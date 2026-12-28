package app

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

type admissionHTTP struct {
	store     *Store
	limiter   *admission.Manager
	addr, key string
	calls     atomic.Int32
}

func newAdmissionHTTP(t *testing.T, mib int64, holdFirst <-chan struct{}) *admissionHTTP {
	t.Helper()
	f := new(admissionHTTP)
	app, key, _ := loopbackApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if f.calls.Add(1) == 1 && holdFirst != nil {
			select {
			case <-holdFirst:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		idleFixtureFrame(w, idleTextChunk)
		idleFixtureFrame(w, idleFinishChunk)
		idleFixtureFrame(w, "[DONE]")
	}))
	useMemoryLimit(t, app, mib)
	f.store, f.limiter = app.store, app.memory
	f.addr, f.key = loopbackServer(t, app.Handler()).Listener.Addr().String(), key.DisplayPrefix
	return f
}

func (f *admissionHTTP) check(t *testing.T, want int, idle bool) {
	t.Helper()
	if idle {
		waitMemory(t, func() bool {
			s := f.limiter.Snapshot()
			return s.Active == 0 && s.Waiting == 0 && s.CommittedBytes == 0
		})
	}
	var logs, success int
	err := f.store.DB().QueryRowContext(t.Context(), "SELECT count(*),COALESCE(sum(success),0) FROM request_logs").Scan(&logs, &success)
	if err != nil || logs != want || int(f.calls.Load()) != want || idle && success != want {
		t.Fatalf("logs=%d success=%d upstream=%d want=%d err=%v", logs, success, f.calls.Load(), want, err)
	}
}

// A real HTTP/1.1 client that never sends a body automatically. A 100 response
// is the server's first read. A final response in its place proves early refusal.
type admissionConn struct {
	net.Conn
	reader *bufio.Reader
}

func (f *admissionHTTP) headers(t *testing.T, size int64, key string) *admissionConn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", f.addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(12 * time.Second)); err != nil {
		t.Fatal(err)
	}
	length := fmt.Sprintf("Content-Length: %d", size)
	if size < 0 {
		length = "Transfer-Encoding: chunked"
	}
	c := &admissionConn{conn, bufio.NewReader(conn)}
	c.send(t, "POST "+loopbackEndpoint+" HTTP/1.1\r\nHost: api.example.invalid\r\nAuthorization: Bearer "+key+
		"\r\nContent-Type: application/json\r\nExpect: 100-continue\r\n"+length+"\r\n\r\n")
	return c
}

func (c *admissionConn) send(t *testing.T, body string) {
	t.Helper()
	if _, err := io.WriteString(c, body); err != nil {
		t.Fatal(err)
	}
}

func (c *admissionConn) expect(t *testing.T, status int, code string) {
	t.Helper()
	resp, err := http.ReadResponse(c.reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != status {
		t.Fatalf("HTTP %d, want %d", resp.StatusCode, status)
	}
	if status == 100 {
		return
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if status == 200 {
		if !bytes.Contains(body, []byte(`"content":"x"`)) || !bytes.HasSuffix(body, []byte("data: [DONE]\n\n")) {
			t.Fatal("incomplete SSE response")
		}
	} else if memoryResponseCode(body) != code || (status == 503 && resp.Header.Get("Retry-After") != "1") {
		t.Fatalf("unexpected rejection: %s", body)
	}
}

func (f *admissionHTTP) post(t *testing.T, body string) *admissionConn {
	t.Helper()
	c := f.headers(t, int64(len(body)), f.key)
	c.expect(t, 100, "")
	c.send(t, body)
	return c
}

func TestAdmissionHTTPConcurrentUploads(t *testing.T) {
	f := newAdmissionHTTP(t, 256, nil)
	body, _ := chatPayload(128 << 10)
	conns := make([]*admissionConn, 8)
	for i := range conns {
		size := int64(len(body))
		if i%2 == 1 {
			size = -1
		}
		c := f.headers(t, size, f.key)
		c.expect(t, 100, "")
		if size < 0 {
			c.send(t, fmt.Sprintf("%x\r\n", len(body)))
		}
		c.send(t, body[:1])
		conns[i] = c
	}
	if s := f.limiter.Snapshot(); s.Uploading != 8 || s.Waiting != 0 || s.HeldBytes > 8*(72<<10) {
		t.Fatalf("unjustified concurrency restriction or allocation: %+v", s)
	}
	f.post(t, keepAliveChatBody).expect(t, 200, "")
	for i, c := range conns {
		c.send(t, body[1:])
		if i%2 == 1 {
			c.send(t, "\r\n0\r\n\r\n")
		}
		c.expect(t, 200, "")
	}
	f.check(t, 9, true)
}

const admissionToolChatBody = `{"model":"general-chat","stream":true,"messages":[{"role":"user","content":"test"}],"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]}`

func TestAdmissionHTTPSmallChatInMargin(t *testing.T) {
	f := newAdmissionHTTP(t, 128, nil)
	held, err := f.limiter.Begin(t.Context(), admission.Execute, admission.Plan{Held: 56 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	f.limiter.SetLimit(64)
	if s := f.limiter.Snapshot(); s.State != "high" {
		t.Fatal(s)
	}
	f.post(t, keepAliveChatBody).expect(t, 200, "")
	// Declaring tools on two OpenAI routes should fit the same margin.
	f.post(t, admissionToolChatBody).expect(t, 200, "")
	if s := f.limiter.Snapshot(); s.Waited != 0 || s.Rejected != 0 || s.PeakBytes >= 64*admission.MiB*90/100 {
		t.Fatal("small job crossed protected space", s)
	}
	held.Release()
	f.check(t, 2, true)
}

func TestAdmissionHTTPMixedToolGrowthYieldsThenCompletes(t *testing.T) {
	f := newAdmissionHTTP(t, 128, nil)
	// The primary still speaks OpenAI, but the fallback may buffer arguments.
	if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE providers SET protocol=? WHERE name='p2'", ProtocolAnthropic); err != nil {
		t.Fatal(err)
	}
	held, err := f.limiter.Begin(t.Context(), admission.Execute, admission.Plan{Held: 56 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	f.limiter.SetLimit(64)
	f.post(t, admissionToolChatBody).expect(t, 200, "")
	if s := f.limiter.Snapshot(); s.Waited != 1 || s.WaitMicros < 250000 || s.TimedOut != 0 || s.Rejected != 0 {
		t.Fatal("missing bounded deferral for larger growth", s)
	}
	held.Release()
	f.check(t, 1, true)
}

func TestAdmissionHTTPPressureBeforeRead(t *testing.T) {
	f := newAdmissionHTTP(t, 128, nil)
	l := f.limiter
	block, err := l.Begin(t.Context(), admission.Execute, admission.Plan{Held: 58 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer block.Release()
	l.SetLimit(64)
	f.headers(t, 100, "invalid").expect(t, 401, "invalid_api_key")
	f.headers(t, maxPublicChatRequestBytes+1, f.key).expect(t, 413, "body_too_large")
	c := f.headers(t, int64(len(keepAliveChatBody)), f.key)
	waitMemory(t, func() bool { return l.Snapshot().Waiting == 1 })
	if s := l.Snapshot(); s.Uploading != 0 || s.QueueBytes == 0 || s.State != "high" {
		t.Fatal(s)
	}
	f.check(t, 0, false)
	l.SetLimit(128)
	c.expect(t, 100, "")
	c.send(t, keepAliveChatBody)
	c.expect(t, 200, "")
	l.SetLimit(64)
	f.headers(t, 100, f.key).expect(t, 503, "request_capacity_unavailable")
	if s := l.Snapshot(); s.TimedOut != 1 || s.Rejected != 1 || s.QueueBytes != 0 {
		t.Fatal(s)
	}
	block.Release()
	f.check(t, 1, true)
}

func TestAdmissionHTTPDecodeWaitCancel(t *testing.T) {
	f := newAdmissionHTTP(t, 128, nil)
	l := f.limiter
	block, err := l.Begin(t.Context(), admission.Execute, admission.Plan{Held: 56 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer block.Release()
	body, _ := chatPayload(2 << 20)
	c := f.headers(t, int64(len(body)), f.key)
	c.expect(t, 100, "")
	c.send(t, body[:1])
	l.SetLimit(64)
	c.send(t, body[1:])
	// Growth itself may first yield to smaller work. Observe the later
	// decode wait only after the complete body has been retained.
	waitMemory(t, func() bool {
		s := l.Snapshot()
		return s.Waiting == 1 && s.HeldBytes >= 58<<20 && s.Uploading == 1
	})
	s := l.Snapshot()
	if s.CommittedBytes < 58<<20 || s.CommittedBytes > s.LimitBytes || s.QueueBytes == 0 {
		t.Fatal("lost the retained body", s)
	}
	f.check(t, 0, false)
	c.Close()
	waitMemory(t, func() bool { return l.Snapshot().Canceled == 1 })
	block.Release()
	f.check(t, 0, true)
}

func TestAdmissionHTTPClientDisconnectAndCleanup(t *testing.T) {
	hold := make(chan struct{})
	f := newAdmissionHTTP(t, 128, hold)
	defer close(hold)
	c := f.post(t, keepAliveChatBody)
	waitMemory(t, func() bool { return f.calls.Load() == 1 })
	if s := f.limiter.Snapshot(); s.Executing != 1 || s.Uploading != 0 || s.Decoding != 0 || s.ReservedBytes == 0 {
		t.Fatal(s)
	}
	c.Close()
	waitMemory(t, func() bool { return f.limiter.Snapshot().CommittedBytes == 0 })
	f.check(t, 1, false)
}
