package app

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// A normal response and a complete SSE stream are different evidence. Do not
// spend inference credits for other APIs, absent telemetry or authentication,
// billing and rate-limit errors.
func probeMode(endpoint, delivery string, status int) string {
	if status == 401 || status == 403 || status == 402 {
		return "credentials"
	}
	if status == 429 {
		return "rate_limit"
	}
	if endpoint != "/v1/chat/completions" || (status >= 400 && status < 500 && status != 408) {
		return "other"
	}
	switch delivery {
	case "native_stream", "nonstream_synthesized":
		return probeStreamKind
	case "nonstream":
		return probeTextKind
	}
	return "other"
}

// Only a text-only check can demonstrate recovery of a text-only request.
// Do not store the prompt, tools, or any part of the request in this table.
func plainTextProbeEligible(r ChatRequest) bool {
	if !r.RequiresText || !r.RequiresTextOutput || r.RequiresImage || r.RequiresAudio || r.RequiresImageOutput || len(r.Tools) > 0 || hasSemanticValue(r.ToolChoice) {
		return false
	}
	// Unknown extensions may select a different capability (e.g. a vendor's
	// native tools). Never infer that they can be verified with a text ping.
	for key, value := range r.Raw {
		switch key {
		case "model", "messages", "stream", "stream_options", "temperature", "top_p", "top_k", "stop",
			"max_tokens", "max_completion_tokens", "frequency_penalty", "presence_penalty", "seed", "user", "metadata":
			continue
		}
		if hasSemanticValue(value) {
			return false
		}
	}
	for _, m := range r.Messages {
		if m.Role == "tool" || m.Role == "function" || m.ToolCallID != "" || len(m.ToolCalls) > 0 || len(m.Extensions) > 0 {
			return false
		}
	}
	return true
}

// Multiple failed attempts on one route share one vote and one generation.
// Neither retry order nor a subsequent plain request can turn a mixed
// incident into proof that a text-only verification is appropriate.
func mergeProbeMode(previous, next string) string {
	switch {
	case previous == "" || previous == next:
		return next
	case previous == "credentials" || next == "credentials":
		return "credentials"
	case previous == "rate_limit" || next == "rate_limit":
		return "rate_limit"
	default:
		return "other"
	}
}

type probeFailure struct {
	mode       string
	providerID int64
	target     *Route
}

// Record a failure generation in the completion transaction, independent of
// sampling. A long stream or a busy route can otherwise disappear from the
// rolling window before the health collector sees it. No writes on success.
func failedProbeRoutes(r RequestRecord) map[int64]probeFailure {
	var failed map[int64]probeFailure
	var endpoint, delivery string
	if v := r.Telemetry; v != nil && v.textProbeEligible && r.KeyID > 0 {
		endpoint, delivery = v.endpoint, v.deliveryMode
	}
	for _, attempt := range r.Attempts {
		if attempt.RouteID <= 0 {
			continue
		}
		outcome := classifyRouteHealthAttempt(attempt)
		if outcome != routeHealthFailure && outcome != routeHealthTimeout && !(attempt.Status == "failed" && attempt.HTTPStatus == 402) {
			continue
		}
		if failed == nil {
			failed = make(map[int64]probeFailure)
		}
		prev := failed[attempt.RouteID]
		mode := probeMode(endpoint, delivery, attempt.HTTPStatus)
		if prev.mode != "" && prev.providerID != attempt.ProviderID {
			mode = mergeProbeMode(mode, "other")
		}
		failed[attempt.RouteID] = probeFailure{mode: mergeProbeMode(prev.mode, mode), providerID: attempt.ProviderID}
	}
	if len(failed) > 0 && r.Telemetry != nil {
		for i := range r.Telemetry.probeRoutes {
			route := &r.Telemetry.probeRoutes[i]
			if f, ok := failed[route.ID]; ok && f.providerID == route.ProviderID {
				f.target = route
				failed[route.ID] = f
			}
		}
	}
	return failed
}

func sameProbeDestination(old, current *Route) bool {
	return old != nil && old.ID == current.ID && old.ProviderID == current.ProviderID &&
		old.ProviderModelID == current.ProviderModelID && old.UpstreamModel == current.UpstreamModel &&
		old.ProviderProtocol == current.ProviderProtocol && old.ProviderBaseURL == current.ProviderBaseURL &&
		old.ProviderAPIKey != "" && old.ProviderAPIKey == current.ProviderAPIKey
}

func writeProbeEvidence(ctx context.Context, tx *sql.Tx, r RequestRecord, failed map[int64]probeFailure) error {
	if len(failed) == 0 {
		return nil
	}
	at := r.StartedAt.UnixMilli() + max(r.DurationMS, 0)
	if r.StartedAt.IsZero() {
		at = time.Now().UnixMilli()
	}
	for id, failure := range failed {
		// Read the current destination and the prior evidence under the same
		// writer lock as the completion. No secrets are bound to a write.
		current := Route{ID: id}
		var previous string
		var last, closed int64
		var open, public bool
		err := tx.QueryRowContext(ctx, `SELECT pm.provider_id,pm.id,pm.upstream_model,p.protocol,p.base_url,p.api_key,
 COALESCE(e.mode,''),COALESCE(e.last_at,0),
 EXISTS(SELECT 1 FROM route_health_incidents WHERE route_id=r.id AND kind='attempt_failure' AND closed_at IS NULL),
 COALESCE((SELECT MAX(closed_at) FROM route_health_incidents WHERE route_id=r.id AND kind='attempt_failure' AND closed_at IS NOT NULL),0),
 EXISTS(SELECT 1 FROM request_logs WHERE id=? AND source='api' AND downstream_key_id=?)
 FROM routes r JOIN provider_models pm ON pm.id=r.provider_model_id JOIN providers p ON p.id=pm.provider_id
 LEFT JOIN health_probe_evidence e ON e.route_id=r.id WHERE r.id=?`, r.ID, r.KeyID, id).
			Scan(&current.ProviderID, &current.ProviderModelID, &current.UpstreamModel, &current.ProviderProtocol,
				&current.ProviderBaseURL, &current.ProviderAPIKey, &previous, &last, &open, &closed, &public)
		if errors.Is(err, sql.ErrNoRows) {
			continue // Route deleted while the request was in flight.
		}
		if err != nil {
			return err
		}
		mode := failure.mode
		if (mode == probeTextKind || mode == probeStreamKind) && (!public || !sameProbeDestination(failure.target, &current)) {
			mode = "other"
		}
		// Before the first incident opens, protect the entire sample window.
		// Once open, keep that restriction even through long periods of silence.
		if open && previous == "" {
			// An incident opened on an older binary has no trustworthy mode.
			previous = "other"
		}
		if open || (last > closed && last >= at-routeHealthWindow.Milliseconds()) {
			mode = mergeProbeMode(previous, mode)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO health_probe_evidence(route_id,generation,mode,last_at)
 VALUES(?,1,?,?) ON CONFLICT(route_id) DO UPDATE SET
 generation=generation+1,mode=excluded.mode,last_at=max(last_at,excluded.last_at)`, id, mode, at); err != nil {
			return err
		}
	}
	return nil
}
