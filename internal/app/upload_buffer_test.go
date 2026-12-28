package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

func TestUploadBufferLengthHints(t *testing.T) {
	const maxHint = 2 << 20
	for _, tc := range []struct {
		name           string
		declared, size int
	}{
		{"unknown", -1, 128 << 10},
		{"zero", 0, 128 << 10},
		{"small", (32 << 10) - 1, (32 << 10) - 1},
		{"lower", 32 << 10, 32 << 10},
		{"regular", (1 << 20) + 80, (1 << 20) + 80},
		{"upper", maxHint, maxHint},
		{"large", maxHint + 1, maxHint + 1},
		{"under", 32 << 10, 128 << 10},
		{"over", maxHint, 300 << 10},
		{"stalled", maxHint, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := bytes.Repeat([]byte("abcdefgh"), (tc.size+7)/8)[:tc.size]
			// An honest declaration can land exactly on the hard limit.
			body := http.MaxBytesReader(nil, io.NopCloser(bytes.NewReader(want)), int64(max(tc.declared, tc.size)))
			got, err := admission.ReadBody(t.Context(), body, int64(tc.declared), int64(max(tc.declared, tc.size)), func(int64, int64) error { return nil })
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("received %d/%d bytes: %v", len(got), tc.size, err)
			}
			if tc.declared > tc.size && cap(got) > min(tc.declared+2, max(4<<10, 8*tc.size)) {
				t.Fatal("inflated declaration caused unchecked allocation")
			}
			if tc.declared == tc.size && cap(got) > len(got)+2 {
				t.Fatalf("retained %d bytes for %d-byte body", cap(got), len(got))
			}
		})
	}
}

// An empty or slowly trickling client cannot claim the entire declared body.
type uploadGrowthProbe struct {
	t               *testing.T
	remaining, sent int
}

func (p *uploadGrowthProbe) Read(dst []byte) (int, error) {
	if size := len(dst) + p.sent; size > max(4<<10, 8*p.sent) {
		p.t.Fatalf("reserved %d bytes after %d received", size, p.sent)
	}
	n := min(1003, len(dst), p.remaining)
	p.sent += n
	p.remaining -= n
	if p.remaining == 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

func TestUploadBufferGrowthAndFinalError(t *testing.T) {
	const size = 2 << 20
	r := &uploadGrowthProbe{t: t, remaining: size}
	got, err := admission.ReadBody(t.Context(), r, size, size, func(int64, int64) error { return nil })
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(got) != size {
		t.Fatalf("lost last read or its error: bytes=%d err=%v", len(got), err)
	}
}

func TestUploadBufferFailures(t *testing.T) {
	s := testServer(t, testStore(t))
	const limit = 64 << 10
	for _, tc := range []struct {
		name             string
		declared, actual int
		err              error
		status           int
		code             string
	}{
		{"declared", limit + 1, 1, context.Canceled, 413, "body_too_large"},
		{"extra-byte", limit, limit + 1, nil, 413, "body_too_large"},
		{"understated", 32 << 10, limit + 1, nil, 413, "body_too_large"},
		{"chunked", -1, limit + 1, nil, 413, "body_too_large"},
		{"truncated", limit, limit - 1, io.ErrUnexpectedEOF, 400, "request_body_read_error"},
		{"probe-error", limit, limit, io.ErrUnexpectedEOF, 400, "request_body_read_error"},
		{"later-timeout", 32 << 10, limit, context.DeadlineExceeded, 408, "request_body_timeout"},
		{"canceled", limit, 1, context.Canceled, 400, "request_body_canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := strings.NewReader(strings.Repeat("z", tc.actual))
			var stream io.Reader = source
			if tc.err != nil {
				stream = io.MultiReader(source, iotest.ErrReader(tc.err))
			}
			r := httptest.NewRequest(http.MethodPost, "/", stream)
			r.ContentLength = int64(tc.declared)
			w := httptest.NewRecorder()
			got, ticket, ok := s.readPublicUpload(w, r, limit)
			if ticket != nil {
				ticket.Release()
			}
			if ok || got != nil || w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || !r.Close || w.Header().Get("Connection") != "close" {
				t.Fatalf("accepted=%t status=%d close=%t response=%s", ok, w.Code, r.Close, w.Body)
			}
			if tc.status == 408 && w.Header().Get("Retry-After") != "1" {
				t.Fatal("missing retry delay")
			}
			if tc.declared > limit && source.Len() != tc.actual {
				t.Fatal("read an oversized declared body")
			}
		})
	}
}

func BenchmarkUploadBuffer(b *testing.B) {
	for _, size := range []struct {
		name string
		n    int
	}{{"128KiB", 128 << 10}, {"1MiB", 1 << 20}} {
		body, _ := chatPayload(size.n)
		for _, mode := range []string{"ReadAll", "Hint"} {
			b.Run(size.name+"/"+mode, func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				for b.Loop() {
					r := http.MaxBytesReader(nil, io.NopCloser(strings.NewReader(body)), maxPublicChatRequestBytes)
					var got []byte
					var err error
					if mode == "Hint" {
						got, err = admission.ReadBody(b.Context(), r, int64(len(body)), maxPublicChatRequestBytes, func(int64, int64) error { return nil })
					} else {
						got, err = io.ReadAll(r)
					}
					if err != nil || len(got) != len(body) {
						b.Fatalf("received %d bytes: %v", len(got), err)
					}
				}
			})
		}
	}
}
