package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type KeyReasoningRule struct {
	Mode   string `json:"mode"`
	Effort string `json:"effort,omitempty"`
}

type KeyReasoningPolicy struct {
	Default KeyReasoningRule            `json:"default"`
	Models  map[string]KeyReasoningRule `json:"models,omitempty"`
}

// These snapshots are metadata, independent of content logging. Empty effort
// means absent/default; a nil snapshot means historical data was not recorded.
type ReasoningRequestAudit struct {
	Version            int            `json:"version"`
	ReceivedEffort     string         `json:"received_effort"`
	ReceivedParameters map[string]any `json:"received_parameters,omitempty"`
	PolicyMode         string         `json:"policy_mode"`
	PolicyScope        string         `json:"policy_scope"`
	PolicyEffort       string         `json:"policy_effort,omitempty"`
	EffectiveEffort    string         `json:"effective_effort"`
}

// input_effort is the effort after the key policy; route_effort is the level
// used for this route before its map; mapped_effort is what the route map
// produces and parameters is what was actually serialized upstream.
type ReasoningAttemptAudit struct {
	InputEffort     string                  `json:"input_effort"`
	RouteEffort     string                  `json:"route_effort"`
	RouteEffortRule string                  `json:"route_effort_rule,omitempty"`
	MappedEffort    string                  `json:"mapped_effort"`
	Protocol        string                  `json:"protocol"`
	UpstreamModel   string                  `json:"upstream_model"`
	DispatchState   string                  `json:"dispatch_state"`
	CaptureState    string                  `json:"capture_state"`
	Parameters      map[string]any          `json:"parameters"`
	Fallback        *ReasoningFallbackAudit `json:"fallback,omitempty"`
}

// Empty effective effort means the upstream default, with competing generation
// controls omitted. Reasons are constants; provider messages never enter here.
type ReasoningFallbackAudit struct {
	RequestedEffort   string `json:"requested_effort"`
	EffectiveEffort   string `json:"effective_effort"`
	ReasonCode        string `json:"reason_code"`
	Reason            string `json:"reason"`
	TriggerHTTPStatus int    `json:"trigger_http_status,omitempty"`
}

func normalizeKeyReasoningPolicy(in *KeyReasoningPolicy) (KeyReasoningPolicy, error) {
	out := KeyReasoningPolicy{Default: KeyReasoningRule{Mode: "follow"}}
	if in == nil {
		return out, nil
	}
	normalize := func(rule KeyReasoningRule) (KeyReasoningRule, error) {
		rule.Mode = strings.ToLower(strings.TrimSpace(rule.Mode))
		rule.Effort = strings.ToLower(strings.TrimSpace(rule.Effort))
		if rule.Mode == "" {
			rule.Mode = "follow"
		}
		switch rule.Mode {
		case "follow":
			if rule.Effort != "" {
				return rule, errors.New("follow reasoning rule must not specify effort")
			}
		case "force":
			if rule.Effort == "" || rule.Effort == "default" || !validReasoningEffort(rule.Effort) {
				return rule, errors.New("force reasoning rule requires a supported explicit effort")
			}
		default:
			return rule, errors.New("reasoning rule mode must be follow or force")
		}
		return rule, nil
	}
	var err error
	if out.Default, err = normalize(in.Default); err != nil {
		return out, err
	}
	if len(in.Models) > 256 {
		return out, errors.New("at most 256 model reasoning overrides are allowed")
	}
	for name, rule := range in.Models {
		model := strings.TrimSpace(name)
		if model == "" || len(model) > 512 || strings.ContainsAny(model, "\x00\r\n") {
			return out, errors.New("invalid reasoning override model")
		}
		if out.Models == nil {
			out.Models = make(map[string]KeyReasoningRule)
		}
		if _, exists := out.Models[model]; exists {
			return out, errors.New("duplicate reasoning override model")
		}
		if rule, err = normalize(rule); err != nil {
			return out, fmt.Errorf("model reasoning override: %w", err)
		}
		out.Models[model] = rule
	}
	return out, nil
}

// Use the same lookup during request validation and application. In particular,
// an explicit model follow rule exempts that model from the default force.
func resolveKeyReasoningRule(policy KeyReasoningPolicy, model string) (KeyReasoningRule, string) {
	rule, scope := policy.Default, "default"
	if rule.Mode == "" {
		rule.Mode = "follow"
	}
	if modelRule, ok := policy.Models[strings.TrimSpace(model)]; ok {
		rule, scope = modelRule, "model"
	}
	return rule, scope
}

func safeReasoningEffortAudit(effort string) string {
	if effort == "" {
		return ""
	}
	if len(effort) <= 32 {
		value := strings.ToLower(strings.TrimSpace(effort))
		if validReasoningEffort(value) {
			return value
		}
	}
	return "[unrecognized]"
}

func keyModelPermissionsChanged(current DownstreamKey, mode string, allowed []string) bool {
	if current.PermissionMode != mode {
		return true
	}
	if mode == "all" {
		return false
	}
	before, after := uniqueStrings(current.AllowedModels), uniqueStrings(allowed)
	if len(before) != len(after) {
		return true
	}
	seen := make(map[string]bool, len(before))
	for _, name := range before {
		seen[name] = true
	}
	for _, name := range after {
		if !seen[name] {
			return true
		}
	}
	return false
}

// Catalog validation belongs on writes, never on key decoding/authentication:
// historical keys must remain readable even when models are later changed.
func validateKeyReasoningCatalog(ctx context.Context, db configDB, key DownstreamKey, policy KeyReasoningPolicy) error {
	hasForce := policy.Default.Mode == "force"
	for _, rule := range policy.Models {
		hasForce = hasForce || rule.Mode == "force"
	}
	if !hasForce {
		return nil
	}
	catalog, err := publicModelCatalog(ctx, db, DownstreamKey{PermissionMode: "all"})
	if err != nil {
		return err
	}
	models := make(map[string]PublicModelCatalogEntry, len(catalog))
	for _, model := range catalog {
		models[model.ID] = model
	}
	validate := func(name string, rule KeyReasoningRule) error {
		model, exists := models[name]
		// Unknown effort metadata is intentionally stricter here than ordinary
		// client follow mode: it cannot justify a persistent forced choice.
		if !exists || model.SupportedReasoningEfforts == nil || !containsReasoningEffort(model.SupportedReasoningEfforts, rule.Effort) {
			return fmt.Errorf("model %q does not advertise forced reasoning effort %q", name, rule.Effort)
		}
		return nil
	}
	for name, rule := range policy.Models {
		if rule.Mode == "force" {
			if err := validate(name, rule); err != nil {
				return err
			}
		}
	}
	if policy.Default.Mode == "force" {
		applicable := 0
		for _, model := range catalog {
			_, overridden := policy.Models[model.ID]
			if KeyAllowsModel(key, model.ID) && !overridden {
				applicable++
				if err := validate(model.ID, policy.Default); err != nil {
					return err
				}
			}
		}
		if applicable == 0 {
			return errors.New("default forced reasoning requires at least one accessible public model without an override")
		}
	}
	return nil
}

func applyKeyReasoningPolicy(req ChatRequest, policy KeyReasoningPolicy) (ChatRequest, *ReasoningRequestAudit) {
	rule, scope := resolveKeyReasoningRule(policy, req.Model)
	audit := &ReasoningRequestAudit{Version: 1, ReceivedEffort: safeReasoningEffortAudit(req.ReasoningEffort), PolicyMode: rule.Mode, PolicyScope: scope, EffectiveEffort: safeReasoningEffortAudit(req.ReasoningEffort)}
	// Serialize only the bounded set of control fields, never messages or headers.
	audit.ReceivedParameters = reasoningParametersFromRaw(req.Raw)
	if rule.Mode == "force" {
		req.Raw = cloneRawMap(req.Raw)
		if req.Raw == nil {
			req.Raw = make(map[string]json.RawMessage)
		}
		// Prevent alternate provider-specific controls from overriding the key rule.
		for _, key := range []string{"thinking", "thinking_budget", "thinkingConfig", "thinking_config", "enable_thinking", "enableThinking"} {
			delete(req.Raw, key)
		}
		// Keep unrelated summary/format options while removing competing effort.
		for _, key := range []string{"reasoning", "output_config"} {
			if raw, ok := req.Raw[key]; ok {
				var object map[string]json.RawMessage
				if json.Unmarshal(raw, &object) == nil && object != nil {
					delete(object, "effort")
					if len(object) == 0 {
						delete(req.Raw, key)
					} else {
						putJSON(req.Raw, key, object)
					}
				} else {
					delete(req.Raw, key)
				}
			}
		}
		for _, key := range []string{"generationConfig", "generation_config"} {
			if raw, ok := req.Raw[key]; ok {
				var gen map[string]json.RawMessage
				if json.Unmarshal(raw, &gen) == nil && gen != nil {
					delete(gen, "thinkingConfig")
					delete(gen, "thinking_config")
					if len(gen) == 0 {
						delete(req.Raw, key)
					} else {
						putJSON(req.Raw, key, gen)
					}
				}
			}
		}
		req.ReasoningEffort, req.ReasoningForced = rule.Effort, true
		putJSON(req.Raw, "reasoning_effort", rule.Effort)
		audit.PolicyEffort, audit.EffectiveEffort = rule.Effort, rule.Effort
	}
	return req, audit
}

// Only explicit controls with known enum values (or numeric budgets/booleans)
// may enter logs. Unrecognized strings are replaced, not copied to diagnostics.
var reasoningParameterPaths = map[string]bool{
	"reasoning_effort": true, "reasoning.effort": true,
	"thinking.type": true, "thinking.budget_tokens": true,
	"thinking_budget": true, "output_config.effort": true,
	"enable_thinking": true, "enableThinking": true,
}

var reasoningPrefixes = make(map[string]bool)

func init() {
	for _, prefix := range []string{"thinkingConfig", "thinking_config", "generationConfig.thinkingConfig", "generationConfig.thinking_config", "generation_config.thinkingConfig", "generation_config.thinking_config", "request.generationConfig.thinkingConfig"} {
		for _, field := range []string{"thinkingLevel", "thinkingBudget", "includeThoughts", "thinking_level", "thinking_budget", "include_thoughts"} {
			reasoningParameterPaths[prefix+"."+field] = true
		}
	}
	for path := range reasoningParameterPaths {
		for i, c := range path {
			if c == '.' {
				reasoningPrefixes[path[:i]] = true
			}
		}
	}
}

func safeReasoningParameter(value any) (any, bool) {
	switch v := value.(type) {
	case string:
		if len(v) > 32 {
			return "[unrecognized]", true
		}
		s := strings.ToLower(strings.TrimSpace(v))
		if validReasoningEffort(s) || s == "auto" || s == "enabled" || s == "disabled" {
			return v, true
		}
		return "[unrecognized]", true
	case bool:
		return v, true
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n, true
		}
	}
	return nil, false
}

func reasoningPathPrefix(path string) bool { return reasoningPrefixes[path] }

// For large encoded objects without even a candidate root key, the encoder
// can prove the audit is empty. The marker belongs to the exact replay body,
// never to the context or input ChatRequest. Replacing GetBody therefore
// restores the full wire check. Control values always come from the wire.
type noReasoningReplay struct{ io.Reader }

func (noReasoningReplay) Close() error { return nil }

func noReasoningRoots[T any](fields map[string]T) bool {
	if fields == nil { // a nil map encodes null, not an object
		return false
	}
	for key := range fields {
		if reasoningParameterPaths[key] || reasoningPathPrefix(key) {
			return false
		}
	}
	return true
}

func knownEmptyReasoning(body any) bool {
	// Only ordinary string-keyed maps. In particular, a custom Marshaler may
	// choose completely different fields and must use the regular audit reader.
	switch fields := body.(type) {
	case map[string]any:
		return noReasoningRoots(fields)
	case map[string]json.RawMessage:
		return noReasoningRoots(fields)
	default:
		return false
	}
}

// Stream over the serialized body so large messages/media are never retained in
// the audit snapshot. GetBody provides a copy without consuming the HTTP body.
func readReasoningParameters(reader io.Reader) (map[string]any, error) {
	out := make(map[string]any)
	dec := json.NewDecoder(reader)
	dec.UseNumber()
	var skip func() error
	skip = func() error {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := token.(json.Delim); !ok || (d != '{' && d != '[') {
			return nil
		}
		depth := 1
		for depth > 0 {
			token, err = dec.Token()
			if err != nil {
				return err
			}
			if d, ok := token.(json.Delim); ok {
				if d == '{' || d == '[' {
					depth++
				} else {
					depth--
				}
			}
		}
		return nil
	}
	var object func(string) error
	object = func(path string) error {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		if token != json.Delim('{') {
			return errors.New("reasoning control container is not an object")
		}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return errors.New("invalid JSON key")
			}
			full := name
			if path != "" {
				full = path + "." + name
			}
			if reasoningParameterPaths[full] {
				var value any
				if err := dec.Decode(&value); err != nil {
					return err
				}
				if safe, ok := safeReasoningParameter(value); ok {
					out[full] = safe
				}
			} else if reasoningPathPrefix(full) {
				// Known control containers must be objects. Failure marks capture
				// unavailable; it never causes a follow-mode request to be changed.
				if err := object(full); err != nil {
					return err
				}
			} else if err := skip(); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	}
	if err := object(""); err != nil {
		return nil, err
	}
	return out, nil
}

func reasoningParametersFromRaw(raw map[string]json.RawMessage) map[string]any {
	// Copy only roots which can contain controls; never marshal the messages.
	controls := make(map[string]json.RawMessage)
	for key, value := range raw {
		if reasoningParameterPaths[key] || reasoningPathPrefix(key) {
			controls[key] = value
		}
	}
	if len(controls) == 0 {
		return map[string]any{}
	}
	data, err := json.Marshal(controls)
	if err != nil {
		return nil
	}
	values, err := readReasoningParameters(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	return values
}

func beginReasoningAttempt(req ChatRequest, route Route) *ReasoningAttemptAudit {
	return &ReasoningAttemptAudit{InputEffort: safeReasoningEffortAudit(req.ReasoningEffort), MappedEffort: safeReasoningEffortAudit(req.ReasoningEffort), Protocol: route.ProviderProtocol, UpstreamModel: route.UpstreamModel, DispatchState: "not_sent", CaptureState: "unavailable", Parameters: map[string]any{}}
}

func captureReasoningAttempt(a *ReasoningAttemptAudit, request *http.Request) {
	if request == nil || request.GetBody == nil {
		return
	}
	body, err := request.GetBody()
	if err != nil {
		return
	}
	defer body.Close()
	if _, empty := body.(noReasoningReplay); empty {
		a.Parameters, a.CaptureState, a.DispatchState = map[string]any{}, "captured", "prepared"
		return
	}
	values, err := readReasoningParameters(body)
	if err != nil {
		return
	}
	a.Parameters, a.CaptureState, a.DispatchState = values, "captured", "prepared"
}

// A forced effort is compared with the request after route mapping, so the
// administrator's client→upstream translation is honoured but never dropped.
func forcedReasoningMatches(req ChatRequest, audit *ReasoningAttemptAudit) bool {
	if !req.ReasoningForced {
		return true
	}
	return audit.CaptureState == "captured" && reasoningWireMatches(audit, req.ReasoningEffort)
}

func reasoningWireMatches(audit *ReasoningAttemptAudit, effort string) bool {
	p := audit.Parameters
	switch audit.Protocol {
	case ProtocolOpenAI:
		return p["reasoning_effort"] == effort
	case ProtocolGemini:
		if effort == "none" {
			return p["generationConfig.thinkingConfig.thinkingBudget"] == int64(0)
		}
		return p["generationConfig.thinkingConfig.thinkingLevel"] == effort
	case ProtocolAnthropic:
		if effort == "none" {
			return p["thinking.type"] == "disabled"
		}
		return p["output_config.effort"] == effort
	}
	return false
}

func forcedReasoningError() error {
	return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "forced_reasoning_unavailable", Message: "no compatible route can send the API key's forced reasoning effort without changing or omitting it"}
}
