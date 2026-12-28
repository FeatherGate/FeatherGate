package app

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPublicTimeoutEnvelopeBeforeAndAfterCommit(t *testing.T) {
	for _, stage := range []string{"connect", "failover", "idle", "max_duration"} {
		for _, committed := range []bool{false, true} {
			t.Run(stage+map[bool]string{false: "/http", true: "/sse"}[committed], func(t *testing.T) {
				d := &AttemptDiagnostics{TimeoutStage: stage, TimeoutWaitedMS: 120012, TimeoutBudgetMS: 120000,
					ProviderErrorMessage: "private-provider-message", UpstreamRequestID: "private-upstream-id"}
				api := upstreamTimeoutError(d, 2)
				w := httptest.NewRecorder()
				if committed {
					startSSE(w)
					if err := writeSSEAPIError(w, api); err != nil {
						t.Fatal(err)
					}
				} else {
					writeAPIError(w, api)
				}
				wantStatus := http.StatusGatewayTimeout
				if committed {
					wantStatus = http.StatusOK
				}
				if w.Code != wantStatus || safeClientError(api) != "upstream_timeout" {
					t.Fatalf("status=%d error=%q", w.Code, safeClientError(api))
				}
				raw := strings.TrimSpace(strings.TrimPrefix(w.Body.String(), "data: "))
				var payload struct {
					Error map[string]any `json:"error"`
				}
				if err := json.Unmarshal([]byte(raw), &payload); err != nil {
					t.Fatal(err)
				}
				fields := payload.Error
				if fields["type"] != "upstream_error" || fields["code"] != "upstream_timeout" || fields["message"] != "upstream timed out" ||
					fields["timeout_stage"] != stage || fields["waited_ms"] != float64(120012) || fields["budget_ms"] != float64(120000) ||
					fields["attempts"] != float64(2) || fields["failed_over"] != true {
					t.Fatalf("timeout envelope=%s", raw)
				}
				if strings.Contains(raw, "private-") || strings.Contains(raw, "[DONE]") {
					t.Fatalf("unsafe terminal event=%s", raw)
				}
			})
		}
	}
}

func TestTimeoutEnvelopeOmitsUnknownBudget(t *testing.T) {
	for _, stream := range []bool{false, true} {
		w := httptest.NewRecorder()
		api := upstreamTimeoutError(&AttemptDiagnostics{TimeoutStage: "max_duration"}, 0)
		if stream {
			startSSE(w)
			if err := writeSSEAPIError(w, api); err != nil {
				t.Fatal(err)
			}
		} else {
			writeAPIError(w, api)
		}
		for _, field := range []string{`"waited_ms":0`, `"attempts":0`, `"failed_over":false`} {
			if !strings.Contains(w.Body.String(), field) {
				t.Fatalf("missing %s: %s", field, w.Body.String())
			}
		}
		if strings.Contains(w.Body.String(), `"budget_ms"`) {
			t.Fatalf("invented timeout budget: %s", w.Body.String())
		}
	}
}

func TestTerminalTimeoutCountsDispatchesAndPreservesLastFailure(t *testing.T) {
	d := &AttemptDiagnostics{ErrorCode: "upstream_idle_timeout", TimeoutStage: "idle", TimeoutWaitedMS: 300001, TimeoutBudgetMS: 300000}
	dispatch := func(diag *AttemptDiagnostics) AttemptLog {
		return AttemptLog{Diagnostics: diag, Reasoning: &ReasoningAttemptAudit{DispatchState: "dispatch_attempted"}}
	}
	last := dispatch(d)
	preparation := AttemptLog{Diagnostics: &AttemptDiagnostics{ErrorCode: "request_build_failed"}}
	one := []AttemptLog{preparation, last, preparation}
	api := terminalUpstreamError(one, &last, "")
	if api.Code != "upstream_timeout" || api.Status != 504 || api.Attempts != 1 || api.Timeout.FailedOver {
		t.Fatalf("preparation counted as dispatch: %+v", api)
	}
	two := []AttemptLog{dispatch(&AttemptDiagnostics{ErrorCode: "upstream_http_error"}), last, preparation}
	api = terminalUpstreamError(two, &last, "")
	if api.Code != "all_routes_failed" || api.LastFailure == nil || !api.LastFailure.FailedOver {
		t.Fatalf("missing last timeout: %+v", api)
	}
	w := httptest.NewRecorder()
	writeAPIError(w, api)
	var payload struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	failure := payload.Error["last_failure"].(map[string]any)
	if _, exists := failure["attempts"]; exists || failure["timeout_stage"] != "idle" || failure["budget_ms"] != float64(300000) {
		t.Fatalf("last_failure=%+v", failure)
	}
	// Only the final dispatched failure can contribute timeout metadata.
	finalHTTP := dispatch(&AttemptDiagnostics{ErrorCode: "upstream_http_error"})
	finalHTTP.HTTPStatus = 503
	if api = terminalUpstreamError([]AttemptLog{last, finalHTTP}, &finalHTTP, ""); api.LastFailure != nil || api.Code != "all_routes_failed" || api.Status != 503 {
		t.Fatalf("stale timeout leaked: %+v", api)
	}
}

func TestFinalizeRequestTimeoutDoesNotRewriteAttemptCause(t *testing.T) {
	attempts := []AttemptLog{{Status: "success", Diagnostics: &AttemptDiagnostics{Version: 1}}}
	api := upstreamTimeoutError(&AttemptDiagnostics{TimeoutStage: "max_duration", TimeoutWaitedMS: 150002, TimeoutBudgetMS: 150000}, 2)
	finalizeDiagnostics(attempts, api)
	if attempts[0].Status != "success" || attempts[0].Diagnostics.ErrorCode != "" || attempts[0].Diagnostics.TimeoutStage != "" {
		t.Fatalf("request deadline rewrote successful attempt: %+v", attempts[0])
	}
	d := requestDiagnostics(attempts)
	if d.ErrorCode != "upstream_max_duration_timeout" || d.TimeoutStage != "max_duration" || d.TimeoutWaitedMS != 150002 || d.TimeoutBudgetMS != 150000 {
		t.Fatalf("request deadline lost: %+v", d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	finalizeDiagnostics(attempts, classifyDiagnostic(ctx, nil, ctx.Err(), "prepare"))
	d = requestDiagnostics(attempts)
	if d.ErrorCode != "downstream_closed" || d.TimeoutStage != "" || d.TimeoutBudgetMS != 0 || d.RequestOutcome != "downstream_closed" {
		t.Fatalf("cancellation retained stale deadline: %+v", d)
	}
}

func TestCommittedTimeoutUsesFinalPublicCodeAndInterruptedEvent(t *testing.T) {
	for _, count := range []int{1, 2} {
		for _, budget := range []int64{0, 300000} {
			d := &AttemptDiagnostics{ErrorCode: "upstream_idle_timeout", TimeoutStage: "idle", TimeoutWaitedMS: 300005, TimeoutBudgetMS: budget}
			a := AttemptLog{SafeError: diagnosticMessage(d.ErrorCode), Diagnostics: d, Reasoning: &ReasoningAttemptAudit{DispatchState: "dispatch_attempted"}}
			attempts := []AttemptLog{a}
			if count > 1 {
				attempts = append(attempts, a)
			}
			api := terminalUpstreamError(attempts, &a, "")
			w := httptest.NewRecorder()
			startSSE(w)
			if err := writeCommittedTimeout(w, api, &a); err != nil {
				t.Fatal(err)
			}
			raw := w.Body.String()
			if w.Code != 200 || strings.Count(raw, "data: ") != 1 || strings.Contains(raw, "[DONE]") {
				t.Fatalf("invalid terminal frame: status=%d body=%s", w.Code, raw)
			}
			var payload struct {
				Event string         `json:"event"`
				Error map[string]any `json:"error"`
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(raw, "data: "))), &payload); err != nil {
				t.Fatal(err)
			}
			wantCode := "upstream_timeout"
			if count > 1 {
				wantCode = "all_routes_failed"
			}
			fields := payload.Error
			if payload.Event != "stream_interrupted" || fields["code"] != wantCode || fields["reason"] != "upstream_idle_timeout" ||
				fields["timeout_stage"] != "idle" || fields["waited_ms"] != float64(300005) || safeClientError(api) != wantCode {
				t.Fatalf("lost final error or interruption evidence: %s", raw)
			}
			if budget > 0 && fields["budget_ms"] != float64(budget) {
				t.Fatalf("missing known timeout budget: %s", raw)
			}
			if budget == 0 && strings.Contains(raw, `"budget_ms"`) {
				t.Fatalf("invented timeout budget: %s", raw)
			}
			if count > 1 {
				failure, ok := fields["last_failure"].(map[string]any)
				if !ok || failure["code"] != "upstream_timeout" || failure["timeout_stage"] != "idle" {
					t.Fatalf("missing last_failure: %s", raw)
				}
			}
		}
	}
}

func TestNewTimeoutCausesAndClientCancellationRemainDistinct(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errUpstreamMaxDurationTimeout)
	if d := classifyDiagnostic(ctx, ctx, context.Canceled, "headers"); d.code != "upstream_max_duration_timeout" {
		t.Fatalf("gateway deadline became client cancellation: %+v", d)
	}
	if d := classifyDiagnostic(context.Background(), nil, errUpstreamFailoverTimeout, "first_event"); d.code != "upstream_failover_timeout" {
		t.Fatalf("failover cause=%+v", d)
	}
	if d := classifyDiagnostic(context.Background(), nil, &net.DNSError{IsTimeout: true}, "headers"); d.code != "upstream_connect_timeout" {
		t.Fatalf("DNS timeout=%+v", d)
	}
	deadlineCtx, deadlineCancel := context.WithDeadlineCause(context.Background(), time.Now().Add(-time.Second), errUpstreamMaxDurationTimeout)
	defer deadlineCancel()
	if d := classifyDiagnostic(deadlineCtx, nil, deadlineCtx.Err(), "downstream_write"); d.code != "upstream_max_duration_timeout" {
		t.Fatalf("gateway deadline became downstream write deadline: %+v", d)
	}
	clientDeadline, stopClientDeadline := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stopClientDeadline()
	if d := classifyDiagnostic(clientDeadline, nil, clientDeadline.Err(), "downstream_write"); d.code != "downstream_deadline" {
		t.Fatalf("client deadline became gateway timeout: %+v", d)
	}
	clientCtx, clientCancel := context.WithCancel(context.Background())
	clientCancel()
	d := classifyDiagnostic(clientCtx, nil, context.Canceled, "headers")
	if d.code != "downstream_closed" || safeClientError(d) == "upstream_timeout" {
		t.Fatalf("client cancellation became upstream timeout: %+v", d)
	}
}

type publicTLSHandshakeTimeout struct{}

func (publicTLSHandshakeTimeout) Error() string   { return "net/http: TLS handshake timeout" }
func (publicTLSHandshakeTimeout) Timeout() bool   { return true }
func (publicTLSHandshakeTimeout) Temporary() bool { return true }

func TestConnectionTimeoutsFeedUsageClassification(t *testing.T) {
	for _, err := range []error{&net.DNSError{IsTimeout: true}, publicTLSHandshakeTimeout{}} {
		a := AttemptLog{Status: "failed", Reasoning: &ReasoningAttemptAudit{DispatchState: "dispatch_attempted"}}
		classified := failAttempt(&a, context.Background(), nil, err, "headers")
		finalizeDiagnostics([]AttemptLog{a}, classified)
		if a.Diagnostics.ErrorCode != "upstream_connect_timeout" || a.Diagnostics.TimeoutStage != "connect" {
			t.Fatalf("connection timeout not classified: %+v", a.Diagnostics)
		}
		raw, marshalErr := json.Marshal([]AttemptLog{a})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if kind := usageFailureKind("failed", safeClientError(classified), string(raw)); kind != "timeout_connect" {
			t.Fatalf("connection timeout usage classification=%q attempts=%s", kind, raw)
		}
	}
}
