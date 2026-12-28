package admission

import (
	"context"
	"time"
)

const (
	priorityAfter    = maxWait / 8
	upgradeWaitBytes = 4 << 10
)

func (t *Ticket) hasPriority() bool {
	waited := t.waited
	if t.pending != nil {
		waited += time.Since(t.pending.start)
	}
	return waited >= priorityAfter
}

type waiter struct {
	t              *Ticket
	ctx            context.Context
	plan           Plan
	phase          Phase
	cost           int64
	start, expires time.Time
	ready          chan struct{}
	gcTried        bool
	err            error
}

func (m *Manager) reject(err error) error {
	switch err {
	case ErrTooLarge:
		m.stats.TooLarge++
	case ErrBusy:
		m.stats.Rejected++
	default:
		m.stats.Canceled++
	}
	return err
}

func (t *Ticket) valid(phase Phase, p Plan) error {
	if t.closed || t.m.closed || phase < Upload || phase > CancelProbe || phase < t.phase ||
		t.phase >= Cancel || phase >= Cancel && t.phase != 0 {
		return context.Canceled
	}
	if p.Held < 0 || p.Growth < 0 {
		return ErrTooLarge
	}
	if plus(p.Held, p.Growth) > t.m.single() && plus(p.Held, p.Growth) > t.plan.Held+t.plan.Growth {
		return ErrTooLarge
	}
	return nil
}

// Update may wait for additional bytes. While waiting, the stage and total
// commitment stay in force. Materialized decoder objects can move from
// growth to held bytes. Release the original ticket even on failure.
func (t *Ticket) Update(ctx context.Context, phase Phase, p Plan) error {
	m := t.m
	start := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.pending != nil {
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return m.reject(err)
	}
	p.Held = plus(p.Held, requestBytes)
	if err := t.valid(phase, p); err != nil {
		return m.reject(err)
	}
	// In-progress requests must be able to return credits even behind a
	// protected waiter. Empty cancellation doesn't compete with inference.
	more := p.Held+p.Growth > t.plan.Held+t.plan.Growth
	// Every release, pressure sample and limit change already dispatches.
	// New demand alone cannot make a blocked waiter fit. Avoid rescanning
	// the whole queue under the mutex on every arrival.
	protected := len(m.queue) > 0 && m.queue[0].t.hasPriority()
	if (!more || phase >= Cancel || t.phase != 0 || !protected) && m.fits(t, phase, p) {
		t.grant(phase, p)
		if !more || phase == Execute {
			m.dispatch()
		}
		return nil
	}
	cost := requestBytes
	if t.phase != 0 {
		cost = upgradeWaitBytes
	} // the connection was already charged
	if phase >= Cancel || t.waited >= maxWait || cost > min(m.queueBudget()-m.stats.QueueBytes, m.remaining()) {
		return m.reject(ErrBusy)
	}
	// The decoder has materialized part of its reservation already. If
	// executing needs more space, report the retained portion as held
	// while waiting. Otherwise samples count it both in RSS and in future
	// growth, and can block the only job able to make progress.
	if t.phase == Decode && phase == Execute && p.Held > t.plan.Held {
		converted := min(t.plan.Growth, p.Held-t.plan.Held)
		if converted > 0 {
			t.apply(Decode, Plan{Held: t.plan.Held + converted, Growth: t.plan.Growth - converted})
		}
	}
	w := &waiter{t: t, phase: phase, plan: p, ctx: ctx, cost: cost, ready: make(chan struct{}),
		start: start, expires: start.Add(maxWait - t.waited)}
	t.pending = w
	m.queue = append(m.queue, w)
	m.stats.QueueBytes += cost
	m.stats.PeakWaiting = max(m.stats.PeakWaiting, len(m.queue))
	m.stats.PeakBytes = max(m.stats.PeakBytes, m.stats.HeldBytes+m.stats.ReservedBytes+m.stats.QueueBytes)
	m.reassess()
	m.mu.Unlock()

	timer := time.NewTimer(time.Until(w.expires))
	var wake error
	select {
	case <-ctx.Done():
		wake = ctx.Err()
	case <-timer.C:
		wake = ErrBusy
	case <-w.ready:
	}
	timer.Stop()
	m.mu.Lock()
	if t.pending == w {
		for i, item := range m.queue {
			if item == w {
				m.finish(i, wake)
				break
			}
		}
		m.dispatch()
	}
	if w.err != nil {
		return w.err
	}
	if t.closed {
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		t.release()
		m.dispatch()
		return m.reject(err)
	}
	return nil
}

func (w *waiter) check() error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(w.expires) {
		return ErrBusy
	}
	return w.t.valid(w.phase, w.plan)
}

func (m *Manager) finish(i int, err error) {
	w := m.queue[i]
	m.stats.QueueBytes -= w.cost
	copy(m.queue[i:], m.queue[i+1:])
	m.queue[len(m.queue)-1] = nil
	m.queue = m.queue[:len(m.queue)-1]
	elapsed := time.Since(w.start)
	w.t.waited += elapsed
	w.t.pending = nil
	m.stats.Waited++
	us := uint64(elapsed.Microseconds())
	m.stats.WaitMicros += us
	m.stats.MaxWaitMicros = max(m.stats.MaxWaitMicros, us)
	w.err = err
	if err == nil {
		w.t.grant(w.phase, w.plan)
	} else {
		if err == ErrBusy {
			m.stats.TimedOut++
		}
		m.reject(err)
		m.reassess()
	}
	close(w.ready)
}

// An older stalled waiter eventually keeps newly freed space for itself.
// Uploads already holding data must still be able to finish and release it.
// No broadcast, background retry loop per request, or timer reset on wakeup.
func (m *Manager) dispatch() {
	for i := 0; i < len(m.queue); {
		if err := m.queue[i].check(); err != nil {
			m.finish(i, err)
			continue
		}
		i++
	}
	for len(m.queue) > 0 && m.grantReady() {
		// Each repeat follows at least one removal. Coalesce all returned
		// credits in a pass instead of rescanning after every grant.
	}
}

// A later ticket can leave preparation, or grow by less than the cost of
// its wait. In either case a previously blocked request may fit now.
func (m *Manager) grantReady() bool {
	protected, again := false, false
	for i := 0; i < len(m.queue); {
		w := m.queue[i]
		m.stats.QueueBytes -= w.cost
		fits := (!protected || w.t.phase != 0) && m.fits(w.t, w.phase, w.plan)
		m.stats.QueueBytes += w.cost
		if fits {
			if err := w.check(); err != nil {
				m.finish(i, err)
				again = again || i > 0
				continue
			}
			again = again || (i > 0 && w.t.phase != 0)
			m.finish(i, nil)
			continue
		}
		if w.t.hasPriority() {
			protected = true
		}
		i++
	}
	return again
}
