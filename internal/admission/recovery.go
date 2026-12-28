package admission

import "time"

// Once requests stop allocating, the runtime may have no reason to start
// another cycle. A queued request can then wait for garbage until it expires.
type recovery struct {
	collect  func()
	last     time.Time
	finished uint64
	tried    bool
}

// Called by the sampler after normal dispatch. Try once per blocked
// candidate, and only after a completion or an empty queue since the
// previous attempt. A hypothetical lower bound can request a measurement
// only. Grants always use a real post-collection sample.
func (m *Manager) shouldCollect(collected bool) bool {
	r := &m.recovery
	if len(m.queue) == 0 {
		r.tried = false
		return false
	}
	finished := m.stats.Admitted - uint64(m.stats.Active)
	if r.collect == nil || collected || r.tried && r.finished == finished ||
		time.Since(r.last) < maxWait/4 || time.Since(m.queue[0].start) < samplePeriod/2 {
		return false
	}
	working := m.working()
	if m.obs.HeapObjects < MiB || working <= m.idle+m.stats.HeldBytes {
		return false
	}
	// Even collecting every object cannot free an admission reservation or
	// remove external pressure. Exclude those stalls, including credit limits.
	best := max(0, m.obs.inUse()-m.obs.HeapObjects)
	level := m.level.next(m.pressureAt(best, 0, 0, 0))
	if level == critical {
		return false
	}
	protected := false
	for _, w := range m.queue {
		if !protected || w.t.phase != 0 {
			m.stats.QueueBytes -= w.cost
			// A brief turn given to smaller work does not need a forced GC.
			fits := m.evaluate(w.t, w.phase, w.plan, best, level) == grantNow &&
				m.evaluate(w.t, w.phase, w.plan, working, m.level) == insufficient
			m.stats.QueueBytes += w.cost
			if fits && w.check() == nil {
				if w.gcTried {
					return false
				}
				w.gcTried = true
				r.finished, r.tried = finished, true
				return true
			}
		}
		if w.t.hasPriority() {
			protected = true
		}
	}
	return false
}
