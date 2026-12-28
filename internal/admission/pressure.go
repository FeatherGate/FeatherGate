package admission

import "time"

// Only the current pressure has hysteresis. Checking a hypothetical large
// request must never put an idle gateway into a lasting high-pressure state.
type pressureLevel uint8

const (
	normal pressureLevel = iota
	elevated
	high
	critical
)

func (l pressureLevel) String() string {
	return [...]string{"normal", "elevated", "high", "critical"}[l]
}

func (s Sample) inUse() int64 {
	physical := max(s.GoBytes, s.RSS)
	reusable := min(max(0, s.HeapFree), s.GoBytes)
	return max(0, physical-reusable)
}

// A freed span is reusable before the OS sees an RSS drop. Heap objects
// allocated since the last mark are *not* all garbage. Discount only the
// overlap with retired charges and never below the last live mark.
func (m *Manager) working() int64 {
	s := m.obs
	retiring := min(m.retired, max(0, s.HeapObjects-s.HeapLive))
	return max(0, s.inUse()-retiring)
}

func pressureBand(total int64) int64 {
	return max(1, min(total/10, 512*MiB))
}

// Pressure approaches 100% as the host or any enclosing group runs out
// of headroom. An unknown available-memory reading contributes nothing.
func environment(total, available, future int64) float64 {
	left := available - future
	if left <= 0 {
		return 100
	}
	band := pressureBand(total)
	return max(0, 100-30*float64(left)/float64(band))
}

// The ledger covers *all* retained bytes. To avoid counting the same buffers
// a second time in RSS, use the larger of the ledger plus idle footprint and
// the sampled working set plus acquisitions not yet observed. Growth is an
// additional commitment in either case. All arguments are signed changes.
func (m *Manager) pressure(dHeld, dGrowth, dFresh int64) float64 {
	return m.pressureAt(m.working(), dHeld, dGrowth, dFresh)
}

func (m *Manager) pressureAt(working, dHeld, dGrowth, dFresh int64) float64 {
	process, external := m.projected(working, dHeld, dGrowth, dFresh)
	return max(process, external)
}

// Keep the components until the grant decision. The margin for small
// increases must never relax host or ancestor protection.
func (m *Manager) projected(working, dHeld, dGrowth, dFresh int64) (process, external float64) {
	s := m.stats
	fresh := max(0, m.fresh+dFresh) + m.sampling
	pending := s.ReservedBytes + dGrowth + s.QueueBytes
	accounted := max(plus(m.idle, s.HeldBytes+dHeld), plus(working, fresh))
	process = float64(plus(accounted, pending)) * 100 / float64(m.limit.Bytes)
	next := plus(pending, fresh)
	if m.obs.HostKnown {
		external = max(external, environment(m.obs.HostTotal, m.obs.HostAvailable, next))
	}
	if m.obs.groups != nil {
		for g := m.obs.groups; g != nil; g = g.next {
			external = max(external, environment(g.limit, g.available, next))
		}
	} else if m.obs.CgroupKnown {
		// A custom sampler may supply only a single limit and usage pair.
		external = max(external, environment(m.obs.CgroupLimit, m.obs.CgroupAvailable, next))
	}
	return process, external
}

func (old pressureLevel) next(p float64) pressureLevel {
	switch {
	case p >= 94 || old >= critical && p >= 88:
		return critical
	case p >= 85 || old >= high && p >= 78:
		return high
	case p >= 70 || old >= elevated && p >= 64:
		return elevated
	default:
		return normal
	}
}

func (m *Manager) reassess() {
	old := m.level
	m.level = old.next(m.pressure(0, 0, 0))
	if old < high && m.level >= high {
		m.stats.LastHighMS = time.Now().UnixMilli()
	}
}

func (m *Manager) remaining() int64 {
	return m.limit.Bytes - m.stats.HeldBytes - m.stats.ReservedBytes - m.stats.QueueBytes
}

func (m *Manager) available() int64 {
	return m.limit.Bytes/100*94 - min(m.idle, m.limit.Bytes/2) - m.queueBudget()
}

func (m *Manager) single() int64 {
	return min(m.limit.Bytes/5*3, m.available()/4*3)
}

func preparing(p Phase) bool { return p == Upload || p == Decode }

func (m *Manager) queueBudget() int64 { return min(m.limit.Bytes/80, 16*MiB) }

func (t *Ticket) delta(p Plan) (held, growth, fresh int64) {
	held = p.Held - t.plan.Held
	growth = p.Growth - t.plan.Growth
	fresh = max(0, held)
	if t.epoch == t.m.epoch {
		fresh = max(-t.fresh, held)
	}
	return
}

// A plan includes the per-request connection state. Returning credits never
// waits, even if a live configuration update just reduced the target.
func (m *Manager) fits(t *Ticket, phase Phase, p Plan) bool {
	return m.evaluate(t, phase, p, m.working(), m.level) == grantNow
}

type decision uint8

const (
	insufficient decision = iota
	yieldTurn
	grantNow
)

func (m *Manager) evaluate(t *Ticket, phase Phase, p Plan, working int64, level pressureLevel) decision {
	if phase == CancelProbe {
		if p.Held+p.Growth <= m.limit.Bytes/64-m.probes {
			return grantNow
		}
		return insufficient
	}
	if phase == Cancel {
		// Empty, authorized cancellations use the management margin. They must
		// remain bounded even if no ordinary request can currently be started.
		// The two controls and the queue share less than the 6% safety
		// margin. Keep the cancellation path open even when a live shrink
		// or an already-billable response temporarily exceeds the target.
		if p.Held+p.Growth <= m.limit.Bytes/32-m.controls {
			return grantNow
		}
		return insufficient
	}
	dh, dg, df := t.delta(p)
	if dh+dg <= 0 {
		return grantNow
	}
	if dh+dg > m.remaining() {
		return insufficient
	}
	if preparing(phase) {
		// One unfinished job can use its entire single-request allowance.
		// All other partial uploads and decodes together must leave that
		// space. The largest may change as a buffer copy finishes.
		// This path is only reached for increases, so the new maximum
		// is the larger of the current one and the proposed charge.
		other := m.preparing + dh + dg - max(m.pendingBodies.largest(), p.Held+p.Growth)
		if other > m.available()-m.single() {
			return insufficient
		}
	}
	if level == critical {
		return insufficient
	}
	process, external := m.projected(working, dh, dg, df)
	after := max(process, external)
	if after >= 94 {
		return insufficient
	}
	if level < high && after < 85 {
		return grantNow
	}

	// At high process pressure, small increases can still pass if there
	// is space below 90% for this increase and one more of the same size.
	// Use unseen demand, including growth replacing already sampled bytes.
	// No endpoint, request count or upload length selects this path.
	aged := t.hasPriority()
	if external < 70 && process < 90 {
		increment := 100 * float64(df+dg) / float64(m.limit.Bytes)
		if process+increment < 90 || aged {
			return grantNow
		}
		if t.phase == 0 {
			return yieldTurn
		}
	}
	if t.phase == 0 {
		return insufficient
	}

	// Existing holders get a turn to complete below the 94% hard guard.
	// A voluntary deferral must not exhaust the wait budget repeatedly or
	// turn into an immediate refusal when no queue memory is available.
	if aged || df+dg <= upgradeWaitBytes ||
		upgradeWaitBytes > min(m.queueBudget()-m.stats.QueueBytes, m.remaining()) ||
		m.pressureAt(working, 0, upgradeWaitBytes, 0) >= 94 {
		return grantNow
	}
	return yieldTurn
}
