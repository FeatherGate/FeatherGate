package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
)

// StreamEvidence contains protocol observations, not proof of client receipt.
// The decoder owns its state; snapshots must not share mutable maps.
type StreamEvidence struct {
	DeliveryMode string `json:"delivery_mode,omitempty"`
	// Timing is measured when normalized output is received, before downstream
	// writes. Offsets are relative to this upstream attempt, not log completion.
	TimingVersion       int            `json:"timing_version,omitempty"`
	HeadersMS           *int64         `json:"headers_ms,omitempty"`
	FirstEventMS        *int64         `json:"first_event_ms,omitempty"`
	OutputFirstMS       *int64         `json:"output_first_ms,omitempty"`
	OutputLastMS        *int64         `json:"output_last_ms,omitempty"`
	OutputEvents        int            `json:"output_events,omitempty"`
	ProgressFirstMS     *int64         `json:"progress_first_ms,omitempty"`
	ProgressLastMS      *int64         `json:"progress_last_ms,omitempty"`
	ProgressEvents      int            `json:"progress_events,omitempty"`
	IdleTimeoutMS       int64          `json:"idle_timeout_ms,omitempty"`
	ReasoningObserved   bool           `json:"reasoning_observed,omitempty"`
	FinishReasons       map[int]string `json:"finish_reasons,omitempty"`
	ExpectedChoices     int            `json:"expected_choices,omitempty"`
	AllChoicesFinished  bool           `json:"all_choices_finished"`
	UsageReceived       bool           `json:"usage_received"`
	TerminalReceived    bool           `json:"terminal_received"`
	CompletionForwarded bool           `json:"completion_forwarded"`
}

type streamEvidenceProvider interface {
	StreamEvidence() StreamEvidence
}

// Diagnostics is additive inside attempts_json; historical records remain absent.
type AttemptDiagnostics struct {
	Version           int    `json:"version"`
	ErrorCode         string `json:"error_code,omitempty"`
	ErrorStage        string `json:"error_stage,omitempty"`
	ErrorSource       string `json:"error_source,omitempty"`
	UpstreamRequestID string `json:"upstream_request_id,omitempty"`
	ProviderErrorCode string `json:"provider_error_code,omitempty"`
	TimeoutStage      string `json:"timeout_stage,omitempty"`
	TimeoutWaitedMS   int64  `json:"timeout_waited_ms,omitempty"`
	TimeoutBudgetMS   int64  `json:"timeout_budget_ms,omitempty"`
	// Sanitized upstream detail is for authenticated administrator diagnostics.
	// Never use this field for public API/SSE messages or error strings.
	ProviderErrorMessage string                  `json:"provider_error_message,omitempty"`
	Stream               *StreamEvidence         `json:"stream,omitempty"`
	RequestOutcome       string                  `json:"request_outcome,omitempty"`
	RequestError         *RequestDiagnosticError `json:"request_error,omitempty"`
}

// A request may be cancelled between attempts. Keep that final cause separate
// from the preceding attempt's HTTP/protocol failure.
type RequestDiagnosticError struct {
	Code            string `json:"code"`
	Stage           string `json:"stage"`
	Source          string `json:"source"`
	TimeoutStage    string `json:"timeout_stage,omitempty"`
	TimeoutWaitedMS int64  `json:"timeout_waited_ms,omitempty"`
	TimeoutBudgetMS int64  `json:"timeout_budget_ms,omitempty"`
}

var errUpstreamIdleTimeout = errors.New("upstream idle timeout")
var errUpstreamMaxDurationTimeout = errors.New("upstream max duration timeout")
var errUpstreamFailoverTimeout = errors.New("upstream failover timeout")

type diagnosticError struct {
	code, stage, source string
	cause               error
}

func (e *diagnosticError) Error() string { return diagnosticMessage(e.code) }
func (e *diagnosticError) Unwrap() error { return e.cause }

func diagnosticMessage(code string) string {
	switch code {
	case "downstream_closed":
		return "downstream connection closed"
	case "downstream_deadline":
		return "downstream request deadline exceeded"
	case "downstream_write_failed":
		return "failed to write downstream response"
	case "upstream_dns_error":
		return "upstream DNS lookup failed"
	case "upstream_connect_error":
		return "upstream connection failed"
	case "upstream_connect_timeout":
		return "upstream connection timed out"
	case "upstream_failover_timeout":
		return "upstream did not produce output before the failover deadline"
	case "upstream_max_duration_timeout":
		return "upstream request exceeded its configured maximum duration"
	case "upstream_tls_error":
		return "upstream TLS negotiation failed"
	case "upstream_header_timeout":
		return "timed out waiting for upstream response headers"
	case "upstream_first_event_timeout":
		return "timed out waiting for the first upstream event"
	case "upstream_first_progress_timeout":
		return "timed out waiting for upstream generation progress"
	case "upstream_idle_timeout":
		return "upstream generation stopped making progress"
	case "upstream_stream_total_timeout":
		return "upstream stream exceeded its configured time limit"
	case "upstream_total_timeout":
		return "upstream attempt exceeded its total time limit"
	case "upstream_timeout":
		return "upstream network operation timed out"
	case "upstream_rate_limited":
		return "upstream rate limit exceeded"
	case "upstream_auth_error":
		return "upstream rejected authentication or permission"
	case "upstream_http_error":
		return "upstream returned an unsuccessful HTTP status"
	case "upstream_provider_error":
		return "upstream sent an explicit error event"
	case "upstream_invalid_json":
		return "upstream returned invalid JSON"
	case "upstream_invalid_response":
		return "upstream returned an invalid response structure"
	case "upstream_missing_image":
		return "upstream returned no image for an image generation request"
	case "upstream_invalid_image":
		return "upstream returned corrupt, oversized, or unexpected image data"
	case "upstream_event_too_large":
		return "upstream SSE event exceeds size limit"
	case "upstream_missing_terminal":
		return "upstream stream ended without its terminal marker"
	case "upstream_incomplete_response":
		return "upstream response ended before completion"
	case "upstream_read_failed":
		return "failed to read upstream response"
	case "request_incompatible":
		return "request cannot be represented by this upstream protocol"
	case "request_build_failed":
		return "gateway could not build the upstream request"
	case "gateway_stream_unsupported":
		return "response writer does not support streaming"
	case "gateway_stream_synthesis_failed":
		return "gateway could not synthesize fallback stream"
	default:
		return "request ended for an unclassified reason"
	}
}

// Classify before closing bodies/calling cancel: cleanup is not the root cause.
// Explicit protocol errors outrank a cancellation observed concurrently afterward.
func classifyDiagnostic(ctx, attemptCtx context.Context, err error, stage string) *diagnosticError {
	var existing *diagnosticError
	if errors.As(err, &existing) {
		return existing
	}
	makeError := func(code, source string) *diagnosticError { return &diagnosticError{code, stage, source, err} }
	var provider *providerStreamError
	if errors.As(err, &provider) {
		return makeError("upstream_provider_error", "upstream")
	}
	var protocol *protocolDiagnosticError
	if errors.As(err, &protocol) {
		return makeError(protocol.code, "upstream")
	}
	var semantic *adapterSemanticError
	if errors.As(err, &semantic) {
		return makeError("request_incompatible", "gateway")
	}
	// Gateway request deadlines remain upstream failures even when the timeout
	// is first noticed by a downstream writer checking its request context.
	if errors.Is(err, errUpstreamMaxDurationTimeout) ||
		(attemptCtx != nil && errors.Is(context.Cause(attemptCtx), errUpstreamMaxDurationTimeout)) ||
		(ctx != nil && errors.Is(context.Cause(ctx), errUpstreamMaxDurationTimeout)) {
		return makeError("upstream_max_duration_timeout", "upstream")
	}
	if stage == "downstream_write" && errors.Is(err, errUpstreamIdleTimeout) {
		return makeError("upstream_idle_timeout", "upstream")
	}
	if stage == "downstream_write" {
		if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return makeError("downstream_deadline", "downstream")
		}
		if (ctx != nil && ctx.Err() != nil) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, context.Canceled) {
			return makeError("downstream_closed", "downstream")
		}
		return makeError("downstream_write_failed", "downstream")
	}
	// A client closing its request takes precedence over a new streaming timer.
	if ctx != nil && ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return makeError("downstream_deadline", "downstream")
		}
		return makeError("downstream_closed", "downstream")
	}
	for _, timeout := range []struct {
		cause error
		code  string
	}{
		{errUpstreamFailoverTimeout, "upstream_failover_timeout"},
		{errUpstreamIdleTimeout, "upstream_idle_timeout"},
	} {
		if errors.Is(err, timeout.cause) || (attemptCtx != nil && errors.Is(context.Cause(attemptCtx), timeout.cause)) {
			return makeError(timeout.code, "upstream")
		}
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			return makeError("upstream_connect_timeout", "upstream")
		}
		return makeError("upstream_dns_error", "upstream")
	}
	var cert *tls.CertificateVerificationError
	var unknownCA x509.UnknownAuthorityError
	var host x509.HostnameError
	var record tls.RecordHeaderError
	if errors.As(err, &cert) || errors.As(err, &unknownCA) || errors.As(err, &host) || errors.As(err, &record) {
		return makeError("upstream_tls_error", "upstream")
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return makeError("upstream_connect_timeout", "upstream")
		}
		if stage == "headers" || stage == "connect" || stage == "tls" {
			return makeError("upstream_connect_timeout", "upstream")
		}
		return makeError("upstream_timeout", "upstream")
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		if stage == "stream" || stage == "first_event" {
			return makeError("upstream_missing_terminal", "upstream")
		}
		return makeError("upstream_incomplete_response", "upstream")
	}
	if stage == "prepare" {
		return makeError("request_build_failed", "gateway")
	}
	if stage == "headers" || stage == "connect" {
		return makeError("upstream_connect_error", "upstream")
	}
	if stage == "decode" {
		return makeError("upstream_invalid_response", "upstream")
	}
	return makeError("upstream_read_failed", "upstream")
}

func ensureDiagnostics(a *AttemptLog) *AttemptDiagnostics {
	if a.Diagnostics == nil {
		a.Diagnostics = &AttemptDiagnostics{Version: 1}
	}
	return a.Diagnostics
}

func snapshotStream(a *AttemptLog, decoder StreamDecoder, forwarded bool) {
	provider, ok := decoder.(streamEvidenceProvider)
	if !ok {
		return
	}
	d := ensureDiagnostics(a)
	e := provider.StreamEvidence()
	if d.Stream != nil {
		e.DeliveryMode = d.Stream.DeliveryMode
		e.CompletionForwarded = d.Stream.CompletionForwarded
		e.TimingVersion = d.Stream.TimingVersion
		e.HeadersMS = d.Stream.HeadersMS
		e.FirstEventMS = d.Stream.FirstEventMS
		e.OutputFirstMS = d.Stream.OutputFirstMS
		e.OutputLastMS = d.Stream.OutputLastMS
		e.OutputEvents = d.Stream.OutputEvents
		e.ProgressFirstMS = d.Stream.ProgressFirstMS
		e.ProgressLastMS = d.Stream.ProgressLastMS
		e.ProgressEvents = d.Stream.ProgressEvents
		e.IdleTimeoutMS = d.Stream.IdleTimeoutMS
		e.ReasoningObserved = d.Stream.ReasoningObserved
	}
	if forwarded && e.AllChoicesFinished {
		e.CompletionForwarded = true
	}
	d.Stream = &e
}

func failAttempt(a *AttemptLog, ctx, attemptCtx context.Context, err error, stage string) error {
	e := classifyDiagnostic(ctx, attemptCtx, err, stage)
	d := ensureDiagnostics(a)
	d.ErrorCode, d.ErrorStage, d.ErrorSource = e.code, e.stage, e.source
	d.TimeoutStage = timeoutStage(e.code, e.stage)
	d.TimeoutWaitedMS, d.TimeoutBudgetMS = 0, 0
	if d.TimeoutStage != "" {
		timingCtx := attemptCtx
		if timingCtx == nil {
			timingCtx = ctx
		}
		recordTimeoutTiming(d, timingCtx)
	}
	var provider *providerStreamError
	if errors.As(err, &provider) {
		d.ProviderErrorCode = provider.code
		d.ProviderErrorMessage = provider.message
	}
	a.Status, a.SafeError = "failed", e.Error()
	return e
}

func failHTTPAttempt(a *AttemptLog, status int) {
	code := "upstream_http_error"
	if status == 429 {
		code = "upstream_rate_limited"
	}
	if status == 401 || status == 403 {
		code = "upstream_auth_error"
	}
	d := ensureDiagnostics(a)
	d.ErrorCode, d.ErrorStage, d.ErrorSource = code, "headers", "upstream"
	a.SafeError = safeHTTPStatus(status)
}

func captureUpstreamID(a *AttemptLog, headers http.Header, secret string) {
	for _, name := range []string{"X-Request-ID", "Request-ID", "OpenAI-Request-ID"} {
		value := strings.TrimSpace(headers.Get(name))
		if value == "" || len(value) > 128 || (secret != "" && strings.Contains(value, secret)) {
			continue
		}
		valid := true
		for _, c := range value {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.:", c)) {
				valid = false
				break
			}
		}
		if valid {
			ensureDiagnostics(a).UpstreamRequestID = value
			return
		}
	}
}

func finalizeDiagnostics(attempts []AttemptLog, err error) *AttemptDiagnostics {
	if len(attempts) == 0 {
		return nil
	}
	for i := range attempts {
		if attempts[i].Diagnostics != nil {
			attempts[i].Diagnostics.RequestOutcome = ""
			attempts[i].Diagnostics.RequestError = nil
		}
	}
	d := ensureDiagnostics(&attempts[len(attempts)-1])
	d.RequestOutcome = "failed"
	if err == nil {
		d.RequestOutcome = "success"
		return d
	}
	var classified *diagnosticError
	if errors.As(err, &classified) {
		d.RequestError = &RequestDiagnosticError{Code: classified.code, Stage: classified.stage, Source: classified.source}
		if classified.code == d.ErrorCode && classified.stage == d.ErrorStage && classified.source == d.ErrorSource {
			d.RequestError.TimeoutStage = d.TimeoutStage
			d.RequestError.TimeoutWaitedMS, d.RequestError.TimeoutBudgetMS = d.TimeoutWaitedMS, d.TimeoutBudgetMS
		}
	}
	var api *APIError
	if errors.As(err, &api) {
		failure := api.Timeout
		if failure == nil {
			failure = api.LastFailure
		}
		if failure != nil {
			code := "upstream_timeout"
			switch failure.TimeoutStage {
			case "max_duration":
				code = "upstream_max_duration_timeout"
			case "failover":
				code = "upstream_failover_timeout"
			case "idle":
				code = "upstream_idle_timeout"
			case "connect":
				code = "upstream_connect_timeout"
			}
			stage := failure.TimeoutStage
			if d.ErrorCode == code {
				stage = d.ErrorStage
			}
			d.RequestError = &RequestDiagnosticError{Code: code, Stage: stage, Source: "upstream",
				TimeoutStage: failure.TimeoutStage, TimeoutWaitedMS: failure.WaitedMS, TimeoutBudgetMS: failure.BudgetMS}
		}
	}
	if classified != nil && classified.code == "downstream_closed" {
		d.RequestOutcome = "downstream_closed"
		if d.Stream != nil && d.Stream.AllChoicesFinished && d.Stream.CompletionForwarded {
			d.RequestOutcome = "completed_then_closed"
		}
	}
	return d
}

// Only explicitly finalized diagnostics represent the whole request.
func requestDiagnostics(attempts []AttemptLog) *AttemptDiagnostics {
	for i := len(attempts) - 1; i >= 0; i-- {
		if d := attempts[i].Diagnostics; d != nil && d.Version == 1 && d.RequestOutcome != "" {
			projection := *d
			if d.RequestError != nil {
				projection.ErrorCode, projection.ErrorStage, projection.ErrorSource = d.RequestError.Code, d.RequestError.Stage, d.RequestError.Source
				// The final cause can differ from the last upstream attempt (for
				// example, cancellation between routes). Keep its provider detail
				// on the attempt, without attributing it to the request's new cause.
				if d.RequestError.Code != d.ErrorCode || d.RequestError.Stage != d.ErrorStage || d.RequestError.Source != d.ErrorSource {
					projection.ProviderErrorMessage = ""
					projection.ProviderErrorCode = ""
					projection.UpstreamRequestID = ""
					projection.TimeoutStage = ""
					projection.TimeoutWaitedMS, projection.TimeoutBudgetMS = 0, 0
				}
				projection.TimeoutStage = d.RequestError.TimeoutStage
				projection.TimeoutWaitedMS, projection.TimeoutBudgetMS = d.RequestError.TimeoutWaitedMS, d.RequestError.TimeoutBudgetMS
			}
			return &projection
		}
	}
	return nil
}

// Tracks what the gateway committed, not an invented replacement status after
// an SSE stream fails. Flush errors must be checked just like Write errors.
type responseStateWriter struct {
	http.ResponseWriter
	status int
	err    error
}

func (w *responseStateWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *responseStateWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	if status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *responseStateWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil && w.err == nil {
		w.err = err
	}
	return n, err
}
func (w *responseStateWriter) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err != nil && w.err == nil {
		w.err = err
	}
	return err
}
func (w *responseStateWriter) Flush() { _ = w.FlushError() }

func (s *Server) finishRequest(ctx context.Context, record RequestRecord) {
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.FinishRequest(logCtx, record); err != nil {
		// Do not echo database errors: they may contain runtime paths or data.
		s.logger.Printf("request log persistence failed request_id=%s code=request_log_write_failed", record.ID)
	}
}
