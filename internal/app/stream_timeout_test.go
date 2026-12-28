package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const idleTextChunk = `{"choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}]}`
const idleRoleChunk = `{"choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`
const idleToolChunk = `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"x"}}]},"finish_reason":null}]}`
const idleFinishChunk = `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`

func idleFixtureFrame(w http.ResponseWriter, frame string) {
	_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
	w.(http.Flusher).Flush()
}

func idleFixtureWait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func idleTestGateway(t *testing.T, maxDuration int) *Gateway {
	t.Helper()
	store := testStore(t)
	if err := store.PutSetting(context.Background(), "timeouts", timeoutSettings{Connect: 500, FailoverAfter: 70, MaxDuration: maxDuration, StreamIdle: 110, RequestBody: 30}); err != nil {
		t.Fatal(err)
	}
	g := testServer(t, store).gateway
	g.timeoutUnit = time.Millisecond
	return g
}

func idleTestRequest(t *testing.T) ChatRequest {
	t.Helper()
	return auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
}

func TestStreamProgressOutlivesLegacyTotal(t *testing.T) {
	for _, mode := range []string{"text", "tool", "custom_decoder"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for i := 0; i < 6; i++ {
					frame := idleTextChunk
					if mode == "tool" {
						frame = idleToolChunk
					}
					idleFixtureFrame(w, frame)
					if !idleFixtureWait(r.Context(), 30*time.Millisecond) {
						return
					}
				}
				idleFixtureFrame(w, idleFinishChunk)
				idleFixtureFrame(w, "[DONE]")
			}))
			t.Cleanup(up.Close)
			g := idleTestGateway(t, 0)
			if mode == "custom_decoder" {
				g.adapters = NewAdapterRegistry(&idleLegacyAdapter{})
			}
			route := diagnosticRoute(up.URL)
			w := httptest.NewRecorder()
			_, _, _, _, attempts, err := g.ExecuteStream(context.Background(), w, idleTestRequest(t), []Route{route})
			if err != nil || len(attempts) != 1 || attempts[0].Status != "success" || !strings.Contains(w.Body.String(), "[DONE]") {
				t.Fatalf("err=%v attempts=%+v body=%s", err, attempts, w.Body.String())
			}
			e := attempts[0].Diagnostics.Stream
			if attempts[0].DurationMS < 150 || e.ProgressEvents != 6 || e.ProgressFirstMS == nil || e.ProgressLastMS == nil || e.IdleTimeoutMS != 110 {
				t.Fatalf("duration=%d evidence=%+v", attempts[0].DurationMS, e)
			}
		})
	}
}

// Wrapping only StreamDecoder deliberately removes the optional reporter, as
// third-party adapters may implement the original interface alone.
type idleLegacyAdapter struct{ OpenAIAdapter }
type idleLegacyDecoder struct{ StreamDecoder }

func (a *idleLegacyAdapter) NewStreamDecoder(route Route, req ChatRequest, body io.Reader) StreamDecoder {
	return &idleLegacyDecoder{a.OpenAIAdapter.NewStreamDecoder(route, req, body)}
}

func TestStreamIdleUsesLastProgressAndNeverReplaysAfterOutput(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		idleFixtureFrame(w, idleTextChunk)
		if !idleFixtureWait(r.Context(), 45*time.Millisecond) {
			return
		}
		idleFixtureFrame(w, idleTextChunk)
		for idleFixtureWait(r.Context(), 15*time.Millisecond) {
			_, _ = io.WriteString(w, ": provider keepalive\n\n")
			idleFixtureFrame(w, idleRoleChunk)
		}
	}))
	t.Cleanup(up.Close)
	w := httptest.NewRecorder()
	_, _, _, _, attempts, err := idleTestGateway(t, 0).ExecuteStream(context.Background(), w, idleTestRequest(t), []Route{diagnosticRoute(up.URL), diagnosticRoute(up.URL)})
	if err == nil || len(attempts) != 1 || calls.Load() != 1 || attempts[0].Diagnostics.ErrorCode != "upstream_idle_timeout" {
		t.Fatalf("calls=%d err=%v attempts=%+v", calls.Load(), err, attempts)
	}
	if attempts[0].DurationMS < 145 || attempts[0].DurationMS > 1200 || attempts[0].Diagnostics.Stream.ProgressEvents != 2 {
		t.Fatalf("duration=%d evidence=%+v", attempts[0].DurationMS, attempts[0].Diagnostics.Stream)
	}
	if safeClientError(err) != "upstream_timeout" || attempts[0].Diagnostics.TimeoutStage != "idle" || attempts[0].Diagnostics.TimeoutBudgetMS != 110 || !strings.Contains(w.Body.String(), `"timeout_stage":"idle"`) || !strings.Contains(w.Body.String(), `"reason":"upstream_idle_timeout"`) || strings.Contains(w.Body.String(), "[DONE]") {
		t.Fatalf("body=%s", w.Body.String())
	}
}

func TestStreamRoleAndCommentsDoNotSatisfyFirstProgress(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(r.URL.Path, "/ready/") {
			idleFixtureFrame(w, idleTextChunk)
			idleFixtureFrame(w, "[DONE]")
			return
		}
		for {
			idleFixtureFrame(w, idleRoleChunk)
			_, _ = io.WriteString(w, ": keepalive\n\n")
			if !idleFixtureWait(r.Context(), 15*time.Millisecond) {
				return
			}
		}
	}))
	t.Cleanup(up.Close)
	w := httptest.NewRecorder()
	_, _, _, _, attempts, err := idleTestGateway(t, 0).ExecuteStream(context.Background(), w, idleTestRequest(t), []Route{diagnosticRoute(up.URL), diagnosticRoute(up.URL + "/ready")})
	if err != nil || len(attempts) != 2 || strings.Contains(w.Body.String(), `"role":"assistant"`) || attempts[0].Diagnostics.ErrorCode != "upstream_failover_timeout" || attempts[0].Diagnostics.Stream.ProgressEvents != 0 || attempts[0].DurationMS > 2400 {
		t.Fatalf("err=%v attempts=%+v", err, attempts)
	}
}

func TestStreamMaxDurationIndependentOfProgress(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			idleFixtureFrame(w, idleTextChunk)
			if !idleFixtureWait(r.Context(), 10*time.Millisecond) {
				return
			}
		}
	}))
	t.Cleanup(up.Close)
	_, _, _, _, attempts, err := idleTestGateway(t, 160).ExecuteStream(context.Background(), httptest.NewRecorder(), idleTestRequest(t), []Route{diagnosticRoute(up.URL)})
	if err == nil || len(attempts) != 1 || attempts[0].Diagnostics.ErrorCode != "upstream_max_duration_timeout" || attempts[0].Diagnostics.Stream.ProgressEvents < 5 {
		t.Fatalf("err=%v attempts=%+v", err, attempts)
	}
}

func TestStreamHiddenThinkingKeepsBlockedNextAlive(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		idleFixtureFrame(w, `{"type":"message_start","message":{"id":"msg-id","usage":{"input_tokens":1}}}`)
		idleFixtureFrame(w, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
		for i := 0; i < 6; i++ {
			idleFixtureFrame(w, `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"PRIVATE_THINKING"}}`)
			if !idleFixtureWait(r.Context(), 30*time.Millisecond) {
				return
			}
		}
		idleFixtureFrame(w, `{"type":"content_block_stop","index":0}`)
		idleFixtureFrame(w, `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"answer"}}`)
		idleFixtureFrame(w, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":8}}`)
		idleFixtureFrame(w, `{"type":"message_stop"}`)
	}))
	t.Cleanup(up.Close)
	route := diagnosticRoute(up.URL)
	route.ProviderProtocol = ProtocolAnthropic
	w := httptest.NewRecorder()
	_, _, text, _, attempts, err := idleTestGateway(t, 0).ExecuteStream(context.Background(), w, idleTestRequest(t), []Route{route})
	if err != nil || text != "answer" || len(attempts) != 1 || attempts[0].Diagnostics.Stream.ProgressEvents != 7 {
		t.Fatalf("err=%v text=%q attempts=%+v", err, text, attempts)
	}
	if strings.Contains(w.Body.String(), "PRIVATE_THINKING") || strings.Contains(stringJSON(attempts), "PRIVATE_THINKING") {
		t.Fatal("hidden thinking leaked")
	}
}

func TestStreamFirstProgressTimeoutFailsOverWithDiagnostic(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(r.URL.Path, "stalled") {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		idleFixtureFrame(w, idleTextChunk)
		idleFixtureFrame(w, idleFinishChunk)
		idleFixtureFrame(w, "[DONE]")
	}))
	t.Cleanup(up.Close)
	first, second := diagnosticRoute(up.URL+"/stalled"), diagnosticRoute(up.URL+"/ready")
	first.ID, second.ID = 1, 2
	w := httptest.NewRecorder()
	g := idleTestGateway(t, 0)
	route, _, text, _, attempts, err := g.ExecuteStream(context.Background(), w, idleTestRequest(t), []Route{first, second})
	if err != nil || route == nil || route.ID != 2 || text != "x" || len(attempts) != 2 || attempts[0].Diagnostics.ErrorCode != "upstream_failover_timeout" || g.cooldowns.entries[first.ID] == nil || attempts[0].Diagnostics.ErrorSource != "upstream" {
		t.Fatalf("route=%+v err=%v attempts=%+v", route, err, attempts)
	}
}

func TestNonStreamMaxDurationWhileReadingBody(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(up.Close)
	req := idleTestRequest(t)
	req.Stream = false
	putJSON(req.Raw, "stream", false)
	_, attempts, err := idleTestGateway(t, 100).ExecuteNonStream(context.Background(), req, []Route{diagnosticRoute(up.URL)})
	if err == nil || len(attempts) != 1 || attempts[0].Diagnostics.ErrorCode != "upstream_max_duration_timeout" {
		t.Fatalf("err=%v attempts=%+v", err, attempts)
	}
}

func TestStreamWatchdogCancellationAndCleanup(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	w := newStreamWatchdog(ctx, cancel, 20*time.Millisecond)
	w.headersPending(time.Second)
	w.progress()
	a := AttemptLog{}
	w.stop(&a, time.Now())
	w.progress()
	select {
	case <-ctx.Done():
		t.Fatal("stopped watchdog canceled context")
	case <-time.After(40 * time.Millisecond):
	}
	if a.Diagnostics.Stream.ProgressEvents != 1 {
		t.Fatalf("evidence=%+v", a.Diagnostics.Stream)
	}
	parent, cancelParent := context.WithCancel(context.Background())
	attempt, cancelAttempt := context.WithCancelCause(parent)
	cancelParent()
	cancelAttempt(errUpstreamIdleTimeout)
	if got := classifyDiagnostic(parent, attempt, context.Canceled, "stream"); got.code != "downstream_closed" || !errors.Is(got, context.Canceled) {
		t.Fatalf("classification=%+v", got)
	}
}

func TestStreamReadPreservesExplicitErrorsRacingCancellation(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"provider_rejection", &providerStreamError{protocol: ProtocolOpenAI, code: "invalid_request"}, "upstream_provider_error"},
		{"malformed_frame", protocolError("upstream_invalid_json", "invalid JSON"), "upstream_invalid_json"},
		{"closed_body_eof", io.EOF, "upstream_idle_timeout"},
		{"closed_body_read", io.ErrUnexpectedEOF, "upstream_idle_timeout"},
		{"closed_body_missing_terminal", protocolError("upstream_missing_terminal", "missing terminal"), "upstream_idle_timeout"},
		{"canceled_read", context.Canceled, "upstream_idle_timeout"},
		{"success_after_expiry", nil, "upstream_idle_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt, cancel := context.WithCancelCause(context.Background())
			cancel(errUpstreamIdleTimeout)
			err := streamReadError(attempt, tc.err)
			got := classifyDiagnostic(context.Background(), attempt, err, "stream")
			if got.code != tc.want {
				t.Fatalf("got=%+v want=%s", got, tc.want)
			}
			if tc.err != nil && (tc.want == "upstream_provider_error" || tc.want == "upstream_invalid_json") && !errors.Is(err, tc.err) {
				t.Fatal("lost explicit upstream error")
			}
		})
	}
}

func TestStreamCompatibilityFallbackBudgetEligibility(t *testing.T) {
	for _, cause := range []error{errUpstreamFailoverTimeout, errUpstreamIdleTimeout, errUpstreamMaxDurationTimeout} {
		attempt, cancel := context.WithCancelCause(context.Background())
		cancel(cause)
		want := cause == errUpstreamIdleTimeout || cause == errUpstreamMaxDurationTimeout
		if got := streamBudgetExpired(attempt); got != want {
			t.Fatalf("cause=%v got=%t want=%t", cause, got, want)
		}
	}
}
