package app

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const (
	sharedImages     = "/v1/images/generations"
	sharedResponses  = "/v1/responses"
	sharedPlayground = "/admin/api/tools/playground"
)

// One server, one authenticated downstream key and one OpenAI-compatible
// route for all public APIs. The admin request also goes through session/CSRF.
func sharedAdmissionServer(t *testing.T, mib int64) (*Server, string) {
	t.Helper()
	store := testStore(t)
	key := seedImageGateway(t, store, "http://127.0.0.1:1")
	app := testServer(t, store)
	useMemoryLimit(t, app, mib)
	admin, err := store.Admin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession(t.Context(), playgroundSSESession, playgroundSSECSRF, admin.SessionEpoch, "127.0.0.1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return app, key.DisplayPrefix
}

func sharedAdmissionRequest(t *testing.T, app *Server, token, path string) *http.Request {
	t.Helper()
	var body string
	switch path {
	case loopbackEndpoint:
		body = `{"model":"route-1","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	case sharedImages:
		body = `{"model":"route-1","prompt":"circle"}`
	case transcriptionEndpoint:
		return audioTestRequest(t, token, [][2]string{{"model", "route-1"}}, []byte("RIFF\x00\xffWAVE"))
	case decisionsEndpoint:
		body = `{"model":"route-1","input":"hello","questions":[{"name":"ok","type":"predicate"}]}`
	case sharedResponses:
		body = `{"model":"route-1","input":"hello"}`
	case sharedPlayground:
		body = playgroundSSEBody(t, "http://127.0.0.1:1/v1", true)
	default:
		t.Fatalf("unknown fixture %s", path)
	}
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if path == sharedPlayground {
		r.Host = app.cfg.AdminHost
		r.Header.Set("Origin", "https://"+r.Host)
		r.Header.Set("X-CSRF-Token", playgroundSSECSRF)
		r.Header.Set("Accept", "text/event-stream")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: playgroundSSESession})
		r.AddCookie(&http.Cookie{Name: csrfCookie, Value: playgroundSSECSRF})
	} else {
		r.Host = app.cfg.APIHost
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func checkSharedAdmission(t *testing.T, app *Server, active int, committed int64, logs, success int) {
	t.Helper()
	s := app.memory.Snapshot()
	if s.Uploading != 0 || s.Decoding != 0 || s.Canceling != 0 || s.Active != active || s.Executing != active ||
		s.CommittedBytes != committed || s.HeldBytes+s.ReservedBytes != committed || s.Waiting != 0 || s.QueueBytes != 0 {
		t.Fatalf("unexpected resource ownership: %+v", s)
	}
	var count, passed int
	err := app.store.DB().QueryRowContext(t.Context(), "SELECT count(*), COALESCE(sum(success),0) FROM request_logs").Scan(&count, &passed)
	if err != nil || count != logs || passed != success {
		t.Fatalf("requests=%d/%d successes=%d/%d err=%v", count, logs, passed, success, err)
	}
}

func holdSharedExecution(t *testing.T, app *Server, growth int64) *admission.Ticket {
	t.Helper()
	ticket, err := app.memory.Begin(t.Context(), admission.Execute, admission.Plan{Growth: growth})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ticket.Release)
	return ticket
}

func TestSharedAdmissionAcrossInferenceAPIs(t *testing.T) {
	for _, tc := range []struct {
		name, lead, output string
		cancel             bool
	}{
		{"chat", loopbackEndpoint, "data: [DONE]", false},
		{"images", sharedImages, testPNGBase64, false},
		{"audio", transcriptionEndpoint, `"text":"hello"`, false},
		{"decisions", decisionsEndpoint, `"value":true`, false},
		{"cancel-audio", transcriptionEndpoint, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, token := sharedAdmissionServer(t, 256)
			m := app.memory
			entered, resume := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if calls.Add(1) != 1 {
					return nativeHandlerJSON(r, 400, `{}`), nil
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				close(entered)
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-resume:
				}
				switch tc.lead {
				case sharedImages:
					return nativeHandlerJSON(r, 200, generatedImageFixture(true)), nil
				case transcriptionEndpoint:
					if !bytes.Contains(raw, []byte("RIFF\x00\xffWAVE")) {
						t.Error("multipart audio lost")
					}
					return nativeHandlerJSON(r, 200, `{"text":"hello"}`), nil
				case decisionsEndpoint:
					return nativeHandlerJSON(r, 200, `{"answers":[{"value":true}]}`), nil
				default:
					resp := nativeHandlerJSON(r, 200, diagnosticSSE(idleTextChunk, idleFinishChunk, "[DONE]"))
					resp.Header.Set("Content-Type", "text/event-stream")
					return resp, nil
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			first := sharedAdmissionRequest(t, app, token, tc.lead).WithContext(ctx)
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); app.Handler().ServeHTTP(w, first) }()
			defer func() { cancel(); <-done }()
			select {
			case <-entered:
			case <-done:
				t.Fatalf("first request failed before dispatch: HTTP %d", w.Code)
			case <-ctx.Done():
				t.Fatal("upstream not reached")
			}
			// Keep the actual request alive and bring the instance to high
			// pressure without assuming a fixed execution estimate.
			start := m.Snapshot()
			if start.CommittedBytes <= 0 || start.CommittedBytes >= start.LimitBytes/2 {
				t.Fatalf("unexpected execution reservation: %+v", start)
			}
			checkSharedAdmission(t, app, 1, start.CommittedBytes, 1, 0)
			m.SetLimit(512)
			firstFill := holdSharedExecution(t, app, start.LimitBytes/2-start.CommittedBytes)
			secondFill := holdSharedExecution(t, app, start.LimitBytes*41/100)
			m.SetLimit(256) // 91% is above the small-growth margin
			busy := m.Snapshot()
			if busy.State != "high" {
				t.Fatalf("failed to create pressure: %+v", busy)
			}
			others := []string{loopbackEndpoint}
			if tc.lead == loopbackEndpoint {
				others = []string{sharedImages, transcriptionEndpoint, decisionsEndpoint, sharedResponses, sharedPlayground}
			}
			var contenders sync.WaitGroup
			for _, path := range others {
				req := sharedAdmissionRequest(t, app, token, path)
				contenders.Go(func() {
					rejected := httptest.NewRecorder()
					app.Handler().ServeHTTP(rejected, req)
					if rejected.Code != 503 || rejected.Header().Get("Retry-After") != "1" ||
						memoryResponseCode(rejected.Body.Bytes()) != "request_capacity_unavailable" {
						t.Errorf("%s did not return capacity error before commitment: HTTP %d", path, rejected.Code)
					}
				})
			}
			contenders.Wait()
			full := m.Snapshot()
			if calls.Load() != 1 || full.Rejected != uint64(len(others)) || full.TimedOut != full.Rejected || full.Admitted != busy.Admitted {
				t.Fatalf("refusal accounting: upstream=%d memory=%+v", calls.Load(), full)
			}
			checkSharedAdmission(t, app, 3, busy.CommittedBytes, 1, 0)
			firstFill.Release()
			secondFill.Release()
			checkSharedAdmission(t, app, 1, start.CommittedBytes, 1, 0)
			if tc.cancel {
				cancel()
			} else {
				close(resume)
			}
			<-done
			if calls.Load() != 1 || (!tc.cancel && (w.Code != 200 || !strings.Contains(w.Body.String(), tc.output))) {
				t.Fatalf("first request: HTTP %d calls=%d", w.Code, calls.Load())
			}
			checkSharedAdmission(t, app, 0, 0, 1, boolInt(!tc.cancel))
		})
	}
}

func TestSharedAdmissionEarlyErrors(t *testing.T) {
	app, token := sharedAdmissionServer(t, 256)
	m := app.memory
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		t.Error("invalid request reached upstream")
		return nativeHandlerJSON(r, 400, `{}`), nil
	})
	for _, tc := range []struct {
		path, code string
		limit      int64
	}{
		{sharedImages, "invalid_prompt", 1 << 20},
		{transcriptionEndpoint, "missing_file", 32 << 20},
		{decisionsEndpoint, "missing_model", 64 << 20},
	} {
		t.Run(strings.TrimPrefix(tc.path, "/v1/"), func(t *testing.T) {
			before := m.Snapshot()
			for _, unauthorized := range []bool{true, false} {
				r := sharedAdmissionRequest(t, app, token, tc.path)
				spy := &memorySpyReader{}
				r.Body, r.ContentLength = io.NopCloser(spy), tc.limit+1
				status, code := 413, "body_too_large"
				if unauthorized {
					r.Header.Del("Authorization")
					status, code = 401, "invalid_api_key"
				}
				w := httptest.NewRecorder()
				app.Handler().ServeHTTP(w, r)
				if w.Code != status || memoryResponseCode(w.Body.Bytes()) != code || spy.reads.Load() != 0 || m.Snapshot().Admitted != before.Admitted {
					t.Fatalf("early rejection failed: HTTP %d want %d, reads=%d", w.Code, status, spy.reads.Load())
				}
			}
			// Valid wire format, invalid API fields. The decoder must release
			// the admission ticket without creating a request log.
			r := sharedAdmissionRequest(t, app, token, tc.path)
			if tc.path == transcriptionEndpoint {
				r = audioTestRequest(t, token, [][2]string{{"model", "route-1"}}, nil)
			} else {
				r.Body, r.ContentLength = io.NopCloser(strings.NewReader("{}")), 2
			}
			w := httptest.NewRecorder()
			app.Handler().ServeHTTP(w, r)
			if w.Code != 400 || memoryResponseCode(w.Body.Bytes()) != tc.code || m.Snapshot().Admitted != before.Admitted+1 {
				t.Fatalf("wrong decode error: HTTP %d code=%s", w.Code, memoryResponseCode(w.Body.Bytes()))
			}
			checkSharedAdmission(t, app, 0, 0, 0, 0)
		})
	}
}

func TestSharedAdmissionCustomLimit(t *testing.T) {
	app, token := sharedAdmissionServer(t, 1)
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		t.Error("over-budget request reached upstream")
		return nativeHandlerJSON(r, 400, `{}`), nil
	})
	for _, path := range []string{sharedImages, transcriptionEndpoint, decisionsEndpoint} {
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, sharedAdmissionRequest(t, app, token, path))
		if w.Code != 413 || memoryResponseCode(w.Body.Bytes()) != "request_too_complex" || w.Header().Get("Retry-After") != "" {
			t.Fatalf("%s ignored per-request limit: HTTP %d", path, w.Code)
		}
		checkSharedAdmission(t, app, 0, 0, 0, 0)
	}
}

type sharedUploadEOF struct {
	io.ReadCloser
	onEOF func()
}

func (r *sharedUploadEOF) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err == io.EOF {
		r.onEOF()
	}
	return n, err
}

func TestSharedAdmissionQueuedCancellation(t *testing.T) {
	app, token := sharedAdmissionServer(t, 256)
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		t.Error("canceled request reached upstream")
		return nativeHandlerJSON(r, 400, `{}`), nil
	})
	m := app.memory
	a := holdSharedExecution(t, app, 30*admission.MiB)
	b := holdSharedExecution(t, app, 31*admission.MiB)
	busy := m.Snapshot()
	ctx, cancel := context.WithCancel(t.Context())
	r := audioTestRequest(t, token, [][2]string{{"model", "route-1"}}, make([]byte, 256<<10)).WithContext(ctx)
	// Cross the critical threshold at EOF. The queued request must keep
	// its completed upload and return it on cancellation before logging.
	r.Body = &sharedUploadEOF{r.Body, func() { m.SetLimit(64) }}
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); app.Handler().ServeHTTP(w, r) }()
	defer func() { cancel(); <-done }()
	waitMemory(t, func() bool {
		s := m.Snapshot()
		return s.Waiting == 1 && s.Uploading == 1 && s.HeldBytes-busy.HeldBytes >= r.ContentLength && s.Decoding == 0
	})
	cancel()
	<-done
	if w.Code != 408 || memoryResponseCode(w.Body.Bytes()) != "request_canceled" || m.Snapshot().Canceled != 1 {
		t.Fatalf("incorrect cancellation: HTTP %d", w.Code)
	}
	checkSharedAdmission(t, app, 2, busy.CommittedBytes, 0, 0)
	a.Release()
	b.Release()
	checkSharedAdmission(t, app, 0, 0, 0, 0)
}
