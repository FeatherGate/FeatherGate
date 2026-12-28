package app

import (
	"bytes"
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"strings"
)

const decisionsEndpoint = "/v1/decisions"

func (s *Server) decisions(w http.ResponseWriter, r *http.Request) {
	s.publicCompletion(w, r, decisionsEndpoint)
}

func decisionsError(code, message string) *APIError {
	return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: code, Message: message}
}

func parseDecisionsRequest(raw []byte) (ChatRequest, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || top == nil {
		return ChatRequest{}, decisionsError("invalid_json", "request body must be a JSON object")
	}
	var model string
	if rawModel, ok := top["model"]; ok && hasSemanticValue(rawModel) {
		if json.Unmarshal(rawModel, &model) != nil {
			return ChatRequest{}, decisionsError("invalid_model", "model must be a string")
		}
		model = strings.TrimSpace(model)
	}
	if model == "" {
		return ChatRequest{}, decisionsError("missing_model", "model is required")
	}
	if len(model) > 300 {
		return ChatRequest{}, decisionsError("invalid_model", "invalid model")
	}
	if rawStream, ok := top["stream"]; ok && hasSemanticValue(rawStream) {
		var stream bool
		if json.Unmarshal(rawStream, &stream) != nil {
			return ChatRequest{}, decisionsError("invalid_stream", "stream must be a boolean")
		}
		if stream {
			return ChatRequest{}, decisionsError("unsupported_stream", "stream is not supported for decisions")
		}
	}
	if rawInput, ok := top["input"]; !ok || !hasSemanticValue(rawInput) {
		return ChatRequest{}, decisionsError("missing_input", "input is required")
	}
	rawQuestions, ok := top["questions"]
	if !ok || !hasSemanticValue(rawQuestions) {
		return ChatRequest{}, decisionsError("missing_questions", "questions is required")
	}
	var questions []json.RawMessage
	if json.Unmarshal(rawQuestions, &questions) != nil || len(questions) == 0 {
		return ChatRequest{}, decisionsError("missing_questions", "questions must be a non-empty array")
	}
	return ChatRequest{Model: model, Raw: top, decisions: true}, nil
}

func buildDecisionsUpstreamRequest(ctx context.Context, target string, route Route, raw map[string]json.RawMessage) (*http.Request, error) {
	body := cloneRawMap(raw)
	putJSON(body, "model", route.UpstreamModel)
	req, err := jsonRequest(ctx, http.MethodPost, target, body)
	if err != nil {
		return nil, err
	}
	setBearer(req, route.ProviderAPIKey)
	return req, nil
}

func decisionsUsage(contentType string, body []byte, secret string) Usage {
	unknown := Usage{Quality: "unknown"}
	if contentType != "" {
		media, _, _ := mime.ParseMediaType(contentType)
		if media != "application/json" && !strings.HasSuffix(media, "+json") {
			return unknown
		}
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil || root == nil {
		return unknown
	}
	raw := boundedUsageRaw(root["usage"])
	if len(raw) == 0 || (secret != "" && bytes.Contains(raw, []byte(secret))) {
		return unknown
	}
	u := nativeResponsesUsage(root)
	if secret != "" && strings.Contains(u.ServiceTier, secret) {
		u.ServiceTier = ""
	}
	if u.InputTokens != nil && u.OutputTokens == nil {
		u.OutputTokens = int64ptr(0)
	}
	return u
}

func isDataURL(value string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "data:")
}

func redactedDecisionsPromptJSON(raw map[string]json.RawMessage) []byte {
	data, err := json.Marshal(raw)
	if err != nil {
		return []byte(`{"input":"[unavailable]"}`)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var doc any
	if err := decoder.Decode(&doc); err != nil {
		return []byte(`{"input":"[unavailable]"}`)
	}
	sanitized := redactDecisionsValue(doc)
	out, err := json.Marshal(sanitized)
	if err != nil {
		return []byte(`{"input":"[unavailable]"}`)
	}
	return out
}

func redactDecisionsValue(v any) any {
	switch typed := v.(type) {
	case []any:
		for i, item := range typed {
			typed[i] = redactDecisionsValue(item)
		}
		return typed
	case map[string]any:
		for k, val := range typed {
			if k == "image_url" {
				if s, ok := val.(string); ok {
					if isDataURL(s) {
						typed[k] = "[redacted]"
					}
					continue
				}
				if obj, ok := val.(map[string]any); ok {
					if u, ok := obj["url"].(string); ok && isDataURL(u) {
						obj["url"] = "[redacted]"
					}
					typed[k] = redactDecisionsValue(obj)
					continue
				}
			}
			typed[k] = redactDecisionsValue(val)
		}
		return typed
	default:
		return v
	}
}
