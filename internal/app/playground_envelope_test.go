package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

type playgroundReadFunc func([]byte) (int, error)

func (f playgroundReadFunc) Read(p []byte) (int, error) { return f(p) }

func TestPlaygroundEnvelopeDecoderBudget(t *testing.T) {
	// Observe the actual buffer passed by the running Go decoder. The
	// reservation must already cover both buffers when the next read starts.
	for _, chunk := range []int{317, 1 << 22} {
		m := admission.New(admission.Options{LimitMiB: 64, Sampler: func() admission.Sample { return admission.Sample{} }})
		defer m.Close()
		ticket, err := m.Begin(t.Context(), admission.Upload, admission.Plan{Growth: playgroundDecoderSlack})
		if err != nil {
			t.Fatal(err)
		}
		overhead := m.Snapshot().HeldBytes
		const payload = 1 << 20
		body := strings.NewReader(`{"API":"chat","request":{"text":"` + strings.Repeat("x", payload) + `"}} {}`)
		var sent, capacity int64
		src := playgroundReadFunc(func(p []byte) (int, error) {
			current := sent + int64(cap(p))
			if current != capacity {
				if available := m.Snapshot().CommittedBytes - overhead; available < current+capacity {
					t.Fatalf("read at %d: %d bytes available for %d + %d", sent, available, capacity, current)
				}
				capacity = current
			}
			n, err := body.Read(p[:min(len(p), chunk)])
			sent += int64(n)
			return n, err
		})
		r := httptest.NewRequest(http.MethodPost, playgroundAdmissionPath, src)
		r.ContentLength = playgroundEnvelopeLimit
		w := httptest.NewRecorder()
		var in playgroundInput
		if !decodePlaygroundEnvelope(w, r, &in, ticket) || in.API != "chat" || len(in.Request) != payload+len(`{"text":""}`) || !r.Close {
			t.Fatalf("chunk %d: status=%d bytes=%d close=%t", chunk, w.Code, len(in.Request), r.Close)
		}
		if s := m.Snapshot(); s.CommittedBytes-overhead < capacity+int64(cap(in.Request)) || s.PeakBytes > 10*admission.MiB {
			t.Fatalf("unaccounted copy or charged the full declaration: %+v", s)
		}
		ticket.Release()
	}
}

func TestPlaygroundEnvelopeWireLimit(t *testing.T) {
	app, _, _ := loopbackApp(t, http.NotFoundHandler())
	useMemoryLimit(t, app, 256)
	padding := strings.Repeat(" ", int(playgroundEnvelopeLimit))
	for _, extra := range []int{0, 1} {
		src := io.MultiReader(strings.NewReader(padding[:len(padding)-2+extra]), strings.NewReader("{}"))
		r := httptest.NewRequest(http.MethodPost, playgroundAdmissionPath, src)
		w := httptest.NewRecorder()
		app.adminPlayground(w, r)
		if extra == 0 {
			// The exact-limit envelope succeeds and reaches the inner validator.
			if w.Code != 400 || memoryResponseCode(w.Body.Bytes()) != "invalid_json" {
				t.Fatalf("exact limit: HTTP %d %s", w.Code, w.Body)
			}
		} else if w.Code != 413 || strings.TrimSpace(w.Body.String()) != `{"error":"request body is too large (limit 24 MiB)"}` {
			t.Fatalf("chunked oversize: HTTP %d %s", w.Code, w.Body)
		}
		checkPlaygroundIdle(t, app, 0)
	}
}

func TestPlaygroundEnvelopeDenialOnFinalRead(t *testing.T) {
	app, _, _ := loopbackApp(t, http.NotFoundHandler())
	useMemoryLimit(t, app, 1)
	body := strings.NewReader(strings.Repeat(" ", 128<<10) + `{"api":"bad"}`)
	r := httptest.NewRequest(http.MethodPost, playgroundAdmissionPath, playgroundReadFunc(func(p []byte) (int, error) {
		n, err := body.Read(p)
		if body.Len() == 0 {
			return n, io.EOF
		}
		return n, err
	}))
	r.Header.Set("Accept", "text/event-stream")
	w := httptest.NewRecorder()
	app.adminPlayground(w, r)
	if body.Len() != 0 || w.Code != 413 || memoryResponseCode(w.Body.Bytes()) != "request_too_complex" ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("denied final read left %d bytes, HTTP %d %s", body.Len(), w.Code, w.Body)
	}
	checkPlaygroundIdle(t, app, 0)
}
