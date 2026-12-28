package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

const adapterMaxBodyBytes = 32 << 20
const probeRawResponseBytes = 32 << 10
const openAIModelSearchPageSize = 100
const openAIModelSearchMaxPages = 100
const openAIModelSearchMaxModels = 10000

type OpenAIAdapter struct{}

func NewOpenAIAdapter() Adapter         { return &OpenAIAdapter{} }
func (*OpenAIAdapter) Protocol() string { return ProtocolOpenAI }

func (*OpenAIAdapter) Discover(ctx context.Context, p Provider, client *http.Client) (DiscoveryResult, error) {
	base, err := normalizeBaseURL(p.BaseURL, "https://api.openai.com/v1")
	if err != nil {
		return DiscoveryResult{}, err
	}
	primary, primaryErr := discoverOpenAIModelsAtURL(ctx, p, client, openAIEndpointURL(base, "models"))
	if primaryErr == nil {
		return enrichOpenAIDocumentedCatalog(ctx, p, client, primary), nil
	}
	if !shouldFallbackOpenAIModelDiscovery(primary) {
		return primary, primaryErr
	}

	fallback, fallbackErr := discoverOpenAIModelSearch(ctx, p, client, base)
	fallback.Debug.FallbackFrom = primary.Debug.URL
	fallback.Debug.FallbackReason = truncateUTF8(primaryErr.Error(), 512)
	if fallbackErr == nil {
		return enrichOpenAIDocumentedCatalog(ctx, p, client, fallback), nil
	}
	return fallback, fmt.Errorf("openai model discovery failed at the standard endpoint: %v; fallback /models/search failed: %w", primaryErr, fallbackErr)
}

func (*OpenAIAdapter) DiscoverModel(ctx context.Context, p Provider, modelID string, client *http.Client) (DiscoveredModel, error) {
	modelID, err := normalizeManualModel(modelID)
	if err != nil {
		return DiscoveredModel{}, err
	}
	base, err := normalizeBaseURL(p.BaseURL, "https://api.openai.com/v1")
	if err != nil {
		return DiscoveredModel{}, err
	}
	endpoint := strings.TrimRight(openAIEndpointURL(base, "models"), "/") + "/" + url.PathEscape(modelID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return DiscoveredModel{}, err
	}
	req.Header.Set("Accept", "application/json")
	setBearer(req, p.APIKey)
	resp, err := client.Do(req)
	if err != nil {
		return DiscoveredModel{}, errors.New("openai model detail request failed")
	}
	body, readErr := readAdapterBody(resp.Body)
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return DiscoveredModel{}, fmt.Errorf("openai model detail returned HTTP %d", resp.StatusCode)
	}
	if readErr != nil {
		return DiscoveredModel{}, readErr
	}
	metadata, err := openAIModelDetailObject(body, modelID)
	if err != nil {
		return DiscoveredModel{}, err
	}
	return enrichOpenAIDocumentedModel(ctx, p, client, DiscoveredModel{ID: modelID, Metadata: metadata, Capabilities: discoveredCapabilities(ProtocolOpenAI, metadata, unknownCapabilities())}), nil
}

func openAIModelDetailObject(body []byte, modelID string) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil || object == nil {
		return nil, errors.New("openai model detail returned invalid JSON")
	}
	if raw, ok := object["error"]; ok && len(raw) > 0 && string(raw) != "null" {
		return nil, errors.New("openai model detail returned an error object")
	}
	metadata := json.RawMessage(body)
	if _, hasID := object["id"]; !hasID {
		if raw, ok := object["data"]; ok {
			var nested map[string]json.RawMessage
			if json.Unmarshal(raw, &nested) == nil && nested != nil {
				object = nested
				metadata = cloneRaw(raw)
			}
		}
	}
	if rawID, ok := object["id"]; ok {
		var returnedID string
		if json.Unmarshal(rawID, &returnedID) == nil && strings.TrimSpace(returnedID) != "" && strings.TrimSpace(returnedID) != modelID {
			return nil, errors.New("openai model detail returned a different model id")
		}
	}
	return cloneRaw(metadata), nil
}

func shouldFallbackOpenAIModelDiscovery(result DiscoveryResult) bool {
	if result.HTTPStatus >= 200 && result.HTTPStatus < 300 {
		return true
	}
	switch result.HTTPStatus {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	default:
		return false
	}
}

func discoverOpenAIModelsAtURL(ctx context.Context, p Provider, client *http.Client, endpoint string) (DiscoveryResult, error) {
	result, items, shape, _, err := requestOpenAIModelPage(ctx, p, client, endpoint)
	if err != nil {
		return result, err
	}
	models, rejected := openAIDiscoveredModelsWithDuplicates(items, shape, false, p.ModelOwner != "")
	result.Models = models
	result.Debug.ReceivedItems = len(items)
	result.Debug.AcceptedItems = len(models)
	result.Debug.RejectedItems = rejected
	result.Debug.PageCount = 1
	if len(models) == 0 {
		if len(items) == 0 {
			return result, errors.New("openai model discovery returned an empty model list")
		}
		return result, errors.New("openai model discovery returned no usable model IDs")
	}
	result.Authoritative = rejected == 0
	return result, nil
}

type openAIModelPageInfo struct {
	Present    bool
	Page       int
	PerPage    int
	TotalCount *int
	TotalPages *int
}

func (i openAIModelPageInfo) pageCount(requestedPerPage int) (int, bool) {
	if !i.Present {
		return 0, false
	}
	if i.TotalPages != nil && *i.TotalPages > 0 {
		return *i.TotalPages, true
	}
	perPage := i.PerPage
	if perPage <= 0 {
		perPage = requestedPerPage
	}
	if perPage > 0 && i.TotalCount != nil && *i.TotalCount > 0 {
		return (*i.TotalCount + perPage - 1) / perPage, true
	}
	if i.TotalCount != nil && *i.TotalCount == 0 {
		return 1, true
	}
	return 0, false
}

func discoverOpenAIModelSearch(ctx context.Context, p Provider, client *http.Client, base *url.URL) (DiscoveryResult, error) {
	result := DiscoveryResult{}
	models := make([]DiscoveredModel, 0)
	seen := make(map[string]struct{})
	received, rejected := 0, 0
	complete := true
	totalPages, totalPagesKnown := 0, false
	paginationInfoSeen := false
	var expectedTotalCount, expectedTotalPages *int
	expectedPerPage := 0
	preferCatalogName := strings.EqualFold(base.Hostname(), "api.cloudflare.com")

	for page := 1; page <= openAIModelSearchMaxPages; page++ {
		endpoint := openAIModelSearchURL(base, page, openAIModelSearchPageSize)
		pageResult, items, shape, pageInfo, err := requestOpenAIModelPage(ctx, p, client, endpoint)
		if err != nil {
			if shape != "" {
				pageResult.Debug.ResponseShape = "models-search." + shape
			}
			pageResult.Debug.PageCount = page
			return pageResult, err
		}
		if page == 1 {
			result = pageResult
			result.Debug.ResponseShape = "models-search." + shape
		}
		if pageInfo.Page > 0 && pageInfo.Page != page {
			complete = false
		}
		if pageInfo.Present {
			if !paginationInfoSeen {
				paginationInfoSeen = true
				expectedTotalCount = cloneOptionalInt(pageInfo.TotalCount)
				expectedTotalPages = cloneOptionalInt(pageInfo.TotalPages)
				expectedPerPage = pageInfo.PerPage
			} else if !optionalIntsEqual(expectedTotalCount, pageInfo.TotalCount) ||
				!optionalIntsEqual(expectedTotalPages, pageInfo.TotalPages) ||
				(expectedPerPage > 0 && pageInfo.PerPage > 0 && expectedPerPage != pageInfo.PerPage) {
				complete = false
			}
			if pageInfo.TotalCount != nil && *pageInfo.TotalCount < 0 {
				complete = false
			}
			if pageInfo.TotalPages != nil && *pageInfo.TotalPages <= 0 {
				complete = false
			}
			if pageInfo.TotalCount != nil && *pageInfo.TotalCount > 0 && pageInfo.TotalPages != nil && *pageInfo.TotalPages > 0 {
				perPage := pageInfo.PerPage
				if perPage <= 0 {
					perPage = openAIModelSearchPageSize
				}
				calculatedPages := (*pageInfo.TotalCount + perPage - 1) / perPage
				if calculatedPages != *pageInfo.TotalPages {
					complete = false
				}
			}
		} else if paginationInfoSeen {
			complete = false
		}
		result.Debug.PageCount = page
		received += len(items)
		pageModels, pageRejected := openAIDiscoveredModelsWithDuplicates(items, shape, preferCatalogName, p.ModelOwner != "")
		rejected += pageRejected
		added := 0
		limitReached := false
		for _, model := range pageModels {
			if _, duplicate := seen[model.ID]; duplicate {
				rejected++
				if p.ModelOwner == "" {
					continue
				}
			}
			if len(models) >= openAIModelSearchMaxModels {
				complete = false
				limitReached = true
				break
			}
			seen[model.ID] = struct{}{}
			models = append(models, model)
			added++
		}
		if limitReached {
			break
		}

		if !totalPagesKnown {
			totalPages, totalPagesKnown = pageInfo.pageCount(openAIModelSearchPageSize)
			if totalPagesKnown && totalPages > openAIModelSearchMaxPages {
				totalPages = openAIModelSearchMaxPages
				complete = false
			}
		}
		if totalPagesKnown {
			if page >= totalPages {
				break
			}
			continue
		}
		effectivePageSize := openAIModelSearchPageSize
		if pageInfo.PerPage > 0 {
			effectivePageSize = pageInfo.PerPage
		}
		if len(items) < effectivePageSize {
			break
		}
		if added == 0 {
			complete = false
			break
		}
		if page == openAIModelSearchMaxPages {
			complete = false
		}
	}

	result.Models = models
	result.Debug.ReceivedItems = received
	result.Debug.AcceptedItems = len(models)
	result.Debug.RejectedItems = rejected
	if expectedTotalCount != nil && len(models) != *expectedTotalCount {
		complete = false
	}
	if totalPagesKnown && result.Debug.PageCount != totalPages {
		complete = false
	}
	if len(models) == 0 {
		if received == 0 {
			return result, errors.New("openai model search returned an empty model list")
		}
		return result, errors.New("openai model search returned no usable model IDs")
	}
	result.Authoritative = complete && rejected == 0
	return result, nil
}

func cloneOptionalInt(value *int) *int {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func optionalIntsEqual(left, right *int) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func requestOpenAIModelPage(ctx context.Context, p Provider, client *http.Client, endpoint string) (DiscoveryResult, []json.RawMessage, string, openAIModelPageInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return DiscoveryResult{}, nil, "", openAIModelPageInfo{}, err
	}
	req.Header.Set("Accept", "application/json")
	setBearer(req, p.APIKey)
	result := DiscoveryResult{Debug: discoveryRequestDebug(req, p.APIKey)}
	resp, err := client.Do(req)
	if err != nil {
		return result, nil, "", openAIModelPageInfo{}, errors.New("openai model discovery request failed")
	}
	defer resp.Body.Close()
	result.HTTPStatus = resp.StatusCode
	result.Debug.ResponseHeaders = discoveryResponseHeaders(resp.Header, p.APIKey)
	body, err := readAdapterBody(resp.Body)
	if err != nil {
		return result, nil, "", openAIModelPageInfo{}, err
	}
	result.Debug.RawResponse, result.Debug.RawResponseTruncated = boundedProbeResponse(body, p.APIKey)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return result, nil, "", openAIModelPageInfo{}, fmt.Errorf("openai model discovery returned HTTP %d", resp.StatusCode)
	}
	items, shape, err := openAIModelItems(body)
	result.Debug.ResponseShape = shape
	if err != nil {
		return result, nil, shape, openAIModelPageInfo{}, err
	}
	return result, items, shape, openAIModelPageInformation(body), nil
}

func (*OpenAIAdapter) BuildChatRequest(ctx context.Context, route Route, in ChatRequest) (*http.Request, []string, error) {
	if err := validateAdapterSemantics(in, ProtocolOpenAI); err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(route.UpstreamModel) == "" {
		return nil, nil, errors.New("openai route has no upstream model")
	}
	base, err := normalizeBaseURL(route.ProviderBaseURL, "https://api.openai.com/v1")
	if err != nil {
		return nil, nil, err
	}
	if in.transcription != nil {
		req, err := in.transcription.request(ctx, openAIEndpointURL(base, "audio/transcriptions"), route)
		return req, nil, err
	}
	if in.decisions {
		req, err := buildDecisionsUpstreamRequest(ctx, openAIEndpointURL(base, "decisions"), route, in.Raw)
		return req, nil, err
	}
	body := cloneRawMap(in.Raw)
	if err := putOpenAIReasoning(body, in.ReasoningEffort); err != nil {
		return nil, nil, err
	}
	changes, err := normalizeOfficialOpenAIRequest(base, route, in, body)
	if err != nil {
		return nil, nil, err
	}
	if in.Stream && isOfficialOpenAIBaseURL(base.String()) && !wantsStreamUsage(body) {
		// The official API streams usage only on request; without it the call
		// could only be logged with estimated tokens. The decoder hides the
		// extra usage chunk from a client that did not ask for it.
		var options map[string]json.RawMessage
		if json.Unmarshal(body["stream_options"], &options) != nil || options == nil {
			options = map[string]json.RawMessage{}
		}
		putJSON(options, "include_usage", true)
		putJSON(body, "stream_options", options)
		changes = append(changes, "stream_options.include_usage enabled upstream (official OpenAI)")
	}
	// Only normalized messages may reach the wire. Keep unrelated raw fields
	// (including explicit null or empty tools) and encode the typed values
	// directly, without serializing the entire conversation a second time.
	wire := extensionFields(body, []string{"messages"})
	wire["model"], wire["stream"], wire["messages"] = route.UpstreamModel, in.Stream, in.Messages
	if len(in.Tools) > 0 {
		wire["tools"] = in.Tools
	}
	if len(in.ToolChoice) > 0 {
		wire["tool_choice"] = in.ToolChoice
	}
	req, err := jsonRequest(ctx, http.MethodPost, openAIEndpointURL(base, "chat/completions"), wire)
	if err != nil {
		return nil, nil, err
	}
	setBearer(req, route.ProviderAPIKey)
	if in.Stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	return req, changes, nil
}

func discoveryRequestDebug(req *http.Request, apiKey string) DiscoveryDebug {
	headers := map[string]string{"Accept": req.Header.Get("Accept")}
	requestURL := req.URL.String()
	if apiKey != "" {
		headers["Authorization"] = "Bearer [REDACTED]"
		requestURL = strings.ReplaceAll(requestURL, apiKey, "[REDACTED]")
	}
	return DiscoveryDebug{URL: requestURL, Method: req.Method, Headers: headers}
}

func discoveryResponseHeaders(header http.Header, apiKey string) map[string]string {
	out := map[string]string{}
	for _, name := range []string{"Content-Type", "Date", "Request-ID", "X-Request-ID", "OpenAI-Request-ID", "Server"} {
		if value := strings.TrimSpace(header.Get(name)); value != "" {
			if apiKey != "" {
				value = strings.ReplaceAll(value, apiKey, "[REDACTED]")
			}
			out[name] = truncateUTF8(value, 1024)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func boundedProbeResponse(body []byte, apiKey string) (string, bool) {
	value := strings.ToValidUTF8(string(body), "\uFFFD")
	if apiKey != "" {
		value = strings.ReplaceAll(value, apiKey, "[REDACTED]")
	}
	truncated := len(value) > probeRawResponseBytes
	return truncateUTF8(value, probeRawResponseBytes), truncated
}

func openAIModelItems(body []byte) ([]json.RawMessage, string, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, "empty", errors.New("openai model discovery returned an empty response")
	}
	if strings.HasPrefix(trimmed, "[") {
		var items []json.RawMessage
		if json.Unmarshal(body, &items) != nil {
			return nil, "array", errors.New("openai model discovery returned invalid JSON")
		}
		return items, "array", nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil {
		return nil, "unknown", errors.New("openai model discovery returned invalid JSON")
	}
	if raw, ok := object["success"]; ok {
		var success bool
		if json.Unmarshal(raw, &success) == nil && !success {
			return nil, "object.result", errors.New("openai model discovery provider reported success=false")
		}
	}
	if raw, ok := object["data"]; ok {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) == nil {
			return items, "object.data", nil
		}
		var nested map[string]json.RawMessage
		if json.Unmarshal(raw, &nested) == nil {
			if models, ok := nested["models"]; ok && json.Unmarshal(models, &items) == nil {
				return items, "object.data.models", nil
			}
		}
		return nil, "object.data", errors.New("openai model discovery field data is not a model array")
	}
	if raw, ok := object["models"]; ok {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return nil, "object.models", errors.New("openai model discovery field models is not an array")
		}
		return items, "object.models", nil
	}
	if raw, ok := object["result"]; ok {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return nil, "object.result", errors.New("openai model discovery field result is not an array")
		}
		return items, "object.result", nil
	}
	return nil, "object.unknown", errors.New("openai model discovery JSON has no data or models array and no result array")
}

func openAIModelPageInformation(body []byte) openAIModelPageInfo {
	var object struct {
		ResultInfo *struct {
			Page       int  `json:"page"`
			PerPage    int  `json:"per_page"`
			TotalCount *int `json:"total_count"`
			TotalPages *int `json:"total_pages"`
		} `json:"result_info"`
	}
	if json.Unmarshal(body, &object) != nil || object.ResultInfo == nil {
		return openAIModelPageInfo{}
	}
	return openAIModelPageInfo{
		Present:    true,
		Page:       object.ResultInfo.Page,
		PerPage:    object.ResultInfo.PerPage,
		TotalCount: object.ResultInfo.TotalCount,
		TotalPages: object.ResultInfo.TotalPages,
	}
}

func openAIDiscoveredModels(items []json.RawMessage, shape string, preferCatalogName bool) ([]DiscoveredModel, int) {
	return openAIDiscoveredModelsWithDuplicates(items, shape, preferCatalogName, false)
}

func openAIDiscoveredModelsWithDuplicates(items []json.RawMessage, shape string, preferCatalogName, preserveDuplicates bool) ([]DiscoveredModel, int) {
	models := make([]DiscoveredModel, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	rejected := 0
	for _, raw := range items {
		fields := []string{"id", "model", "name"}
		if shape == "object.result" && (preferCatalogName || hasCloudflareCallableModelName(raw)) {
			// Cloudflare's catalog may put an internal UUID in id and the callable
			// @cf/... identifier in name. Other providers' result envelopes retain
			// the standard id-first behavior so display names are never routed.
			fields = []string{"name", "id", "model"}
		}
		id, metadata, ok := openAIModelID(raw, fields)
		if !ok {
			rejected++
			continue
		}
		if _, duplicate := seen[id]; duplicate {
			rejected++
			// Source filtering must inspect every usable raw item. Discarding
			// a duplicate here could conceal a contradictory owned_by value.
			if !preserveDuplicates {
				continue
			}
		}
		seen[id] = struct{}{}
		models = append(models, DiscoveredModel{ID: id, Metadata: metadata, Capabilities: discoveredCapabilities(ProtocolOpenAI, metadata, unknownCapabilities())})
	}
	return models, rejected
}

func hasCloudflareCallableModelName(raw json.RawMessage) bool {
	var object struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &object) != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(object.Name), "@cf/")
}

func openAIModelID(raw json.RawMessage, fields []string) (string, json.RawMessage, bool) {
	var stringID string
	if json.Unmarshal(raw, &stringID) == nil {
		stringID = strings.TrimSpace(stringID)
		if stringID == "" {
			return "", nil, false
		}
		metadata, _ := json.Marshal(map[string]string{"id": stringID})
		return stringID, metadata, true
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return "", nil, false
	}
	for _, field := range fields {
		var id string
		if value, ok := object[field]; ok && json.Unmarshal(value, &id) == nil {
			id = strings.TrimSpace(id)
			if id != "" {
				return id, cloneRaw(raw), true
			}
		}
	}
	return "", nil, false
}

func (*OpenAIAdapter) DecodeChatResponse(route Route, in ChatRequest, body []byte) ([]byte, Usage, string, error) {
	if err := explicitProviderResponseError(ProtocolOpenAI, body, route.ProviderAPIKey); err != nil {
		return nil, Usage{}, "", err
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return nil, Usage{}, "", protocolError("upstream_invalid_json", "openai chat response is invalid JSON")
	}
	text, err := decodeOpenAIResponseChoices(obj["choices"])
	if err != nil {
		return nil, Usage{}, "", err
	}
	putJSON(obj, "model", in.Model)
	u := parseOpenAIUsage(obj["usage"])
	u.ServiceTier = rawJSONString(obj["service_tier"])
	if !in.RequiresImageOutput && route.Capabilities.OutputImage != CapabilitySupported {
		u = estimateMessageUsage(u, in.Messages, text, adapterEstimate)
	} else if u.Quality == "" {
		u.Quality = "unknown"
	}
	out, err := json.Marshal(obj)
	return out, u, text, err
}

func putOpenAIReasoning(body map[string]json.RawMessage, effort string) error {
	effort = strings.TrimSpace(effort)
	if effort == "" || effort == "default" {
		delete(body, "reasoning_effort")
		return nil
	}
	switch effort {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "adaptive":
		putJSON(body, "reasoning_effort", effort)
		return nil
	default:
		return fmt.Errorf("unsupported reasoning_effort %q", effort)
	}
}

// Inspect tool fields without converting arguments to Go numbers. Keep the
// provider's original JSON, including large integers, on the wire.
type openAIFunctionDelta struct {
	Name      string
	Arguments json.RawMessage
}

// Empty string fragments can start a call without advancing the model clock.
// A complete object, including {}, is a provider's equivalent of a JSON string.
func (f openAIFunctionDelta) hasOutput() bool {
	if f.Name != "" {
		return true
	}
	raw := f.Arguments
	if len(raw) == 0 {
		return false
	}
	return raw[0] == '{' || (raw[0] == '"' && len(raw) > 2)
}

func (f openAIFunctionDelta) present() bool {
	return f.hasOutput() || string(f.Arguments) == `""`
}

// json.Unmarshal already validated these tokens. Compatible servers use
// either a nonempty string or a number, including zero, for the call ID.
func openAIToolIDPresent(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	if raw[0] == '"' {
		return len(raw) > 2
	}
	return raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9')
}

// An explicit empty text is a valid part. Indexes, null fields and empty
// objects on their own cannot distinguish an answer from a usage-only frame.
type openAIChoicePart struct {
	Content                           any
	Role                              string
	Refusal, Reasoning, Audio, Images any
	ReasoningContent                  any                 `json:"reasoning_content"`
	ReasoningText                     any                 `json:"reasoning_text"`
	FunctionCall                      openAIFunctionDelta `json:"function_call"`
	ToolCalls                         []struct {
		ID       json.RawMessage
		Function openAIFunctionDelta
	} `json:"tool_calls"`
}

// A nonempty provider object can carry protocol extensions. Reject empty
// containers and placeholders without imposing one vendor's media schema.
func openAIChoiceValue(v any) bool {
	switch value := v.(type) {
	case string:
		return value != ""
	case map[string]any:
		return len(value) > 0
	case []any:
		for _, part := range value {
			if openAIChoiceValue(part) {
				return true
			}
		}
	}
	return false
}

func (p *openAIChoicePart) present() bool {
	if p == nil {
		return false
	}
	if _, ok := p.Content.(string); ok || p.Role != "" {
		return true
	}
	if openAIChoiceValue(p.Content) || openAIChoiceValue(p.Images) || openAIChoiceValue(p.Audio) || openAIChoiceValue(p.Refusal) ||
		openAIChoiceValue(p.Reasoning) || openAIChoiceValue(p.ReasoningContent) || openAIChoiceValue(p.ReasoningText) ||
		p.FunctionCall.present() {
		return true
	}
	for _, call := range p.ToolCalls {
		if openAIToolIDPresent(call.ID) || call.Function.present() {
			return true
		}
	}
	return false
}

// Non-stream responses have to stand on their own. A missing message in
// one choice cannot be repaired by a later event.
func decodeOpenAIResponseChoices(raw json.RawMessage) (string, error) {
	var choices []struct {
		Message, Delta *openAIChoicePart
		Finish         json.RawMessage `json:"finish_reason"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &choices) != nil {
		return "", protocolError("upstream_invalid_response", "openai choices has invalid shape")
	}
	var texts []string
	valid := false
	for _, item := range choices {
		switch {
		case item.Message.present() || item.Delta.present():
			valid = true
		case hasSemanticValue(item.Finish):
			if normalizeDiagnosticFinish(rawJSONString(item.Finish)) != "unknown" {
				valid = true
			}
		default:
			return "", protocolError("upstream_invalid_response", "openai choice contains no message, delta, or finish reason")
		}
		for _, part := range []*openAIChoicePart{item.Message, item.Delta} {
			if part != nil {
				if text, ok := textOnlyContent(part.Content); ok {
					texts = append(texts, text)
				}
			}
		}
	}
	if !valid {
		return "", protocolError("upstream_invalid_response", "openai chat response contains no choices")
	}
	return strings.Join(texts, ""), nil
}

func parseOpenAIUsage(raw json.RawMessage) Usage {
	if len(raw) == 0 || string(raw) == "null" {
		return Usage{}
	}
	var v struct {
		Prompt        *int64 `json:"prompt_tokens"`
		Completion    *int64 `json:"completion_tokens"`
		PromptDetails struct {
			Cached     *int64          `json:"cached_tokens"`
			CacheWrite *int64          `json:"cache_write_tokens"`
			Audio      json.RawMessage `json:"audio_tokens"`
		} `json:"prompt_tokens_details"`
		Details struct {
			Reasoning *int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return Usage{}
	}
	u := Usage{InputTokens: v.Prompt, OutputTokens: v.Completion, ReasoningTokens: v.Details.Reasoning}
	if v.Prompt != nil || v.Completion != nil {
		u.Quality = "real"
		u.CachedInputTokens = nonNegativeTokens(v.PromptDetails.Cached)
		u.CacheWriteTokens = nonNegativeTokens(v.PromptDetails.CacheWrite)
		u.AudioInputTokens = nonNegativeJSONInt64(v.PromptDetails.Audio)
		u.Raw = boundedUsageRaw(raw)
	}
	return u
}

func readAdapterBody(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, adapterMaxBodyBytes+1))
	if err != nil {
		return nil, errors.New("failed to read upstream response")
	}
	if len(b) > adapterMaxBodyBytes {
		return nil, errors.New("upstream response exceeds size limit")
	}
	return b, nil
}

func setBearer(req *http.Request, key string) {
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
}

func unknownCapabilities() Capabilities {
	return Capabilities{
		Chat: CapabilityUnknown, Streaming: CapabilityUnknown, Tools: CapabilityUnknown, Reasoning: CapabilityUnknown,
		InputText: CapabilityUnknown, InputImage: CapabilityUnknown, InputAudio: CapabilityUnknown, OutputText: CapabilityUnknown, OutputImage: CapabilityUnknown,
	}
}

func cloneRaw(v json.RawMessage) json.RawMessage { return append(json.RawMessage(nil), v...) }

// Attempts may replace or delete fields, but their JSON bytes are read-only.
// Clip capacity so append cannot overwrite a sibling's backing array. Use
// cloneRaw when an independent, mutable byte buffer is needed.
func cloneRawMap(in map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(in)+4)
	for k, v := range in {
		if len(v) == 0 {
			v = nil // preserve the previous JSON null for an empty buffer
		}
		out[k] = v[:len(v):len(v)]
	}
	return out
}

func putJSON(m map[string]json.RawMessage, key string, value any) {
	b, _ := json.Marshal(value)
	m[key] = b
}

func textOnlyContent(v any) (string, bool) {
	parts, _, err := parseChatContent(v)
	if err != nil {
		return "", false
	}
	var out strings.Builder
	for _, part := range parts {
		if part.Type != "text" {
			return "", false
		}
		out.WriteString(part.Text)
	}
	return out.String(), true
}

func requireTextContent(v any, where string) (string, error) {
	s, ok := textOnlyContent(v)
	if !ok {
		return "", fmt.Errorf("%s contains unsupported non-text content", where)
	}
	return s, nil
}

func rawInt(m map[string]json.RawMessage, names ...string) (int64, bool, error) {
	for _, name := range names {
		raw, ok := m[name]
		if !ok {
			continue
		}
		var n int64
		if json.Unmarshal(raw, &n) != nil || n <= 0 {
			return 0, true, fmt.Errorf("%s must be a positive integer", name)
		}
		return n, true, nil
	}
	return 0, false, nil
}

func rawBool(m map[string]json.RawMessage, name string) (bool, bool, error) {
	raw, ok := m[name]
	if !ok {
		return false, false, nil
	}
	var v bool
	if json.Unmarshal(raw, &v) != nil {
		return false, true, fmt.Errorf("%s must be a boolean", name)
	}
	return v, true, nil
}

func stringSlice(raw json.RawMessage) ([]string, error) {
	if strings.TrimSpace(string(raw)) == "null" {
		return nil, nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, nil
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many, nil
	}
	return nil, errors.New("stop must be a string or array of strings")
}

func wantsStreamUsage(raw map[string]json.RawMessage) bool {
	v, ok := raw["stream_options"]
	if !ok {
		return false
	}
	var options struct {
		Include bool `json:"include_usage"`
	}
	return json.Unmarshal(v, &options) == nil && options.Include
}

func sortedChanges(values []string) []string {
	sort.Strings(values)
	return values
}
