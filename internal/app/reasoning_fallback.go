package app

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var reasoningFallbackReasons = map[string]string{
	"invalid_client_effort":               "Unrecognized client effort; using the upstream default.",
	"model_reasoning_unsupported":         "Route does not support explicit reasoning; using the upstream default.",
	"model_effort_unsupported":            "Route does not advertise the requested effort; using the upstream default.",
	"adapter_effort_unsupported":          "Native adapter cannot represent the requested effort; using the upstream default.",
	"adapter_native_controls_unsupported": "Native adapter cannot preserve the supplied reasoning controls; using the upstream default.",
	"adapter_wire_mismatch":               "Adapter could not send the preferred effort exactly; using the upstream default.",
	"upstream_reasoning_rejected":         "Upstream rejected reasoning controls before output; retrying with its default.",
}

func reasoningPreflightFallback(req ChatRequest, route Route) string {
	if req.ReasoningEffort != "" && !validReasoningEffort(req.ReasoningEffort) {
		return "invalid_client_effort"
	}
	if !reasoningEffortControlPresent(req.ReasoningEffort) {
		if (route.ProviderProtocol == ProtocolAnthropic || route.ProviderProtocol == ProtocolGemini) && hasNativeReasoningControls(req) {
			return "adapter_native_controls_unsupported"
		}
		return ""
	}
	if route.Capabilities.Reasoning == CapabilityUnsupported {
		return "model_reasoning_unsupported"
	}
	if !routeAcceptsReasoningEffort(route, req.ReasoningEffort) {
		return "model_effort_unsupported"
	}
	mapped, _ := mapReasoningEffortForRoute(req, route)
	var err error
	switch route.ProviderProtocol {
	case ProtocolGemini:
		err = geminiReasoning(map[string]any{}, strings.TrimPrefix(strings.TrimSpace(route.UpstreamModel), "models/"), mapped.ReasoningEffort)
	case ProtocolAnthropic:
		err = anthropicReasoning(map[string]any{}, mapped.ReasoningEffort)
	}
	if err != nil {
		return "adapter_effort_unsupported"
	}
	return ""
}

// Ordinal effort levels. default/adaptive are not ordered and have no neighbour.
var reasoningEffortRank = map[string]int{"none": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5, "max": 6}

// An explicit route map entry is an administrator-declared translation, so it
// makes the client value acceptable even when the value itself is not listed.
func routeAcceptsReasoningEffort(route Route, effort string) bool {
	if _, mapped := route.ReasoningEffortMap[effort]; mapped {
		return true
	}
	return containsReasoningEffort(route.SupportedReasoningEfforts, effort)
}

// Pick the lowest listed level at or above the request; a request above every
// listed level uses the highest one. A request below every level therefore
// gets the lowest, and one above every level gets the highest.
func nearestReasoningEffort(listed *[]string, effort string) (string, bool) {
	rank, ordinal := reasoningEffortRank[effort]
	if !ordinal || listed == nil {
		return "", false
	}
	above, aboveRank, top, topRank := "", 0, "", -1
	for _, value := range *listed {
		r, ok := reasoningEffortRank[value]
		if !ok {
			continue
		}
		if r > topRank {
			top, topRank = value, r
		}
		if r >= rank && (above == "" || r < aboveRank) {
			above, aboveRank = value, r
		}
	}
	if above != "" {
		return above, true
	}
	return top, topRank >= 0
}

// Replace an unadvertised ordinal effort with the nearest advertised level for
// this route only. The route map then applies to that level at dispatch. This
// is a translation, not a fallback: an effort is still sent upstream.
func nearestReasoningPlan(plan routeAttempt) (routeAttempt, bool) {
	requested := plan.request.ReasoningEffort
	level, ok := nearestReasoningEffort(plan.route.SupportedReasoningEfforts, requested)
	if !ok {
		return plan, false
	}
	adapted := plan.request
	adapted.ReasoningEffort = level
	if adapted.Raw != nil {
		adapted.Raw = cloneRawMap(adapted.Raw)
		putJSON(adapted.Raw, "reasoning_effort", level)
	}
	if reasoningPreflightFallback(adapted, plan.route) != "" || len(filterRoutes([]Route{plan.route}, adapted)) == 0 {
		return plan, false
	}
	plan.request = adapted
	plan.nearestFrom = requested
	plan.changes = append(append([]string(nil), plan.changes...), "reasoning_effort:nearest_supported:"+requested+"->"+level)
	return plan, true
}

// Record the effort chosen for this route before its map is applied.
func recordRouteEffort(audit *ReasoningAttemptAudit, plan routeAttempt) {
	audit.RouteEffort = safeReasoningEffortAudit(plan.request.ReasoningEffort)
	if plan.nearestFrom != "" {
		audit.RouteEffortRule = "nearest"
	}
}

func reasoningFallbackPlan(plan routeAttempt, requested, reason string, status int) routeAttempt {
	requestedAudit := safeReasoningEffortAudit(requested)
	if !reasoningEffortControlPresent(requested) && hasNativeReasoningControls(plan.request) {
		requestedAudit = "[native controls]"
	}
	plan.request = withoutReasoningEffort(plan.request)
	plan.nearestFrom = ""
	plan.fallback = &ReasoningFallbackAudit{RequestedEffort: requestedAudit, ReasonCode: reason, Reason: reasoningFallbackReasons[reason], TriggerHTTPStatus: status}
	plan.changes = append(append([]string(nil), plan.changes...), "reasoning_effort:fallback_to_upstream_default:"+reason)
	return plan
}

func sameReasoningRoute(a, b Route) bool {
	return a.ID == b.ID && a.ProviderID == b.ProviderID && a.ProviderProtocol == b.ProviderProtocol && a.ProviderBaseURL == b.ProviderBaseURL && a.UpstreamModel == b.UpstreamModel && a.Alias == b.Alias
}

// One reasoning-only fallback per route across faithful and semantic passes.
// The caller invokes this only before downstream headers or data are committed.
func queueReasoningFallback(planned *[]routeAttempt, plan routeAttempt, requested, reason string, status int) {
	if plan.fallback != nil || reasoningFallbackReasons[reason] == "" {
		return
	}
	for _, existing := range *planned {
		if existing.fallback != nil && sameReasoningRoute(existing.route, plan.route) {
			return
		}
	}
	*planned = append(*planned, reasoningFallbackPlan(plan, requested, reason, status))
}

func fallbackWireMatches(a *ReasoningAttemptAudit) bool {
	return a.CaptureState == "captured" && len(a.Parameters) == 0
}

func reasoningRejectionExcluded(code, message string) bool {
	code, message = strings.ToLower(code), strings.ToLower(message)
	// Reject auth, rate-limit, quota and transient failures even when their
	// messages happen to mention reasoning models or controls.
	for _, term := range []string{"auth", "api_key", "api key", "permission", "quota", "rate_limit", "rate limit", "too many", "timeout", "timed out", "overload", "signature", "signed", "tool_history", "tool history", "tool_call", "tool call", "thinking blocks", "thinking block", "continuation", "history"} {
		if strings.Contains(code, term) || strings.Contains(message, term) {
			return true
		}
	}
	return false
}

var reasoningControlPattern = regexp.MustCompile(`(?i)reasoning_effort|reasoning[ .]effort|thinking_budget|thinkingbudget|thinkingconfig|thinking_config|thinkinglevel|thinking_level|thinking level|thinking budget|output_config[.]effort|thinking[.](type|budget_tokens)|enable_thinking|enablethinking|thinking parameter|reasoning parameter`)
var reasoningRejectionPattern = regexp.MustCompile(`(?i)unsupported|not supported|does not support|invalid|not allowed|not permitted|not available|unknown|unrecognized|unexpected|must be|cannot|only supports|only supported|allowed values`)
var reasoningClauseBoundaryPattern = regexp.MustCompile(`[;\r\n]+|\.\s+`)
var reasoningUnrelatedParameterPattern = regexp.MustCompile(`(?i)\b(messages|temperature|top_p|top_k|max_tokens|max_completion_tokens|response_format|seed|frequency_penalty|presence_penalty|tools|tool_choice|parallel_tool_calls)\b`)

func reasoningControlRejection(code, message string) bool {
	if reasoningRejectionExcluded(code, message) {
		return false
	}
	// Require the named control and rejection in the same bounded clause.
	// A diagnostic merely listing requested controls beside a message error
	// must not cause another request with tool history to be dispatched.
	for _, clause := range reasoningClauseBoundaryPattern.Split(message, -1) {
		// Mixed parameter errors do not establish that removing reasoning alone
		// can fix the request. Keep their ordinary route-failure behavior.
		if reasoningUnrelatedParameterPattern.MatchString(clause) {
			continue
		}
		control := reasoningControlPattern.FindStringIndex(clause)
		rejection := reasoningRejectionPattern.FindStringIndex(clause)
		if control != nil && rejection != nil && absReasoningDistance(control[0]-rejection[0]) <= 160 {
			return true
		}
	}
	return false
}

func absReasoningDistance(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func reasoningControlParam(param string) bool {
	if len(param) > 128 {
		return false
	}
	param = strings.ToLower(strings.TrimSpace(param))
	if param == "thinking" || param == "reasoning" || param == "thinkingconfig" || param == "thinking_config" {
		return true
	}
	for path := range reasoningParameterPaths {
		if strings.ToLower(path) == param {
			return true
		}
	}
	return false
}

func rejectedReasoningHTTP(status int, body []byte, secret string) bool {
	if status != 400 && status != 422 {
		return false
	}
	if embedded := reasoningErrorStatus(body); embedded != 0 && embedded != 400 && embedded != 422 {
		return false
	}
	code, message := providerErrorDetails(body, secret)
	if reasoningControlRejection(code, message) {
		return true
	}
	// Some OpenAI-compatible providers identify the rejected field in param
	// rather than in message. Restrict traversal and fields to error envelopes.
	if len(body) > maxProviderErrorBodyBytes {
		return false
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	for depth := 0; depth < maxProviderErrorDepth; depth++ {
		var param string
		if json.Unmarshal(envelope["param"], &param) == nil && reasoningControlParam(param) && !reasoningRejectionExcluded(code, message) && !reasoningUnrelatedParameterPattern.MatchString(message) && reasoningRejectionPattern.MatchString(message) {
			return true
		}
		var nested map[string]json.RawMessage
		if json.Unmarshal(envelope["error"], &nested) != nil || nested == nil {
			break
		}
		envelope = nested
	}
	return false
}

func reasoningErrorStatus(body []byte) int {
	if len(body) > maxProviderErrorBodyBytes {
		return 0
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil {
		return 0
	}
	for depth := 0; depth < maxProviderErrorDepth; depth++ {
		for _, key := range []string{"code", "status", "status_code"} {
			raw := strings.Trim(strings.TrimSpace(string(envelope[key])), `"`)
			if value, err := strconv.Atoi(raw); err == nil && value >= 400 && value <= 599 {
				return value
			}
		}
		var nested map[string]json.RawMessage
		if json.Unmarshal(envelope["error"], &nested) != nil || nested == nil {
			break
		}
		envelope = nested
	}
	return 0
}

func rejectedReasoningStream(err error) bool {
	var provider *providerStreamError
	return errors.As(err, &provider) && provider.reasoningRejected
}

func hasReasoningControls(req ChatRequest) bool {
	return reasoningEffortControlPresent(req.ReasoningEffort) || hasNativeReasoningControls(req)
}

// Unlike explicitReasoning (which controls signed-history guards), none is an
// explicit generation control and can itself be rejected by an upstream.
func reasoningEffortControlPresent(effort string) bool {
	return effort != "" && effort != "default"
}

func hasNativeReasoningControls(req ChatRequest) bool {
	for path := range reasoningParametersFromRaw(req.Raw) {
		if path != "reasoning_effort" {
			return true
		}
	}
	return false
}
