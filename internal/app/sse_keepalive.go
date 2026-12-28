package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const publicSSEKeepAliveInterval = 10 * time.Second
const publicSSEWriteTimeout = 15 * time.Second

// startSSE is the single header initialization path for native, synthesized and
// keep-alive output. A public writer owns the header map under its write lock.
func startSSE(w http.ResponseWriter) {
	if starter, ok := w.(interface{ StartSSE() }); ok {
		starter.StartSSE()
		return
	}
	setSSEHeaders(w.Header())
	w.WriteHeader(http.StatusOK)
}

func setSSEHeaders(header http.Header) {
	header.Set("Content-Type", "text/event-stream; charset=utf-8")
	header.Set("Cache-Control", "no-store, no-transform")
	header.Set("X-Accel-Buffering", "no")
}

// sseKeepAliveWriter commits nothing until the first interval expires or real
// SSE output starts, preserving the ordinary JSON status for fast failures.
// Comments are transport activity only; they never enter model timing/usage.
type sseKeepAliveWriter struct {
	http.ResponseWriter
	ctx          context.Context
	parentCtx    context.Context
	cancel       context.CancelFunc
	mu           sync.Mutex
	started      bool
	terminal     bool
	err          error
	stop         chan struct{}
	done         chan struct{}
	stopOnce     sync.Once
	inFlight     atomic.Bool
	writeTimeout time.Duration
}

func newSSEKeepAliveWriter(ctx, parentCtx context.Context, cancel context.CancelFunc, w http.ResponseWriter, interval time.Duration) *sseKeepAliveWriter {
	if interval <= 0 {
		interval = publicSSEKeepAliveInterval
	}
	writer := &sseKeepAliveWriter{ResponseWriter: w, ctx: ctx, parentCtx: parentCtx, cancel: cancel, stop: make(chan struct{}), done: make(chan struct{}), writeTimeout: publicSSEWriteTimeout}
	go writer.keepAlive(interval)
	return writer
}

func (w *sseKeepAliveWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *sseKeepAliveWriter) StartSSE() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.startLocked()
}

func (w *sseKeepAliveWriter) startLocked() {
	if !w.started {
		setSSEHeaders(w.ResponseWriter.Header())
		w.ResponseWriter.WriteHeader(http.StatusOK)
		w.started = true
	}
}

func (w *sseKeepAliveWriter) WriteHeader(status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.started {
		w.ResponseWriter.WriteHeader(status)
		if status >= 200 {
			w.started = true
		}
	}
}

func (w *sseKeepAliveWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	w.startLocked()
	if terminalSSEFrame(data) {
		w.terminal = true
	}
	if err := w.beginWriteLocked(false); err != nil {
		return 0, err
	}
	n, err := w.ResponseWriter.Write(data)
	w.endWriteLocked()
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	w.failLocked(err)
	if err != nil {
		return n, w.err
	}
	return n, nil
}

func terminalSSEFrame(data []byte) bool {
	data = bytes.TrimSpace(data)
	if !bytes.HasPrefix(data, []byte("data:")) {
		return false
	}
	payload := bytes.TrimSpace(bytes.TrimPrefix(data, []byte("data:")))
	if bytes.Equal(payload, []byte("[DONE]")) {
		return true
	}
	if !bytes.Contains(payload, []byte(`"error"`)) {
		return false
	}
	var event map[string]json.RawMessage
	if json.Unmarshal(payload, &event) != nil {
		return false
	}
	return hasProviderError(event["error"])
}

func (w *sseKeepAliveWriter) FlushError() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	if err := w.ctx.Err(); err != nil {
		return err
	}
	w.startLocked()
	if err := w.beginWriteLocked(false); err != nil {
		return err
	}
	err := http.NewResponseController(w.ResponseWriter).Flush()
	w.endWriteLocked()
	w.failLocked(err)
	return w.err
}

func (w *sseKeepAliveWriter) Flush() { _ = w.FlushError() }

func (w *sseKeepAliveWriter) failLocked(err error) {
	if err != nil && w.err == nil {
		// Classify using the original downstream context before our cancellation
		// stops the provider. That cancellation is cleanup, not error evidence.
		w.err = classifyDiagnostic(w.parentCtx, nil, err, "downstream_write")
		w.cancel()
	}
}

func (w *sseKeepAliveWriter) beginWriteLocked(heartbeat bool) error {
	controller := http.NewResponseController(w.ResponseWriter)
	if err := controller.SetWriteDeadline(time.Now().Add(w.writeTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.failLocked(err)
		return w.err
	}
	w.inFlight.Store(true)
	if heartbeat {
		// Close may have raced the deadline setup. Check again after publishing
		// the operation so it cannot miss or have its interrupt overwritten.
		select {
		case <-w.stop:
			_ = controller.SetWriteDeadline(time.Now())
		default:
		}
	}
	return nil
}

func (w *sseKeepAliveWriter) endWriteLocked() {
	w.inFlight.Store(false)
	// Each subsequent write receives a fresh deadline, including the terminal
	// error emitted after Close. Do not leave an expired deadline behind.
	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Time{})
}

func (w *sseKeepAliveWriter) keepAlive(interval time.Duration) {
	defer close(w.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-w.ctx.Done():
			return
		case <-ticker.C:
			w.mu.Lock()
			select {
			case <-w.stop:
				w.mu.Unlock()
				return
			default:
			}
			if w.terminal || w.err != nil || w.ctx.Err() != nil {
				w.mu.Unlock()
				return
			}
			w.startLocked()
			err := w.beginWriteLocked(true)
			if err != nil {
				w.mu.Unlock()
				return
			}
			n, err := io.WriteString(w.ResponseWriter, ": keep-alive\n\n")
			if err == nil && n != len(": keep-alive\n\n") {
				err = io.ErrShortWrite
			}
			if err == nil {
				err = http.NewResponseController(w.ResponseWriter).Flush()
			}
			w.endWriteLocked()
			w.failLocked(err)
			w.mu.Unlock()
		}
	}
}

// Close joins the goroutine before the caller inspects response state or writes
// a final JSON/SSE error. It does not cancel a successfully completed request.
func (w *sseKeepAliveWriter) Close() {
	w.stopOnce.Do(func() {
		close(w.stop)
		// Deadline interruption deliberately bypasses mu: a slow socket can be
		// blocked inside Write/Flush while holding it. The response controller
		// reaches the network writer through responseStateWriter.Unwrap.
		if w.inFlight.Load() {
			_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now())
		}
	})
	<-w.done
}

func (w *sseKeepAliveWriter) state() (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.started, w.err
}

func writeSSEAPIError(w http.ResponseWriter, err error) error {
	code := safeClientError(err)
	fields := map[string]any{
		"type": "upstream_error", "code": code, "message": "upstream request failed",
	}
	if api := timeoutAPIError(err); api != nil {
		if api.Timeout != nil {
			fields["message"] = api.Message
		}
		addUpstreamErrorFields(fields, api)
	}
	payload, marshalErr := json.Marshal(map[string]any{"error": fields})
	if marshalErr != nil {
		return marshalErr
	}
	if _, err = w.Write(append(append([]byte("data: "), payload...), '\n', '\n')); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}

// Chat and native Responses emit one terminal gateway event after a timeout
// interrupts an already committed stream.
func writeCommittedTimeout(w http.ResponseWriter, err error, attempt *AttemptLog) error {
	api := timeoutAPIError(err)
	if api == nil || (api.Timeout == nil && api.LastFailure == nil) {
		return nil
	}
	fields := map[string]any{"type": api.Type, "code": api.Code, "message": api.Message}
	addUpstreamErrorFields(fields, api)
	failure := api.Timeout
	if failure == nil {
		failure = api.LastFailure
	}
	// Preserve interruption evidence alongside the request's final public code.
	// A single frame avoids making clients choose between two terminal errors.
	fields["timeout_stage"], fields["waited_ms"] = failure.TimeoutStage, failure.WaitedMS
	if failure.BudgetMS > 0 {
		fields["budget_ms"] = failure.BudgetMS
	}
	if attempt != nil && attempt.Diagnostics != nil {
		fields["reason"] = attempt.Diagnostics.ErrorCode
	}
	payload, marshalErr := json.Marshal(map[string]any{"event": "stream_interrupted", "error": fields})
	if marshalErr != nil {
		return marshalErr
	}
	if _, writeErr := w.Write(append(append([]byte("data: "), payload...), '\n', '\n')); writeErr != nil {
		return writeErr
	}
	return http.NewResponseController(w).Flush()
}
