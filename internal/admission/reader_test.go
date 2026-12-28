package admission

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

type bodyReaderFunc func([]byte) (int, error)

func (f bodyReaderFunc) Read(p []byte) (int, error) { return f(p) }

func TestReadBodyReservations(t *testing.T) {
	const limit = 64 << 20
	for _, tc := range []struct {
		name           string
		declared, size int64
	}{
		{"tiny", 95, 95},
		{"known128K", 128 << 10, 128 << 10},
		{"known1M", 1 << 20, 1 << 20},
		{"stalled", limit, 1},
		{"overstated", 2 << 20, 300 << 10},
		{"understated", 32 << 10, 300 << 10},
		{"zeroHint", 0, 128 << 10},
		{"largeHint", limit, 5 << 20},
		{"chunkedAtLimit", -1, limit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent, held, allocated int64
			var copying bool
			reserve := func(peak, retained int64) error {
				if copying {
					if peak != held || retained != held {
						t.Fatalf("expected drop to %d, got %d/%d", held, peak, retained)
					}
					copying = false
					return nil
				}
				if peak != held+retained || retained > limit+1 || peak > (96<<20)+3 {
					t.Fatalf("held=%d requested=%d/%d", held, peak, retained)
				}
				factor := int64(2)
				if tc.declared >= sent && tc.declared <= 2<<20 {
					factor = 8
				}
				if retained > max(4<<10, factor*sent) {
					t.Fatalf("reserved %d after receiving %d", retained, sent)
				}
				copying = held > 0
				held = retained
				allocated += retained
				return nil
			}
			source := bodyReaderFunc(func(p []byte) (int, error) {
				if copying || int64(len(p)) != max(1, held-sent-1) {
					t.Fatalf("read %d at %d with reservation %d, copying=%t", len(p), sent, held, copying)
				}
				if sent == tc.size {
					return 0, io.EOF
				}
				n := min(tc.size-sent, int64(len(p)), 1003)
				clear(p[:n])
				sent += n
				return int(n), nil
			})
			r := http.MaxBytesReader(nil, io.NopCloser(source), limit)
			raw, err := ReadBody(t.Context(), r, tc.declared, limit, reserve)
			if err != nil || int64(len(raw)) != tc.size || int64(cap(raw)) != held || copying {
				t.Fatalf("received %d/%d held=%d copying=%t err=%v", len(raw), cap(raw), held, copying, err)
			}
			if tc.declared >= tc.size && held > min(tc.declared+2, max(4<<10, 8*tc.size)) {
				t.Fatalf("retained %d for %d bytes (hint %d)", held, tc.size, tc.declared)
			}
			if tc.declared == tc.size && allocated > tc.size*6/5+1 {
				t.Fatalf("allocated %d for %d bytes", allocated, tc.size)
			}
		})
	}
}

func TestReadBodyLimits(t *testing.T) {
	const limit = 64 << 10
	for _, tc := range []struct {
		name                 string
		declared, size, want int
		tooLarge             bool
	}{
		{"declared", limit + 1, 17, 0, true},
		{"exact", limit, limit, limit, false},
		{"extraByte", limit, limit + 1, limit, true},
		{"chunked", -1, limit + 1, limit, true},
		{"understated", 1, limit + 1, limit, true},
		{"trailingData", 3, limit, limit, false},
		{"short", limit, 5001, 5001, false},
		{"empty", 0, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := bytes.Repeat([]byte("abcdefgh"), (tc.size+7)/8)[:tc.size]
			src := bytes.NewReader(payload)
			r := http.MaxBytesReader(nil, io.NopCloser(src), limit)
			got, err := ReadBody(t.Context(), r, int64(tc.declared), limit, func(_, _ int64) error {
				if tc.declared > limit {
					t.Fatal("reserved a rejected body")
				}
				return nil
			})
			var over *http.MaxBytesError
			if tc.tooLarge && (!errors.As(err, &over) || over.Limit != limit) || !tc.tooLarge && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !bytes.Equal(got, payload[:tc.want]) || tc.declared > limit && src.Len() != tc.size {
				t.Fatalf("got %d bytes, %d left", len(got), src.Len())
			}
		})
	}
}

func TestReadBodyEOFWithinBudget(t *testing.T) {
	for _, tc := range []struct {
		name           string
		declared, size int64
	}{
		{"fullChunk", -1, (16 << 20) + 1},
		{"alsoFilledProbe", -1, (16 << 20) + 2},
		{"shortChunk", -1, 10 << 20},
		{"shortDeclared", 16 << 20, 10 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			left := tc.size
			eof := false
			src := bodyReaderFunc(func(p []byte) (int, error) {
				if left == 0 {
					eof = true
					return 0, io.EOF
				}
				n := min(left, int64(len(p)))
				clear(p[:n])
				left -= n
				return int(n), nil
			})
			got, err := ReadBody(t.Context(), src, tc.declared, 64<<20, func(peak, retained int64) error {
				// Enough space for growth from 8 to 16 MiB, but no further
				// growth or copy to a smaller buffer once input is complete.
				if eof || peak > (24<<20)+4 {
					t.Fatalf("unnecessary reservation %d/%d at EOF=%t", peak, retained, eof)
				}
				return nil
			})
			if err != nil || int64(len(got)) != tc.size || !eof {
				t.Fatalf("got %d bytes, EOF=%t, err=%v", len(got), eof, err)
			}
		})
	}
}

func TestReadBodyProbeData(t *testing.T) {
	denied := errors.New("denied")
	for _, last := range []error{nil, io.EOF, io.ErrUnexpectedEOF} {
		first := true
		src := bodyReaderFunc(func(p []byte) (int, error) {
			if first {
				first = false
				return copy(p, "short"), nil
			}
			if len(p) != 1 {
				t.Fatalf("unexpected probe size %d", len(p))
			}
			return copy(p, "!"), last
		})
		got, err := ReadBody(t.Context(), src, 4, 64, func(peak, retained int64) error {
			if peak > retained {
				return denied
			}
			return nil
		})
		want := last
		if last == nil {
			want = denied
		} else if last == io.EOF {
			want = nil
		}
		if string(got) != "short!" || err != want {
			t.Fatalf("probe with %v: got %q with %v", last, got, err)
		}
	}
}

func TestReadBodyRejectsResize(t *testing.T) {
	denied := errors.New("denied")
	for _, phase := range []string{"initial", "grow", "drop"} {
		t.Run(phase, func(t *testing.T) {
			const hint = 2 << 20
			payload := strings.Repeat("abc", 100<<10)
			src := strings.NewReader(payload)
			var held int64
			reserve := func(peak, retained int64) error {
				switch {
				case held == 0 && phase == "initial",
					retained > held && held > 0 && phase == "grow",
					retained == held && peak == held && phase == "drop":
					return denied
				}
				held = retained
				return nil
			}
			got, err := ReadBody(t.Context(), src, hint, hint, reserve)
			retained := len(payload) - src.Len()
			if phase != "initial" {
				retained--
			} // one lookahead byte requested growth
			if !errors.Is(err, denied) || len(got) != retained || string(got) != payload[:len(got)] || int64(cap(got)) != held {
				t.Fatalf("held=%d received=%d/%d remaining=%d err=%v", held, len(got), cap(got), src.Len(), err)
			}
		})
	}
}

func TestReadBodyFinalRead(t *testing.T) {
	for _, last := range []error{io.EOF, io.ErrUnexpectedEOF, context.Canceled, context.DeadlineExceeded} {
		t.Run(last.Error(), func(t *testing.T) {
			const payload = "final bytes"
			src := bodyReaderFunc(func(p []byte) (int, error) {
				return copy(p, payload), last
			})
			got, err := ReadBody(t.Context(), src, int64(len(payload)-1), 4096, func(_, _ int64) error { return nil })
			if string(got) != payload || (last == io.EOF && err != nil) || (last != io.EOF && err != last) {
				t.Fatalf("got %q with %v", got, err)
			}
		})
	}
}

func TestReadBodyCancellation(t *testing.T) {
	for _, phase := range []string{"before", "waiting", "reading"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if phase == "before" {
				cancel()
			}
			src := bodyReaderFunc(func(p []byte) (int, error) {
				if phase != "reading" {
					t.Fatal("read after cancellation")
				}
				cancel()
				return copy(p, "x"), io.EOF
			})
			got, err := ReadBody(ctx, src, -1, 4096, func(_, _ int64) error {
				if phase == "before" {
					t.Fatal("reserved after cancellation")
				}
				if phase == "waiting" {
					cancel()
				}
				return nil
			})
			if !errors.Is(err, context.Canceled) || phase == "reading" && string(got) != "x" || phase != "reading" && cap(got) != 0 {
				t.Fatalf("got %q cap=%d err=%v", got, cap(got), err)
			}
		})
	}
}

func TestReadBodyErrorAfterHint(t *testing.T) {
	src := io.MultiReader(strings.NewReader("short"), iotest.ErrReader(io.ErrUnexpectedEOF))
	got, err := ReadBody(t.Context(), src, 4, 64, func(_, _ int64) error { return nil })
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(got) != "short" {
		t.Fatalf("got %q with %v", got, err)
	}
}

func TestReadBodyNoProgress(t *testing.T) {
	reads := 0
	src := bodyReaderFunc(func(p []byte) (int, error) {
		reads++
		if reads == 2 {
			return copy(p, "partial"), nil
		}
		if reads > 200 {
			t.Fatal("reader spun on empty reads")
		}
		return 0, nil
	})
	got, err := ReadBody(t.Context(), src, -1, 64, func(_, _ int64) error { return nil })
	if !errors.Is(err, io.ErrNoProgress) || string(got) != "partial" {
		t.Fatalf("got %q with %v", got, err)
	}
}

func TestReadResponseGrowthAndAccounting(t *testing.T) {
	const limit = 32 << 20
	for _, tc := range []struct {
		name       string
		hint, size int64
		terminal   error
	}{
		{"declared", 14 << 20, 14 << 20, io.EOF},
		{"largeDeclarationSmallPrefix", limit, 1024, io.ErrUnexpectedEOF},
		{"truncated", limit, 5 << 20, io.ErrUnexpectedEOF},
		{"chunked", -1, 3 << 20, io.EOF},
		{"understated", 4 << 20, 5 << 20, io.EOF},
		{"terminalError", 3 << 20, 3 << 20, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(Options{LimitMiB: 256, Sampler: func() Sample { return Sample{} }})
			defer m.Close()
			ticket, err := m.Begin(t.Context(), Execute, Plan{})
			if err != nil {
				t.Fatal(err)
			}
			defer ticket.Release()
			var sent, held, allocated int64
			src := bodyReaderFunc(func(p []byte) (int, error) {
				s := m.Snapshot()
				if s.ResponseBytes != held {
					held = s.ResponseBytes
					allocated += held
					factor := int64(4)
					if tc.hint < 0 {
						factor = 2
					}
					if held > max(4<<10, sent*factor) || held > limit+1 {
						t.Fatalf("retained %d after reading %d", held, sent)
					}
				}
				if want := requestBytes + 4*max(tc.hint, held); s.CommittedBytes != want {
					t.Fatalf("recorded %d, want %d", s.CommittedBytes, want)
				}
				n := min(int64(len(p)), tc.size-sent, 32<<10)
				for i := range n {
					p[i] = byte(sent + i)
				}
				sent += n
				if sent == tc.size {
					return int(n), tc.terminal
				}
				return int(n), nil
			})
			got, err := ReadResponse(ticket.Bind(t.Context()), src, tc.hint, limit)
			want := tc.terminal
			if want == io.EOF {
				want = nil
			}
			if err != want || int64(len(got)) != tc.size || held != int64(cap(got)) {
				t.Fatalf("bytes=%d cap=%d held=%d err=%v", len(got), cap(got), held, err)
			}
			for i, b := range got {
				if b != byte(i) {
					t.Fatalf("wrong byte at %d", i)
				}
			}
			if tc.hint == tc.size && allocated > tc.size*14/10 {
				t.Fatalf("allocated %d for %d bytes", allocated, tc.size)
			}
			ticket.Release()
			if s := m.Snapshot(); s.CommittedBytes != 0 || s.ResponseBytes != 0 {
				t.Fatal(s)
			}
		})
	}
}
