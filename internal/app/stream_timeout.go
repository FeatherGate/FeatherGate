package app

import (
	"context"
	"errors"
	"sync"
	"time"
)

// streamWatchdog owns the attempt's clearable phase deadline. Only semantic
// progress resets idle. A confirmed finish may start the idle phase when
// no tokens were generated. Gateway and client keepalives are ignored.
// Timer callbacks and progress serialize under mu so an obsolete callback cannot
// cancel an attempt after a newer progress event has extended its deadline.
type streamWatchdog struct {
	mu               sync.Mutex
	ctx              context.Context
	cancel           context.CancelCauseFunc
	phase            *time.Timer
	generation       uint64
	stopped, expired bool
	idle             time.Duration
	first, last      time.Time
	events           int
}

func newStreamWatchdog(ctx context.Context, cancel context.CancelCauseFunc, idle time.Duration) *streamWatchdog {
	return &streamWatchdog{ctx: ctx, cancel: cancel, idle: idle}
}

func (w *streamWatchdog) armLocked(budget time.Duration, cause error) {
	if w.stopped || w.expired {
		return
	}
	if w.phase != nil {
		w.phase.Stop()
	}
	w.generation++
	if budget <= 0 {
		return
	}
	window := timeoutWindow{time.Now(), budget}
	if deadline, ok := w.ctx.Deadline(); ok && !window.start.Add(budget).Before(deadline) {
		return
	}
	generation := w.generation
	w.phase = time.AfterFunc(budget, func() {
		w.mu.Lock()
		if w.stopped || w.expired || generation != w.generation {
			w.mu.Unlock()
			return
		}
		w.expired = true
		w.cancel(&phaseTimeout{cause, window})
		w.mu.Unlock()
	})
}

func (w *streamWatchdog) headersPending(budget time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.armLocked(budget, errUpstreamFailoverTimeout)
}

// A billed response can end without producing a visible token. Once the
// provider has finished, wait for its tail under the idle deadline, without
// fabricating progress or extending an already running idle timer.
func (w *streamWatchdog) awaitTerminal() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.events == 0 && w.ctx.Err() == nil {
		w.armLocked(w.idle, errUpstreamIdleTimeout)
	}
}

func (w *streamWatchdog) hasProgress() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.events > 0
}

func (w *streamWatchdog) progress() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || w.expired || w.ctx.Err() != nil {
		return
	}
	now := time.Now()
	if w.first.IsZero() {
		w.first = now
	}
	w.last = now
	w.events++
	w.armLocked(w.idle, errUpstreamIdleTimeout)
}

// stop also snapshots aggregate timestamps. No provider text or tool arguments
// are retained by the callback, and no decoder state is read by timer goroutines.
func (w *streamWatchdog) stop(a *AttemptLog, started time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	if w.phase != nil {
		w.phase.Stop()
	}
	d := ensureDiagnostics(a)
	if d.Stream == nil {
		d.Stream = &StreamEvidence{}
	}
	d.Stream.IdleTimeoutMS = w.idle.Milliseconds()
	d.Stream.ProgressEvents = w.events
	if !w.first.IsZero() {
		first, last := max(int64(0), w.first.Sub(started).Milliseconds()), max(int64(0), w.last.Sub(started).Milliseconds())
		d.Stream.ProgressFirstMS, d.Stream.ProgressLastMS = &first, &last
	}
}

func streamBudgetExpired(ctx context.Context) bool {
	cause := context.Cause(ctx)
	return errors.Is(cause, errUpstreamIdleTimeout) || errors.Is(cause, errUpstreamMaxDurationTimeout)
}

func streamReadError(ctx context.Context, err error) error {
	if ctx.Err() == nil {
		return err
	}
	// A decoded rejection or malformed provider frame is direct evidence. Keep
	// it if cancellation races the return from Next. EOF/missing-terminal/read
	// errors, however, can be caused by our body closer and need its real cause.
	var provider *providerStreamError
	if errors.As(err, &provider) {
		return err
	}
	var protocol *protocolDiagnosticError
	if errors.As(err, &protocol) && protocol.code != "upstream_missing_terminal" && protocol.code != "upstream_incomplete_response" && protocol.code != "upstream_read_failed" {
		return err
	}
	return context.Cause(ctx)
}
