package app

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const playgroundAdmissionPath = "/admin/api/tools/playground"

// Send only the first JSON value, leaving the declared remainder or final
// chunk unsent. The decoder's own errors and the first SSE flush must work
// without waiting for another byte. Fully read bodies retain HTTP/1 reuse.
func TestPlaygroundAdmissionUnreadBody(t *testing.T) {
	app, server, finished := playgroundSSEFixture(t, time.Second)
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		return nativeHandlerJSON(r, 200, `{"choices":[{"message":{"content":"answer"},"finish_reason":"stop"}]}`), nil
	})
	valid := playgroundSSEBody(t, "http://127.0.0.1:1/v1", false)
	dial := func(t *testing.T) net.Conn {
		t.Helper()
		conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	completed := 0
	for _, mode := range []string{"short", "chunked", "complete"} {
		t.Run(mode, func(t *testing.T) {
			var conn net.Conn
			var reader *bufio.Reader
			for _, tc := range []struct {
				body   string
				status int
				marker string
			}{
				{`{"unexpected":true}`, 400, "invalid request body"},
				{`{}`, 400, "invalid_json"},
				{valid + " {}", 200, "event: result"},
			} {
				if conn == nil || mode != "complete" {
					conn = dial(t)
					reader = bufio.NewReader(conn)
				}
				if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
					t.Fatal(err)
				}
				body := tc.body
				header := fmt.Sprintf("Content-Length: %d", len(body))
				switch mode {
				case "short":
					header = fmt.Sprintf("Content-Length: %d", len(body)+100)
				case "chunked":
					header = "Transfer-Encoding: chunked"
					body = fmt.Sprintf("%x\r\n%s\r\n", len(body), body)
				}
				_, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nOrigin: https://%s\r\nCookie: %s=%s; %s=%s\r\nX-CSRF-Token: %s\r\nAccept: text/event-stream\r\nContent-Type: application/json\r\n%s\r\n\r\n%s",
					playgroundAdmissionPath, app.cfg.AdminHost, app.cfg.AdminHost, sessionCookie, playgroundSSESession, csrfCookie, playgroundSSECSRF, playgroundSSECSRF, header, body)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := http.ReadResponse(reader, nil)
				if err != nil {
					t.Fatalf("waiting for %s: %v", tc.marker, err)
				}
				raw, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || resp.StatusCode != tc.status || resp.Close != (mode != "complete") || !strings.Contains(string(raw), tc.marker) {
					t.Fatalf("want %s, status=%d close=%t err=%v", tc.marker, resp.StatusCode, resp.Close, err)
				}
				awaitKeepAliveHandler(t, finished)
				if tc.status == 200 {
					if !strings.HasPrefix(string(raw), ": keep-alive\n\n") {
						t.Fatal("missing first SSE heartbeat")
					}
					completed++
				}
				checkPlaygroundIdle(t, app, completed)
			}
		})
	}
}

func checkPlaygroundIdle(t *testing.T, s *Server, want int) {
	t.Helper()
	got := s.memory.Snapshot()
	if got.Active != 0 || got.Uploading != 0 || got.Decoding != 0 || got.Executing != 0 || got.CommittedBytes != 0 || got.Waiting != 0 || got.QueueBytes != 0 || got.ResponseBytes != 0 {
		t.Fatalf("Playground leaked admission: %+v", got)
	}
	var logs, completed, contents int
	err := s.store.DB().QueryRow(`SELECT count(*),count(*) FILTER (WHERE success=1 AND source='playground' AND downstream_key_id IS NULL),
		(SELECT count(*) FROM request_contents) FROM request_logs`).Scan(&logs, &completed, &contents)
	if err != nil || logs != want || completed != want || contents != 0 {
		t.Fatalf("logs=%d completed=%d contents=%d err=%v", logs, completed, contents, err)
	}
}

func holdPlaygroundMemory(t *testing.T, m *admission.Manager) *admission.Ticket {
	t.Helper()
	held, err := m.Begin(t.Context(), admission.Execute, admission.Plan{Growth: 32 * admission.MiB})
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// Deliver a separate final brace after the current decoder refill has
// already been approved. Both decoders have spare room at byte 600. Lowering
// the target here lets the envelope return credits before the inner request
// must wait (33 MiB) or fail immediately for lack of queue space (32 MiB).
func playgroundFinalLimit(body string, m *admission.Manager, mib int64) *http.Request {
	prefix := fmt.Sprintf("%599s", body[:len(body)-1])
	src := io.MultiReader(strings.NewReader(prefix), playgroundReadFunc(func(p []byte) (int, error) {
		m.SetLimit(mib)
		return copy(p, "}"), io.EOF
	}))
	return httptest.NewRequest(http.MethodPost, playgroundAdmissionPath, src)
}

func TestPlaygroundAdmissionShared(t *testing.T) {
	for _, tc := range []struct {
		api, request, reply string
		kind                admission.Kind
	}{
		{"chat", `{"model":"m","messages":[{"role":"user","content":"test"}]}`, `{"choices":[{"message":{"content":"answer"},"finish_reason":"stop"}]}`, admission.Chat},
		{"responses", `{"model":"m","input":"test"}`, `{"id":"resp_pg","object":"response","status":"completed","output":[]}`, admission.Native},
		{"transcriptions", `{"model":"m","file":{"data":"YQ=="}}`, `{"text":"answer"}`, admission.AudioJSON},
		{"decisions", `{"model":"m","input":"test","questions":[{"type":"predicate","instructions":"test"}]}`, `{"answers":[]}`, admission.Decisions},
	} {
		t.Run(tc.api, func(t *testing.T) {
			app, _, group := loopbackApp(t, http.NotFoundHandler())
			m := useMemoryLimit(t, app, 64)
			body := fmt.Sprintf(`{"API":%q,"target_type":"route","target_id":%d,"request":%s}`, tc.api, group.Routes[0].ID, tc.request)
			extra := int64(len(tc.api) + len("route"))
			estimate, err := admission.EstimateJSON([]byte(tc.request), tc.kind, extra)
			if err != nil {
				t.Fatal(err)
			}
			held := holdPlaygroundMemory(t, m)
			defer held.Release()
			want := estimate.Execute
			switch tc.kind {
			case admission.Chat:
				want = want.CompactText(1)
				want.Growth += admission.ResponsePlan().Growth + 2*playgroundPreviewBytes
			case admission.Native:
				want.Growth += 2 * playgroundPreviewBytes
			case admission.AudioJSON:
				raw, _, err := buildPlaygroundTranscriptionMultipart([]byte(tc.request))
				if err != nil {
					t.Fatal(err)
				}
				want = admission.Multipart(raw).Execute
				want.Held += extra
			}
			want.Held += m.Snapshot().HeldBytes // common HTTP state
			calls := 0
			nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
				calls++
				s := m.Snapshot()
				// The request is already encoded. Byte-slice capacity includes
				// allocator rounding for these sub-512-byte JSON fixtures. The
				// Playground still needs its full commitment for debug capture.
				wire := s.HeldBytes - want.Held
				if s.Uploading != 0 || s.Decoding != 0 || s.Executing != 1 || s.Active != 1 ||
					s.ResponseBytes != 0 || r.ContentLength <= 0 || wire < r.ContentLength || wire > r.ContentLength+64 ||
					s.ReservedBytes != want.Growth-wire || s.CommittedBytes != want.Held+want.Growth {
					t.Errorf("incorrect execution reservation: %+v want %+v", s, want)
				}
				return nativeHandlerJSON(r, 200, tc.reply), nil
			})
			req := playgroundFinalLimit(body, m, 32)
			req.Header.Set("Accept", "text/event-stream")
			w := httptest.NewRecorder()
			app.adminPlayground(w, req)
			if w.Code != 503 || m.Snapshot().Admitted != 2 || w.Header().Get("Retry-After") != "1" || memoryResponseCode(w.Body.Bytes()) != "request_capacity_unavailable" ||
				!strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || calls != 0 {
				t.Fatalf("capacity denial started stream or upstream: status=%d calls=%d", w.Code, calls)
			}
			held.Release()
			m.SetLimit(64)
			checkPlaygroundIdle(t, app, 0)
			before := m.Snapshot()
			// The admin envelope has always decoded just the first JSON value.
			w = playgroundCallJSON(t, app, body+" {}")
			after := m.Snapshot()
			if w.Code != 200 || calls != 1 || after.Admitted != before.Admitted+1 {
				t.Fatalf("wrong admission count: HTTP %d calls=%d", w.Code, calls)
			}
			checkPlaygroundIdle(t, app, 1)
		})
	}
}

func TestPlaygroundAdmissionBeforeRead(t *testing.T) {
	app, _, _ := loopbackApp(t, http.NotFoundHandler())
	m := useMemoryLimit(t, app, 64)
	held := holdPlaygroundMemory(t, m)
	defer held.Release()
	m.SetLimit(32)
	for _, size := range []int64{2, (24 << 20) + 1} {
		spy := new(memorySpyReader)
		req := httptest.NewRequest(http.MethodPost, playgroundAdmissionPath, spy)
		req.ContentLength = size
		w := httptest.NewRecorder()
		app.adminPlayground(w, req)
		if spy.reads.Load() != 0 || !req.Close || w.Header().Get("Connection") != "close" {
			t.Fatal("rejected upload was read or kept open")
		}
		if size == 2 {
			if w.Code != 503 || w.Header().Get("Retry-After") != "1" {
				t.Fatal("missing capacity response")
			}
		} else if w.Code != 413 || strings.TrimSpace(w.Body.String()) != `{"error":"request body is too large (limit 24 MiB)"}` {
			t.Fatalf("changed size error: %s", w.Body)
		}
	}
	held.Release()
	w := playgroundCallJSON(t, app, `{"unknown":true}`)
	if w.Code != 400 || strings.TrimSpace(w.Body.String()) != `{"error":"invalid request body"}` {
		t.Fatalf("changed envelope error: %s", w.Body)
	}
	checkPlaygroundIdle(t, app, 0)
}

func TestPlaygroundAdmissionBorrowedKeyDuringWait(t *testing.T) {
	app, key, group := loopbackApp(t, http.NotFoundHandler())
	m := useMemoryLimit(t, app, 64)
	held := holdPlaygroundMemory(t, m)
	base := m.Snapshot().HeldBytes
	body := fmt.Sprintf(`{"api":"chat","target_type":"route","target_id":%d,"key_id":%d,"api_key":"unused","protocol":"openai","base_url":"unused","request":%s}`, group.Routes[0].ID, key.ID, keepAliveChatBody)
	var in playgroundInput
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		t.Fatal(err)
	}
	staged := int64(cap(in.Request) + len(in.API) + len(in.TargetType) + len(in.APIKey) + len(in.Protocol) + len(in.BaseURL))
	r := playgroundFinalLimit(body, m, 33)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); app.adminPlayground(w, r) }()
	defer func() { held.Release(); <-done }()
	waitMemory(t, func() bool {
		s := m.Snapshot()
		return s.Waiting == 1 && s.HeldBytes == 2*base+staged && s.Uploading == 1
	})
	if _, err := app.store.UpdateKey(t.Context(), key.ID, KeyInput{Name: key.Name, PermissionMode: "selected", AllowedModels: []string{"other"}}); err != nil {
		t.Fatal(err)
	}
	held.Release()
	<-done
	if w.Code != 409 || memoryResponseCode(w.Body.Bytes()) != "config_conflict" {
		t.Fatalf("unexpected stale policy status: %d", w.Code)
	}
	checkPlaygroundIdle(t, app, 0)
}

func TestPlaygroundAdmissionMultipartExpansion(t *testing.T) {
	app, _, group := loopbackApp(t, http.NotFoundHandler())
	key := strings.Repeat("x", 8<<10)
	body := fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"request":{"model":"m","file":{"data":"YQ=="},%q:[%s0]}}`, group.Routes[0].ID, key, strings.Repeat("0,", 4095))
	w := playgroundCallJSON(t, app, body)
	if w.Code != 413 || memoryResponseCode(w.Body.Bytes()) != "request_too_complex" || app.memory.Snapshot().Admitted != 1 {
		t.Fatalf("multipart amplification not bounded: %d", w.Code)
	}
	checkPlaygroundIdle(t, app, 0)
}

func TestPlaygroundAdmission16MiBAudio(t *testing.T) {
	const size = 16 << 20
	app, _, group := loopbackApp(t, http.NotFoundHandler())
	m := useMemoryLimit(t, app, 192)
	var received int64
	nativeHandlerTransport(app, func(r *http.Request) (*http.Response, error) {
		reader, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		for {
			part, err := reader.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if part.FormName() == "file" {
				received, err = io.Copy(io.Discard, part)
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		return nativeHandlerJSON(r, 200, `{"text":"answer"}`), nil
	})
	// A zero-filled 16 MiB file is all 'A' with two final padding bytes.
	prefix := fmt.Sprintf(`{"api":"transcriptions","target_type":"route","target_id":%d,"request":{"model":"m","file":{"data":"`, group.Routes[0].ID)
	data := strings.Repeat("A", base64.StdEncoding.EncodedLen(size)-2)
	run := func() *httptest.ResponseRecorder {
		body := io.MultiReader(strings.NewReader(prefix), strings.NewReader(data), strings.NewReader(`=="}}}`))
		r := httptest.NewRequest(http.MethodPost, playgroundAdmissionPath, body)
		w := httptest.NewRecorder()
		app.adminPlayground(w, r)
		return w
	}
	w := run()
	if w.Code != 413 || memoryResponseCode(w.Body.Bytes()) != "request_too_complex" || received != 0 {
		t.Fatalf("over-budget audio: HTTP %d upstream bytes=%d", w.Code, received)
	}
	checkPlaygroundIdle(t, app, 0)
	m.SetLimit(256)
	w = run()
	if w.Code != 200 || received != size {
		t.Fatalf("16 MiB transcription: HTTP %d upstream bytes=%d", w.Code, received)
	}
	checkPlaygroundIdle(t, app, 1)
}
