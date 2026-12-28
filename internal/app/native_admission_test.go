package app

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const nativeAdmissionResponse = `{"object":"response","id":"resp_1","status":"completed","usage":{"input_tokens":13,"output_tokens":7}}`
const nativeAdmissionCancelPath = "/v1/responses/resp_1/cancel"

func nativeAdmissionServer(t *testing.T) (*Server, Route, string) {
	t.Helper()
	store := testStore(t)
	_, route := nativeHandlerRoute(t, store, "admission")
	route, err := store.UpdateRoute(t.Context(), route.ID, RouteInput{
		ProviderModelID: route.ProviderModelID, Alias: route.Alias, Enabled: true, PublicVisible: true, CostType: "paid",
		InputPriceNano: int64ptr(2_000_000), OutputPriceNano: int64ptr(3_000_000),
	})
	if err != nil {
		t.Fatal(err)
	}
	token := nativeHandlerKey(t, store, "native-control", KeyInput{SaveContent: true})
	s := testServer(t, store)
	t.Cleanup(s.CloseUpstreams)
	useMemoryLimit(t, s, 128)
	return s, route, token
}

func nativeAdmissionBind(t *testing.T, s *Server, route Route, token string) int64 {
	t.Helper()
	key, err := s.store.AuthenticateKey(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.rememberNativeResponse(t.Context(), key.ID, "response", "resp_1", route.Alias, route); err != nil {
		t.Fatal(err)
	}
	return key.ID
}

func nativeAdmissionIdle(t *testing.T, s *Server) {
	t.Helper()
	state := s.memory.Snapshot()
	if state.Active != 0 || state.Uploading != 0 || state.Decoding != 0 || state.Executing != 0 ||
		state.Canceling != 0 || state.Probing != 0 || state.Waiting != 0 || state.HeldBytes != 0 || state.ReservedBytes != 0 || state.QueueBytes != 0 || state.ResponseBytes != 0 {
		t.Fatalf("native admission leaked: %+v", state)
	}
}

// Reduce a live target with an in-flight request and fill the ordinary queue.
// Keep enough space for cancellation so a wrong bypass would reach upstream.
func nativeAdmissionLoad(t *testing.T, s *Server, phase admission.Phase) func() {
	t.Helper()
	m := s.memory
	before := m.Snapshot()
	held, err := m.Begin(t.Context(), phase, admission.Plan{Held: 58 * admission.MiB})
	if err != nil {
		t.Fatal(err)
	}
	m.SetLimit(64)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	release := sync.OnceFunc(func() {
		cancel()
		wg.Wait()
		held.Release()
		m.SetLimit(before.LimitMiB)
	})
	t.Cleanup(release)
	for range 64 {
		wg.Go(func() {
			ticket, err := m.Begin(ctx, admission.Upload, admission.Plan{})
			if err == nil {
				ticket.Release()
				t.Error("ordinary upload admitted under high pressure")
			} else if !errors.Is(err, context.Canceled) && !errors.Is(err, admission.ErrBusy) {
				t.Errorf("unexpected queue error: %v", err)
			}
		})
	}
	waitMemory(t, func() bool {
		state := m.Snapshot()
		return state.Waiting > 0 && state.Rejected > before.Rejected
	})
	return release
}

// Every registered native operation goes through the public handler. The
// provider echoes prior usage on reads and cancel, but only new inference
// (create and compact) is allowed to affect totals.
func TestNativeAdmissionRoutes(t *testing.T) {
	s, _, token := nativeAdmissionServer(t)
	const input = `{"model":"alias-admission","input":"sensitive"}`
	const wire = `{"input":"sensitive","model":"actual-admission"}`
	const conversation = `{"id":"conv_1","object":"conversation"}`
	const list = `{"object":"list","data":[{"id":"item_1","type":"message"}],"has_more":false}`
	const item = `{"id":"item_1","type":"message"}`
	const completed = `data: {"type":"response.completed","response":` + nativeAdmissionResponse + "}\n\n"
	ops := []struct{ method, path, input, wire, reply string }{
		{"POST", "/v1/responses", input, wire, nativeAdmissionResponse},
		{"POST", "/v1/responses/compact", input, wire, `{"id":"cmp_1","object":"response.compaction","output":[],"usage":{"input_tokens":13,"output_tokens":7}}`},
		{"POST", "/v1/responses/input_tokens", input, wire, `{"object":"response.input_tokens","input_tokens":13}`},
		{"GET", "/v1/responses/resp_1", "", "", nativeAdmissionResponse},
		{"HEAD", "/v1/responses/resp_1", "", "", nativeAdmissionResponse},
		{"GET", "/v1/responses/resp_1?stream=true", "", "", completed},
		{"GET", "/v1/responses/resp_1/input_items", "", "", list},
		{"POST", nativeAdmissionCancelPath, "", "{}", nativeAdmissionResponse},
		{"POST", "/v1/conversations", "", "{}", conversation},
		{"GET", "/v1/conversations/conv_1", "", "", conversation},
		{"POST", "/v1/conversations/conv_1", "", "{}", conversation},
		{"POST", "/v1/conversations/conv_1/items", "", "{}", list},
		{"GET", "/v1/conversations/conv_1/items", "", "", list},
		{"GET", "/v1/conversations/conv_1/items/item_1", "", "", item},
		{"DELETE", "/v1/conversations/conv_1/items/item_1", "", "", ""},
		{"DELETE", "/v1/conversations/conv_1", "", "", ""},
		{"DELETE", "/v1/responses/resp_1", "", "", ""},
	}
	calls := 0
	for _, op := range ops {
		t.Run(op.method+" "+op.path, func(t *testing.T) {
			nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
				calls++
				state := s.memory.Snapshot()
				active, cancel := 1, 0
				if op.path == nativeAdmissionCancelPath {
					active, cancel = 0, 1
				}
				if state.Active != 1 || state.Executing != active || state.Canceling != cancel ||
					state.Uploading != 0 || state.Decoding != 0 || state.Waiting != 0 || state.CommittedBytes <= 0 {
					t.Errorf("incorrect native dispatch accounting: %+v", state)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != op.method || r.URL.RequestURI() != op.path || string(body) != op.wire {
					t.Fatalf("unexpected upstream %s %s body=%s err=%v", r.Method, r.URL.RequestURI(), body, err)
				}
				if op.method == "DELETE" {
					return nativeHandlerJSON(r, 204, ""), nil
				}
				if op.reply == completed {
					return nativeResponsesTestResponse(completed, true), nil
				}
				return nativeHandlerJSON(r, 200, op.reply), nil
			})
			before := s.memory.Snapshot()
			anon := request(s.Handler(), op.method, op.path, s.cfg.APIHost, "", []byte(op.input))
			nativeHandlerRequireStatus(t, anon, 401)
			if s.memory.Snapshot() != before {
				t.Fatal("anonymous request entered admission")
			}
			w := request(s.Handler(), op.method, op.path, s.cfg.APIHost, token, []byte(op.input))
			want := 200
			if op.method == "DELETE" {
				want = 204
			}
			nativeHandlerRequireStatus(t, w, want)
			if w.Body.String() != op.reply {
				t.Fatalf("reply changed: %s", w.Body.String())
			}
			nativeAdmissionIdle(t, s)
		})
	}
	key, err := s.store.AuthenticateKey(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	for kind, id := range map[string]string{"response": "resp_1", "item": "item_1", "conversation": "conv_1"} {
		if _, err := s.store.nativeResponseOwner(t.Context(), key.ID, kind, id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("%s binding retained after DELETE: %v", kind, err)
		}
	}
	var logs, success, inputTotal, outputTotal, cost, billed, contents int
	err = s.store.DB().QueryRow(`SELECT count(*),sum(success),sum(input_tokens),sum(output_tokens),sum(cost_nano),count(cost_nano),(SELECT count(*) FROM request_contents) FROM request_logs`).Scan(&logs, &success, &inputTotal, &outputTotal, &cost, &billed, &contents)
	if err != nil || calls != len(ops) || logs != calls || success != logs || inputTotal != 26 || outputTotal != 14 || cost != 94 || billed != 2 || contents != 0 {
		t.Fatalf("calls=%d logs=%d success=%d input=%d output=%d cost=%d billed=%d contents=%d err=%v", calls, logs, success, inputTotal, outputTotal, cost, billed, contents, err)
	}
}

func TestNativeAdmissionCancelUnderLoad(t *testing.T) {
	s, route, token := nativeAdmissionServer(t)
	nativeAdmissionBind(t, s, route, token)
	other := nativeHandlerKey(t, s.store, "other", KeyInput{})
	release := nativeAdmissionLoad(t, s, admission.Execute)
	wantCancel := 1
	calls := 0
	nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
		calls++
		body, err := io.ReadAll(r.Body)
		state := s.memory.Snapshot()
		if err != nil || string(body) != "{}" || r.URL.RequestURI() != nativeAdmissionCancelPath ||
			state.Canceling != wantCancel || state.Executing != 1 || state.ReservedBytes != int64(wantCancel)*(256<<10) ||
			state.Uploading != 0 || state.Decoding != 0 {
			t.Fatalf("invalid control dispatch: path=%q body=%s state=%+v err=%v", r.URL.RequestURI(), body, state, err)
		}
		return nativeHandlerJSON(r, 200, nativeAdmissionResponse), nil
	})
	for _, c := range []struct {
		method, path, auth, body string
		status                   int
	}{
		{"POST", nativeAdmissionCancelPath, "", "", 401},
		{"POST", nativeAdmissionCancelPath, other, "{}", 404},
		{"POST", nativeAdmissionCancelPath, token, "", 200},
		{"POST", nativeAdmissionCancelPath, token, " { \t\r\n } ", 200},
		{"POST", nativeAdmissionCancelPath, token, "\v{}", 400},
		{"POST", nativeAdmissionCancelPath, token, "\n", 400},
		{"POST", nativeAdmissionCancelPath, token, "{}{}", 400},
		{"POST", nativeAdmissionCancelPath, token, `{"stream":true}`, 503},
		{"POST", nativeAdmissionCancelPath, token, `{"model":null}`, 503},
		{"POST", nativeAdmissionCancelPath, token, `{"input":"new"}`, 503},
		{"POST", nativeAdmissionCancelPath, token, strings.Repeat(" ", 1024) + "{}", 503},
		{"POST", nativeAdmissionCancelPath + "?stream=true", token, "", 503},
		{"POST", nativeAdmissionCancelPath + "?", token, "", 503},
		{"POST", "/v1/conversations", token, "{}", 503},
		{"GET", "/v1/responses/resp_1", token, "", 503},
		{"DELETE", "/v1/responses/resp_1", token, "", 503},
		{"POST", "/v1/responses", token, `{"model":"alias-admission"}`, 503},
	} {
		w := request(s.Handler(), c.method, c.path, s.cfg.APIHost, c.auth, []byte(c.body))
		if w.Code != c.status || w.Code == 503 && (w.Header().Get("Retry-After") != "1" || memoryResponseCode(w.Body.Bytes()) != "request_capacity_unavailable") {
			t.Fatalf("%s %s length=%d: status=%d want=%d body=%s", c.method, c.path, len(c.body), w.Code, c.status, w.Body.String())
		}
	}
	// Content-Length=0 does not prove the supplied reader is empty.
	req := httptest.NewRequest("POST", nativeAdmissionCancelPath, strings.NewReader(`{"stream":true}`))
	req.ContentLength = 0
	req.Host = s.cfg.APIHost
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	nativeHandlerRequireStatus(t, w, 503)
	// A streamed empty object is eligible even with the ordinary queue full.
	req = httptest.NewRequest("POST", nativeAdmissionCancelPath, strings.NewReader("{}"))
	req.ContentLength = -1
	req.Host = s.cfg.APIHost
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	nativeHandlerRequireStatus(t, w, 200)

	// An active cancellation leaves room for another one until their
	// combined reservations exhaust the control margin.
	var controls []*admission.Ticket
	for range s.memory.Snapshot().LimitBytes / (256 << 10) {
		control, err := s.memory.Begin(t.Context(), admission.Cancel, admission.Plan{Growth: 256 << 10})
		if errors.Is(err, admission.ErrBusy) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		defer control.Release()
		controls = append(controls, control)
		if len(controls) == 1 {
			wantCancel = 2
			w = request(s.Handler(), "POST", nativeAdmissionCancelPath, s.cfg.APIHost, token, nil)
			nativeHandlerRequireStatus(t, w, 200)
		}
	}
	if len(controls) < 2 {
		t.Fatalf("only %d control requests admitted", len(controls))
	}
	w = request(s.Handler(), "POST", nativeAdmissionCancelPath, s.cfg.APIHost, token, nil)
	nativeHandlerRequireStatus(t, w, 503)
	if w.Header().Get("Retry-After") != "1" || memoryResponseCode(w.Body.Bytes()) != "request_capacity_unavailable" {
		t.Fatal("missing retry hint after exhausting control reserve")
	}
	for _, control := range controls {
		control.Release()
	}
	release()
	nativeAdmissionIdle(t, s)
	var logs, billed int
	if err := s.store.DB().QueryRow("SELECT count(*),count(cost_nano) FROM request_logs").Scan(&logs, &billed); err != nil || logs != 4 || calls != 4 || billed != 0 {
		t.Fatalf("control calls=%d logs=%d billed=%d err=%v", calls, logs, billed, err)
	}
}

func TestNativeAdmissionCancelProbe(t *testing.T) {
	s, route, token := nativeAdmissionServer(t)
	nativeAdmissionBind(t, s, route, token)
	const small = `{"input":"extra"}`
	large := `{"input":"` + strings.Repeat("abcdef", 400) + `"}`
	for _, tc := range []struct {
		name       string
		length     int64
		body, wire string
		control    bool
	}{
		{"exact empty-object bound", -1, strings.Repeat(" ", 1022) + "{}", "{}", true},
		{"one over", -1, strings.Repeat(" ", 1023) + "{}", "{}", false},
		{"small nonempty", 0, small, small, false},
		{"understated", 2, large, large, false},
		{"chunked", -1, large, large, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
				calls++
				state := s.memory.Snapshot()
				if state.Active != 1 || state.Uploading != 0 || state.Decoding != 0 ||
					(state.Canceling == 1) != tc.control || (state.Executing == 1) != !tc.control {
					t.Errorf("incorrect cancellation classification: %+v", state)
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil || string(raw) != tc.wire {
					t.Fatalf("probe altered upstream payload: got %d bytes, want %d, err=%v", len(raw), len(tc.wire), err)
				}
				return nativeHandlerJSON(r, 200, nativeAdmissionResponse), nil
			})
			req := httptest.NewRequest("POST", nativeAdmissionCancelPath, iotest.OneByteReader(strings.NewReader(tc.body)))
			req.ContentLength = tc.length
			req.Host = s.cfg.APIHost
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			nativeHandlerRequireStatus(t, w, 200)
			if calls != 1 {
				t.Fatalf("got %d upstream calls", calls)
			}
			nativeAdmissionIdle(t, s)
		})
	}

	// The two bytes look like a cancellation, but EOF was never observed.
	nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
		t.Error("incomplete upload reached upstream")
		return nativeHandlerJSON(r, 500, "{}"), nil
	})
	req := httptest.NewRequest("POST", nativeAdmissionCancelPath, io.MultiReader(strings.NewReader("{}"), iotest.ErrReader(io.ErrUnexpectedEOF)))
	req.Host = s.cfg.APIHost
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	nativeHandlerRequireStatus(t, w, 400)
	if memoryResponseCode(w.Body.Bytes()) != "request_body_read_error" {
		t.Fatalf("wrong probe read failure: %s", w.Body.String())
	}
	nativeAdmissionIdle(t, s)
}

func TestNativeAdmissionSlowProbesLeaveRoomForEmptyCancel(t *testing.T) {
	s, route, token := nativeAdmissionServer(t)
	nativeAdmissionBind(t, s, route, token)
	s.memory.SetLimit(32)
	const clients = 20
	started := make(chan struct{}, clients)
	done := make(chan *httptest.ResponseRecorder, clients)
	unblock := make(chan struct{})
	var wg sync.WaitGroup
	stop := sync.OnceFunc(func() {
		close(unblock)
		wg.Wait()
	})
	defer stop()
	var calls atomic.Int32
	nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		state := s.memory.Snapshot()
		if state.Canceling != 1 || state.Probing == 0 || state.Probing != len(started) || state.Executing != 0 {
			t.Errorf("unexpected dispatch during slow probes: %+v", state)
		}
		return nativeHandlerJSON(r, 200, nativeAdmissionResponse), nil
	})
	for range clients {
		wg.Go(func() {
			body := &mutateBeforeRead{Reader: iotest.ErrReader(io.ErrUnexpectedEOF), change: func() {
				started <- struct{}{}
				<-unblock
			}}
			req := httptest.NewRequest("POST", nativeAdmissionCancelPath, body)
			req.ContentLength = -1
			req.TransferEncoding = []string{"chunked"}
			req.Host = s.cfg.APIHost
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			done <- w
		})
	}
	waitMemory(t, func() bool { return len(started)+len(done) == clients })
	probes := len(started)
	if probes == 0 || probes == clients || s.memory.Snapshot().Probing != probes {
		t.Fatalf("expected a bounded set of blocked reads, got %d: %+v", probes, s.memory.Snapshot())
	}
	for range clients - probes {
		w := <-done
		if w.Code != 503 || w.Header().Get("Connection") != "close" || w.Header().Get("Retry-After") != "1" ||
			memoryResponseCode(w.Body.Bytes()) != "request_capacity_unavailable" {
			t.Fatalf("unread probe rejection: %d headers=%v", w.Code, w.Header())
		}
	}
	req := httptest.NewRequest("POST", nativeAdmissionCancelPath, http.NoBody)
	req.ContentLength = 0
	req.Host = s.cfg.APIHost
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	nativeHandlerRequireStatus(t, w, 200)
	stop()
	for range probes {
		w := <-done
		if w.Code != 400 || memoryResponseCode(w.Body.Bytes()) != "request_body_read_error" {
			t.Fatalf("interrupted probe: %d body=%s", w.Code, w.Body.String())
		}
	}
	var logs int
	if err := s.store.DB().QueryRow("SELECT count(*) FROM request_logs").Scan(&logs); err != nil || calls.Load() != 1 || logs != 1 {
		t.Fatalf("calls=%d logs=%d err=%v", calls.Load(), logs, err)
	}
	nativeAdmissionIdle(t, s)
}

func TestNativeAdmissionCancelProbeInterrupted(t *testing.T) {
	s, route, token := nativeAdmissionServer(t)
	nativeAdmissionBind(t, s, route, token)
	nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
		t.Error("interrupted probe reached upstream")
		return nativeHandlerJSON(r, 500, "{}"), nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		body   io.Reader
		status int
		code   string
	}{
		{"timeout after object", t.Context(), io.MultiReader(strings.NewReader("{}"), iotest.ErrReader(context.DeadlineExceeded)), 408, "request_body_timeout"},
		{"canceled with EOF", ctx, iotest.DataErrReader(&mutateBeforeRead{Reader: strings.NewReader("{}"), change: cancel}), 400, "request_body_canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(tc.ctx, "POST", nativeAdmissionCancelPath, tc.body)
			req.Host = s.cfg.APIHost
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			nativeHandlerRequireStatus(t, w, tc.status)
			if memoryResponseCode(w.Body.Bytes()) != tc.code || w.Header().Get("Connection") != "close" ||
				(tc.status == 408 && w.Header().Get("Retry-After") != "1") {
				t.Fatalf("probe rejection headers=%v body=%s", w.Header(), w.Body.String())
			}
			nativeAdmissionIdle(t, s)
		})
	}
	var logs int
	if err := s.store.DB().QueryRow("SELECT count(*) FROM request_logs").Scan(&logs); err != nil || logs != 0 {
		t.Fatalf("interrupted probes: logs=%d err=%v", logs, err)
	}
}

func TestNativeAdmissionLiveStreamAndEmptyCancel(t *testing.T) {
	s, _, token := nativeAdmissionServer(t)
	const created = `data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}` + "\n\n"
	const completed = `data: {"type":"response.completed","response":` + nativeAdmissionResponse + "}\n\n"
	reader, writer := io.Pipe()
	defer writer.Close()
	defer reader.Close()
	var calls atomic.Int32
	nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.Path == "/v1/responses" {
			result := nativeResponsesTestResponse("", true)
			result.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(strings.NewReader(created), reader), reader}
			return result, nil
		}
		state := s.memory.Snapshot()
		if r.URL.Path != nativeAdmissionCancelPath || state.Uploading != 1 || state.Executing != 1 || state.Canceling != 1 || state.Decoding != 0 {
			t.Errorf("unexpected live dispatch: path=%s state=%+v", r.URL.Path, state)
		}
		return nativeHandlerJSON(r, 200, nativeAdmissionResponse), nil
	})
	server := loopbackServer(t, s.Handler())
	post := func(path string, body io.Reader, auth string, want int) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = s.cfg.APIHost
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			resp.Body.Close()
			t.Fatalf("%s status %d want %d", path, resp.StatusCode, want)
		}
		return resp
	}
	stream := post("/v1/responses", strings.NewReader(`{"model":"alias-admission","stream":true,"input":"hello"}`), token, 200)
	defer stream.Body.Close()
	prefix := make([]byte, len(created))
	if _, err := io.ReadFull(stream.Body, prefix); err != nil || string(prefix) != created {
		t.Fatalf("missing creation event: %v", err)
	}
	release := nativeAdmissionLoad(t, s, admission.Upload)
	post(nativeAdmissionCancelPath, nil, "", 401).Body.Close()
	busy := post(nativeAdmissionCancelPath+"?stream=true", nil, token, 503)
	busy.Body.Close()
	if busy.Header.Get("Retry-After") != "1" {
		t.Fatal("busy upload missed Retry-After")
	}
	cancel := post(nativeAdmissionCancelPath, nil, token, 200)
	raw, err := io.ReadAll(cancel.Body)
	cancel.Body.Close()
	if err != nil || string(raw) != nativeAdmissionResponse {
		t.Fatalf("cancel returned %s: %v", raw, err)
	}
	release()
	if _, err = io.WriteString(writer, completed); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(stream.Body)
	if err != nil || string(rest) != completed || calls.Load() != 2 {
		t.Fatalf("stream tail %s calls=%d err=%v", rest, calls.Load(), err)
	}
	nativeAdmissionIdle(t, s)
}

func TestNativeAdmissionRejections(t *testing.T) {
	s, _, token := nativeAdmissionServer(t)
	s.memory.SetLimit(12)
	nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
		t.Error("invalid native request reached upstream")
		return nativeHandlerJSON(r, 500, "{}"), nil
	})
	// Keep the wire body small while exceeding the 12 MiB target's
	// per-request decode ceiling with the new structural estimate.
	complex := `{"model":"alias-admission","items":[` + strings.Repeat("{},", 16384) + "{}]}"
	for _, tc := range []struct {
		path, body, code string
		status           int
	}{
		{"/v1/responses", "", "invalid_model", 400},
		{"/v1/responses", "null", "invalid_json", 400},
		{"/v1/conversations", "[]", "invalid_json", 400},
		{"/v1/responses", complex + "x", "invalid_json", 400},
		{"/v1/responses", complex, "request_too_complex", 413},
		{"/v1/conversations", complex, "request_too_complex", 413},
		{nativeAdmissionCancelPath, complex, "request_too_complex", 413},
		{nativeAdmissionCancelPath, `{"stream":1}`, "invalid_stream", 400},
		{nativeAdmissionCancelPath, "null", "invalid_json", 400},
		{nativeAdmissionCancelPath, "{}", "native_object_not_found", 404},
	} {
		w := request(s.Handler(), "POST", tc.path, s.cfg.APIHost, token, []byte(tc.body))
		if w.Code != tc.status || memoryResponseCode(w.Body.Bytes()) != tc.code ||
			tc.code == "invalid_json" && !strings.Contains(w.Body.String(), "request must be a JSON object") {
			t.Fatalf("%s: got %d %s, want %d %s", tc.path, w.Code, w.Body.String(), tc.status, tc.code)
		}
		nativeAdmissionIdle(t, s)
	}
	for _, tc := range []struct {
		auth, media string
		status      int
	}{
		{"", "application/json", 401}, {token, "application/xml", 415}, {token, "application/json", 413},
	} {
		r := httptest.NewRequest("POST", nativeAdmissionCancelPath, http.NoBody)
		r.Host = s.cfg.APIHost
		r.Header.Set("Authorization", "Bearer "+tc.auth)
		r.Header.Set("Content-Type", tc.media)
		r.ContentLength = maxPublicChatRequestBytes + 1
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		nativeHandlerRequireStatus(t, w, tc.status)
		nativeAdmissionIdle(t, s)
	}
	var logs int
	if err := s.store.DB().QueryRow("SELECT count(*) FROM request_logs").Scan(&logs); err != nil || logs != 0 {
		t.Fatalf("invalid native requests reserved logs: n=%d err=%v", logs, err)
	}
}

func TestNativeAdmissionCancelChecksKeyAndQuota(t *testing.T) {
	s, route, token := nativeAdmissionServer(t)
	id := nativeAdmissionBind(t, s, route, token)
	calls := 0
	nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
		calls++
		return nativeHandlerJSON(r, 200, nativeAdmissionResponse), nil
	})
	// Updating the key during a chunked upload must invalidate the original
	// authorization even when the body turns out to be an empty cancel.
	r := httptest.NewRequest("POST", nativeAdmissionCancelPath, nil)
	r.Host = s.cfg.APIHost
	r.Header.Set("Authorization", "Bearer "+token)
	r.ContentLength = -1
	r.Body = io.NopCloser(&mutateBeforeRead{Reader: strings.NewReader("{}"), change: func() {
		one := 1
		if _, err := s.store.UpdateKey(t.Context(), id, KeyInput{Name: "native-control", PermissionMode: "all", DailyLimit: &one}); err != nil {
			t.Fatal(err)
		}
	}})
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	nativeHandlerRequireStatus(t, w, 401)
	nativeAdmissionIdle(t, s)
	for _, status := range []int{200, 429} {
		w = request(s.Handler(), "POST", nativeAdmissionCancelPath, s.cfg.APIHost, token, nil)
		nativeHandlerRequireStatus(t, w, status)
		nativeAdmissionIdle(t, s)
	}
	var logs int
	if err := s.store.DB().QueryRow("SELECT count(*) FROM request_logs").Scan(&logs); err != nil || logs != 1 || calls != 1 {
		t.Fatalf("key recheck or quota bypassed: calls=%d logs=%d err=%v", calls, logs, err)
	}
}

// A client can send a Content-Length or a chunked header and then stall.
// Send no body bytes and require a final response without the usual HTTP/1
// drain. Ordinary bodyless requests must still reuse a single connection.
func TestNativeAdmissionUnreadBody(t *testing.T) {
	s, route, token := nativeAdmissionServer(t)
	nativeAdmissionBind(t, s, route, token)
	var calls atomic.Int32
	nativeHandlerTransport(s, func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.ContentLength != 0 || r.Body != http.NoBody {
			t.Error("ignored body sent upstream")
		}
		if r.Method == "DELETE" {
			return nativeHandlerJSON(r, 204, ""), nil
		}
		return nativeHandlerJSON(r, 200, nativeAdmissionResponse), nil
	})
	server := loopbackServer(t, s.Handler())
	check := func(path, auth, header string, want int, methods ...string) {
		t.Helper()
		conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err = conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		in := bufio.NewReader(conn)
		if auth != "" {
			auth = "Authorization: Bearer " + auth + "\r\n"
		}
		for _, method := range methods {
			_, err = fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: %s\r\n%s%s\r\n", method, path, s.cfg.APIHost, auth, header)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(in, &http.Request{Method: method})
			if err != nil {
				t.Fatalf("%s with %q stalled: %v", method, header, err)
			}
			_, err = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			status := want
			if want == 200 && method == "DELETE" {
				status = 204
			}
			if err != nil || resp.StatusCode != status || resp.Close != (header != "") || status == 503 && resp.Header.Get("Retry-After") != "1" {
				t.Fatalf("%s %s with %q status=%d want=%d close=%t err=%v", method, path, header, resp.StatusCode, status, resp.Close, err)
			}
		}
	}
	const path = "/v1/responses/resp_1"
	const fixed = "Content-Length: 100\r\n"
	const chunked = "Transfer-Encoding: chunked\r\n"
	before := s.memory.Snapshot()
	check(path, "", fixed, 401, "GET")
	check(path+"?bad=%zz", "", chunked, 401, "HEAD")
	check(path+"?bad=%zz", token, chunked, 400, "DELETE")
	check("/v1/responses", "", chunked, 401, "GET")
	check("/v1/responses", token, fixed, 501, "GET")
	if s.memory.Snapshot() != before || calls.Load() != 0 {
		t.Fatal("early rejection used admission or reached the provider")
	}
	release := nativeAdmissionLoad(t, s, admission.Execute)
	for _, method := range []string{"GET", "HEAD", "DELETE"} {
		check(path, token, fixed, 503, method)
		check(path, token, chunked, 503, method)
	}
	release()
	check(path, token, fixed, 200, "GET")
	check(path, token, "", 200, "GET", "HEAD", "DELETE")
	if calls.Load() != 4 {
		t.Fatalf("upstream calls=%d want=4", calls.Load())
	}
	nativeAdmissionIdle(t, s)
}
