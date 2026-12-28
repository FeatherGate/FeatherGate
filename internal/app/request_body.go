package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/FeatherGate/FeatherGate/internal/admission"
)

const defaultRequestBodyTimeoutSeconds = 300

func (s *Server) requestBodyTimeoutSeconds(_ context.Context) int {
	return s.store.runtimeTimeouts().RequestBody
}

// Old clients and exported configurations do not include request_body.
// Preserve the current value rather than resetting it on their next save.
func (s *Server) normalizeRequestBodyTimeout(ctx context.Context, values map[string]int) error {
	if _, exists := values["request_body"]; !exists {
		values["request_body"] = s.requestBodyTimeoutSeconds(ctx)
	}
	if value := values["request_body"]; value < 1 || value > 3600 {
		return errors.New("request_body timeout must be 1..3600 seconds")
	}
	return nil
}

func closeUnreadUpload(w http.ResponseWriter, r *http.Request) {
	if r.ProtoMajor == 1 {
		r.Close = true
		w.Header().Set("Connection", "close")
	}
}

func (s *Server) readPublicUpload(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, *admission.Ticket, bool) {
	raw, ticket, _, ok := s.readPotentialCancel(w, r, limit, nil)
	return raw, ticket, ok
}

const cancelProbeBytes = 1025 // one byte beyond an eligible empty object

// Use an exact buffer. ReadFull would conflate a partial read followed by
// clean EOF with a body that explicitly reported io.ErrUnexpectedEOF.
func readCancelProbe(ctx context.Context, body io.Reader) ([]byte, error) {
	raw := make([]byte, 0, cancelProbeBytes)
	empty := 0
	for len(raw) < cap(raw) {
		if err := ctx.Err(); err != nil {
			return raw, err
		}
		n, err := body.Read(raw[len(raw):cap(raw)])
		raw = raw[:len(raw)+n]
		if err == io.EOF {
			break
		}
		if err != nil {
			return raw, err
		}
		if n == 0 {
			empty++
			if empty >= 100 {
				return raw, io.ErrNoProgress
			}
		} else {
			empty = 0
		}
	}
	return raw, ctx.Err()
}

// The public handlers share one bounded reader. Both socket reads and waits
// for buffer growth obey the upload deadline. Clear it before inference.
// Only the native cancel route may supply the empty-object predicate.
func (s *Server) readPotentialCancel(w http.ResponseWriter, r *http.Request, limit int64, match func([]byte) bool) ([]byte, *admission.Ticket, bool, bool) {
	if r.ContentLength > limit {
		closeUnreadUpload(w, r)
		writeAPIError(w, requestBodyAPIError(&http.MaxBytesError{Limit: limit}))
		return nil, nil, false, false
	}
	control := admission.Plan{Growth: 256 << 10}
	phase, plan := admission.Upload, admission.Plan{}
	if match != nil {
		// A stalled probe must leave room for already verified cancellations.
		phase, plan = admission.CancelProbe, admission.Plan{Held: cancelProbeBytes}
		if r.Body == http.NoBody && r.ContentLength == 0 {
			phase, plan = admission.Cancel, control
		}
	}
	ticket, err := s.memory.Begin(r.Context(), phase, plan)
	if err != nil {
		closeUnreadUpload(w, r)
		writeMemoryError(w, err)
		return nil, nil, false, false
	}

	if phase == admission.Cancel {
		return nil, ticket, true, true
	}
	started := time.Now()
	seconds := s.requestBodyTimeoutSeconds(r.Context())
	deadline := started.Add(time.Duration(seconds) * time.Second)
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		ticket.Release()
		closeUnreadUpload(w, r)
		writeAPIError(w, &APIError{Status: 500, Type: "server_error", Code: "request_body_deadline_error", Message: "unable to configure request body timeout"})
		return nil, nil, false, false
	}
	defer controller.SetReadDeadline(time.Time{})
	ctx, stop := context.WithDeadline(r.Context(), deadline)
	defer stop()
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	var source io.Reader = r.Body
	var raw []byte
	if phase == admission.CancelProbe {
		raw, err = readCancelProbe(ctx, source)
		if err == nil {
			ticket.Release()
			if len(raw) < cancelProbeBytes {
				if match(raw) {
					ticket, err = s.memory.Begin(ctx, admission.Cancel, control)
					if err != nil {
						writeMemoryError(w, err)
						return nil, nil, false, false
					}
					return raw, ticket, true, true
				}
				b := bytes.TrimSpace(raw)
				if !json.Valid(raw) || len(b) == 0 || b[0] != '{' {
					writeAPIError(w, &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_json", Message: "request must be a JSON object"})
					return nil, nil, false, false
				}
			}
			// Replay only the bounded prefix. Remaining socket reads and
			// any capacity wait share the original upload deadline.
			source = io.MultiReader(bytes.NewReader(raw), source)
			ticket, err = s.memory.Begin(ctx, admission.Upload, admission.Plan{})
		}
	}
	if err == nil {
		raw, err = ticket.Read(ctx, source, r.ContentLength, limit)
	}
	if err == nil {
		return raw, ticket, false, true
	}
	if ticket != nil {
		ticket.Release()
	}
	closeUnreadUpload(w, r)
	if errors.Is(err, admission.ErrBusy) || errors.Is(err, admission.ErrTooLarge) {
		writeMemoryError(w, err)
		return nil, nil, false, false
	}
	apiErr := requestBodyAPIError(err)
	if apiErr.Status == http.StatusRequestTimeout {
		w.Header().Set("Retry-After", "1")
	}
	s.logf("upload failed code=%s retained_bytes=%d declared_bytes=%d elapsed_ms=%d timeout_seconds=%d", apiErr.Code, len(raw), r.ContentLength, time.Since(started).Milliseconds(), seconds)
	writeAPIError(w, apiErr)
	return nil, nil, false, false
}

func requestBodyAPIError(err error) *APIError {
	var sizeErr *http.MaxBytesError
	var netErr net.Error
	switch {
	case errors.As(err, &sizeErr):
		return &APIError{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error", Code: "body_too_large", Message: fmt.Sprintf("request body is too large (limit %d bytes)", sizeErr.Limit)}
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		return &APIError{Status: http.StatusRequestTimeout, Type: "timeout_error", Code: "request_body_timeout", Message: "request body upload timed out; retry the request"}
	case errors.Is(err, context.Canceled):
		return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "request_body_canceled", Message: "request body upload was canceled"}
	default:
		return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "request_body_read_error", Message: "request body could not be read completely"}
	}
}
