package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type GeminiAdapter struct{}

func NewGeminiAdapter() Adapter         { return &GeminiAdapter{} }
func (*GeminiAdapter) Protocol() string { return ProtocolGemini }

func (*GeminiAdapter) Discover(ctx context.Context, p Provider, client *http.Client) (DiscoveryResult, error) {
	base, err := normalizeBaseURL(p.BaseURL, "https://generativelanguage.googleapis.com/v1beta")
	if err != nil {
		return DiscoveryResult{}, err
	}
	pageToken := ""
	var models []DiscoveredModel
	for page := 0; page < 100; page++ {
		u, _ := url.Parse(endpointURL(base, "/v1beta/models"))
		q := u.Query()
		q.Set("pageSize", "1000")
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		u.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return DiscoveryResult{}, err
		}
		setGeminiHeaders(req, p.APIKey)
		resp, err := client.Do(req)
		if err != nil {
			return DiscoveryResult{}, errors.New("gemini model discovery request failed")
		}
		body, readErr := readAdapterBody(resp.Body)
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return DiscoveryResult{Models: models, HTTPStatus: resp.StatusCode}, fmt.Errorf("gemini model discovery returned HTTP %d", resp.StatusCode)
		}
		if readErr != nil {
			return DiscoveryResult{Models: models, HTTPStatus: resp.StatusCode}, readErr
		}
		var payload struct {
			Models []json.RawMessage `json:"models"`
			Next   string            `json:"nextPageToken"`
		}
		if json.Unmarshal(body, &payload) != nil {
			return DiscoveryResult{HTTPStatus: resp.StatusCode}, errors.New("gemini model discovery returned invalid JSON")
		}
		for _, raw := range payload.Models {
			id, caps, ok := geminiModelMetadata(raw)
			if !ok {
				continue
			}
			models = append(models, DiscoveredModel{ID: id, Metadata: cloneRaw(raw), Capabilities: caps})
		}
		if payload.Next == "" {
			return DiscoveryResult{Models: models, Authoritative: true, HTTPStatus: resp.StatusCode}, nil
		}
		if payload.Next == pageToken {
			return DiscoveryResult{HTTPStatus: resp.StatusCode}, errors.New("gemini model discovery pagination did not advance")
		}
		pageToken = payload.Next
	}
	return DiscoveryResult{}, errors.New("gemini model discovery exceeded pagination limit")
}

func (*GeminiAdapter) DiscoverModel(ctx context.Context, p Provider, modelID string, client *http.Client) (DiscoveredModel, error) {
	modelID, err := normalizeManualModel(modelID)
	if err != nil {
		return DiscoveredModel{}, err
	}
	target := strings.TrimPrefix(modelID, "models/")
	if target == "" || strings.Contains(target, "/") {
		return DiscoveredModel{}, errors.New("gemini model detail requires a model id without a path separator")
	}
	base, err := normalizeBaseURL(p.BaseURL, "https://generativelanguage.googleapis.com/v1beta")
	if err != nil {
		return DiscoveredModel{}, err
	}
	endpoint := strings.TrimRight(endpointURL(base, "/v1beta/models"), "/") + "/" + url.PathEscape(target)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return DiscoveredModel{}, err
	}
	setGeminiHeaders(req, p.APIKey)
	resp, err := client.Do(req)
	if err != nil {
		return DiscoveredModel{}, errors.New("gemini model detail request failed")
	}
	body, readErr := readAdapterBody(resp.Body)
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return DiscoveredModel{}, fmt.Errorf("gemini model detail returned HTTP %d", resp.StatusCode)
	}
	if readErr != nil {
		return DiscoveredModel{}, readErr
	}
	id, caps, ok := geminiModelMetadata(body)
	if !ok {
		return DiscoveredModel{}, errors.New("gemini model detail returned invalid model metadata")
	}
	if id != target {
		return DiscoveredModel{}, errors.New("gemini model detail returned a different model id")
	}
	return DiscoveredModel{ID: modelID, Metadata: cloneRaw(body), Capabilities: caps}, nil
}

func geminiModelMetadata(raw json.RawMessage) (string, Capabilities, bool) {
	var item struct {
		Name     string   `json:"name"`
		Methods  []string `json:"supportedGenerationMethods"`
		Thinking *bool    `json:"thinking"`
	}
	if json.Unmarshal(raw, &item) != nil || item.Name == "" || !containsString(item.Methods, "generateContent") {
		return "", Capabilities{}, false
	}
	id := strings.TrimPrefix(strings.TrimSpace(item.Name), "models/")
	if id == "" {
		return "", Capabilities{}, false
	}
	caps := Capabilities{
		Chat: CapabilitySupported, Streaming: CapabilitySupported, Tools: CapabilityUnknown, Reasoning: CapabilityUnknown,
		InputText: CapabilitySupported, InputImage: CapabilityUnknown, InputAudio: CapabilityUnknown, OutputText: CapabilitySupported,
	}
	if item.Thinking != nil {
		caps.Reasoning = boolCapability(*item.Thinking)
	}
	return id, discoveredCapabilities(ProtocolGemini, raw, caps), true
}

func (*GeminiAdapter) BuildChatRequest(ctx context.Context, route Route, in ChatRequest) (*http.Request, []string, error) {
	if err := validateAdapterSemantics(in, ProtocolGemini); err != nil {
		return nil, nil, err
	}
	model := strings.TrimPrefix(strings.TrimSpace(route.UpstreamModel), "models/")
	if model == "" || strings.Contains(model, "/") {
		return nil, nil, errors.New("gemini route has an invalid upstream model")
	}
	base, err := normalizeBaseURL(route.ProviderBaseURL, "https://generativelanguage.googleapis.com/v1beta")
	if err != nil {
		return nil, nil, err
	}
	contents, system, historicalTools, err := geminiContents(in.Messages)
	if err != nil {
		return nil, nil, semanticConversionError(err)
	}
	if historicalTools && strings.HasPrefix(model, "gemini-3") {
		return nil, nil, semanticConversionError(errors.New("gemini 3 tool continuation is not supported by the Chat Completions adapter"))
	}
	if historicalTools && (explicitReasoning(in.ReasoningEffort) || in.ReasoningFallbackFromExplicit) {
		return nil, nil, semanticConversionError(errors.New("gemini reasoning tool continuation is not supported by the Chat Completions adapter"))
	}
	body := map[string]any{"contents": contents}
	if system != "" {
		body["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": system}}}
	}
	if len(in.Tools) > 0 {
		decls, err := geminiTools(in.Tools)
		if err != nil {
			return nil, nil, semanticConversionError(err)
		}
		body["tools"] = []any{map[string]any{"functionDeclarations": decls}}
	}
	if len(in.ToolChoice) > 0 && strings.TrimSpace(string(in.ToolChoice)) != "null" {
		if len(in.Tools) == 0 {
			return nil, nil, semanticConversionError(errors.New("tool_choice requires tools"))
		}
		cfg, err := geminiToolChoice(in.ToolChoice)
		if err != nil {
			return nil, nil, semanticConversionError(err)
		}
		body["toolConfig"] = map[string]any{"functionCallingConfig": cfg}
	}
	if parallel, exists, err := rawBool(in.Raw, "parallel_tool_calls"); err != nil {
		return nil, nil, semanticConversionError(err)
	} else if exists && !parallel {
		return nil, nil, semanticConversionError(errors.New("gemini has no documented equivalent for parallel_tool_calls=false"))
	}
	if n, exists, err := rawInt(in.Raw, "n"); err != nil {
		return nil, nil, semanticConversionError(err)
	} else if exists && n != 1 {
		return nil, nil, semanticConversionError(errors.New("gemini adapter does not support n greater than 1"))
	}
	gen := make(map[string]any)
	copyGeminiSampling(gen, in.Raw)
	if raw, ok := in.Raw["stop"]; ok {
		stops, err := stringSlice(raw)
		if err != nil {
			return nil, nil, semanticConversionError(err)
		}
		gen["stopSequences"] = stops
	}
	if n, ok, err := rawInt(in.Raw, "max_completion_tokens", "max_tokens"); err != nil {
		return nil, nil, semanticConversionError(err)
	} else if ok {
		gen["maxOutputTokens"] = n
	}
	if err := geminiReasoning(gen, model, in.ReasoningEffort); err != nil {
		return nil, nil, semanticConversionError(err)
	}
	if len(gen) > 0 {
		body["generationConfig"] = gen
	}
	changes := geminiDroppedFields(in.Raw)
	if chatMessagesHaveImageDetail(in.Messages) {
		changes = append(changes, "image_url.detail:ignored_by_gemini")
	}
	suffix := "/v1beta/models/" + url.PathEscape(model) + ":generateContent"
	endpoint := endpointURL(base, suffix)
	if in.Stream {
		endpoint = endpointURL(base, "/v1beta/models/"+url.PathEscape(model)+":streamGenerateContent")
		u, _ := url.Parse(endpoint)
		q := u.Query()
		q.Set("alt", "sse")
		u.RawQuery = q.Encode()
		endpoint = u.String()
	}
	req, err := jsonRequest(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, nil, semanticConversionError(err)
	}
	setGeminiHeaders(req, route.ProviderAPIKey)
	if in.Stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	return req, changes, nil
}

func (*GeminiAdapter) DecodeChatResponse(route Route, in ChatRequest, body []byte) ([]byte, Usage, string, error) {
	if err := explicitProviderResponseError(ProtocolGemini, body, route.ProviderAPIKey); err != nil {
		return nil, Usage{}, "", err
	}
	var response geminiResponse
	if json.Unmarshal(body, &response) != nil {
		return nil, Usage{}, "", protocolError("upstream_invalid_json", "gemini chat response is invalid JSON")
	}
	choices, text, err := decodeGeminiCandidates(response.Candidates)
	if err != nil {
		return nil, Usage{}, "", err
	}
	if len(choices) == 0 {
		if response.PromptFeedback.BlockReason == "" {
			return nil, Usage{}, "", protocolError("upstream_invalid_response", "gemini chat response contains no candidates")
		}
		choices = []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": ""}, "finish_reason": "content_filter"}}
	}
	u := parseGeminiUsage(response.Usage)
	u = estimateMessageUsage(u, in.Messages, text, adapterEstimate)
	id := response.ResponseID
	if id == "" {
		id = "gemini-" + fmt.Sprint(time.Now().UnixNano())
	}
	out := map[string]any{"id": id, "object": "chat.completion", "created": time.Now().Unix(), "model": in.Model, "choices": choices, "usage": openAIUsageObject(u)}
	b, err := json.Marshal(out)
	return b, u, text, err
}

func (*GeminiAdapter) NewStreamDecoder(route Route, in ChatRequest, r io.Reader) StreamDecoder {
	return &geminiStreamDecoder{sse: NewSSEReader(r), model: in.Model, providerKey: route.ProviderAPIKey, created: time.Now().Unix(), exposeUsage: wantsStreamUsage(in.Raw), diagnostic: streamDiagnosticState{inferChoices: true}}
}

type geminiResponse struct {
	Error          json.RawMessage   `json:"error"`
	Type           json.RawMessage   `json:"type"`
	Candidates     []geminiCandidate `json:"candidates"`
	Usage          json.RawMessage   `json:"usageMetadata"`
	ResponseID     string            `json:"responseId"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
}
type geminiCandidate struct {
	Index   int `json:"index"`
	Content struct {
		Parts []json.RawMessage `json:"parts"`
	} `json:"content"`
	FinishReason string `json:"finishReason"`
}
type geminiFunctionCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// Preserve the native part boundaries: signatures cannot be moved between or
// concatenated with other parts. ToolCallIDs relate id-less native calls to the
// IDs generated for Chat Completions without modifying the signed native part.
type geminiReplayParts struct {
	Version     int               `json:"version"`
	Parts       []json.RawMessage `json:"parts"`
	ToolCallIDs []string          `json:"tool_call_ids,omitempty"`
}

type geminiStreamCandidate struct {
	retained                         int
	sentRole, finished, hasSignature bool
	nextToolIndex                    int
	parts                            []json.RawMessage
	callIDs                          []string
	seenCallIDs                      map[string]bool
}

type geminiStreamDecoder struct {
	streamProgressCallback
	sse           *SSEReader
	model, id     string
	providerKey   string
	created       int64
	usage         Usage
	exposeUsage   bool
	candidates    map[int]*geminiStreamCandidate
	promptBlocked bool
	partBytes     int // cumulative protocol limit, including finished candidates
	retained      int // live replay data only
	diagnostic    streamDiagnosticState
}

func (d *geminiStreamDecoder) StreamEvidence() StreamEvidence { return d.diagnostic.snapshot() }

func (d *geminiStreamDecoder) Next() ([]byte, string, *Usage, bool, bool, error) {
	for {
		event, data, err := d.sse.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				for _, state := range d.candidates {
					if !state.finished {
						return nil, "", usagePtrIfKnown(d.usage), false, false, protocolError("upstream_incomplete_response", "gemini stream ended before a candidate finish reason")
					}
				}
				if len(d.candidates) > 0 || d.promptBlocked {
					d.diagnostic.terminalReceived = true
				}
				// With no candidates validOutput remains false, so the executor
				// rejects even a usage-only stream as ending before output.
				return nil, "", usagePtrIfKnown(d.usage), false, true, nil
			}
			return nil, "", nil, false, false, err
		}
		if event == "error" {
			return nil, "", nil, false, false, newProviderStreamError(ProtocolGemini, data, d.providerKey, false)
		}
		var response geminiResponse
		if json.Unmarshal(data, &response) != nil {
			// A malformed candidate must not mask an explicit provider error.
			if hasStreamErrorEnvelope(data) {
				return nil, "", nil, false, false, newProviderStreamError(ProtocolGemini, data, d.providerKey, false)
			}
			return nil, "", nil, false, false, protocolError("upstream_invalid_json", "gemini stream returned invalid JSON")
		}
		if providerErrorEnvelope(response.Error, response.Type) {
			return nil, "", nil, false, false, newProviderStreamError(ProtocolGemini, data, d.providerKey, false)
		}
		if response.ResponseID != "" {
			d.id = response.ResponseID
		}
		if d.id == "" {
			d.id = "gemini-stream"
		}
		if d.candidates == nil {
			d.candidates = make(map[int]*geminiStreamCandidate)
		}
		chunkChoices := make([]any, 0, len(response.Candidates))
		var text strings.Builder
		// Publish progress only after every part/candidate in this event passes
		// validation, including hidden thought text that is absent from output.
		progress := false
		seenCandidates := make(map[int]bool)
		for _, candidate := range response.Candidates {
			if candidate.Index < 0 || seenCandidates[candidate.Index] || d.promptBlocked {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "gemini stream returned an invalid candidate")
			}
			seenCandidates[candidate.Index] = true
			d.diagnostic.observeChoice(candidate.Index, candidate.FinishReason)
			if err := validateGeminiFinish(candidate.FinishReason); err != nil {
				return nil, "", nil, false, false, err
			}
			state := d.candidates[candidate.Index]
			if state == nil {
				// Even candidates with no parts allocate per-stream state.
				if len(d.candidates) >= maxDiagnosticChoices {
					return nil, "", nil, false, false, protocolError("upstream_event_too_large", "gemini stream has too many candidates")
				}
				state = &geminiStreamCandidate{seenCallIDs: make(map[string]bool)}
				d.candidates[candidate.Index] = state
			}
			if state.finished {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "gemini stream returned a candidate after its finish reason")
			}
			delta := map[string]any{}
			if !state.sentRole {
				delta["role"] = "assistant"
				state.sentRole = true
			}
			toolDeltas := make([]any, 0)
			for _, raw := range candidate.Content.Parts {
				part, recognized, err := decodeGeminiPart(raw)
				if err != nil {
					return nil, "", nil, false, false, err
				}
				if !recognized {
					continue
				}
				progress = progress || part.progress
				d.partBytes += len(raw)
				if d.partBytes > adapterMaxBodyBytes {
					return nil, "", nil, false, false, protocolError("upstream_event_too_large", "gemini stream parts exceed size limit")
				}
				state.parts = append(state.parts, raw)
				state.retained += cap(raw)
				d.retained += cap(raw)
				state.hasSignature = state.hasSignature || part.hasSignature
				if part.text != "" {
					delta["content"] = stringValue(delta["content"]) + part.text
					text.WriteString(part.text)
				}
				if part.call != nil {
					id := part.call.ID
					if id == "" {
						id = fmt.Sprintf("call_gemini_%d_%d", candidate.Index, len(state.parts)-1)
					}
					if state.seenCallIDs[id] {
						return nil, "", nil, false, false, protocolError("upstream_invalid_response", "gemini stream repeated a complete function call id")
					}
					state.seenCallIDs[id] = true
					state.callIDs = append(state.callIDs, id)
					toolDeltas = append(toolDeltas, map[string]any{"index": state.nextToolIndex, "id": id, "type": "function", "function": map[string]any{"name": part.call.Name, "arguments": compactRaw(part.call.Args, 1<<20)}})
					state.nextToolIndex++
				}
			}
			if len(toolDeltas) > 0 {
				delta["tool_calls"] = toolDeltas
			}
			if candidate.FinishReason != "" {
				state.finished = true
				if state.hasSignature {
					delta["gateway_gemini_parts"] = geminiReplayParts{Version: 1, Parts: state.parts, ToolCallIDs: state.callIDs}
				}
				// Preserve the finished marker for late events, releasing the
				// replay data once this final chunk has taken ownership.
				d.retained -= state.retained
				state.retained = 0
				state.parts, state.callIDs, state.seenCallIDs = nil, nil, nil
			}
			finish := geminiFinish(candidate.FinishReason, state.nextToolIndex > 0)
			chunkChoices = append(chunkChoices, map[string]any{"index": candidate.Index, "delta": delta, "finish_reason": nullableFinish(candidate.FinishReason, finish)})
		}
		d.usage = mergeGeminiUsage(d.usage, response.Usage)
		d.diagnostic.observeUsage(d.usage)
		if len(chunkChoices) == 0 && response.PromptFeedback.BlockReason != "" {
			if len(d.candidates) > 0 || d.promptBlocked {
				return nil, "", nil, false, false, protocolError("upstream_invalid_response", "gemini stream returned contradictory prompt feedback")
			}
			d.promptBlocked = true
			d.diagnostic.observeChoice(0, "content_filter")
			chunkChoices = append(chunkChoices, map[string]any{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": "content_filter"})
		}
		if len(chunkChoices) == 0 && (usagePtrIfKnown(d.usage) == nil || !d.exposeUsage) {
			continue
		}
		out := map[string]any{"id": d.id, "object": "chat.completion.chunk", "created": d.created, "model": d.model, "choices": chunkChoices}
		if u := usagePtrIfKnown(d.usage); u != nil && d.exposeUsage {
			out["usage"] = openAIUsageObject(*u)
		}
		b, _ := json.Marshal(out)
		if progress {
			d.reportProgress()
		}
		return b, text.String(), usagePtrIfKnown(d.usage), len(chunkChoices) > 0, false, nil
	}
}

type decodedGeminiPart struct {
	text         string
	call         *geminiFunctionCall
	hasSignature bool
	progress     bool // Records hidden text presence without retaining its value.
}

func decodeGeminiPart(raw json.RawMessage) (decodedGeminiPart, bool, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini response part has invalid shape")
	}
	for field := range fields {
		switch field {
		case "text", "thought", "thoughtSignature", "functionCall":
			if string(bytes.TrimSpace(fields[field])) == "null" {
				return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini response part has invalid null fields")
			}
		default:
			return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini returned a part that Chat Completions cannot represent")
		}
	}
	var p struct {
		Text             string              `json:"text"`
		Thought          bool                `json:"thought"`
		ThoughtSignature string              `json:"thoughtSignature"`
		FunctionCall     *geminiFunctionCall `json:"functionCall"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini response part has invalid shape")
	}
	part := decodedGeminiPart{hasSignature: p.ThoughtSignature != ""}
	if p.FunctionCall != nil {
		if _, hasText := fields["text"]; hasText || p.Thought {
			return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini functionCall cannot also contain text or a thought")
		}
		var callFields map[string]json.RawMessage
		if json.Unmarshal(fields["functionCall"], &callFields) != nil {
			return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini functionCall has invalid shape")
		}
		for field := range callFields {
			switch field {
			case "id", "name", "args":
			default:
				// GenerateContent returns complete object-valued args. Partial
				// arguments from other Google protocols need a separate adapter.
				return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini functionCall contains unsupported fields or partial arguments")
			}
		}
		if p.FunctionCall.Name == "" {
			return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini functionCall is missing name")
		}
		if len(p.FunctionCall.Args) == 0 {
			p.FunctionCall.Args = json.RawMessage(`{}`)
		}
		if !validNativeToolInput(p.FunctionCall.Args) {
			return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini functionCall args must be a complete JSON object")
		}
		part.call = p.FunctionCall
		part.progress = true
		return part, true, nil
	}
	if _, exists := fields["functionCall"]; exists {
		return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini functionCall has invalid shape")
	}
	// A signature is opaque metadata, not a marker for hidden text.
	if !p.Thought {
		part.text = p.Text
	}
	_, hasText := fields["text"]
	if !hasText && !p.Thought && !part.hasSignature {
		return decodedGeminiPart{}, false, protocolError("upstream_invalid_response", "gemini returned an empty or unsupported response part")
	}
	part.progress = p.Text != ""
	return part, true, nil
}

func decodeGeminiCandidates(candidates []geminiCandidate) ([]any, string, error) {
	choices := make([]any, 0, len(candidates))
	var allText strings.Builder
	seenCandidates := make(map[int]bool)
	for _, candidate := range candidates {
		if candidate.Index < 0 || seenCandidates[candidate.Index] {
			return nil, "", protocolError("upstream_invalid_response", "gemini chat response has an invalid or incomplete candidate")
		}
		if candidate.FinishReason == "" {
			return nil, "", protocolError("upstream_incomplete_response", "gemini chat response has an invalid or incomplete candidate")
		}
		seenCandidates[candidate.Index] = true
		if err := validateGeminiFinish(candidate.FinishReason); err != nil {
			return nil, "", err
		}
		var text strings.Builder
		calls := make([]ToolCall, 0)
		hasSignature := false
		callIDs := make([]string, 0)
		seenCallIDs := make(map[string]bool)
		for pi, raw := range candidate.Content.Parts {
			part, recognized, err := decodeGeminiPart(raw)
			if err != nil {
				return nil, "", err
			}
			if !recognized {
				continue
			}
			text.WriteString(part.text)
			hasSignature = hasSignature || part.hasSignature
			if part.call != nil {
				id := part.call.ID
				if id == "" {
					id = fmt.Sprintf("call_gemini_%d_%d", candidate.Index, pi)
				}
				if seenCallIDs[id] {
					return nil, "", protocolError("upstream_invalid_response", "gemini response repeated a function call id")
				}
				seenCallIDs[id] = true
				callIDs = append(callIDs, id)
				calls = append(calls, ToolCall{ID: id, Type: "function", Function: ToolFunctionCall{Name: part.call.Name, Arguments: compactRaw(part.call.Args, 1<<20)}})
			}
		}
		msg := map[string]any{"role": "assistant", "content": text.String()}
		if hasSignature {
			msg["gateway_gemini_parts"] = geminiReplayParts{Version: 1, Parts: candidate.Content.Parts, ToolCallIDs: callIDs}
		}
		if len(calls) > 0 {
			msg["tool_calls"] = calls
		}
		choices = append(choices, map[string]any{"index": candidate.Index, "message": msg, "finish_reason": geminiFinish(candidate.FinishReason, len(calls) > 0)})
		allText.WriteString(text.String())
	}
	return choices, allText.String(), nil
}

func geminiReplayForMessage(m ChatMessage) (*geminiReplayParts, error) {
	raw, exists := m.Extensions["gateway_gemini_parts"]
	if !exists {
		return nil, nil
	}
	if m.Role != "assistant" || len(raw) > adapterMaxBodyBytes {
		return nil, errors.New("gateway_gemini_parts requires a bounded assistant history message")
	}
	var replay geminiReplayParts
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&replay) != nil || replay.Version != 1 || len(replay.Parts) == 0 {
		return nil, errors.New("gateway_gemini_parts has an unsupported or invalid shape")
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return nil, errors.New("gateway_gemini_parts has trailing data")
	}
	visible, err := requireTextContent(m.Content, "assistant replay")
	if err != nil {
		return nil, err
	}
	var text strings.Builder
	hasSignature := false
	callIndex := 0
	seenIDs := make(map[string]bool)
	for _, rawPart := range replay.Parts {
		part, recognized, err := decodeGeminiPart(rawPart)
		if err != nil || !recognized {
			return nil, errors.New("gateway_gemini_parts contains an unsupported native part")
		}
		text.WriteString(part.text)
		hasSignature = hasSignature || part.hasSignature
		if part.call == nil {
			continue
		}
		if callIndex >= len(m.ToolCalls) || callIndex >= len(replay.ToolCallIDs) {
			return nil, errors.New("gateway_gemini_parts does not match assistant tool calls")
		}
		call := m.ToolCalls[callIndex]
		id := replay.ToolCallIDs[callIndex]
		if id == "" || seenIDs[id] || call.ID != id || call.Type != "function" || call.Function.Name != part.call.Name ||
			(part.call.ID != "" && part.call.ID != id) || !geminiJSONEqual([]byte(call.Function.Arguments), part.call.Args) {
			return nil, errors.New("gateway_gemini_parts does not match assistant tool calls")
		}
		seenIDs[id] = true
		callIndex++
	}
	if !hasSignature || text.String() != visible || callIndex != len(m.ToolCalls) || callIndex != len(replay.ToolCallIDs) {
		return nil, errors.New("gateway_gemini_parts does not match signed assistant content")
	}
	return &replay, nil
}

func geminiJSONEqual(a, b []byte) bool {
	decode := func(raw []byte) (any, bool) {
		if len(raw) > adapterMaxBodyBytes || !json.Valid(raw) {
			return nil, false
		}
		var value any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&value) != nil {
			return nil, false
		}
		return value, true
	}
	av, aok := decode(a)
	bv, bok := decode(b)
	return aok && bok && geminiJSONValuesEqual(av, bv)
}

func geminiJSONValuesEqual(a, b any) bool {
	switch av := a.(type) {
	case json.Number:
		bv, ok := b.(json.Number)
		if !ok {
			return false
		}
		an, aok := geminiCanonicalNumber(av)
		bn, bok := geminiCanonicalNumber(bv)
		return aok && bok && an == bn
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for key, value := range av {
			other, exists := bv[key]
			if !exists || !geminiJSONValuesEqual(value, other) {
				return false
			}
		}
		return true
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i, value := range av {
			if !geminiJSONValuesEqual(value, bv[i]) {
				return false
			}
		}
		return true
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case nil:
		return b == nil
	default:
		return false
	}
}

type geminiExactNumber struct {
	negative        bool
	digits          string
	decimalExponent int64
}

// A number is compared as signed digits * 10^decimalExponent. No decimal
// expansion or float conversion is performed, so large integer precision and
// exponent-sized memory allocation are avoided. This is comparison metadata
// only: signed native parts are always replayed in their original JSON form.
func geminiCanonicalNumber(number json.Number) (geminiExactNumber, bool) {
	const maxExponent int64 = 1_000_000
	text := number.String()
	if len(text) == 0 || len(text) > adapterMaxBodyBytes {
		return geminiExactNumber{}, false
	}
	negative := text[0] == '-'
	if negative {
		text = text[1:]
	}
	var exponent int64
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		parsed, err := strconv.ParseInt(text[i+1:], 10, 32)
		if err != nil || parsed < -maxExponent || parsed > maxExponent {
			return geminiExactNumber{}, false
		}
		exponent = parsed
		text = text[:i]
	}
	if i := strings.IndexByte(text, '.'); i >= 0 {
		exponent -= int64(len(text) - i - 1)
		text = text[:i] + text[i+1:]
	}
	text = strings.TrimLeft(text, "0")
	if text == "" {
		return geminiExactNumber{digits: "0"}, true
	}
	digits := strings.TrimRight(text, "0")
	exponent += int64(len(text) - len(digits))
	return geminiExactNumber{negative: negative, digits: digits, decimalExponent: exponent}, true
}

func geminiContents(in []ChatMessage) ([]map[string]any, string, bool, error) {
	out := make([]map[string]any, 0, len(in))
	var systems []string
	seen := false
	callNames := map[string]string{}
	providerCallIDs := map[string]string{}
	historicalTools := false
	var toolTurn map[string]any // user content collecting the tool results that directly follow one another
	for i, m := range in {
		if m.Role != "tool" {
			toolTurn = nil
		}
		replay, err := geminiReplayForMessage(m)
		if err != nil {
			return nil, "", false, err
		}
		switch m.Role {
		case "system", "developer":
			if seen {
				return nil, "", false, errors.New("gemini cannot preserve a non-leading system message")
			}
			s, err := requireTextContent(m.Content, fmt.Sprintf("message %d", i))
			if err != nil {
				return nil, "", false, err
			}
			systems = append(systems, s)
		case "user":
			seen = true
			parts, err := geminiUserParts(m.Content, fmt.Sprintf("message %d", i))
			if err != nil {
				return nil, "", false, err
			}
			out = append(out, map[string]any{"role": "user", "parts": parts})
		case "assistant":
			seen = true
			if replay != nil {
				callIndex := 0
				for _, raw := range replay.Parts {
					part, _, _ := decodeGeminiPart(raw) // Already validated above.
					if part.call != nil {
						id := replay.ToolCallIDs[callIndex]
						callNames[id] = part.call.Name
						providerCallIDs[id] = part.call.ID
						callIndex++
						historicalTools = true
					}
				}
				out = append(out, map[string]any{"role": "model", "parts": replay.Parts})
				continue
			}
			parts := make([]any, 0, len(m.ToolCalls)+1)
			s, err := requireTextContent(m.Content, fmt.Sprintf("message %d", i))
			if err != nil {
				return nil, "", false, err
			}
			if s != "" {
				parts = append(parts, map[string]any{"text": s})
			}
			for _, call := range m.ToolCalls {
				if call.ID == "" || call.Function.Name == "" {
					return nil, "", false, errors.New("assistant tool call is missing id or name")
				}
				args := json.RawMessage(call.Function.Arguments)
				if !validNativeToolInput(args) {
					return nil, "", false, errors.New("assistant tool arguments must be one complete JSON object")
				}
				parts = append(parts, map[string]any{"functionCall": map[string]any{"id": call.ID, "name": call.Function.Name, "args": args}})
				callNames[call.ID] = call.Function.Name
				providerCallIDs[call.ID] = call.ID
				historicalTools = true
			}
			out = append(out, map[string]any{"role": "model", "parts": parts})
		case "tool":
			seen = true
			name := callNames[m.ToolCallID]
			if m.ToolCallID == "" || name == "" {
				return nil, "", false, errors.New("gemini tool result cannot be matched to a preceding tool call")
			}
			s, err := requireTextContent(m.Content, fmt.Sprintf("message %d", i))
			if err != nil {
				return nil, "", false, err
			}
			response := map[string]any{"name": name, "response": geminiFunctionResponseValue(s)}
			if id := providerCallIDs[m.ToolCallID]; id != "" {
				response["id"] = id
			}
			part := map[string]any{"functionResponse": response}
			if toolTurn == nil {
				toolTurn = map[string]any{"role": "user", "parts": []any{part}}
				out = append(out, toolTurn)
			} else {
				// Gemini requires all responses to one parallel function-call turn in a single user content.
				toolTurn["parts"] = append(toolTurn["parts"].([]any), part)
			}
			historicalTools = true
		default:
			return nil, "", false, fmt.Errorf("gemini does not support message role %q", m.Role)
		}
	}
	return out, strings.Join(systems, "\n\n"), historicalTools, nil
}

func geminiUserParts(content any, where string) ([]any, error) {
	canonical, _, err := parseChatContent(content)
	if err != nil {
		return nil, fmt.Errorf("%s contains invalid content: %w", where, err)
	}
	parts := make([]any, 0, len(canonical))
	for _, part := range canonical {
		switch part.Type {
		case "text":
			parts = append(parts, map[string]any{"text": part.Text})
		case "input_audio":
			if part.InputAudio == nil {
				return nil, fmt.Errorf("%s contains an empty audio block", where)
			}
			mimeType := ""
			switch part.InputAudio.Format {
			case "wav":
				mimeType = "audio/wav"
			case "mp3":
				mimeType = "audio/mp3"
			default:
				return nil, fmt.Errorf("%s contains unsupported audio format %q", where, part.InputAudio.Format)
			}
			parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": mimeType, "data": part.InputAudio.Data}})
		case "image_url":
			if part.ImageURL == nil {
				return nil, fmt.Errorf("%s contains an empty image block", where)
			}
			image, err := validateImageData(*part.ImageURL)
			if err != nil {
				return nil, fmt.Errorf("%s contains invalid image data: %w", where, err)
			}
			parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": image.mimeType, "data": image.base64Data}})
		default:
			return nil, fmt.Errorf("%s contains unsupported content type %q", where, part.Type)
		}
	}
	return parts, nil
}

// A JSON-object tool result is forwarded as the response object. Numbers stay
// json.Number so integers beyond float64 precision are not rounded.
func geminiFunctionResponseValue(s string) map[string]any {
	var obj map[string]any
	decoder := json.NewDecoder(strings.NewReader(s))
	decoder.UseNumber()
	if decoder.Decode(&obj) == nil && obj != nil {
		if _, err := decoder.Token(); err == io.EOF {
			return obj
		}
	}
	return map[string]any{"result": s}
}
func geminiTools(rawTools []json.RawMessage) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(rawTools))
	for _, raw := range rawTools {
		var t struct {
			Type     string `json:"type"`
			Function struct {
				Name, Description string
				Parameters        json.RawMessage `json:"parameters"`
				Strict            bool            `json:"strict"`
			} `json:"function"`
		}
		if json.Unmarshal(raw, &t) != nil || t.Type != "function" || t.Function.Name == "" {
			return nil, errors.New("gemini only supports valid function tools")
		}
		if t.Function.Strict {
			return nil, errors.New("gemini cannot guarantee OpenAI strict tool schema semantics")
		}
		decl := map[string]any{"name": t.Function.Name, "description": t.Function.Description}
		if len(t.Function.Parameters) > 0 {
			if !json.Valid(t.Function.Parameters) {
				return nil, errors.New("tool parameters are invalid JSON")
			}
			decl["parametersJsonSchema"] = t.Function.Parameters
		}
		out = append(out, decl)
	}
	return out, nil
}
func geminiToolChoice(raw json.RawMessage) (map[string]any, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "none":
			return map[string]any{"mode": "NONE"}, nil
		case "auto":
			return map[string]any{"mode": "AUTO"}, nil
		case "required":
			return map[string]any{"mode": "ANY"}, nil
		default:
			return nil, fmt.Errorf("unsupported tool_choice %q", s)
		}
	}
	var v struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Type != "function" || v.Function.Name == "" {
		return nil, errors.New("invalid tool_choice")
	}
	return map[string]any{"mode": "ANY", "allowedFunctionNames": []string{v.Function.Name}}, nil
}
func geminiReasoning(gen map[string]any, model, effort string) error {
	effort = strings.TrimSpace(effort)
	switch effort {
	case "", "default":
		return nil
	case "none":
		if strings.HasPrefix(model, "gemini-2.5-flash") {
			gen["thinkingConfig"] = map[string]any{"thinkingBudget": 0}
			return nil
		}
		return errors.New("gemini model has no documented lossless mapping for reasoning_effort=none")
	case "minimal", "low", "medium", "high":
		if strings.HasPrefix(model, "gemini-2.5-") {
			return errors.New("gemini 2.5 thinkingBudget has no documented semantic effort conversion")
		}
		if effort == "minimal" && strings.Contains(model, "pro") {
			return errors.New("gemini Pro model does not document minimal thinking level")
		}
		gen["thinkingConfig"] = map[string]any{"thinkingLevel": effort}
		return nil
	case "xhigh":
		return errors.New("gemini has no documented xhigh thinking level")
	default:
		return fmt.Errorf("unsupported reasoning_effort %q", effort)
	}
}
func copyGeminiSampling(dst map[string]any, raw map[string]json.RawMessage) {
	pairs := map[string]string{"temperature": "temperature", "top_p": "topP", "top_k": "topK"}
	for src, target := range pairs {
		if v, ok := raw[src]; ok {
			var n any
			if json.Unmarshal(v, &n) == nil {
				dst[target] = n
			}
		}
	}
}
func parseGeminiUsage(raw json.RawMessage) Usage {
	var v struct {
		Prompt     *int64 `json:"promptTokenCount"`
		Candidates *int64 `json:"candidatesTokenCount"`
		Thoughts   *int64 `json:"thoughtsTokenCount"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return Usage{}
	}
	var output *int64
	if v.Candidates != nil || v.Thoughts != nil {
		n := value64(v.Candidates) + value64(v.Thoughts)
		output = &n
	}
	u := Usage{InputTokens: v.Prompt, OutputTokens: output, ReasoningTokens: v.Thoughts}
	if v.Prompt != nil || output != nil {
		u.Quality = "real"
	}
	return u
}
func mergeGeminiUsage(old Usage, raw json.RawMessage) Usage {
	n := parseGeminiUsage(raw)
	if n.InputTokens != nil {
		old.InputTokens = n.InputTokens
	}
	if n.OutputTokens != nil {
		old.OutputTokens = n.OutputTokens
	}
	if n.ReasoningTokens != nil {
		old.ReasoningTokens = n.ReasoningTokens
	}
	if old.InputTokens != nil || old.OutputTokens != nil {
		old.Quality = "real"
	}
	return old
}
func validateGeminiFinish(reason string) error {
	switch reason {
	case "", "STOP", "MAX_TOKENS", "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		return nil
	case "MALFORMED_FUNCTION_CALL":
		return protocolError("upstream_invalid_response", "gemini returned a malformed function call")
	default:
		return protocolError("upstream_invalid_response", "gemini returned an unsupported or unsuccessful finish reason")
	}
}

func geminiFinish(reason string, hasTools bool) string {
	switch reason {
	case "STOP", "":
		if hasTools {
			return "tool_calls"
		}
		return "stop"
	case "MAX_TOKENS":
		return "length"
	case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		return "content_filter"
	case "MALFORMED_FUNCTION_CALL":
		return "stop"
	default:
		return "stop"
	}
}
func nullableFinish(raw, mapped string) any {
	if raw == "" {
		return nil
	}
	return mapped
}
func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
func setGeminiHeaders(req *http.Request, key string) {
	if key != "" {
		req.Header.Set("x-goog-api-key", key)
	}
}
func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
func geminiDroppedFields(raw map[string]json.RawMessage) []string {
	known := map[string]bool{"model": true, "messages": true, "stream": true, "stream_options": true, "tools": true, "tool_choice": true, "reasoning_effort": true, "max_completion_tokens": true, "max_tokens": true, "temperature": true, "top_p": true, "top_k": true, "stop": true, "parallel_tool_calls": true, "n": true}
	var out []string
	for k := range raw {
		if !known[k] {
			out = append(out, k+":dropped_unsupported_for_gemini")
		}
	}
	return sortedChanges(out)
}
