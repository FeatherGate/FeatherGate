package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	reasoningOnlyUsage = `{"choices":[],"usage":{"prompt_tokens":17,"completion_tokens":3,"completion_tokens_details":{"reasoning_tokens":3}}}`
	lengthOnlyFinish   = `{"choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`
	signaturePrefix    = `{"choices":[{"index":0,"delta":{"thought_signature":"first-signature"}}]}`
	reasoningPrefix    = `{"choices":[{"index":0,"delta":{"reasoning_details":[{"signature":"second-signature","ref":9007199254740993}]}}]}`
)

// An empty answer can have real billable reasoning tokens. Verify both
// the downstream frames and the number of actual upstream requests.
func TestOpenAIStreamContractNoBody(t *testing.T) {
	const unknown = `{"choices":[{"index":0,"delta":{},"finish_reason":"future_reason"}]}`
	const stop = `{"choices":[{"index":0,"delta":{"content":""},"finish_reason":"stop"}]}`
	const backupText = `{"choices":[{"index":0,"delta":{"content":"backup"},"finish_reason":"stop"}]}`
	const backupUsage = `{"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":2}}`
	store := testStore(t)
	req := auditRequest(t, `{"model":"client","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello"}]}`)
	for _, tc := range []struct {
		name, reason string
		events       []string
	}{
		{"length", "length", []string{idleRoleChunk, lengthOnlyFinish, reasoningOnlyUsage}},
		{"stop", "stop", []string{idleRoleChunk, stop, reasoningOnlyUsage}},
		{"direct", "length", []string{lengthOnlyFinish, reasoningOnlyUsage}},
		{"extensions", "length", []string{signaturePrefix, idleRoleChunk, reasoningPrefix, lengthOnlyFinish, reasoningOnlyUsage}},
		{"no_finish", "", []string{idleRoleChunk, reasoningOnlyUsage}},
		{"done_only", "", nil},
		{"unknown_finish", "", []string{unknown, reasoningOnlyUsage}},
		{"signature_only", "", []string{signaturePrefix, reasoningPrefix, reasoningOnlyUsage}},
	} {
		for _, mode := range []string{"single", "backup"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				var primary, secondary atomic.Int32
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					if strings.HasPrefix(r.URL.Path, "/backup/") {
						secondary.Add(1)
						io.WriteString(w, diagnosticSSE(backupText, backupUsage, "[DONE]"))
						return
					}
					primary.Add(1)
					io.WriteString(w, diagnosticSSE(append(tc.events, "[DONE]")...))
				}))
				defer up.Close()
				routes := []Route{diagnosticRoute(up.URL + "/primary"), diagnosticRoute(up.URL + "/backup")}
				routes[0].ID, routes[1].ID = 1, 2
				if mode == "single" {
					routes = routes[:1]
				}
				g := testServer(t, store).gateway
				defer g.CloseUpstreams()
				w := httptest.NewRecorder()
				route, usage, text, ttft, attempts, err := g.ExecuteStream(t.Context(), w, req, routes)
				if primary.Load() != 1 || len(attempts) == 0 || attempts[0].Diagnostics == nil || attempts[0].Diagnostics.Stream == nil {
					t.Fatalf("missing primary evidence: calls=%d err=%v", primary.Load(), err)
				}
				first := attempts[0]
				ev := first.Diagnostics.Stream
				if !ev.TerminalReceived || first.TTFTMS != nil || ev.ProgressEvents != 0 || ev.OutputEvents != 0 {
					t.Fatalf("empty answer created a token or lost its terminal: %+v", ev)
				}
				if tc.reason != "" {
					if err != nil || route == nil || route.ID != 1 || text != "" || ttft != nil || secondary.Load() != 0 || len(attempts) != 1 || first.Status != "success" || g.cooldowns.entries[1] != nil {
						t.Fatalf("valid finish rejected or replayed: attempts=%d backup=%d text=%q err=%v", len(attempts), secondary.Load(), text, err)
					}
					if !ev.AllChoicesFinished || !ev.CompletionForwarded || ev.FinishReasons[0] != tc.reason || !ev.UsageReceived || usage.Quality != "real" || value64(usage.InputTokens) != 17 || value64(usage.OutputTokens) != 3 || value64(usage.ReasoningTokens) != 3 {
						t.Fatalf("lost finish or reasoning usage: %+v %+v", ev, usage)
					}
					checkOpenAIWire(t, w.Body.String(), tc.events)
					return
				}
				if first.Status != "failed" || first.Diagnostics.ErrorCode != "upstream_incomplete_response" || ev.CompletionForwarded {
					t.Fatalf("empty stream accepted without a recognized finish: %+v", first.Diagnostics)
				}
				if mode == "single" {
					if err == nil || secondary.Load() != 0 || strings.Contains(w.Body.String(), "[DONE]") {
						t.Fatalf("failed stream looked complete: %s", w.Body)
					}
					return
				}
				if err != nil || route == nil || route.ID != 2 || secondary.Load() != 1 || len(attempts) != 2 || text != "backup" || value64(usage.InputTokens) != 9 {
					t.Fatalf("wrong fallback: backup=%d text=%q err=%v", secondary.Load(), text, err)
				}
				checkOpenAIWire(t, w.Body.String(), []string{backupText, backupUsage})
			})
		}
	}
}

func TestOpenAIStreamContractFinishBeforeDelayedTail(t *testing.T) {
	const withoutIndex = `{"choices":[{"delta":{},"finish_reason":"length"}]}`
	store := testStore(t)
	if err := store.PutSetting(t.Context(), "timeouts", timeoutSettings{Connect: 500, FailoverAfter: 150, MaxDuration: 0, StreamIdle: 1200, RequestBody: 30}); err != nil {
		t.Fatal(err)
	}
	req := auditRequest(t, `{"model":"client","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello"}]}`)
	for _, tc := range []struct{ name, finish, failure string }{
		{"delayed_usage", lengthOnlyFinish, ""},
		{"delayed_done_without_index", withoutIndex, ""},
		{"truncated", lengthOnlyFinish, "upstream_missing_terminal"},
		{"error", lengthOnlyFinish, "upstream_provider_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) > 1 {
					io.WriteString(w, diagnosticSSE(idleTextChunk, "[DONE]"))
					return
				}
				idleFixtureFrame(w, idleRoleChunk)
				idleFixtureFrame(w, tc.finish)
				if tc.failure != "" {
					if tc.name == "error" {
						idleFixtureFrame(w, `{"type":"error","message":"synthetic"}`)
					}
					return
				}
				if tc.name == "delayed_usage" && !idleFixtureWait(r.Context(), 350*time.Millisecond) {
					return
				}
				idleFixtureFrame(w, reasoningOnlyUsage)
				if tc.name == "delayed_done_without_index" && !idleFixtureWait(r.Context(), 350*time.Millisecond) {
					return
				}
				idleFixtureFrame(w, "[DONE]")
			}))
			defer up.Close()
			routes := []Route{diagnosticRoute(up.URL + "/primary"), diagnosticRoute(up.URL + "/backup")}
			routes[0].ID, routes[1].ID = 1, 2
			g := testServer(t, store).gateway
			defer g.CloseUpstreams()
			g.timeoutUnit = time.Millisecond
			w := httptest.NewRecorder()
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			route, usage, text, ttft, attempts, err := g.ExecuteStream(ctx, w, req, routes)
			if route == nil || route.ID != 1 || calls.Load() != 1 || len(attempts) != 1 || ttft != nil || text != "" || attempts[0].Diagnostics.Stream.ProgressEvents != 0 {
				t.Fatalf("finish selected the wrong route, was retried or counted as a token: calls=%d text=%q err=%v", calls.Load(), text, err)
			}
			if tc.failure != "" {
				if err == nil || attempts[0].Diagnostics.ErrorCode != tc.failure || strings.Contains(w.Body.String(), "[DONE]") || !strings.Contains(w.Body.String(), "stream_interrupted") {
					t.Fatalf("invalid tail reported as success: %v %s", err, w.Body)
				}
				return
			}
			if err != nil || value64(usage.ReasoningTokens) != 3 {
				t.Fatalf("tail not received: err=%v usage=%+v", err, usage)
			}
			checkOpenAIWire(t, w.Body.String(), []string{idleRoleChunk, tc.finish, reasoningOnlyUsage})
		})
	}
}

func TestOpenAIStreamContractBufferedUsageOnWriteFailure(t *testing.T) {
	const finish = `{"choices":[{"index":0,"finish_reason":"length"}],"usage":{"prompt_tokens":17,"completion_tokens":3,"completion_tokens_details":{"reasoning_tokens":3}}}`
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, diagnosticSSE(signaturePrefix, idleRoleChunk, finish, "[DONE]"))
	}))
	defer up.Close()
	routes := []Route{diagnosticRoute(up.URL + "/primary"), diagnosticRoute(up.URL + "/backup")}
	routes[0].ID, routes[1].ID = 1, 2
	g := testServer(t, testStore(t)).gateway
	defer g.CloseUpstreams()
	w := &diagnosticFailWriter{header: make(http.Header), failFlush: true}
	_, usage, _, ttft, attempts, err := g.ExecuteStream(t.Context(), w, idleTestRequest(t), routes)
	if err == nil || len(attempts) != 1 || calls.Load() != 1 || ttft != nil || value64(usage.ReasoningTokens) != 3 || attempts[0].Diagnostics.Stream.CompletionForwarded {
		t.Fatalf("failed header flush lost counters or confirmed delivery: calls=%d usage=%+v err=%v", calls.Load(), usage, err)
	}
}

func TestOpenAIStreamContractFinishIdle(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			idleFixtureFrame(w, lengthOnlyFinish)
			idleFixtureFrame(w, signaturePrefix)
			if !idleFixtureWait(r.Context(), 15*time.Millisecond) {
				return
			}
		}
	}))
	defer up.Close()
	routes := []Route{diagnosticRoute(up.URL + "/primary"), diagnosticRoute(up.URL + "/backup")}
	routes[0].ID, routes[1].ID = 1, 2
	g := idleTestGateway(t, 0)
	defer g.CloseUpstreams()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	w := httptest.NewRecorder()
	_, _, _, ttft, attempts, err := g.ExecuteStream(ctx, w, idleTestRequest(t), routes)
	if err == nil || len(attempts) != 1 || calls.Load() != 1 || ttft != nil || strings.Contains(w.Body.String(), "[DONE]") ||
		attempts[0].Diagnostics.ErrorCode != "upstream_idle_timeout" || attempts[0].Diagnostics.Stream.ProgressEvents != 0 {
		t.Fatalf("duplicate finishes kept the stream alive or retried: calls=%d err=%v", calls.Load(), err)
	}
}

// Force the deadline to land after decoding a charged finish and before
// Next returns to the executor, without depending on a scheduling race.
type finishDeadlineAdapter struct {
	OpenAIAdapter
	attempt context.Context
}

func (a *finishDeadlineAdapter) BuildChatRequest(ctx context.Context, route Route, in ChatRequest) (*http.Request, []string, error) {
	a.attempt = ctx
	return a.OpenAIAdapter.BuildChatRequest(ctx, route, in)
}

func (a *finishDeadlineAdapter) NewStreamDecoder(route Route, in ChatRequest, r io.Reader) StreamDecoder {
	d := a.OpenAIAdapter.NewStreamDecoder(route, in, r).(*openAIStreamDecoder)
	return &finishDeadlineDecoder{d, a.attempt}
}

type finishDeadlineDecoder struct {
	*openAIStreamDecoder
	attempt context.Context
}

func (d *finishDeadlineDecoder) Next() ([]byte, string, *Usage, bool, bool, error) {
	data, text, usage, valid, done, err := d.openAIStreamDecoder.Next()
	select {
	case <-d.attempt.Done():
	case <-time.After(3 * time.Second):
		return nil, "", nil, false, false, context.DeadlineExceeded
	}
	return data, text, usage, valid, done, err
}

func TestOpenAIStreamContractFinishDeadlineAccounting(t *testing.T) {
	for _, heartbeat := range []bool{false, true} {
		t.Run(map[bool]string{false: "before_headers", true: "after_heartbeat"}[heartbeat], func(t *testing.T) {
			var calls atomic.Int32
			app, key, group := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				idleFixtureFrame(w, `{"choices":[{"index":0,"finish_reason":"length"}],"usage":{"prompt_tokens":17,"completion_tokens":3,"completion_tokens_details":{"reasoning_tokens":3}}}`)
			}))
			if _, err := app.store.DB().ExecContext(t.Context(), `UPDATE routes SET cost_type='paid',input_price_nano=1000000000,output_price_nano=5000000000 WHERE id=?`, group.Routes[0].ID); err != nil {
				t.Fatal(err)
			}
			if err := app.store.PutSetting(t.Context(), "timeouts", timeoutSettings{Connect: 500, FailoverAfter: 500, StreamIdle: 100, RequestBody: 30}); err != nil {
				t.Fatal(err)
			}
			app.gateway.timeoutUnit = time.Millisecond
			app.gateway.adapters = NewAdapterRegistry(&finishDeadlineAdapter{})
			if heartbeat {
				app.sseKeepAliveInterval = 5 * time.Millisecond
			}
			w := request(app.Handler(), http.MethodPost, loopbackEndpoint, "api.example.invalid", key.DisplayPrefix, []byte(keepAliveChatBody))
			body := w.Body.String()
			if calls.Load() != 1 || strings.Count(body, `"code":"upstream_timeout"`) != 1 ||
				!strings.Contains(body, `"timeout_stage":"idle"`) || strings.Contains(body, "finish_reason") || strings.Contains(body, "[DONE]") {
				t.Fatalf("unexpected retry or timeout envelope: calls=%d body=%s", calls.Load(), body)
			}
			if heartbeat {
				if w.Code != 200 || !strings.Contains(body, ": keep-alive") || !strings.Contains(body, "data: ") {
					t.Fatalf("expected stream timeout: %d %s", w.Code, body)
				}
			} else if w.Code != 504 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("expected JSON timeout: %d %s", w.Code, body)
			}
			var success, status, cost, reasoning, fallbacks int
			var alias string
			err := app.store.DB().QueryRowContext(t.Context(), `SELECT success,http_status,actual_route_alias,coalesce(cost_nano,-1),reasoning_tokens,fallback_count FROM request_logs WHERE id=?`, w.Header().Get("X-Request-ID")).Scan(&success, &status, &alias, &cost, &reasoning, &fallbacks)
			if err != nil || success != 0 || status != w.Code || alias != "route-1" || cost != 32000 || reasoning != 3 || fallbacks != 0 {
				t.Fatalf("finish lost charge or status: success=%d status=%d route=%q cost=%d reasoning=%d fallbacks=%d err=%v", success, status, alias, cost, reasoning, fallbacks, err)
			}
		})
	}
}
