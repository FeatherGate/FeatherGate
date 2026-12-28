package app

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

func TestPlaygroundCaptureBoundedWrites(t *testing.T) {
	const limit = 2 << 20
	for _, tail := range []string{"", "a", "🙂", "🙂x", "🙂界", "界🙂a"} {
		first := strings.Repeat("a", limit-4)
		var c playgroundStreamCapture
		_, _ = c.Write([]byte(first))
		for i := range len(tail) {
			if n, err := c.Write([]byte{tail[i]}); err != nil || n != 1 {
				t.Fatal("capture returned a short write")
			}
		}
		if c.rawSSE() != truncateUTF8(first+tail, limit) {
			t.Fatalf("incorrect boundary for %q", tail)
		}
	}
	var c playgroundStreamCapture
	chunk := bytes.Repeat([]byte("a"), 7919)
	for range 4096 {
		if n, err := c.Write(chunk); err != nil || n != len(chunk) {
			t.Fatal("capture rejected bytes beyond the preview")
		}
	}
	if len(c.preview) != limit+1 || cap(c.preview) > limit+1 {
		t.Fatalf("retained len=%d cap=%d", len(c.preview), cap(c.preview))
	}
	if err := http.NewResponseController(&c).Flush(); err != nil {
		t.Fatal(err)
	}
}

func TestPlaygroundCaptureResponseTextFragments(t *testing.T) {
	const delta = `data: {"type":"response.output_text.delta","delta":"🧪"}`
	for _, tc := range []struct{ name, input, want string }{
		{"split-final", ": keep-alive\r\n\r\ndata: bad\n" + delta + "\r\n" + delta, "🧪🧪"},
		{"only-completion", strings.TrimSpace(captureCompleted), "末尾正文"},
		{"avoid-duplicate", delta + "\n" + captureCompleted, "🧪"},
		{"empty-delta", strings.ReplaceAll(delta, "🧪", "") + "\n" + captureCompleted, "末尾正文"},
		{"malformed-delta", `data: {"type":"response.output_text.delta","delta":{}}` + "\n" + captureCompleted, "末尾正文"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for split := 0; split <= len(tc.input); split++ {
				var c playgroundResponseText
				c.write([]byte(tc.input[:split]))
				c.write([]byte(tc.input[split:]))
				if got := c.finish(); got != tc.want {
					t.Fatalf("split %d: got %q want %q", split, got, tc.want)
				}
			}
		})
	}
	line := bytes.Repeat([]byte("x"), 8<<20)
	for _, size := range []int{len(line) - 1, len(line)} {
		var c playgroundResponseText
		c.write([]byte(delta + "\n"))
		c.write(line[:size/2])
		c.write(line[size/2 : size])
		c.write([]byte("\n" + delta + "\n"))
		want := "🧪🧪"
		if size == len(line) {
			want = "🧪"
		}
		if got := c.finish(); got != want {
			t.Fatalf("line length %d: got %q want %q", size, got, want)
		}
	}
}
