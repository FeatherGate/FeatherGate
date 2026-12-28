package app

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// These profiles describe the Chat Completions contract, not every endpoint
// exposed by a model. Reviewed 2026-11-05 against the official model pages and
// https://developers.openai.com/api/docs/guides/latest-model.
// Unknown model IDs and third-party OpenAI-compatible providers stay untouched.
type officialOpenAIProfile struct {
	model string
	none  bool
}

func isOfficialOpenAIBaseURL(raw string) bool {
	base, err := normalizeBaseURL(raw, "https://api.openai.com/v1")
	return err == nil && base.Scheme == "https" && strings.EqualFold(base.Hostname(), "api.openai.com") && (base.Port() == "" || base.Port() == "443")
}

func officialOpenAIModelProfile(model string) (officialOpenAIProfile, bool) {
	switch model {
	case "gpt-6.1-sol":
		return officialOpenAIProfile{model: model}, true
	case "gpt-6.1-terra":
		return officialOpenAIProfile{model: model, none: true}, true
	default:
		return officialOpenAIProfile{}, false
	}
}

func normalizeOfficialOpenAIRequest(base *url.URL, route Route, in ChatRequest, body map[string]json.RawMessage) ([]string, error) {
	if !isOfficialOpenAIBaseURL(base.String()) {
		return nil, nil
	}
	var changes []string
	limits := map[string]int64{}
	for _, name := range []string{"max_tokens", "max_completion_tokens"} {
		raw, present := body[name]
		if !present {
			continue
		}
		if strings.TrimSpace(string(raw)) == "null" {
			delete(body, name)
			changes = append(changes, name+" omitted (null)")
			continue
		}
		var value int64
		if json.Unmarshal(raw, &value) != nil || value <= 0 {
			return nil, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_token_limit", Message: fmt.Sprintf("%s must be a positive integer", name)}
		}
		limits[name] = value
	}
	legacy, hasLegacy := limits["max_tokens"]
	modern, hasModern := limits["max_completion_tokens"]
	if hasLegacy && hasModern && legacy != modern {
		return nil, &APIError{Status: 400, Type: "invalid_request_error", Code: "conflicting_token_limits", Message: "max_tokens and max_completion_tokens must match when both are supplied"}
	}
	if hasLegacy {
		putJSON(body, "max_completion_tokens", legacy)
		delete(body, "max_tokens")
		changes = append(changes, "max_tokens -> max_completion_tokens (official OpenAI)")
	}
	profile, known := officialOpenAIModelProfile(route.UpstreamModel)
	if !known {
		return changes, nil
	}
	// These models support ordinary chat here, but tools require Responses.
	// Do not discard tool definitions or signed conversation history.
	if len(in.Tools) > 0 || hasToolHistory(in) {
		return nil, unsupportedSemantics(ProtocolOpenAI, "tool calling for "+profile.model+"; use the Responses API")
	}
	if profile.none && in.ReasoningEffort == "none" {
		return changes, nil
	}
	// Omitted/default reasoning uses the documented medium default. Preserve
	// sampling for Terra's explicit none mode; record every removed preference.
	for _, name := range []string{"temperature", "top_p", "logprobs", "top_logprobs"} {
		if _, present := body[name]; present {
			delete(body, name)
			changes = append(changes, name+" omitted (official OpenAI reasoning mode)")
		}
	}
	return changes, nil
}

// Fill documented gaps only after a successful authenticated catalog/detail
// response. Keep the response's actual fields and annotate every added field;
// catalog availability is never presented as a successful inference test.
func enrichOfficialOpenAIModel(provider Provider, model DiscoveredModel) DiscoveredModel {
	return enrichCachedOpenAIDocumentedModel(provider, model)
}

func enrichOfficialOpenAIDiscovery(provider Provider, result DiscoveryResult) DiscoveryResult {
	for i := range result.Models {
		result.Models[i] = enrichOfficialOpenAIModel(provider, result.Models[i])
	}
	return result
}

var officialOpenAIDocumentedKeys = map[string]string{
	"supported_endpoints": "supported_endpoints", "native_responses_capabilities": "native_responses_capabilities",
	"context_window": "context_window_tokens", "max_output": "max_output_tokens",
	"reasoning_efforts": "supported_reasoning_efforts", "chat": "supports_chat",
	"streaming": "supports_streaming", "tools": "supports_tools", "reasoning": "supports_reasoning",
	"input_text": "supports_text_input", "input_image": "supports_image_input", "input_audio": "supports_audio_input",
	"output_text": "supports_text_output", "output_image": "supports_image_output",
}

// Before merging two responses, remove values that we supplied from docs.
// Otherwise a sparse detail response could overwrite earlier actual metadata,
// or an old canonical default could mask a newly returned metadata alias.
func withoutOfficialOpenAIDocumentedDefaults(raw json.RawMessage, caps Capabilities) (json.RawMessage, Capabilities) {
	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return raw, caps
	}
	var profile struct {
		Source string          `json:"source"`
		Fields map[string]bool `json:"fields"`
	}
	if json.Unmarshal(root["gateway_documented_profile"], &profile) != nil || profile.Source != "official_documentation" {
		return raw, caps
	}
	capFields := map[string]*string{
		"chat": &caps.Chat, "streaming": &caps.Streaming, "tools": &caps.Tools, "reasoning": &caps.Reasoning,
		"input_text": &caps.InputText, "input_image": &caps.InputImage, "input_audio": &caps.InputAudio,
		"output_text": &caps.OutputText, "output_image": &caps.OutputImage,
	}
	for field, added := range profile.Fields {
		if added {
			if key := officialOpenAIDocumentedKeys[field]; key != "" {
				delete(root, key)
			}
			if value := capFields[field]; value != nil {
				*value = CapabilityUnknown
			}
		}
	}
	delete(root, "gateway_documented_profile")
	clean, _ := json.Marshal(root)
	return clean, caps
}

func mergeProviderModelDetail(provider Provider, modelID string, existing json.RawMessage, current Capabilities, detail DiscoveredModel) (DiscoveredModel, error) {
	if isOfficialOpenAIBaseURL(provider.BaseURL) && provider.Protocol == ProtocolOpenAI {
		existing, current = withoutOfficialOpenAIDocumentedDefaults(existing, current)
		detail.Metadata, detail.Capabilities = withoutOfficialOpenAIDocumentedDefaults(detail.Metadata, detail.Capabilities)
		// Canonicalize explicitly returned limits/efforts before merging, so
		// a previous spelling cannot mask an updated alias for the same field.
		var incoming map[string]json.RawMessage
		if json.Unmarshal(detail.Metadata, &incoming) == nil && incoming != nil {
			metadata := normalizeModelMetadata(detail.Metadata)
			if metadata.contextWindow != nil {
				putJSON(incoming, "context_window_tokens", *metadata.contextWindow)
			}
			if metadata.maxOutput != nil {
				putJSON(incoming, "max_output_tokens", *metadata.maxOutput)
			}
			if metadata.reasoningEfforts != nil {
				putJSON(incoming, "supported_reasoning_efforts", *metadata.reasoningEfforts)
			}
			// Explicit booleans also have several supported nested spellings.
			actualCaps := discoveredCapabilities(ProtocolOpenAI, detail.Metadata, detail.Capabilities)
			for field, value := range map[string]string{
				"chat": actualCaps.Chat, "streaming": actualCaps.Streaming, "tools": actualCaps.Tools, "reasoning": actualCaps.Reasoning,
				"input_text": actualCaps.InputText, "input_image": actualCaps.InputImage, "input_audio": actualCaps.InputAudio,
				"output_text": actualCaps.OutputText, "output_image": actualCaps.OutputImage,
			} {
				if value == CapabilitySupported || value == CapabilityUnsupported {
					putJSON(incoming, officialOpenAIDocumentedKeys[field], value == CapabilitySupported)
				}
			}
			detail.Metadata, _ = json.Marshal(incoming)
		}
		merged, err := mergeModelMetadata(existing, detail.Metadata)
		if err != nil {
			return DiscoveredModel{}, err
		}
		caps := mergeModelCapabilities(current, discoveredCapabilities(ProtocolOpenAI, detail.Metadata, detail.Capabilities))
		return enrichOfficialOpenAIModel(provider, DiscoveredModel{ID: modelID, Metadata: merged, Capabilities: caps}), nil
	}
	merged, err := mergeModelMetadata(existing, detail.Metadata)
	if err != nil {
		return DiscoveredModel{}, err
	}
	caps := mergeModelCapabilities(discoveredProviderCapabilities(provider, modelID, merged, current), detail.Capabilities)
	return DiscoveredModel{ID: modelID, Metadata: merged, Capabilities: caps}, nil
}

func applyOfficialOpenAIMetadataSources(route *Route, metadata json.RawMessage) {
	if !isOfficialOpenAIBaseURL(route.ProviderBaseURL) {
		return
	}
	var root struct {
		Profile struct {
			Source string          `json:"source"`
			Fields map[string]bool `json:"fields"`
		} `json:"gateway_documented_profile"`
	}
	if json.Unmarshal(metadata, &root) != nil || root.Profile.Source != "official_documentation" {
		return
	}
	for field, source := range map[string]*string{
		"context_window": &route.MetadataSources.ContextWindow, "max_output": &route.MetadataSources.MaxOutput,
		"reasoning_efforts": &route.MetadataSources.ReasoningEfforts,
		"chat":              &route.MetadataSources.Chat, "streaming": &route.MetadataSources.Streaming,
		"tools": &route.MetadataSources.Tools, "reasoning": &route.MetadataSources.Reasoning,
		"input_text": &route.MetadataSources.InputText, "input_image": &route.MetadataSources.InputImage,
		"input_audio": &route.MetadataSources.InputAudio, "output_text": &route.MetadataSources.OutputText,
		"output_image": &route.MetadataSources.OutputImage,
	} {
		if root.Profile.Fields[field] && *source == "upstream" {
			*source = "documentation"
		}
	}
}
