package app

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// Both one-line and fragmented multi-line events must own their payload
// across the next buffered read, including the route selection prelude.
func TestSSEPayloadOwnershipAndJoining(t *testing.T) {
	large := strings.Repeat("x", 96<<10)
	cases := []struct{ raw, event, data string }{
		{": comment\n\nevent: start\r\ndata: first\r\n\r\n", "start", "first"},
		{"data:\ndata: second\ndata\n\n", "", "\nsecond\n"},
		{"data:  spaced\nignored: line\ndata: " + large + "\n\n", "", " spaced\n" + large},
		{"event: eof\n\n", "eof", ""},
		{"data: \n\n", "", ""},
		{"data: last", "", "last"},
	}
	var wire strings.Builder
	for _, tc := range cases {
		wire.WriteString(tc.raw)
	}
	for _, input := range []io.Reader{strings.NewReader(wire.String()), iotest.OneByteReader(strings.NewReader(wire.String())), iotest.DataErrReader(strings.NewReader(wire.String()))} {
		r := NewSSEReader(input)
		var seen [][]byte
		for i, tc := range cases {
			event, data, err := r.Next()
			if err != nil || event != tc.event || string(data) != tc.data {
				t.Fatalf("event %d: type=%q len=%d err=%v", i, event, len(data), err)
			}
			if (tc.event == "eof" && data == nil) || (tc.raw == "data: \n\n" && data != nil) {
				t.Fatal("changed nil/empty SSE semantics")
			}
			seen = append(seen, data)
		}
		if _, _, err := r.Next(); !errors.Is(err, io.EOF) {
			t.Fatalf("EOF: %v", err)
		}
		for i, d := range seen {
			if string(d) != cases[i].data {
				t.Fatalf("event %d was overwritten", i)
			}
		}
	}
	raw := bytes.Repeat([]byte("data:\n"), 10000)
	reader := NewSSEReader(bytes.NewReader(raw))
	_, data, err := reader.Next()
	if err != nil || len(data) != 9999 || bytes.Count(data, []byte{'\n'}) != 9999 {
		t.Fatal("lost empty data lines")
	}
	reader = NewSSEReader(bytes.NewReader(raw))
	reader.max = len(raw) - 1
	if _, _, err = reader.Next(); err == nil {
		t.Fatal("merged payload bypassed wire byte limit")
	}
}
