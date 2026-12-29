package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	healthProbeConnect      = 5 * time.Second
	healthProbeTimeout      = 15 * time.Second
	healthProbeCatalogBytes = 1 << 20
	healthProbeTextBytes    = 64 << 10
)

// No request, response, provider error or credential can escape in the result.
type healthProbeResult struct {
	Status     string
	HTTPStatus int
	RetryAfter time.Duration
	Tokens     int64
	CostNano   *int64
}

// Use the gateway's actual dialer, including its proxy and address policy.
// A fresh HTTP/1 transport cannot retry a stale pooled connection or replay
// a refused HTTP/2 stream. RoundTrip never follows a Location header.
func (s *Server) dispatchHealthProbe(req *http.Request, limit int64, read func(io.Reader, *healthProbeResult) error) healthProbeResult {
	base := s.gateway.httpClient(healthProbeConnect).Transport.(*http.Transport)
	tr := base.Clone()
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP1(true)
	tr.ForceAttemptHTTP2 = false
	// Clone initializes the shared transport's HTTP/2 defaults and copies its
	// ALPN list. Restrict the clone's TLS offer as well as its HTTP handlers.
	if tr.TLSClientConfig != nil {
		tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
	}
	tr.DisableKeepAlives = true
	tr.MaxResponseHeaderBytes = 32 << 10
	req.GetBody = nil
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return healthProbeResult{Status: probeIOStatus(req.Context(), err)}
	}
	defer resp.Body.Close()
	result := healthProbeResult{HTTPStatus: resp.StatusCode}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		result.Status = "http_error"
		if after := resp.Header.Values("Retry-After"); len(after) == 1 {
			now := time.Now()
			safe := safeUpstreamRetryAfter(after[0], now)
			if seconds, err := strconv.Atoi(safe); err == nil {
				result.RetryAfter = time.Duration(seconds) * time.Second
			} else if when, err := http.ParseTime(safe); err == nil {
				result.RetryAfter = when.Sub(now)
			}
		}
		return result
	}
	if resp.ContentLength > limit {
		result.Status = "too_large"
		return result
	}
	body := &io.LimitedReader{R: resp.Body, N: limit + 1}
	err = read(body, &result)
	switch {
	case body.N == 0:
		result.Status = "too_large"
	case err != nil || req.Context().Err() != nil:
		result.Status = probeIOStatus(req.Context(), err)
	}
	return result
}

func probeIOStatus(ctx context.Context, err error) string {
	var networkErr net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || (errors.As(err, &networkErr) && networkErr.Timeout()) {
		return "timeout"
	}
	return "network_error"
}

func (s *Server) probeCatalog(ctx context.Context, provider Provider) (map[string]bool, healthProbeResult) {
	if _, err := s.gateway.adapters.Get(provider.Protocol); err != nil {
		return nil, healthProbeResult{Status: "unsupported"}
	}
	base, err := normalizeBaseURL(provider.BaseURL, "")
	_, ownerErr := normalizeProviderModelOwner(provider.Protocol, provider.ModelOwner)
	if err != nil || ownerErr != nil || strings.TrimSpace(provider.APIKey) == "" {
		return nil, healthProbeResult{Status: "invalid"}
	}
	var endpoint string
	var auth func(*http.Request, string)
	switch provider.Protocol {
	case ProtocolOpenAI:
		endpoint, auth = openAIEndpointURL(base, "models"), setBearer
	case ProtocolAnthropic:
		endpoint, auth = endpointURL(base, "/v1/models")+"?limit=1000", setAnthropicHeaders
	case ProtocolGemini:
		endpoint, auth = endpointURL(base, "/v1beta/models")+"?pageSize=1000", setGeminiHeaders
	default:
		return nil, healthProbeResult{Status: "unsupported"}
	}
	ctx, cancel := context.WithTimeout(ctx, healthProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, healthProbeResult{Status: "invalid"}
	}
	req.Header.Set("Accept", "application/json")
	auth(req, provider.APIKey)
	var names map[string]bool
	result := s.dispatchHealthProbe(req, healthProbeCatalogBytes, func(r io.Reader, result *healthProbeResult) error {
		body, err := io.ReadAll(r)
		if err == nil && len(body) <= healthProbeCatalogBytes {
			names, result.Status = probeCatalogNames(provider, body)
		}
		return err
	})
	if result.Status != "ok" {
		return nil, result
	}
	return names, result
}

// Only positive matches on the first page are evidence. Never synchronize a
// catalog, fall back to search or fetch metadata on the basis of this request.
func probeCatalogNames(provider Provider, body []byte) (map[string]bool, string) {
	if hasStreamErrorEnvelope(body) {
		return nil, "invalid"
	}
	names := make(map[string]bool)
	if provider.Protocol == ProtocolOpenAI {
		items, shape, err := openAIModelItems(body)
		if err != nil || items == nil {
			return nil, "invalid"
		}
		if len(items) > openAIModelSearchMaxModels {
			return nil, "too_large"
		}
		models, _ := openAIDiscoveredModelsWithDuplicates(items, shape, false, provider.ModelOwner != "")
		models, err = filterProviderDiscoveryModels(provider, models)
		if err != nil {
			return nil, "invalid"
		}
		for _, model := range models {
			names[model.ID] = true
		}
		return names, "ok"
	}
	var page struct {
		Data   []json.RawMessage `json:"data"`
		Models []json.RawMessage `json:"models"`
	}
	if json.Unmarshal(body, &page) != nil {
		return nil, "invalid"
	}
	items, metadata := page.Data, anthropicModelMetadata
	if provider.Protocol == ProtocolGemini {
		items, metadata = page.Models, geminiModelMetadata
	}
	if items == nil {
		return nil, "invalid"
	}
	if len(items) > 1000 {
		return nil, "too_large"
	}
	for _, raw := range items {
		if id, _, ok := metadata(raw); ok {
			names[id] = true
		}
	}
	return names, "ok"
}

func (s *Server) probeText(ctx context.Context, route Route, stream bool) healthProbeResult {
	adapter, err := s.gateway.adapters.Get(route.ProviderProtocol)
	caps := route.Capabilities
	if err != nil || !isBuiltinProtocol(route.ProviderProtocol) || caps.Chat == CapabilityUnsupported ||
		caps.InputText == CapabilityUnsupported || caps.OutputText == CapabilityUnsupported || (stream && caps.Streaming == CapabilityUnsupported) {
		return healthProbeResult{Status: "unsupported"}
	}
	if strings.TrimSpace(route.ProviderAPIKey) == "" || strings.TrimSpace(route.ProviderBaseURL) == "" {
		return healthProbeResult{Status: "invalid"}
	}
	limit := int64(8)
	if route.MaxOutputTokens != nil {
		limit = min(limit, *route.MaxOutputTokens)
	}
	if limit <= 0 {
		return healthProbeResult{Status: "invalid"}
	}
	in := ChatRequest{
		Model: route.UpstreamModel, Stream: stream, RequiresText: true, RequiresTextOutput: true,
		Messages: []ChatMessage{{Role: "user", Content: "Reply only OK."}},
		Raw:      make(map[string]json.RawMessage),
	}
	// The adapters map this to max_completion_tokens for official OpenAI,
	// max_tokens for compatible Chat and Anthropic, and maxOutputTokens for Gemini.
	putJSON(in.Raw, "max_tokens", limit)
	if stream && route.ProviderProtocol == ProtocolOpenAI {
		putJSON(in.Raw, "stream_options", map[string]bool{"include_usage": true})
	}
	ctx, cancel := context.WithTimeout(ctx, healthProbeTimeout)
	defer cancel()
	req, _, err := adapter.BuildChatRequest(ctx, route, in)
	if err != nil {
		return healthProbeResult{Status: "invalid"}
	}
	return s.dispatchHealthProbe(req, healthProbeTextBytes, func(r io.Reader, result *healthProbeResult) error {
		result.Status = "incomplete"
		if stream {
			return result.readTextStream(adapter.NewStreamDecoder(route, in, r), route)
		}
		body, err := io.ReadAll(r)
		if err != nil || len(body) > healthProbeTextBytes {
			return err
		}
		data, usage, text, err := adapter.DecodeChatResponse(route, in, body)
		result.recordProbeUsage(route, usage)
		if err != nil || strings.TrimSpace(text) == "" || !probeTextFrame(data, false) {
			return nil
		}
		// The Chat translation maps some non-final native reasons to "stop".
		if route.ProviderProtocol == ProtocolAnthropic {
			var msg anthropicMessageResponse
			if json.Unmarshal(body, &msg) != nil || normalizeDiagnosticFinish(msg.StopReason) != "stop" {
				return nil
			}
		}
		result.Status = "ok"
		return nil
	})
}

func (result *healthProbeResult) recordProbeUsage(route Route, usage Usage) {
	// The first step in pricing multiplies each count by its per-million
	// price. Discard untrusted counts that could overflow that product.
	const maxCount = math.MaxInt64 / maxPriceNano
	if usage.Quality != "real" || !hasTokenCounts(usage) || *usage.InputTokens < 0 || *usage.InputTokens > maxCount ||
		*usage.OutputTokens < 0 || *usage.OutputTokens > maxCount {
		return
	}
	result.Tokens = *usage.InputTokens + *usage.OutputTokens
	result.CostNano = ComputeCost(route, usage)
}

func (result *healthProbeResult) readTextStream(decoder StreamDecoder, route Route) error {
	hasText := false
	for {
		data, text, usage, _, done, err := decoder.Next()
		if usage != nil {
			result.recordProbeUsage(route, *usage)
		}
		if err != nil {
			var networkErr net.Error
			if errors.As(err, &networkErr) {
				return err
			}
			return nil
		}
		if len(data) != 0 && !probeTextFrame(data, true) {
			return nil
		}
		hasText = hasText || strings.TrimSpace(text) != ""
		if done {
			if reporter, ok := decoder.(streamEvidenceProvider); ok && hasText {
				evidence := reporter.StreamEvidence()
				if evidence.TerminalReceived && evidence.AllChoicesFinished && evidence.ExpectedChoices == 1 && evidence.FinishReasons[0] == "stop" {
					result.Status = "ok"
				}
			}
			return nil
		}
	}
}

// Chat and all three stream decoders return normalized choices. A text
// fragment next to a refusal, a tool call or media cannot establish health.
func probeTextFrame(data []byte, stream bool) bool {
	var frame struct {
		Choices []struct {
			Index int `json:"index"`
			streamChoice
		} `json:"choices"`
	}
	if json.Unmarshal(data, &frame) != nil || len(frame.Choices) > 1 {
		return false
	}
	if len(frame.Choices) == 0 {
		return stream
	}
	choice := frame.Choices[0]
	if choice.Index != 0 || (!stream && rawJSONString(choice.Finish) != "stop") {
		return false
	}
	for _, raw := range []json.RawMessage{choice.Message, choice.Delta} {
		if !hasSemanticValue(raw) {
			continue
		}
		var part streamPart
		if json.Unmarshal(raw, &part) != nil || streamFieldHasText(part.Refusal) || streamMediaPayload(part.Audio) ||
			streamMediaPayload(part.Images) || hasSemanticValue(part.FunctionCall) {
			return false
		}
		if role, _ := part.Role.(string); role != "" && role != "assistant" {
			return false
		}
		var tools []json.RawMessage
		if hasSemanticValue(part.ToolCalls) && (json.Unmarshal(part.ToolCalls, &tools) != nil || len(tools) > 0) {
			return false
		}
	}
	return true
}
