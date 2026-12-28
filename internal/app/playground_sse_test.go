package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const playgroundSSESession = "synthetic-playground-sse-session"
const playgroundSSECSRF = "synthetic-playground-sse-csrf"

func playgroundSSEFixture(t *testing.T, interval time.Duration) (*Server, *httptest.Server, <-chan struct{}) {
	t.Helper()
	app := testServer(t, testStore(t))
	app.sseKeepAliveInterval = interval
	admin, err := app.store.Admin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err = app.store.CreateSession(context.Background(), playgroundSSESession, playgroundSSECSRF, admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{}, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		app.Handler().ServeHTTP(w, r)
		finished <- struct{}{}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(app.CloseUpstreams)
	return app, server, finished
}

func playgroundSSEBody(t *testing.T, upstream string, stream bool) string {
	t.Helper()
	body, err := json.Marshal(playgroundInput{
		TargetType: "temporary", BaseURL: upstream, APIKey: "synthetic-private-playground-key", Protocol: ProtocolOpenAI,
		Request: json.RawMessage(fmt.Sprintf(`{"model":"upstream","stream":%t,"messages":[{"role":"user","content":"synthetic-private-message"}],"reasoning_effort":"low"}`, stream)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func playgroundSSERequest(t *testing.T, app *Server, server *httptest.Server, body, accept string, session, csrf bool, timeout time.Duration) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/admin/api/tools/playground", strings.NewReader(body))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	req.Host = app.cfg.AdminHost
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	if session {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: playgroundSSESession})
	}
	if csrf {
		req.Header.Set("Origin", "https://"+app.cfg.AdminHost)
		req.Header.Set("X-CSRF-Token", playgroundSSECSRF)
		req.AddCookie(&http.Cookie{Name: csrfCookie, Value: playgroundSSECSRF})
	}
	transport := &http.Transport{ResponseHeaderTimeout: 300 * time.Millisecond}
	t.Cleanup(transport.CloseIdleConnections)
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		cancel()
		t.Fatalf("Playground response did not flush before header cutoff: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close(); cancel() })
	return resp, cancel
}

func playgroundSSEResult(t *testing.T, frames <-chan keepAliveFrame) map[string]any {
	t.Helper()
	var result map[string]any
	for result == nil {
		frame := nextKeepAliveFrame(t, frames)
		if frame == ": keep-alive\n\n" {
			continue
		}
		const prefix = "event: result\ndata: "
		if !strings.HasPrefix(frame, prefix) || !strings.HasSuffix(frame, "\n\n") {
			t.Fatalf("unexpected outer SSE frame: %q", frame)
		}
		if err := json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimPrefix(frame, prefix), "\n\n")), &result); err != nil {
			t.Fatal(err)
		}
	}
	// Reading to EOF proves there is one result and no trailing heartbeats.
	select {
	case frame, ok := <-frames:
		if !ok || frame.err != io.EOF || frame.data != "" {
			t.Fatalf("unexpected output after result: %+v, open=%t", frame, ok)
		}
	case <-time.After(time.Second):
		t.Fatal("Playground transport did not close after result")
	}
	return result
}

func playgroundSSEComments(t *testing.T, frames <-chan keepAliveFrame, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		if frame := nextKeepAliveFrame(t, frames); frame != ": keep-alive\n\n" {
			t.Fatalf("expected transport comment while upstream is quiet: %q", frame)
		}
	}
}

func TestPlaygroundSSEBeforeHeadersQuietGapsAndPersistence(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			headers, terminal, upstreamDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var headersOnce, terminalOnce sync.Once
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-headers:
				case <-r.Context().Done():
					return
				}
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n")
				} else {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, " ")
				}
				w.(http.Flusher).Flush()
				select {
				case <-terminal:
				case <-r.Context().Done():
					return
				}
				reasoningFlowReply(w, stream)
				close(upstreamDone)
			}))
			t.Cleanup(up.Close)
			app, server, finished := playgroundSSEFixture(t, 10*time.Millisecond)
			t.Cleanup(func() {
				headersOnce.Do(func() { close(headers) })
				terminalOnce.Do(func() { close(terminal) })
			})
			resp, _ := playgroundSSERequest(t, app, server, playgroundSSEBody(t, up.URL, stream), "text/event-stream", true, true, 5*time.Second)
			if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || resp.Header.Get("Cache-Control") != "no-store, no-transform" || resp.Header.Get("X-Accel-Buffering") != "no" {
				t.Fatalf("wrong Playground SSE headers: %d %v", resp.StatusCode, resp.Header)
			}
			frames := keepAliveFrames(resp)
			playgroundSSEComments(t, frames, 6)
			headersOnce.Do(func() { close(headers) })
			playgroundSSEComments(t, frames, 6)
			// Pin the sole database connection after reservation so final logging
			// must wait. Browser comments must continue during that wait as well.
			app.store.DB().SetMaxOpenConns(1)
			conn, err := app.store.DB().Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			terminalOnce.Do(func() { close(terminal) })
			select {
			case <-upstreamDone:
			case <-time.After(time.Second):
				t.Fatal("synthetic upstream did not finish")
			}
			playgroundSSEComments(t, frames, 6)
			select {
			case <-finished:
				t.Fatal("handler finished while persistence connection was pinned")
			default:
			}
			_ = conn.Close()
			result := playgroundSSEResult(t, frames)
			awaitKeepAliveHandler(t, finished)
			if result["success"] != true || result["http_status"] != float64(200) || result["text"] != "ok" || result["credentials_persisted"] != false {
				t.Fatalf("unexpected result: %#v", result)
			}
			if stream {
				if raw, _ := result["raw_sse"].(string); !strings.Contains(raw, "data: [DONE]") || strings.Contains(raw, ": keep-alive") {
					t.Fatalf("provider transcript changed by outer transport: %q", raw)
				}
			} else if _, ok := result["response"]; !ok {
				t.Fatalf("nonstream response missing: %#v", result)
			}
			playgroundSSEAssertAudit(t, app.store, result)
		})
	}
}

func playgroundSSEAssertAudit(t *testing.T, store *Store, result map[string]any) {
	t.Helper()
	id, _ := result["request_id"].(string)
	var attemptsJSON, reasoningJSON string
	var success, status, contentCount int
	if err := store.DB().QueryRow(`SELECT success,http_status,attempts_json,reasoning_json FROM request_logs WHERE id=? AND source='playground'`, id).Scan(&success, &status, &attemptsJSON, &reasoningJSON); err != nil {
		t.Fatal(err)
	}
	for key, raw := range map[string]string{"attempts": attemptsJSON, "reasoning": reasoningJSON} {
		var stored any
		if err := json.Unmarshal([]byte(raw), &stored); err != nil || !reflect.DeepEqual(result[key], stored) {
			t.Fatalf("SSE %s differs from persisted audit: result=%#v stored=%s err=%v", key, result[key], raw, err)
		}
	}
	if (success == 1) != result["success"].(bool) || float64(status) != result["http_status"] {
		t.Fatalf("SSE outcome differs from stored status: %d %d %#v", success, status, result)
	}
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM request_contents WHERE request_id=?`, id).Scan(&contentCount); err != nil || contentCount != 0 {
		t.Fatalf("Playground content persisted: %d %v", contentCount, err)
	}
	if strings.Contains(attemptsJSON, "synthetic-private-playground-key") || strings.Contains(attemptsJSON, "synthetic-private-message") {
		t.Fatal("private content persisted in audit")
	}
}

func TestPlaygroundSSEFallbackAndFinalFailureAudit(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, failAll := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%t/failAll=%t", stream, failAll), func(t *testing.T) {
				var calls atomic.Int32
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if strings.HasPrefix(r.URL.Path, "/one/") || failAll {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = io.WriteString(w, `{"error":{"code":"internal_server_error","message":"`+cpaAuthUnavailableMessage+`"}}`)
						return
					}
					reasoningFlowReply(w, stream)
				}))
				t.Cleanup(up.Close)
				app, server, finished := playgroundSSEFixture(t, 10*time.Millisecond)
				_, group := seedGateway(t, app.store, up.URL+"/one/v1", up.URL+"/two/v1")
				body := fmt.Sprintf(`{"target_type":"group","target_id":%d,"request":{"model":"general-chat","stream":%t,"messages":[{"role":"user","content":"hello"}],"reasoning_effort":"low"}}`, group.ID, stream)
				resp, _ := playgroundSSERequest(t, app, server, body, "text/event-stream", true, true, 5*time.Second)
				result := playgroundSSEResult(t, keepAliveFrames(resp))
				awaitKeepAliveHandler(t, finished)
				if result["success"] != !failAll || calls.Load() != 2 {
					t.Fatalf("fallback changed: calls=%d result=%#v", calls.Load(), result)
				}
				if failAll && (result["error"] != "all_routes_failed" || result["http_status"] != float64(503)) {
					t.Fatalf("failure envelope changed: %#v", result)
				}
				attempts := result["attempts"].([]any)
				if len(attempts) != 2 || !strings.Contains(fmt.Sprint(attempts[0]), "internal_server_error") || result["diagnostics"] == nil {
					t.Fatalf("fallback diagnostics missing: %#v", result)
				}
				playgroundSSEAssertAudit(t, app.store, result)
			})
		}
	}
}

func TestPlaygroundSSEEarlyErrorsAndLegacyJSON(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		reasoningFlowReply(w, body.Stream)
	}))
	t.Cleanup(up.Close)
	app, server, _ := playgroundSSEFixture(t, time.Millisecond)
	for _, tc := range []struct {
		name, body, accept string
		session, csrf      bool
		status             int
	}{
		{"anonymous", `{}`, "text/event-stream", false, false, 401},
		{"missing csrf", `{}`, "text/event-stream", true, false, 403},
		{"malformed", `{`, "text/event-stream", true, true, 400},
		{"invalid chat", `{"target_type":"temporary","request":{}}`, "text/event-stream", true, true, 400},
		{"invalid target", `{"target_type":"unknown","request":{"model":"m","messages":[{"role":"user","content":"hello"}]}}`, "text/event-stream", true, true, 400},
		{"missing route", `{"target_type":"route","target_id":99999,"request":{"model":"m","messages":[{"role":"user","content":"hello"}]}}`, "text/event-stream", true, true, 404},
		{"legacy", playgroundSSEBody(t, up.URL, false), "application/json", true, true, 200},
		{"legacy stream", playgroundSSEBody(t, up.URL, true), "application/json", true, true, 200},
		{"legacy wildcard", playgroundSSEBody(t, up.URL, false), "*/*", true, true, 200},
		{"SSE disabled", playgroundSSEBody(t, up.URL, false), "text/event-stream;q=0", true, true, 200},
		{"SSE disabled decimal", playgroundSSEBody(t, up.URL, false), "text/event-stream;q=0.000, application/json", true, true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := playgroundSSERequest(t, app, server, tc.body, tc.accept, tc.session, tc.csrf, 3*time.Second)
			body, err := io.ReadAll(resp.Body)
			if tc.name == "missing route" {
				// Preserve the existing notFound helper's plain-text response.
				if err != nil || resp.StatusCode != tc.status || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") || string(body) != "not found\n" || resp.Header.Get("X-Accel-Buffering") != "" {
					t.Fatalf("missing route response changed: status=%d header=%v body=%s err=%v", resp.StatusCode, resp.Header, body, err)
				}
				return
			}
			var payload map[string]any
			if err != nil || resp.StatusCode != tc.status || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || json.Unmarshal(body, &payload) != nil {
				t.Fatalf("early/legacy JSON changed: status=%d header=%v body=%s err=%v", resp.StatusCode, resp.Header, body, err)
			}
			if tc.status == 200 && payload["success"] != true {
				t.Fatalf("legacy result changed: %s", body)
			}
		})
	}
}

func TestPlaygroundSSEReasoningFallbackAudit(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if calls.Add(1) == 1 {
					if body["reasoning_effort"] != "low" {
						t.Errorf("initial effort=%v", body["reasoning_effort"])
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":{"code":"unsupported_value","message":"reasoning_effort low is not supported"}}`)
					return
				}
				if _, exists := body["reasoning_effort"]; exists {
					t.Error("reasoning fallback retained unsupported controls")
				}
				reasoningFlowReply(w, stream)
			}))
			t.Cleanup(up.Close)
			app, server, finished := playgroundSSEFixture(t, 10*time.Millisecond)
			resp, _ := playgroundSSERequest(t, app, server, playgroundSSEBody(t, up.URL, stream), "text/event-stream", true, true, 5*time.Second)
			result := playgroundSSEResult(t, keepAliveFrames(resp))
			awaitKeepAliveHandler(t, finished)
			if result["success"] != true || calls.Load() != 2 {
				t.Fatalf("reasoning fallback changed: calls=%d result=%#v", calls.Load(), result)
			}
			playgroundSSEAssertAudit(t, app.store, result)
			_, attempts := reasoningFlowLog(t, app.store, result["request_id"].(string))
			if len(attempts) != 2 || attempts[1].Reasoning == nil || attempts[1].Reasoning.Fallback == nil {
				t.Fatalf("missing reasoning fallback audit: %+v", attempts)
			}
			fallback := attempts[1].Reasoning.Fallback
			if fallback.ReasonCode != "upstream_reasoning_rejected" || fallback.RequestedEffort != "low" || fallback.EffectiveEffort != "" || fallback.TriggerHTTPStatus != 400 {
				t.Fatalf("reasoning fallback audit changed: %+v", fallback)
			}
		})
	}
}

func TestPlaygroundSSEDisconnectCancelsUpstreamWithoutRetry(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			started, cancelled := make(chan struct{}), make(chan struct{})
			release := make(chan struct{})
			var calls atomic.Int32
			var cancelledOnce sync.Once
			up := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				// Draining lets net/http observe a socket disconnect while this
				// synthetic handler waits without writing response headers.
				_, _ = io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
				if calls.Add(1) == 1 {
					close(started)
				}
				select {
				case <-r.Context().Done():
					cancelledOnce.Do(func() { close(cancelled) })
				case <-release:
				}
			}))
			t.Cleanup(up.Close)
			app, server, finished := playgroundSSEFixture(t, 10*time.Millisecond)
			// Release before either server cleanup, even after a failed assertion.
			t.Cleanup(func() { close(release) })
			_, group := seedGateway(t, app.store, up.URL+"/one/v1", up.URL+"/two/v1")
			body := fmt.Sprintf(`{"target_type":"group","target_id":%d,"request":{"model":"general-chat","stream":%t,"messages":[{"role":"user","content":"hello"}]}}`, group.ID, stream)
			resp, cancel := playgroundSSERequest(t, app, server, body, "text/event-stream", true, true, 4*time.Second)
			playgroundSSEComments(t, keepAliveFrames(resp), 2)
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("upstream never started")
			}
			cancel()
			_ = resp.Body.Close()
			select {
			case <-cancelled:
			case <-time.After(3 * time.Second):
				t.Fatal("browser disconnect did not cancel upstream")
			}
			awaitKeepAliveHandler(t, finished)
			if calls.Load() != 1 {
				t.Fatalf("disconnect retried another route: %d", calls.Load())
			}
		})
	}
}

// Explicit opt-in synthetic acceptance test: no external service or real quota.
// It exceeds a 125-second intermediary cutoff while using production intervals.
func TestPlaygroundSSELongSynthetic(t *testing.T) {
	if os.Getenv("GATEWAY_PLAYGROUND_SSE_LONG_TEST") != "1" {
		t.Skip("set GATEWAY_PLAYGROUND_SSE_LONG_TEST=1 for the 130-second local transport acceptance test")
	}
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
				select {
				case <-time.After(130 * time.Second):
					reasoningFlowReply(w, stream)
				case <-r.Context().Done():
				case <-release:
				}
			}))
			t.Cleanup(up.Close)
			app, server, finished := playgroundSSEFixture(t, publicSSEKeepAliveInterval)
			t.Cleanup(func() { close(release) })
			if err := app.store.PutSetting(context.Background(), "timeouts", timeoutSettings{Connect: 10, FailoverAfter: 180, MaxDuration: 240, RequestBody: 30}); err != nil {
				t.Fatal(err)
			}
			resp, _ := playgroundSSERequest(t, app, server, playgroundSSEBody(t, up.URL, stream), "text/event-stream", true, true, 145*time.Second)
			frames := keepAliveFrames(resp)
			comments := 0
			started, last := time.Now(), time.Now()
			var maximumGap time.Duration
			for {
				select {
				case frame, ok := <-frames:
					if !ok || frame.err != nil {
						t.Fatalf("long synthetic transport ended early: %+v open=%t", frame, ok)
					}
					now := time.Now()
					gap := now.Sub(last)
					last = now
					if gap > maximumGap {
						maximumGap = gap
					}
					if frame.data == ": keep-alive\n\n" {
						comments++
						t.Logf("heartbeat %d elapsed=%v gap=%v", comments, now.Sub(started).Round(time.Millisecond), gap.Round(time.Millisecond))
						continue
					}
					var result map[string]any
					if !strings.HasPrefix(frame.data, "event: result\ndata: ") || json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(frame.data, "event: result\ndata: "))), &result) != nil || result["success"] != true || result["text"] != "ok" || time.Since(started) < 125*time.Second || comments < 13 {
						t.Fatalf("long acceptance result: comments=%d elapsed=%v frame=%s", comments, time.Since(started), frame.data)
					}
					select {
					case ending := <-frames:
						if ending.err != io.EOF || ending.data != "" {
							t.Fatalf("output after long result: %+v", ending)
						}
					case <-time.After(time.Second):
						t.Fatal("long transport did not close after result")
					}
					awaitKeepAliveHandler(t, finished)
					playgroundSSEAssertAudit(t, app.store, result)
					t.Logf("completed stream=%t elapsed=%v comments=%d max_gap=%v success=%v http_status=%v request_id=%v", stream, time.Since(started).Round(time.Millisecond), comments, maximumGap.Round(time.Millisecond), result["success"], result["http_status"], result["request_id"])
					return
				case <-time.After(12 * time.Second):
					t.Fatal("synthetic intermediary idle cutoff exceeded")
				}
			}
		})
	}
}
