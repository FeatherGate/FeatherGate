package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const (
	playgroundEnvelopeLimit int64 = 24 << 20
	playgroundDecoderSlack  int64 = 4 << 10
)

// Decode exactly one envelope. Its decoder must be able to finish before
// EOF, including on HTTP/1 connections with an unfinished trailing upload.
type playgroundEnvelopeIO struct {
	request                 *http.Request
	ticket                  *admission.Ticket
	read, capacity, covered int64
	eof                     bool
	denied                  error
}

func (p *playgroundEnvelopeIO) Read(dst []byte) (int, error) {
	// The first buffer is covered by Begin. Thereafter, promise the next
	// growth *before* returning bytes to Decode. Go 1.27 can double a
	// three-quarters-full buffer (old + new <= 4 times input). Go 1.26
	// can double and add 512 with <512 free (<= 3 times input + 2048).
	// A single Decode has no previously consumed values to slide away.
	capacity := p.read + int64(cap(dst))
	n, err := p.request.Body.Read(dst)
	p.read += int64(n)
	p.eof = err == io.EOF
	if n > 0 && (p.read > p.covered || capacity != p.capacity) {
		// Round up so a trickle does not lock the controller on every byte.
		// The decoder may instead finish and copy the RawMessage and strings.
		step := max(playgroundDecoderSlack, capacity/8)
		p.covered = min(playgroundEnvelopeLimit, ((p.read-1)/step+1)*step)
		p.capacity = capacity
		growth := max(4*p.covered-capacity, 3*p.covered) + playgroundDecoderSlack
		plan := admission.Plan{Held: capacity, Growth: growth}
		if p.denied = p.ticket.Update(p.request.Context(), admission.Upload, plan); p.denied != nil {
			// Decode may accept a complete object even with a non-nil error.
			return 0, p.denied
		}
	}
	return n, err
}

func playgroundBodyTooLarge(w http.ResponseWriter) {
	writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
		"error": fmt.Sprintf("request body is too large (limit %d MiB)", playgroundEnvelopeLimit>>20),
	})
}

func decodePlaygroundEnvelope(w http.ResponseWriter, r *http.Request, in *playgroundInput, ticket *admission.Ticket) bool {
	r.Body = http.MaxBytesReader(w, r.Body, playgroundEnvelopeLimit)
	p := &playgroundEnvelopeIO{request: r, ticket: ticket}
	dec := json.NewDecoder(p)
	dec.DisallowUnknownFields()
	err := dec.Decode(in)
	// Prevent net/http from draining a slow HTTP/1 upload before either an
	// error response or the first successful SSE flush.
	if !p.eof && (r.ContentLength < 0 || p.read != r.ContentLength || len(r.TransferEncoding) != 0) {
		closeUnreadUpload(w, r)
	}
	var over *http.MaxBytesError
	switch {
	case p.denied != nil:
		writeMemoryError(w, p.denied)
	case errors.As(err, &over):
		playgroundBodyTooLarge(w)
	case err != nil:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
	default:
		return true
	}
	return false
}

// A JSON array repeats its field name in every generated MIME part. Bound
// both the replay buffer and its capacity, including headers and the final
// boundary. The audio plan covers the decoded input, replay, and the
// upstream request copy.
type playgroundMultipartBody struct {
	data  []byte
	limit int
}

func (b *playgroundMultipartBody) Write(p []byte) (int, error) {
	if len(p) > b.limit-len(b.data) {
		return 0, io.ErrShortBuffer
	}
	if needed := len(b.data) + len(p); needed > cap(b.data) {
		// Avoid doubling a large file just to append its closing boundary.
		next := make([]byte, len(b.data), min(b.limit, max(needed+128, 2*cap(b.data))))
		copy(next, b.data)
		b.data = next
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

func playgroundMultipartError(err error, message string) error {
	if errors.Is(err, io.ErrShortBuffer) {
		return memoryLimitError()
	}
	return transcriptionError("invalid_multipart", message)
}
