package app

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const keepAliveChatBody = `{"model":"general-chat","stream":true,"messages":[{"role":"user","content":"hello"}]}`

func keepAlivePublicFixture(t *testing.T, upstream string, interval time.Duration) (*Server, DownstreamKey, *httptest.Server, <-chan struct{}) {
	t.Helper()
	store := testStore(t)
	key, _ := seedGateway(t, store, upstream+"/one/v1", upstream+"/two/v1")
	app := testServer(t, store)
	app.sseKeepAliveInterval = interval
	finished := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		app.Handler().ServeHTTP(w, r)
		finished <- struct{}{}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(app.CloseUpstreams)
	return app, key, server, finished
}

// ResponseHeaderTimeout and each frame deadline model an intermediary which
// closes a quiet downstream connection. Both are much shorter than provider
// first-event/total timeouts; comments must keep both phases alive.
func keepAlivePublicRequest(t *testing.T, server *httptest.Server, key DownstreamKey, body string) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	req.Host = "api.example.invalid"
	req.Header.Set("Authorization", "Bearer "+key.DisplayPrefix)
	req.Header.Set("Content-Type", "application/json")
	transport := &http.Transport{ResponseHeaderTimeout: 100 * time.Millisecond}
	client := &http.Client{Transport: transport}
	t.Cleanup(transport.CloseIdleConnections)
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("downstream idle cutoff before first response: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close(); cancel() })
	return resp, cancel
}

type keepAliveFrame struct {
	data string
	err  error
}

func keepAliveFrames(resp *http.Response) <-chan keepAliveFrame {
	frames := make(chan keepAliveFrame, 16)
	go func() {
		defer close(frames)
		send := func(frame keepAliveFrame) bool {
			select {
			case frames <- frame:
				return true
			case <-resp.Request.Context().Done():
				return false
			}
		}
		reader := bufio.NewReader(resp.Body)
		for {
			var frame strings.Builder
			for {
				line, err := reader.ReadString('\n')
				frame.WriteString(line)
				if err != nil {
					send(keepAliveFrame{data: frame.String(), err: err})
					return
				}
				if line == "\n" {
					break
				}
			}
			if !send(keepAliveFrame{data: frame.String()}) {
				return
			}
		}
	}()
	return frames
}

func nextKeepAliveFrame(t *testing.T, frames <-chan keepAliveFrame) string {
	t.Helper()
	select {
	case frame, ok := <-frames:
		if !ok || frame.err != nil {
			t.Fatalf("stream ended before expected frame: %v %q", frame.err, frame.data)
		}
		return frame.data
	case <-time.After(100 * time.Millisecond):
		t.Fatal("intermediary idle cutoff: no downstream frame")
		return ""
	}
}

func awaitKeepAliveHandler(t *testing.T, finished <-chan struct{}) {
	t.Helper()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("public handler or keep-alive goroutine did not stop")
	}
}

func TestPublicSSEKeepAliveBeforeHeadersAndDuringSilentNativeGapsWithNullError(t *testing.T) {
	headers, content, terminal := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var headersOnce, contentOnce, terminalOnce sync.Once
	t.Cleanup(func() {
		headersOnce.Do(func() { close(headers) })
		contentOnce.Do(func() { close(content) })
		terminalOnce.Do(func() { close(terminal) })
	})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-headers:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"error\":null,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-content:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-terminal:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(up.Close)
	app, key, server, finished := keepAlivePublicFixture(t, up.URL, 10*time.Millisecond)
	resp, _ := keepAlivePublicRequest(t, server, key, keepAliveChatBody)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || !strings.Contains(resp.Header.Get("Cache-Control"), "no-transform") || resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("wrong public SSE headers: %d %v", resp.StatusCode, resp.Header)
	}
	frames := keepAliveFrames(resp)
	for i := 0; i < 5; i++ {
		if frame := nextKeepAliveFrame(t, frames); frame != ": keep-alive\n\n" {
			t.Fatalf("model output invented before upstream headers: %q", frame)
		}
	}
	headersOnce.Do(func() { close(headers) })
	// Two routes serve this model, so the role frame is held until the first real
	// output proves this route will answer; only keep-alives cross the silent gap.
	for range 5 {
		if frame := nextKeepAliveFrame(t, frames); frame != ": keep-alive\n\n" {
			t.Fatalf("model output invented before first text: %q", frame)
		}
	}
	contentOnce.Do(func() { close(content) })
	for frame := nextKeepAliveFrame(t, frames); !strings.Contains(frame, `"role":"assistant"`); frame = nextKeepAliveFrame(t, frames) {
		if strings.Contains(frame, `"content":"hello"`) {
			t.Fatalf("content forwarded before the held role frame: %q", frame)
		}
	}
	for !strings.Contains(nextKeepAliveFrame(t, frames), `"content":"hello"`) {
	}
	for i := 0; i < 5; i++ {
		if frame := nextKeepAliveFrame(t, frames); frame != ": keep-alive\n\n" {
			t.Fatalf("unexpected silent-gap output: %q", frame)
		}
	}
	terminalOnce.Do(func() { close(terminal) })
	for !strings.Contains(nextKeepAliveFrame(t, frames), "data: [DONE]") {
	}
	awaitKeepAliveHandler(t, finished)
	for frame := range frames {
		if frame.data != "" || !errors.Is(frame.err, io.EOF) {
			t.Fatalf("output after DONE: %+v", frame)
		}
	}
	var success, status int
	var ttft int64
	var attemptsJSON string
	if err := app.store.DB().QueryRow(`SELECT success,http_status,ttft_ms,attempts_json FROM request_logs WHERE id=?`, resp.Header.Get("X-Request-ID")).Scan(&success, &status, &ttft, &attemptsJSON); err != nil {
		t.Fatal(err)
	}
	var attempts []AttemptLog
	if err := json.Unmarshal([]byte(attemptsJSON), &attempts); err != nil {
		t.Fatal(err)
	}
	if success != 1 || status != 200 || ttft < 80 || len(attempts) != 1 || attempts[0].Diagnostics.Stream.OutputEvents != 1 || attempts[0].Diagnostics.Stream.OutputFirstMS == nil || *attempts[0].Diagnostics.Stream.OutputFirstMS < 80 {
		t.Fatalf("comments/role contaminated native timing: success=%d status=%d ttft=%d attempts=%s", success, status, ttft, attemptsJSON)
	}
}

func TestPublicSSEKeepAliveAllRoutesFailedUsesSSEErrorAndLogsFailure(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		http.Error(w, "provider-secret-do-not-expose", http.StatusBadGateway)
	}))
	t.Cleanup(up.Close)
	app, key, server, finished := keepAlivePublicFixture(t, up.URL, 10*time.Millisecond)
	resp, _ := keepAlivePublicRequest(t, server, key, keepAliveChatBody)
	frames := keepAliveFrames(resp)
	if frame := nextKeepAliveFrame(t, frames); frame != ": keep-alive\n\n" {
		t.Fatalf("initial frame=%q", frame)
	}
	releaseOnce.Do(func() { close(release) })
	var errorFrame string
	for {
		frame := nextKeepAliveFrame(t, frames)
		if frame == ": keep-alive\n\n" {
			continue
		}
		errorFrame = frame
		break
	}
	var event struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if !strings.HasPrefix(errorFrame, "data: ") || json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(errorFrame, "data: "))), &event) != nil || event.Error.Code != "all_routes_failed" || event.Error.Message == "" || strings.Contains(errorFrame, "provider-secret") {
		t.Fatalf("invalid or unsafe terminal SSE error: %q", errorFrame)
	}
	awaitKeepAliveHandler(t, finished)
	for frame := range frames {
		if frame.data != "" || !errors.Is(frame.err, io.EOF) {
			t.Fatalf("output after terminal error: %+v", frame)
		}
	}
	var success, status int
	var ttft sql.NullInt64
	var final string
	if err := app.store.DB().QueryRow(`SELECT success,http_status,ttft_ms,final_error FROM request_logs WHERE id=?`, resp.Header.Get("X-Request-ID")).Scan(&success, &status, &ttft, &final); err != nil {
		t.Fatal(err)
	}
	if success != 0 || status != 200 || ttft.Valid || final != "all_routes_failed" {
		t.Fatalf("slow failure misrecorded: success=%d status=%d ttft=%v final=%q", success, status, ttft, final)
	}
}

func TestPublicSSEKeepAliveFastFailurePreservesJSON502(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "fixture failure", 502) }))
	t.Cleanup(up.Close)
	_, key, server, finished := keepAlivePublicFixture(t, up.URL, time.Hour)
	resp, _ := keepAlivePublicRequest(t, server, key, keepAliveChatBody)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	awaitKeepAliveHandler(t, finished)
	if resp.StatusCode != 502 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || !strings.Contains(string(body), `"code":"all_routes_failed"`) || strings.Contains(string(body), "keep-alive") {
		t.Fatalf("fast error changed: %d %v %s", resp.StatusCode, resp.Header, body)
	}
}

func TestPublicSSEKeepAliveClientCancellationStopsUpstreamWithoutRetry(t *testing.T) {
	var calls atomic.Int32
	stopped := make(chan struct{}, 2)
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		calls.Add(1)
		select {
		case <-r.Context().Done():
			stopped <- struct{}{}
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); up.Close() })
	app, key, server, finished := keepAlivePublicFixture(t, up.URL, 10*time.Millisecond)
	resp, cancel := keepAlivePublicRequest(t, server, key, keepAliveChatBody)
	frames := keepAliveFrames(resp)
	if frame := nextKeepAliveFrame(t, frames); frame != ": keep-alive\n\n" {
		t.Fatalf("initial frame=%q", frame)
	}
	cancel()
	resp.Body.Close()
	awaitKeepAliveHandler(t, finished)
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("silent upstream did not cancel")
	}
	var success, status int
	var final, raw string
	if err := app.store.DB().QueryRow(`SELECT success,http_status,final_error,attempts_json FROM request_logs WHERE id=?`, resp.Header.Get("X-Request-ID")).Scan(&success, &status, &final, &raw); err != nil {
		t.Fatal(err)
	}
	var attempts []AttemptLog
	_ = json.Unmarshal([]byte(raw), &attempts)
	if calls.Load() != 1 || success != 0 || status != 200 || final != "downstream_closed" || len(attempts) != 1 || attempts[0].Diagnostics.ErrorCode != "downstream_closed" {
		t.Fatalf("cancel retried or misrecorded: calls=%d success=%d status=%d final=%q attempts=%s", calls.Load(), success, status, final, raw)
	}
}

func TestPublicSSEKeepAlivePreservesMultimodalFallbackAfterCommentCommit(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	var streamCalls, nonstreamCalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Stream   bool            `json:"stream"`
			Messages json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || !strings.Contains(string(input.Messages), "image_url") || !strings.Contains(string(input.Messages), testPNGBase64) {
			t.Error("multimodal input lost during retry")
			http.Error(w, "bad input", 400)
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		if input.Stream {
			streamCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			return
		}
		nonstreamCalls.Add(1)
		_, _ = io.WriteString(w, `{"id":"fallback","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"fallback answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`)
	}))
	t.Cleanup(up.Close)
	app, key, server, finished := keepAlivePublicFixture(t, up.URL, 10*time.Millisecond)
	// The seed has inherited unknown image support. Explicitly mark the fixture
	// routes as image-capable to exercise the same native/fallback policy as CPA.
	if _, err := app.store.DB().Exec(`UPDATE routes SET cap_input_image_override='supported',cap_output_text_override='supported'`); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"general-chat","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNGBase64 + `"}}]}]}`
	resp, _ := keepAlivePublicRequest(t, server, key, body)
	frames := keepAliveFrames(resp)
	for i := 0; i < 3; i++ {
		if frame := nextKeepAliveFrame(t, frames); frame != ": keep-alive\n\n" {
			t.Fatalf("unexpected output before fallback: %q", frame)
		}
	}
	releaseOnce.Do(func() { close(release) })
	var wire strings.Builder
	for {
		frame := nextKeepAliveFrame(t, frames)
		wire.WriteString(frame)
		if frame == "data: [DONE]\n\n" {
			break
		}
	}
	awaitKeepAliveHandler(t, finished)
	if streamCalls.Load() != 2 || nonstreamCalls.Load() != 1 || !strings.Contains(wire.String(), "fallback answer") || !strings.Contains(wire.String(), `"completion_tokens":3`) {
		t.Fatalf("comment commit blocked restored fallback: stream=%d nonstream=%d wire=%s", streamCalls.Load(), nonstreamCalls.Load(), wire.String())
	}
	var success int
	var tps sql.NullFloat64
	var ttft int64
	var quality, attemptsJSON string
	if err := app.store.DB().QueryRow(`SELECT success,tps,tps_quality,ttft_ms,attempts_json FROM request_logs WHERE id=?`, resp.Header.Get("X-Request-ID")).Scan(&success, &tps, &quality, &ttft, &attemptsJSON); err != nil {
		t.Fatal(err)
	}
	var attempts []AttemptLog
	_ = json.Unmarshal([]byte(attemptsJSON), &attempts)
	if success != 1 || tps.Valid || quality != "unknown" || ttft < 20 || len(attempts) != 3 || attempts[2].Diagnostics.Stream.DeliveryMode != "nonstream_synthesized" {
		t.Fatalf("synthetic fallback metrics changed: success=%d tps=%v quality=%s ttft=%d attempts=%s", success, tps, quality, ttft, attemptsJSON)
	}
}

type keepAliveFailingFlushWriter struct {
	*httptest.ResponseRecorder
}

func (w *keepAliveFailingFlushWriter) FlushError() error { return io.ErrClosedPipe }

func TestPublicSSEKeepAliveFlushFailureCancelsWithoutRetry(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		calls.Add(1)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); up.Close() })
	app, key, _, _ := keepAlivePublicFixture(t, up.URL, 20*time.Millisecond)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(keepAliveChatBody))
	req.Host = "api.example.invalid"
	req.Header.Set("Authorization", "Bearer "+key.DisplayPrefix)
	req.Header.Set("Content-Type", "application/json")
	w := &keepAliveFailingFlushWriter{ResponseRecorder: httptest.NewRecorder()}
	finished := make(chan struct{})
	go func() { app.Handler().ServeHTTP(w, req); close(finished) }()
	awaitKeepAliveHandler(t, finished)
	var success int
	var final, raw string
	if err := app.store.DB().QueryRow(`SELECT success,final_error,attempts_json FROM request_logs WHERE id=?`, w.Header().Get("X-Request-ID")).Scan(&success, &final, &raw); err != nil {
		t.Fatal(err)
	}
	var attempts []AttemptLog
	_ = json.Unmarshal([]byte(raw), &attempts)
	if calls.Load() != 1 || success != 0 || final != "downstream_write_failed" || len(attempts) != 1 || attempts[0].Diagnostics.ErrorCode != "downstream_write_failed" || w.Body.String() != ": keep-alive\n\n" {
		t.Fatalf("flush failure did not stop safely: calls=%d success=%d final=%s attempts=%s wire=%q", calls.Load(), success, final, raw, w.Body.String())
	}
}

func TestSSEKeepAliveConcurrentWritesFlushAndTerminalStop(t *testing.T) {
	for _, terminal := range []string{"data: [DONE]\n\n", "data: {\"error\":{\"code\":\"fixture\"}}\n\n"} {
		t.Run(terminal, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			recorder := httptest.NewRecorder()
			writer := newSSEKeepAliveWriter(ctx, ctx, cancel, recorder, time.Millisecond)
			defer writer.Close()
			var workers sync.WaitGroup
			for i := 0; i < 8; i++ {
				workers.Add(1)
				go func() {
					defer workers.Done()
					for j := 0; j < 20; j++ {
						startSSE(writer)
						if _, err := io.WriteString(writer, "data: {\"choices\":[]}\n\n"); err != nil {
							t.Error(err)
						}
						if err := http.NewResponseController(writer).Flush(); err != nil {
							t.Error(err)
						}
					}
				}()
			}
			workers.Wait()
			if _, err := io.WriteString(writer, terminal); err != nil {
				t.Fatal(err)
			}
			if err := http.NewResponseController(writer).Flush(); err != nil {
				t.Fatal(err)
			}
			// Wait for the goroutine itself, before Close, to prove terminal frames
			// independently suppress subsequent comments and release its ticker.
			select {
			case <-writer.done:
			case <-time.After(time.Second):
				t.Fatal("keep-alive goroutine survived terminal output")
			}
			writer.Close()
			if !strings.HasSuffix(recorder.Body.String(), terminal) {
				t.Fatalf("comments appeared after terminal frame: %s", recorder.Body.String())
			}
		})
	}
}

func TestPublicSSEKeepAliveExcludesNonStreamJSON(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(60 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"json answer"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(up.Close)
	app, key, _, _ := keepAlivePublicFixture(t, up.URL, 5*time.Millisecond)
	w := request(app.Handler(), http.MethodPost, "/v1/chat/completions", "api.example.invalid", key.DisplayPrefix, []byte(strings.Replace(keepAliveChatBody, `"stream":true`, `"stream":false`, 1)))
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || strings.Contains(w.Body.String(), "keep-alive") || !strings.Contains(w.Body.String(), "json answer") {
		t.Fatalf("non-stream response changed: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
}

type keepAliveErrorWriter struct {
	*httptest.ResponseRecorder
	writeErr error
	flushErr error
	short    bool
}

func (w *keepAliveErrorWriter) Write(data []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	if w.short {
		return len(data) - 1, nil
	}
	return w.ResponseRecorder.Write(data)
}

func (w *keepAliveErrorWriter) FlushError() error { return w.flushErr }

func TestSSEKeepAliveGenericWriteAndFlushFailuresDoNotInventClientClosure(t *testing.T) {
	generic := errors.New("fixture generic writer failure")
	for _, tc := range []struct {
		name     string
		writeErr error
		flushErr error
		short    bool
		cause    error
	}{
		{name: "write", writeErr: generic, cause: generic},
		{name: "flush", flushErr: generic, cause: generic},
		{name: "short_write", short: true, cause: io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := context.Background()
			ctx, cancel := context.WithCancel(parent)
			defer cancel()
			underlying := &keepAliveErrorWriter{ResponseRecorder: httptest.NewRecorder(), writeErr: tc.writeErr, flushErr: tc.flushErr, short: tc.short}
			writer := newSSEKeepAliveWriter(ctx, parent, cancel, &responseStateWriter{ResponseWriter: underlying}, time.Hour)
			defer writer.Close()
			_, err := io.WriteString(writer, "data: {\"choices\":[]}\n\n")
			if err == nil {
				err = http.NewResponseController(writer).Flush()
			}
			writer.Close()
			_, savedErr := writer.state()
			var diagnostic *diagnosticError
			if !errors.As(err, &diagnostic) || diagnostic.code != "downstream_write_failed" || !errors.Is(err, tc.cause) || safeClientError(savedErr) != "downstream_write_failed" || ctx.Err() == nil || parent.Err() != nil {
				t.Fatalf("cleanup cancellation changed generic error: err=%v saved=%v diagnostic=%+v ctx=%v", err, savedErr, diagnostic, ctx.Err())
			}
		})
	}
}

type keepAliveBlockingDeadlineWriter struct {
	*httptest.ResponseRecorder
	mu       sync.Mutex
	deadline time.Time
	timer    *time.Timer
	entered  chan struct{}
	unblock  chan struct{}
	once     sync.Once
}

func (w *keepAliveBlockingDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadline = deadline
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if deadline.IsZero() {
		return nil
	}
	unblock := func() { w.once.Do(func() { close(w.unblock) }) }
	if !deadline.After(time.Now()) {
		unblock()
	} else {
		w.timer = time.AfterFunc(time.Until(deadline), unblock)
	}
	return nil
}

func (w *keepAliveBlockingDeadlineWriter) FlushError() error {
	close(w.entered)
	<-w.unblock
	return errors.New("fixture write deadline exceeded")
}

func TestSSEKeepAliveCloseInterruptsBlockedFlushWithoutTakingWriteLock(t *testing.T) {
	parent := context.Background()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	underlying := &keepAliveBlockingDeadlineWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), unblock: make(chan struct{})}
	writer := newSSEKeepAliveWriter(ctx, parent, cancel, &responseStateWriter{ResponseWriter: underlying}, time.Millisecond)
	t.Cleanup(writer.Close)
	select {
	case <-underlying.entered:
	case <-time.After(time.Second):
		t.Fatal("heartbeat never entered blocking Flush")
	}
	finished := make(chan struct{})
	go func() { writer.Close(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("Close could not interrupt Flush while it held the writer mutex")
	}
	select {
	case <-writer.done:
	default:
		t.Fatal("Close returned before heartbeat goroutine ended")
	}
	underlying.mu.Lock()
	deadline := underlying.deadline
	underlying.mu.Unlock()
	_, err := writer.state()
	if !deadline.IsZero() || safeClientError(err) != "downstream_write_failed" || ctx.Err() == nil {
		t.Fatalf("deadline was not reset or failure misclassified: deadline=%v err=%v ctx=%v", deadline, err, ctx.Err())
	}
}

func TestSSEKeepAliveTerminalErrorAfterCloseReceivesFreshDeadline(t *testing.T) {
	parent := context.Background()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	underlying := &keepAliveRecordingDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	writer := newSSEKeepAliveWriter(ctx, parent, cancel, &responseStateWriter{ResponseWriter: underlying}, time.Hour)
	writer.Close()
	if err := writeSSEAPIError(writer, &APIError{Status: 502, Code: "all_routes_failed"}); err != nil {
		t.Fatal(err)
	}
	if underlying.freshDeadlines != 2 || !underlying.deadline.IsZero() || !strings.Contains(underlying.Body.String(), `"code":"all_routes_failed"`) {
		t.Fatalf("terminal error reused an expired deadline: fresh=%d deadline=%v wire=%q", underlying.freshDeadlines, underlying.deadline, underlying.Body.String())
	}
}

type keepAliveRecordingDeadlineWriter struct {
	*httptest.ResponseRecorder
	deadline       time.Time
	freshDeadlines int
}

func (w *keepAliveRecordingDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	if !deadline.IsZero() {
		if !deadline.After(time.Now()) {
			return errors.New("fixture expired deadline")
		}
		w.freshDeadlines++
	}
	return nil
}

func (w *keepAliveRecordingDeadlineWriter) FlushError() error {
	if w.deadline.IsZero() || !w.deadline.After(time.Now()) {
		return errors.New("fixture flush had no fresh deadline")
	}
	return nil
}
