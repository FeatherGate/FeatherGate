package app

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// PublicTimeoutFailure contains only gateway-owned evidence. Provider messages
// and identifiers must never be copied into this public envelope.
type PublicTimeoutFailure struct {
	Type         string `json:"type"`
	Code         string `json:"code"`
	Message      string `json:"message"`
	TimeoutStage string `json:"timeout_stage"`
	WaitedMS     int64  `json:"waited_ms"`
	BudgetMS     int64  `json:"budget_ms,omitempty"`
	FailedOver   bool   `json:"failed_over"`
}

func timeoutStage(code, stage string) string {
	switch code {
	case "upstream_max_duration_timeout", "upstream_total_timeout", "upstream_stream_total_timeout":
		return "max_duration"
	case "upstream_failover_timeout", "upstream_header_timeout", "upstream_first_event_timeout", "upstream_first_progress_timeout":
		return "failover"
	case "upstream_idle_timeout":
		return "idle"
	case "upstream_connect_timeout", "upstream_tls_timeout", "upstream_timeout":
		return "connect"
	}
	return ""
}

func publicTimeoutFailure(d *AttemptDiagnostics, dispatched int) *PublicTimeoutFailure {
	if d == nil {
		return nil
	}
	stage := d.TimeoutStage
	if stage == "" {
		stage = timeoutStage(d.ErrorCode, d.ErrorStage)
	}
	switch stage {
	case "connect", "failover", "idle", "max_duration":
	default:
		return nil
	}
	return &PublicTimeoutFailure{Type: "upstream_error", Code: "upstream_timeout", Message: "upstream timed out",
		TimeoutStage: stage, WaitedMS: max(0, d.TimeoutWaitedMS), BudgetMS: max(0, d.TimeoutBudgetMS), FailedOver: dispatched > 1}
}

func upstreamTimeoutError(d *AttemptDiagnostics, dispatched int) *APIError {
	return &APIError{Status: http.StatusGatewayTimeout, Type: "upstream_error", Code: "upstream_timeout", Message: "upstream timed out",
		Timeout: publicTimeoutFailure(d, dispatched), Attempts: dispatched}
}

// terminalUpstreamError counts actual dispatches rather than preparation errors.
func terminalUpstreamError(attempts []AttemptLog, lastDispatched *AttemptLog, retryAfter string) *APIError {
	dispatched := dispatchedAttemptCount(attempts)
	if lastDispatched != nil {
		if dispatched == 0 {
			dispatched = 1
		}
		if failure := publicTimeoutFailure(lastDispatched.Diagnostics, dispatched); failure != nil {
			if dispatched == 1 {
				return upstreamTimeoutError(lastDispatched.Diagnostics, dispatched)
			}
			api := allRoutesFailedError(lastDispatched, retryAfter)
			api.LastFailure = failure
			return api
		}
	}
	return allRoutesFailedError(lastDispatched, retryAfter)
}

func dispatchedAttemptCount(attempts []AttemptLog) int {
	dispatched := 0
	for _, a := range attempts {
		if a.Reasoning != nil && a.Reasoning.DispatchState == "dispatch_attempted" {
			dispatched++
		}
	}
	return dispatched
}

func timeoutAPIError(err error) *APIError {
	var api *APIError
	if errors.As(err, &api) {
		return api
	}
	var diagnostic *diagnosticError
	if errors.As(err, &diagnostic) && timeoutStage(diagnostic.code, diagnostic.stage) != "" {
		return upstreamTimeoutError(&AttemptDiagnostics{ErrorCode: diagnostic.code, ErrorStage: diagnostic.stage}, 1)
	}
	return nil
}

func allRoutesFailedError(lastDispatched *AttemptLog, retryAfter string) *APIError {
	api := &APIError{Status: http.StatusBadGateway, Type: "upstream_error", Code: "all_routes_failed", Message: "all upstream routes failed"}
	if lastDispatched == nil || lastDispatched.HTTPStatus < 400 || lastDispatched.HTTPStatus > 599 {
		return api
	}
	api.Status = lastDispatched.HTTPStatus
	api.UpstreamStatus = lastDispatched.HTTPStatus
	api.RetryAfter = safeUpstreamRetryAfter(retryAfter, time.Now())
	if lastDispatched.Diagnostics != nil {
		code := normalizeProviderErrorCode(lastDispatched.Diagnostics.ProviderErrorCode)
		if code != "unknown" {
			api.UpstreamCode = code
		}
	}
	return api
}

func addUpstreamErrorFields(fields map[string]any, api *APIError) {
	if api.Timeout != nil {
		fields["timeout_stage"] = api.Timeout.TimeoutStage
		fields["waited_ms"] = api.Timeout.WaitedMS
		if api.Timeout.BudgetMS > 0 {
			fields["budget_ms"] = api.Timeout.BudgetMS
		}
		fields["attempts"] = api.Attempts
		fields["failed_over"] = api.Timeout.FailedOver
	}
	if api.LastFailure != nil {
		fields["last_failure"] = api.LastFailure
	}
	if api.UpstreamStatus < 400 || api.UpstreamStatus > 599 {
		return
	}
	fields["source"] = "upstream"
	fields["upstream_status"] = api.UpstreamStatus
	// Only controlled codes are public. Sanitized provider messages are still
	// reserved for authenticated diagnostics, rather than forwarded to clients.
	if code := normalizeProviderErrorCode(api.UpstreamCode); code != "unknown" {
		fields["upstream_code"] = code
	}
}

// Accept only a single bounded Retry-After value. Never copy arbitrary upstream
// headers, dates far in the future, or values that could cause header injection.
func safeUpstreamRetryAfter(raw string, now time.Time) string {
	if len(raw) > 128 || strings.ContainsAny(raw, "\r\n") {
		return ""
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	digits := true
	for _, r := range raw {
		if r < '0' || r > '9' {
			digits = false
			break
		}
	}
	const maxDelay = 24 * time.Hour
	if digits {
		seconds, err := strconv.ParseUint(raw, 10, 32)
		if err == nil && seconds <= uint64(maxDelay/time.Second) {
			return strconv.FormatUint(seconds, 10)
		}
		return ""
	}
	when, err := http.ParseTime(raw)
	if err != nil || when.Before(now) || when.Sub(now) > maxDelay {
		return ""
	}
	return when.UTC().Format(http.TimeFormat)
}
