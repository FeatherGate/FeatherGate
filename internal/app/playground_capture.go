package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const playgroundPreviewBytes = 2 << 20

// The inner response is simulated. Its status is tracked by responseStateWriter
// (Chat) or the native transport. The browser receives only the outer result.
type playgroundCaptureHeaders struct {
	header http.Header
}

func (c *playgroundCaptureHeaders) Header() http.Header {
	if c.header == nil {
		c.header = make(http.Header)
	}
	return c.header
}
func (*playgroundCaptureHeaders) WriteHeader(int) {}
func (*playgroundCaptureHeaders) Flush()          {}

type playgroundNativeCapture struct {
	playgroundCaptureHeaders
	body []byte
}

// The native non-stream transport transfers its one complete body here.
// Ordinary Writer calls must still copy their input.
func (c *playgroundNativeCapture) takeNativeBody(body []byte) { c.body = body }

func (c *playgroundNativeCapture) Write(p []byte) (int, error) {
	c.body = append(c.body, p...)
	return len(p), nil
}

type playgroundStreamCapture struct {
	playgroundCaptureHeaders
	ctx       context.Context
	preview   []byte
	responses *playgroundResponseText
	observed  int
}

func (c *playgroundStreamCapture) Write(p []byte) (int, error) {
	// One byte of lookahead distinguishes an exact fit and lets truncateUTF8
	// find a code point crossing the boundary, even across separate writes.
	const limit = playgroundPreviewBytes + 1
	n := min(len(p), limit-len(c.preview))
	if needed := len(c.preview) + n; needed > cap(c.preview) {
		next := make([]byte, len(c.preview), min(limit, max(needed, 2*cap(c.preview))))
		copy(next, c.preview)
		c.preview = next
	}
	c.preview = append(c.preview, p[:n]...)
	if c.responses != nil {
		c.responses.write(p)
		// Visible deltas can outgrow the bounded wire preview. Account for
		// changes in capacity without taking a ledger lock per token.
		r := c.responses
		held := cap(c.preview) + r.deltas.Cap() + cap(r.completed) + cap(r.partial)
		if c.ctx != nil && held != c.observed {
			c.observed = held
			admission.Observe(c.ctx, int64(held), int64(held))
		}
	}
	return len(p), nil
}

func (c *playgroundStreamCapture) rawSSE() string {
	return truncateUTF8(string(c.preview), playgroundPreviewBytes)
}

// Collect the same individual data lines as the former bufio.Scanner, including
// a final unterminated line. Carry only fragments that span writes. Long lines
// stop text extraction at the old scanner limit, independently of forwarding.
type playgroundResponseText struct {
	partial   []byte
	stopped   bool
	deltas    strings.Builder
	completed json.RawMessage
}

func (c *playgroundResponseText) write(p []byte) {
	for len(p) > 0 && !c.stopped {
		line, rest, found := bytes.Cut(p, []byte{'\n'})
		if len(c.partial)+len(line) >= 8<<20 {
			c.partial = nil
			c.stopped = true
			return
		}
		if !found {
			c.partial = append(c.partial, line...)
			return
		}
		if len(c.partial) > 0 {
			line = append(c.partial, line...)
			c.partial = nil
		}
		c.consume(line)
		p = rest
	}
}

func (c *playgroundResponseText) consume(line []byte) {
	data, found := bytes.CutPrefix(line, []byte("data:"))
	if !found {
		return
	}
	var event struct {
		Type     string          `json:"type"`
		Delta    string          `json:"delta"`
		Response json.RawMessage `json:"response"`
	}
	if json.Unmarshal(bytes.TrimSpace(data), &event) != nil {
		return
	}
	switch event.Type {
	case "response.output_text.delta":
		c.deltas.WriteString(event.Delta)
		if c.deltas.Len() > 0 {
			c.completed = nil
		}
	case "response.completed":
		if c.deltas.Len() == 0 {
			c.completed = event.Response
		}
	}
}

func (c *playgroundResponseText) finish() string {
	if len(c.partial) > 0 {
		c.consume(c.partial)
		c.partial = nil
	}
	if c.deltas.Len() == 0 && len(c.completed) > 0 {
		return responseOutputText(c.completed)
	}
	return c.deltas.String()
}
