package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

type adapterSemanticError struct{ message string }

func (e *adapterSemanticError) Error() string { return e.message }
func unsupportedSemantics(protocol, field string) error {
	return &adapterSemanticError{message: fmt.Sprintf("%s adapter cannot preserve %s", protocol, field)}
}
func hasSemanticValue(raw json.RawMessage) bool {
	return len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// This strict check classifies route fidelity, rather than deciding the final
// public response. The executor tries faithful routes first, then explicitly
// recorded best-effort adaptations. Invalid media and tool history are never
// repaired by discarding their contents.
func validateAdapterSemantics(in ChatRequest, protocol string) error {
	if protocol != ProtocolOpenAI {
		supported := nativeSemanticFields()
		keys := make([]string, 0, len(in.Raw))
		for key := range in.Raw {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if !supported[key] && hasSemanticValue(in.Raw[key]) {
				return unsupportedSemantics(protocol, key)
			}
		}
		if n, exists, err := rawInt(in.Raw, "n"); err != nil {
			return err
		} else if exists && n != 1 {
			return unsupportedSemantics(protocol, "n other than 1")
		}
		if raw := in.Raw["stream_options"]; hasSemanticValue(raw) {
			var options map[string]json.RawMessage
			if json.Unmarshal(raw, &options) != nil || options == nil {
				return unsupportedSemantics(protocol, "invalid stream_options")
			}
			for key, value := range options {
				if key != "include_usage" && hasSemanticValue(value) {
					return unsupportedSemantics(protocol, "stream_options."+key)
				}
				if key == "include_usage" {
					var flag bool
					if json.Unmarshal(value, &flag) != nil {
						return unsupportedSemantics(protocol, "invalid stream_options.include_usage")
					}
				}
			}
		}
	}
	if protocol != ProtocolOpenAI {
		for i, raw := range in.Tools {
			_, fields := nativeToolAdaptation(raw)
			if len(fields) > 0 {
				return unsupportedSemantics(protocol, fmt.Sprintf("tools[%d].%s", i, fields[0]))
			}
		}
		hasSystem, hasDeveloper := false, false
		for _, message := range in.Messages {
			hasSystem = hasSystem || message.Role == "system"
			hasDeveloper = hasDeveloper || message.Role == "developer"
		}
		if hasSystem && hasDeveloper {
			return unsupportedSemantics(protocol, "distinct system/developer instruction precedence")
		}
	}
	for i, m := range in.Messages {
		for key, value := range m.Extensions {
			if !hasSemanticValue(value) {
				continue
			}
			if key == "gateway_gemini_parts" {
				if protocol == ProtocolGemini {
					continue
				}
			} else if protocol == ProtocolOpenAI {
				continue
			}
			return unsupportedSemantics(protocol, fmt.Sprintf("messages[%d].%s", i, key))
		}
		if protocol == ProtocolOpenAI {
			continue
		}
		if m.Name != "" && m.Role != "tool" {
			return unsupportedSemantics(protocol, fmt.Sprintf("messages[%d].name", i))
		}
		for j, call := range m.ToolCalls {
			for key, value := range call.Extensions {
				if hasSemanticValue(value) {
					return unsupportedSemantics(protocol, fmt.Sprintf("messages[%d].tool_calls[%d].%s", i, j, key))
				}
			}
			for key, value := range call.Function.Extensions {
				if hasSemanticValue(value) {
					return unsupportedSemantics(protocol, fmt.Sprintf("messages[%d].tool_calls[%d].function.%s", i, j, key))
				}
			}
		}
	}
	return nil
}

func nativeSemanticFields() map[string]bool {
	return map[string]bool{
		"model": true, "messages": true, "stream": true, "stream_options": true,
		"tools": true, "tool_choice": true, "reasoning_effort": true,
		"max_completion_tokens": true, "max_tokens": true,
		"temperature": true, "top_p": true, "top_k": true, "stop": true,
		"parallel_tool_calls": true, "n": true,
		"user": true, "modalities": true, "output_modalities": true,
	}
}

type routeAttempt struct {
	route    Route
	request  ChatRequest
	changes  []string
	degraded bool
	fallback *ReasoningFallbackAudit
	// The originally requested effort when this plan uses the nearest
	// advertised level instead.
	nearestFrom string
}

// Faithful routes run first, then routes that need a nearest effort level,
// then routes that can only use the upstream default reasoning.
func initialRouteAttempts(routes []Route, request ChatRequest) []routeAttempt {
	attempts := make([]routeAttempt, 0, len(routes))
	var nearest, degraded []routeAttempt
	for _, route := range routes {
		reason := reasoningPreflightFallback(request, route)
		if reason == "" && len(filterRoutes([]Route{route}, request)) > 0 {
			attempts = append(attempts, routeAttempt{route: route, request: request})
			continue
		}
		// Reasoning is an optional generation preference. Media, tool support,
		// availability, and private-address restrictions remain mandatory.
		if reason == "" {
			continue
		}
		if reason == "model_effort_unsupported" {
			if plan, ok := nearestReasoningPlan(routeAttempt{route: route, request: request}); ok {
				nearest = append(nearest, plan)
				continue
			}
		}
		plan := reasoningFallbackPlan(routeAttempt{route: route, request: request}, request.ReasoningEffort, reason, 0)
		if len(filterRoutes([]Route{route}, plan.request)) == 0 {
			continue
		}
		degraded = append(degraded, plan)
	}
	return append(append(attempts, nearest...), degraded...)
}

func (m *ChatMessage) hasToolHistory() bool { return m.Role == "tool" || len(m.ToolCalls) > 0 }

func hasToolHistory(in ChatRequest) bool {
	for i := range in.Messages {
		if in.Messages[i].hasToolHistory() {
			return true
		}
	}
	return false
}

func withoutReasoningEffort(in ChatRequest) ChatRequest {
	out := in
	out.ReasoningFallbackFromExplicit = in.ReasoningFallbackFromExplicit || explicitReasoning(in.ReasoningEffort)
	out.ReasoningEffort = ""
	out.ReasoningForced = false
	out.Raw = cloneRawMap(in.Raw)
	for _, key := range []string{"reasoning_effort", "reasoning", "thinking", "thinking_budget", "thinkingConfig", "thinking_config", "enable_thinking", "enableThinking"} {
		delete(out.Raw, key)
	}
	for _, key := range []string{"generationConfig", "generation_config", "output_config"} {
		var object map[string]json.RawMessage
		if json.Unmarshal(out.Raw[key], &object) != nil || object == nil {
			continue
		}
		if key == "output_config" {
			delete(object, "effort")
		} else {
			delete(object, "thinkingConfig")
			delete(object, "thinking_config")
		}
		if len(object) == 0 {
			delete(out.Raw, key)
		} else {
			putJSON(out.Raw, key, object)
		}
	}
	return out
}

// Build a separate request for the best-effort pass. The original remains
// untouched for other providers (including CPA's signed-history cache).
// Logs identify fields and actions only, never their values or opaque tokens.
func degradeAdapterRequest(in ChatRequest, route Route) (ChatRequest, []string) {
	protocol := route.ProviderProtocol
	if protocol != ProtocolOpenAI && protocol != ProtocolAnthropic && protocol != ProtocolGemini {
		return in, nil
	}
	out := in
	out.Raw = cloneRawMap(in.Raw)
	var changes []string
	record := func(field, action string) {
		changes = append(changes, field+":"+action+"_for_"+protocol)
	}
	native := protocol != ProtocolOpenAI
	if native {
		supported := nativeSemanticFields()
		for key, value := range out.Raw {
			if !supported[key] && hasSemanticValue(value) {
				delete(out.Raw, key)
				record(key, "dropped_unsupported")
			}
		}
		if n, exists, err := rawInt(out.Raw, "n"); err == nil && exists && n != 1 {
			putJSON(out.Raw, "n", 1)
			record("n", "reduced_to_one")
		}
		if protocol == ProtocolGemini {
			if parallel, exists, err := rawBool(out.Raw, "parallel_tool_calls"); err == nil && exists && !parallel {
				delete(out.Raw, "parallel_tool_calls")
				record("parallel_tool_calls", "dropped_unsupported")
			}
		}
		var options map[string]json.RawMessage
		if raw := out.Raw["stream_options"]; hasSemanticValue(raw) && json.Unmarshal(raw, &options) == nil && options != nil {
			for key, value := range options {
				if key != "include_usage" && hasSemanticValue(value) {
					delete(options, key)
					record("stream_options."+key, "dropped_unsupported")
				}
			}
			putJSON(out.Raw, "stream_options", options)
		}
		if in.Tools != nil {
			out.Tools = append([]json.RawMessage{}, in.Tools...)
		}
		for i, raw := range out.Tools {
			adapted, fields := nativeToolAdaptation(raw)
			if len(fields) > 0 {
				out.Tools[i] = adapted
				for _, field := range fields {
					record(fmt.Sprintf("tools[%d].%s", i, field), "dropped_unsupported")
				}
			}
		}
	}
	hasSystem, hasDeveloper := false, false
	for _, message := range in.Messages {
		hasSystem = hasSystem || message.Role == "system"
		hasDeveloper = hasDeveloper || message.Role == "developer"
	}
	out.Messages = append([]ChatMessage(nil), in.Messages...)
	for i := range out.Messages {
		m := &out.Messages[i]
		m.Extensions = cloneRawMap(m.Extensions)
		if native && hasSystem && hasDeveloper && m.Role == "developer" {
			m.Role = "system"
			record(fmt.Sprintf("messages[%d].role", i), "developer_merged_into_system")
		}
		for key, value := range m.Extensions {
			drop := native && key != "gateway_gemini_parts" || protocol != ProtocolGemini && key == "gateway_gemini_parts"
			if drop && hasSemanticValue(value) {
				delete(m.Extensions, key)
				record(fmt.Sprintf("messages[%d].%s", i, key), "dropped_unsupported")
			}
		}
		if !native {
			continue
		}
		if m.Name != "" && m.Role != "tool" {
			m.Name = ""
			record(fmt.Sprintf("messages[%d].name", i), "dropped_unsupported")
		}
		if m.ToolCalls != nil {
			m.ToolCalls = append([]ToolCall{}, m.ToolCalls...)
		}
		for j := range m.ToolCalls {
			call := &m.ToolCalls[j]
			call.Extensions = cloneRawMap(call.Extensions)
			call.Function.Extensions = cloneRawMap(call.Function.Extensions)
			for key, value := range call.Extensions {
				if hasSemanticValue(value) {
					delete(call.Extensions, key)
					record(fmt.Sprintf("messages[%d].tool_calls[%d].%s", i, j, key), "dropped_unsupported")
				}
			}
			for key, value := range call.Function.Extensions {
				if hasSemanticValue(value) {
					delete(call.Function.Extensions, key)
					record(fmt.Sprintf("messages[%d].tool_calls[%d].function.%s", i, j, key), "dropped_unsupported")
				}
			}
		}
	}
	return out, sortedChanges(changes)
}

// Schema contents remain opaque. Only declaration metadata which the native
// adapters do not represent is eligible for best-effort removal.
func nativeToolAdaptation(raw json.RawMessage) (json.RawMessage, []string) {
	var tool, function map[string]json.RawMessage
	if json.Unmarshal(raw, &tool) != nil || tool == nil || json.Unmarshal(tool["function"], &function) != nil || function == nil {
		return raw, nil
	}
	var fields []string
	for key, value := range tool {
		if key != "type" && key != "function" && hasSemanticValue(value) {
			delete(tool, key)
			fields = append(fields, key)
		}
	}
	for key, value := range function {
		drop := key != "name" && key != "description" && key != "parameters" && key != "strict"
		if key == "strict" {
			var strict bool
			drop = json.Unmarshal(value, &strict) == nil && strict
		}
		if drop && hasSemanticValue(value) {
			delete(function, key)
			fields = append(fields, "function."+key)
		}
	}
	if len(fields) == 0 {
		return raw, nil
	}
	putJSON(tool, "function", function)
	adapted, _ := json.Marshal(tool)
	sort.Strings(fields)
	return adapted, fields
}

func incompatibleRequestError() *APIError {
	return &APIError{Status: 400, Type: "invalid_request_error", Code: "unsupported_parameters", Message: "no eligible upstream route can preserve the requested parameters or message metadata"}
}

func semanticConversionError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*adapterSemanticError); ok {
		return err
	}
	return &adapterSemanticError{message: err.Error()}
}
