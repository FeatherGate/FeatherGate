package app

import (
	"context"
	"sync/atomic"
	"time"
)

// SQLite already permits only one writer. Queue request-log writes before
// borrowing a connection so readers can still authenticate and resolve routes.
// Never hold this across upstream I/O, reporting queries or maintenance.
// Waits use the caller's context and are separate from inference admission.
type requestLogWriter struct {
	busy   chan struct{}
	waits  atomic.Uint64
	waitNS atomic.Uint64
}

func (w *requestLogWriter) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case w.busy <- struct{}{}:
	default:
		start := time.Now()
		w.waits.Add(1)
		defer func() { w.waitNS.Add(uint64(time.Since(start))) }()
		select {
		case w.busy <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// Cancellation and the previous commit can race.
	if err := ctx.Err(); err != nil {
		w.release()
		return err
	}
	return nil
}

func (w *requestLogWriter) release() { <-w.busy }
