package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

const maxModelTokenLimit int64 = 100_000_000

var reasoningEffortValues = map[string]struct{}{
	"default":  {},
	"none":     {},
	"minimal":  {},
	"low":      {},
	"medium":   {},
	"high":     {},
	"xhigh":    {},
	"max":      {},
	"adaptive": {},
}

func validReasoningEffort(value string) bool {
	_, ok := reasoningEffortValues[value]
	return ok
}

func normalizeReasoningEfforts(values []string) ([]string, bool) {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if !validReasoningEffort(value) {
			return nil, false
		}
		if _, duplicate := seen[value]; duplicate {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out, true
}

func marshalOptionalStringSlice(value *[]string) any {
	if value == nil {
		return nil
	}
	raw, _ := json.Marshal(*value)
	return string(raw)
}

func marshalStringMap(value map[string]string) any {
	if len(value) == 0 {
		return nil
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

func marshalOptionalStringMap(value *map[string]string) any {
	if value == nil {
		return nil
	}
	raw, _ := json.Marshal(*value)
	return string(raw)
}

func scanOptionalStringSlice(value sql.NullString) (*[]string, error) {
	if !value.Valid {
		return nil, nil
	}
	var result []string
	if err := json.Unmarshal([]byte(value.String), &result); err != nil {
		return nil, err
	}
	if result == nil {
		result = []string{}
	}
	return &result, nil
}

func scanStringMap(value sql.NullString) (map[string]string, error) {
	result := map[string]string{}
	if !value.Valid {
		return result, nil
	}
	if err := json.Unmarshal([]byte(value.String), &result); err != nil {
		return nil, err
	}
	if result == nil {
		result = map[string]string{}
	}
	return result, nil
}

func scanOptionalStringMap(value sql.NullString) (*map[string]string, error) {
	if !value.Valid {
		return nil, nil
	}
	result := map[string]string{}
	if err := json.Unmarshal([]byte(value.String), &result); err != nil {
		return nil, err
	}
	if result == nil {
		result = map[string]string{}
	}
	return &result, nil
}

type normalizedModelMetadata struct {
	contextWindow      *int64
	maxOutput          *int64
	reasoningEfforts   *[]string
	reasoningEffortMap *map[string]string
}

func normalizeModelMetadata(raw json.RawMessage) normalizedModelMetadata {
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return normalizedModelMetadata{}
	}
	result := normalizedModelMetadata{}
	result.contextWindow = firstPositiveMetadataInteger(root, [][]string{
		{"context_window_tokens"}, {"contextWindowTokens"}, {"context_window"}, {"contextWindow"},
		{"context_length"}, {"contextLength"}, {"max_context_tokens"}, {"maxContextTokens"},
		{"input_token_limit"}, {"inputTokenLimit"}, {"max_input_tokens"}, {"maxInputTokens"},
		{"limits", "context_window_tokens"}, {"limits", "contextWindowTokens"}, {"limits", "context_window"}, {"limits", "contextWindow"},
		{"limits", "input_token_limit"}, {"limits", "inputTokenLimit"}, {"capabilities", "context_window_tokens"}, {"capabilities", "contextWindowTokens"},
		{"capabilities", "limits", "context_window_tokens"}, {"capabilities", "limits", "contextWindowTokens"},
	})
	result.maxOutput = firstPositiveMetadataInteger(root, [][]string{
		{"max_output_tokens"}, {"maxOutputTokens"}, {"output_token_limit"}, {"outputTokenLimit"},
		{"max_completion_tokens"}, {"maxCompletionTokens"}, {"limits", "max_output_tokens"}, {"limits", "maxOutputTokens"},
		{"limits", "output_token_limit"}, {"limits", "outputTokenLimit"}, {"limits", "max_completion_tokens"}, {"limits", "maxCompletionTokens"},
		{"capabilities", "max_output_tokens"}, {"capabilities", "maxOutputTokens"},
		{"capabilities", "limits", "max_output_tokens"}, {"capabilities", "limits", "maxOutputTokens"},
	})
	result.reasoningEfforts = firstReasoningEfforts(root)
	result.reasoningEffortMap = firstReasoningEffortMap(root)
	return result
}

func mergeModelMetadata(existing, detail json.RawMessage) (json.RawMessage, error) {
	var detailObject map[string]json.RawMessage
	if json.Unmarshal(detail, &detailObject) != nil || detailObject == nil {
		return nil, errors.New("model detail metadata must be a JSON object")
	}
	var merged map[string]json.RawMessage
	if json.Unmarshal(existing, &merged) != nil || merged == nil {
		merged = make(map[string]json.RawMessage, len(detailObject))
	}
	for key, value := range detailObject {
		merged[key] = cloneRaw(value)
	}
	return json.Marshal(merged)
}

func mergeModelCapabilities(existing, detail Capabilities) Capabilities {
	existing = normalizeCapabilities(existing)
	detail = normalizeCapabilities(detail)
	merge := func(current, discovered string) string {
		if discovered == CapabilityUnknown {
			return current
		}
		return discovered
	}
	return Capabilities{
		Chat:        merge(existing.Chat, detail.Chat),
		Streaming:   merge(existing.Streaming, detail.Streaming),
		Tools:       merge(existing.Tools, detail.Tools),
		Reasoning:   merge(existing.Reasoning, detail.Reasoning),
		InputText:   merge(existing.InputText, detail.InputText),
		InputImage:  merge(existing.InputImage, detail.InputImage),
		InputAudio:  merge(existing.InputAudio, detail.InputAudio),
		OutputText:  merge(existing.OutputText, detail.OutputText),
		OutputImage: merge(existing.OutputImage, detail.OutputImage),
	}
}

func firstPositiveMetadataInteger(root map[string]any, paths [][]string) *int64 {
	for _, path := range paths {
		value, ok := metadataPath(root, path)
		if !ok {
			continue
		}
		number, ok := value.(json.Number)
		if !ok {
			// encoding/json normally decodes to float64. Accept only exact
			// positive integers so malformed catalog data never becomes a limit.
			floating, floatOK := value.(float64)
			if !floatOK || floating != float64(int64(floating)) {
				continue
			}
			n := int64(floating)
			if n > 0 && n <= maxModelTokenLimit {
				return &n
			}
			continue
		}
		n, err := number.Int64()
		if err == nil && n > 0 && n <= maxModelTokenLimit {
			return &n
		}
	}
	return nil
}

func metadataPath(root map[string]any, path []string) (any, bool) {
	var current any = root
	for _, part := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func firstReasoningEfforts(root map[string]any) *[]string {
	paths := [][]string{
		{"supported_reasoning_efforts"}, {"supportedReasoningEfforts"}, {"reasoning_efforts"}, {"reasoningEfforts"},
		{"reasoning_effort"}, {"reasoningEffort"},
		{"limits", "supported_reasoning_efforts"}, {"limits", "supportedReasoningEfforts"},
		{"capabilities", "supported_reasoning_efforts"}, {"capabilities", "supportedReasoningEfforts"},
		{"capabilities", "reasoning_efforts"}, {"capabilities", "reasoningEfforts"},
		{"capabilities", "reasoning", "efforts"}, {"capabilities", "reasoning", "supported_efforts"},
		{"capabilities", "reasoning", "supportedEfforts"}, {"capabilities", "limits", "reasoning_efforts"},
	}
	for _, path := range paths {
		value, ok := metadataPath(root, path)
		if !ok {
			continue
		}
		values, valid := metadataStringList(value)
		if valid {
			if normalized, allowed := normalizeReasoningEfforts(values); allowed {
				return &normalized
			}
		}
		if object, objectOK := value.(map[string]any); objectOK {
			values = values[:0]
			for effort, raw := range object {
				enabled, boolean := raw.(bool)
				if boolean && enabled {
					values = append(values, effort)
				}
			}
			if normalized, allowed := normalizeReasoningEfforts(values); allowed {
				return &normalized
			}
		}
	}
	// An explicit false is strong enough to publish an empty supported set;
	// true alone does not reveal which effort literals the upstream accepts.
	for _, path := range [][]string{{"reasoning"}, {"supports_reasoning"}, {"supportsReasoning"}, {"capabilities", "reasoning"}} {
		if value, ok := metadataPath(root, path); ok {
			if supported, boolean := value.(bool); boolean && !supported {
				empty := []string{}
				return &empty
			}
		}
	}
	return nil
}

func firstReasoningEffortMap(root map[string]any) *map[string]string {
	paths := [][]string{
		{"reasoning_effort_map"}, {"reasoningEffortMap"},
		{"capabilities", "reasoning_effort_map"}, {"capabilities", "reasoningEffortMap"},
		{"capabilities", "reasoning", "effort_map"}, {"capabilities", "reasoning", "effortMap"},
	}
	for _, path := range paths {
		value, ok := metadataPath(root, path)
		if !ok {
			continue
		}
		object, ok := value.(map[string]any)
		if !ok {
			continue
		}
		result := make(map[string]string, len(object))
		valid := true
		for from, raw := range object {
			to, stringOK := raw.(string)
			from = strings.ToLower(strings.TrimSpace(from))
			to = strings.ToLower(strings.TrimSpace(to))
			if !stringOK || !validReasoningEffort(from) || !validReasoningEffort(to) {
				valid = false
				break
			}
			result[from] = to
		}
		if valid {
			return &result
		}
	}
	return nil
}

func metadataStringList(value any) ([]string, bool) {
	switch typed := value.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			return []string{}, true
		}
		return []string{typed}, true
	case []any:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			values = append(values, text)
		}
		return values, true
	default:
		return nil, false
	}
}

func optionalInt64(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	copy := value.Int64
	return &copy
}

func containsReasoningEffort(values *[]string, effort string) bool {
	if values == nil {
		return true
	}
	for _, value := range *values {
		if value == effort {
			return true
		}
	}
	return false
}

func normalizeRouteMetadataInput(in *RouteInput) {
	if in.SupportedReasoningEfforts != nil {
		normalized, _ := normalizeReasoningEfforts(*in.SupportedReasoningEfforts)
		in.SupportedReasoningEfforts = &normalized
	}
	if in.ReasoningEffortMap == nil {
		return
	}
	normalized := make(map[string]string, len(in.ReasoningEffortMap))
	for from, to := range in.ReasoningEffortMap {
		normalized[strings.ToLower(strings.TrimSpace(from))] = strings.ToLower(strings.TrimSpace(to))
	}
	in.ReasoningEffortMap = normalized
}
