package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const diagnosticFinish = `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":4}}`
const diagnosticPartial = `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"read","arguments":"{"}}]},"finish_reason":null}]}`

func diagnosticRoute(base string) Route {
	return Route{ProviderProtocol: ProtocolOpenAI, ProviderBaseURL: base, UpstreamModel: "model", ProviderStatus: "ready", ProviderAPIKey: "upstream-secret", Enabled: true, Available: true}
}

func TestDiagnosticsRealHTTPClientClosesStream(t *testing.T) {
	for _, complete := range []bool{false, true} {
		name := "partial_tool"
		if complete {
			name = "after_finish_and_usage"
		}
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			upstreamStopped := make(chan struct{}, 2)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Request-ID", "up-request-123")
				frame := diagnosticPartial
				if complete {
					frame = diagnosticFinish
				}
				_, _ = io.WriteString(w, "data: "+frame+"\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-time.After(4 * time.Second):
				}
				upstreamStopped <- struct{}{}
			}))
			defer up.Close()
			store := testStore(t)
			key, _ := seedGateway(t, store, up.URL+"/one/v1", up.URL+"/two/v1")
			app := testServer(t, store)
			finished := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { app.Handler().ServeHTTP(w, r); finished <- struct{}{} }))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			r, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"general-chat","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
			r.Host = "api.example.invalid"
			r.Header.Set("Authorization", "Bearer "+key.DisplayPrefix)
			r.Header.Set("Content-Type", "application/json")
			resp, err := server.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			id := resp.Header.Get("X-Request-ID")
			if resp.StatusCode != 200 || id == "" {
				t.Fatalf("status=%d request_id=%q", resp.StatusCode, id)
			}
			reader := bufio.NewReader(resp.Body)
			if _, err = reader.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			if _, err = reader.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			// Real TCP downstream closure, with the provider waiting before [DONE].
			resp.Body.Close()
			cancel()
			select {
			case <-finished:
			case <-time.After(4 * time.Second):
				t.Fatal("gateway did not finish after downstream close")
			}
			select {
			case <-upstreamStopped:
			case <-time.After(4 * time.Second):
				t.Fatal("upstream was not cancelled")
			}
			var success, status int
			var raw, final string
			if err = store.DB().QueryRow(`SELECT success,http_status,attempts_json,final_error FROM request_logs WHERE id=?`, id).Scan(&success, &status, &raw, &final); err != nil {
				t.Fatal(err)
			}
			var attempts []AttemptLog
			if err = json.Unmarshal([]byte(raw), &attempts); err != nil {
				t.Fatal(err)
			}
			d := requestDiagnostics(attempts)
			want := "downstream_closed"
			if complete {
				want = "completed_then_closed"
			}
			if success != 0 || status != 200 || calls.Load() != 1 || len(attempts) != 1 || d == nil || d.RequestOutcome != want || final != "downstream_closed" {
				t.Fatalf("success=%d status=%d calls=%d final=%s attempts=%s", success, status, calls.Load(), final, raw)
			}
			if d.Stream == nil || d.Stream.TerminalReceived || d.Stream.AllChoicesFinished != complete || d.Stream.CompletionForwarded != complete || d.UpstreamRequestID != "up-request-123" {
				t.Fatalf("evidence=%+v", d)
			}
			logs, err := store.ListRequestLogs(context.Background(), LogFilter{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			item := logs["items"].([]map[string]any)[0]
			if item["diagnostics"].(*AttemptDiagnostics).RequestOutcome != want {
				t.Fatalf("projection=%+v", item)
			}
		})
	}
}

func TestDiagnosticsCompletedSignalDoesNotHideUpstreamFailure(t *testing.T) {
	for _, tc := range []struct{ name, tail, code string }{
		{"missing_done", "", "upstream_missing_terminal"},
		{"explicit_error", "data: {\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"upstream-secret\",\"details\":{\"prompt\":\"SECRET_USER_CONTENT\"}}}\n\n", "upstream_provider_error"},
		{"bad_json", "data: {broken\n\n", "upstream_invalid_json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: "+diagnosticFinish+"\n\n"+tc.tail)
			}))
			defer up.Close()
			g := testServer(t, testStore(t)).gateway
			req := auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
			w := httptest.NewRecorder()
			_, _, _, _, attempts, err := g.ExecuteStream(context.Background(), w, req, []Route{diagnosticRoute(up.URL)})
			d := requestDiagnostics(attempts)
			if err == nil || d == nil || d.RequestOutcome != "failed" || d.ErrorCode != tc.code || d.Stream == nil || !d.Stream.AllChoicesFinished || strings.Contains(w.Body.String(), "[DONE]") {
				t.Fatalf("err=%v diagnostics=%+v body=%s", err, d, w.Body.String())
			}
			raw, _ := json.Marshal(attempts)
			if strings.Contains(string(raw), "SECRET_USER_CONTENT") || strings.Contains(w.Body.String(), "SECRET_USER_CONTENT") || strings.Contains(string(raw), "upstream-secret") || strings.Contains(w.Body.String(), "upstream-secret") {
				t.Fatal("provider body leaked")
			}
		})
	}
}

type diagnosticFailWriter struct {
	header    http.Header
	status    int
	failFlush bool
}

func (w *diagnosticFailWriter) Header() http.Header    { return w.header }
func (w *diagnosticFailWriter) WriteHeader(status int) { w.status = status }
func (w *diagnosticFailWriter) Write(b []byte) (int, error) {
	if w.failFlush {
		return len(b), nil
	}
	return 0, syscall.EPIPE
}
func (w *diagnosticFailWriter) Flush() {}
func (w *diagnosticFailWriter) FlushError() error {
	if w.failFlush {
		return syscall.EPIPE
	}
	return nil
}

func TestDiagnosticsWriteFailuresArePersisted(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, flush := range []bool{false, true} {
			t.Run(strings.Join([]string{map[bool]string{true: "stream", false: "nonstream"}[stream], map[bool]string{true: "flush", false: "write"}[flush]}, "_"), func(t *testing.T) {
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						io.WriteString(w, "data: "+diagnosticFinish+"\n\ndata: [DONE]\n\n")
					} else {
						io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
					}
				}))
				defer up.Close()
				store := testStore(t)
				key, _ := seedGateway(t, store, up.URL+"/one", up.URL+"/two")
				app := testServer(t, store)
				body := `{"model":"general-chat","stream":` + map[bool]string{true: "true", false: "false"}[stream] + `,"messages":[{"role":"user","content":"hi"}]}`
				r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
				r.Host = "api.example.invalid"
				r.Header.Set("Authorization", "Bearer "+key.DisplayPrefix)
				r.Header.Set("Content-Type", "application/json")
				w := &diagnosticFailWriter{header: http.Header{}, failFlush: flush}
				app.Handler().ServeHTTP(w, r)
				var success, status int
				var raw, final string
				if err := store.DB().QueryRow(`SELECT success,http_status,attempts_json,final_error FROM request_logs WHERE id=?`, w.header.Get("X-Request-ID")).Scan(&success, &status, &raw, &final); err != nil {
					t.Fatal(err)
				}
				var attempts []AttemptLog
				json.Unmarshal([]byte(raw), &attempts)
				d := requestDiagnostics(attempts)
				if success != 0 || status != 200 || len(attempts) != 1 || d == nil || d.ErrorStage != "downstream_write" || d.RequestOutcome != "downstream_closed" || final != "downstream_closed" {
					t.Fatalf("success=%d status=%d final=%s attempts=%s", success, status, final, raw)
				}
			})
		}
	}
}

func TestDiagnosticsFallbackAndLegacyCompatibility(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/one/") {
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"secret-echo"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+diagnosticFinish+"\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()
	store := testStore(t)
	key, _ := seedGateway(t, store, up.URL+"/one/v1", up.URL+"/two/v1")
	app := testServer(t, store)
	w := request(app.Handler(), "POST", "/v1/chat/completions", "api.example.invalid", key.DisplayPrefix, []byte(`{"model":"general-chat","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	var raw string
	var success int
	if err := store.DB().QueryRow(`SELECT success,attempts_json FROM request_logs WHERE id=?`, w.Header().Get("X-Request-ID")).Scan(&success, &raw); err != nil {
		t.Fatal(err)
	}
	var attempts []AttemptLog
	json.Unmarshal([]byte(raw), &attempts)
	if success != 1 || len(attempts) != 2 || attempts[0].Diagnostics.ErrorCode != "upstream_rate_limited" || attempts[0].Diagnostics.RequestOutcome != "" || attempts[1].Diagnostics.RequestOutcome != "success" {
		t.Fatalf("success=%d attempts=%s", success, raw)
	}
	if requestDiagnostics([]AttemptLog{{Status: "failed", SafeError: "upstream stream interrupted after output"}}) != nil {
		t.Fatal("guessed historical cause")
	}
	var version int
	store.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version)
	if version != supportedSchemaVersion {
		t.Fatalf("schema upgraded to %d", version)
	}
	if _, err := store.DB().Exec(`UPDATE request_logs SET attempts_json='[]' WHERE id=?`, w.Header().Get("X-Request-ID")); err != nil {
		t.Fatal(err)
	}
	logs, err := store.ListRequestLogs(context.Background(), LogFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := logs["items"].([]map[string]any)[0]["diagnostics"]; ok {
		t.Fatal("legacy row gained diagnostics")
	}
}

func TestDiagnosticsClassificationRetainsRootCause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		err         error
		stage, code string
	}{
		{&providerStreamError{protocol: ProtocolOpenAI, code: "unknown"}, "stream", "upstream_provider_error"},
		{context.Canceled, "stream", "downstream_closed"},
		{errUpstreamMaxDurationTimeout, "first_event", "upstream_max_duration_timeout"},
	} {
		if got := classifyDiagnostic(ctx, nil, tc.err, tc.stage); got.code != tc.code {
			t.Fatalf("got=%+v want=%s", got, tc.code)
		}
	}
	before := classifyDiagnostic(context.Background(), nil, &net.DNSError{Err: "SECRET", Name: "SECRET"}, "headers")
	if before.code != "upstream_dns_error" || strings.Contains(before.Error(), "SECRET") {
		t.Fatalf("%+v", before)
	}
	attemptCtx, stop := context.WithTimeoutCause(context.Background(), 0, errUpstreamMaxDurationTimeout)
	defer stop()
	if got := classifyDiagnostic(context.Background(), attemptCtx, context.DeadlineExceeded, "stream"); got.code != "upstream_max_duration_timeout" {
		t.Fatal(got)
	}
	if got := classifyDiagnostic(context.Background(), nil, io.ErrUnexpectedEOF, "stream"); got.code != "upstream_missing_terminal" {
		t.Fatal(got)
	}
	if !errors.Is(classifyDiagnostic(context.Background(), nil, syscall.EPIPE, "downstream_write"), syscall.EPIPE) {
		t.Fatal("lost original cause")
	}
	if got := classifyDiagnostic(context.Background(), nil, syscall.EPIPE, "downstream_write"); got.code != "downstream_closed" {
		t.Fatalf("write failure mislabeled as upstream timeout: %+v", got)
	}
	writeFailure := classifyDiagnostic(context.Background(), nil, io.ErrShortWrite, "downstream_write")
	unknownWriteAttempts := []AttemptLog{{Diagnostics: &AttemptDiagnostics{Version: 1}}}
	finalizeDiagnostics(unknownWriteAttempts, writeFailure)
	if requestDiagnostics(unknownWriteAttempts).RequestOutcome != "failed" {
		t.Fatal("generic write error claimed a downstream disconnect")
	}
	attempts := []AttemptLog{{HTTPStatus: 429, Status: "failed", Diagnostics: &AttemptDiagnostics{Version: 1, ErrorCode: "upstream_rate_limited", ErrorStage: "headers", ErrorSource: "upstream"}}}
	finalizeDiagnostics(attempts, classifyDiagnostic(ctx, nil, ctx.Err(), "prepare"))
	if attempts[0].Diagnostics.ErrorCode != "upstream_rate_limited" || requestDiagnostics(attempts).ErrorCode != "downstream_closed" {
		t.Fatalf("lost attempt or final cause: %+v", attempts[0].Diagnostics)
	}
}

func TestDiagnosticsRequestIDOnRejectedRequest(t *testing.T) {
	w := request(testServer(t, testStore(t)).Handler(), "POST", "/v1/chat/completions", "api.example.invalid", "", []byte(`{}`))
	if w.Code != 401 || w.Header().Get("X-Request-ID") == "" {
		t.Fatalf("status=%d header=%v", w.Code, w.Header())
	}
}

func TestDiagnosticsTimeoutStages(t *testing.T) {
	for _, mode := range []string{"headers", "first_event", "max_duration", "idle"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if calls.Add(1) > 1 {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: "+diagnosticFinish+"\n\ndata: [DONE]\n\n")
					return
				}
				if mode != "headers" {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(200)
					if mode == "max_duration" || mode == "idle" {
						_, _ = io.WriteString(w, "data: "+diagnosticPartial+"\n\n")
					}
					w.(http.Flusher).Flush()
				}
				select {
				case <-r.Context().Done():
				case <-time.After(750 * time.Millisecond):
				}
			}))
			defer up.Close()
			g := testServer(t, testStore(t)).gateway
			g.timeoutUnit = time.Millisecond
			route := diagnosticRoute(up.URL)
			settings := timeoutSettings{Connect: 1000, FailoverAfter: 100, StreamIdle: 1000}
			if mode == "max_duration" {
				settings.MaxDuration = 100
			}
			if mode == "idle" {
				settings.StreamIdle = 100
			}
			if err := g.store.PutSetting(context.Background(), "timeouts", settings); err != nil {
				t.Fatal(err)
			}
			in := auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
			routes := []Route{route}
			failover := mode == "headers" || mode == "first_event"
			if failover {
				routes = append(routes, route)
			}
			_, _, _, _, attempts, err := g.ExecuteStream(context.Background(), httptest.NewRecorder(), in, routes)
			want := map[string]string{"headers": "upstream_failover_timeout", "first_event": "upstream_failover_timeout", "max_duration": "upstream_max_duration_timeout", "idle": "upstream_idle_timeout"}[mode]
			if (err == nil) != failover || len(attempts) != len(routes) || attempts[0].Diagnostics == nil || attempts[0].Diagnostics.ErrorCode != want {
				t.Fatalf("err=%v attempts=%+v diag=%+v", err, attempts, requestDiagnostics(attempts))
			}
			d := attempts[0].Diagnostics
			if d.TimeoutStage == "" || d.TimeoutBudgetMS != 100 || d.TimeoutWaitedMS < d.TimeoutBudgetMS {
				t.Fatalf("missing timeout timing: %+v", d)
			}
			outcome := "failed"
			if failover {
				outcome = "success"
			}
			if requestDiagnostics(attempts).RequestOutcome != outcome {
				t.Fatalf("request outcome=%+v", requestDiagnostics(attempts))
			}
		})
	}
}

func TestDiagnosticsCancelBeforeFirstEventRecordsAttempt(t *testing.T) {
	ready := make(chan struct{}, 2)
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		ready <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
		}
	}))
	defer up.Close()
	g := testServer(t, testStore(t)).gateway
	in := auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan []AttemptLog, 1)
	go func() {
		_, _, _, _, attempts, _ := g.ExecuteStream(ctx, httptest.NewRecorder(), in, []Route{diagnosticRoute(up.URL), diagnosticRoute(up.URL)})
		done <- attempts
	}()
	select {
	case <-ready:
	case <-time.After(4 * time.Second):
		t.Fatal("upstream never started")
	}
	cancel()
	select {
	case attempts := <-done:
		if len(attempts) != 1 || calls.Load() != 1 || requestDiagnostics(attempts) == nil || requestDiagnostics(attempts).RequestOutcome != "downstream_closed" {
			t.Fatalf("calls=%d attempts=%+v", calls.Load(), attempts)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("cancel did not return")
	}
}

type diagnosticThirdWriteFailure struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *diagnosticThirdWriteFailure) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}

func (w *diagnosticThirdWriteFailure) Write(data []byte) (int, error) {
	w.writes++
	if w.writes == 3 {
		return 0, syscall.EPIPE
	}
	return w.ResponseRecorder.Write(data)
}

func TestDiagnosticsRestoredFallbackDoesNotForgeCompletionWhenWriteFails(t *testing.T) {
	var nativeCalls, nonstreamCalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Stream bool `json:"stream"`
		}
		json.NewDecoder(r.Body).Decode(&request)
		if request.Stream {
			nativeCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			return
		}
		nonstreamCalls.Add(1)
		io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
	}))
	defer up.Close()
	g := testServer(t, testStore(t)).gateway
	in := auditRequest(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,`+testPNGBase64+`"}}]}]}`)
	route := diagnosticRoute(up.URL)
	route.Capabilities = Capabilities{InputImage: CapabilitySupported, OutputText: CapabilitySupported}
	w := &diagnosticThirdWriteFailure{ResponseRecorder: httptest.NewRecorder()}
	_, _, _, ttft, attempts, err := g.ExecuteStream(context.Background(), w, in, []Route{route})
	d := requestDiagnostics(attempts)
	if !errors.Is(err, syscall.EPIPE) || len(attempts) != 2 || ttft == nil || nativeCalls.Load() != 1 || nonstreamCalls.Load() != 1 || w.writes != 3 || d == nil || d.RequestOutcome != "downstream_closed" || d.ErrorCode != "downstream_closed" || d.Stream == nil {
		t.Fatalf("err=%v attempts=%+v diag=%+v", err, attempts, d)
	}
	if attempts[0].Status != "failed" || attempts[0].Diagnostics.ErrorCode != "upstream_missing_terminal" || attempts[1].Status != "failed" || attempts[1].Ordinal != 2 || !strings.Contains(strings.Join(attempts[1].ParameterChanges, "\n"), multimodalStreamFallbackChange) {
		t.Fatalf("native failure or fallback write cause lost: %+v", attempts)
	}
	if d.Stream.DeliveryMode != "nonstream_synthesized" || !d.Stream.AllChoicesFinished || !d.Stream.UsageReceived || d.Stream.CompletionForwarded || d.Stream.TerminalReceived || d.Stream.TimingVersion != 0 || d.Stream.OutputEvents != 0 || d.Stream.OutputFirstMS != nil || d.Stream.OutputLastMS != nil {
		t.Fatalf("failed synthesized delivery forged native timing or completion: %+v", d.Stream)
	}
	if !strings.Contains(w.Body.String(), `"content":"ok"`) || !strings.Contains(w.Body.String(), `"finish_reason":"stop"`) || strings.Contains(w.Body.String(), "data: [DONE]") {
		t.Fatalf("partial synthesized delivery=%s", w.Body.String())
	}
}
