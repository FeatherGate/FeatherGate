// Package admission arbitrates one process memory target for inference.
// No request holds a database transaction or an upstream response while waiting.
package admission

import (
	"context"
	"errors"
	"io"
	"math"
	"runtime"
	"sync"
	"time"
)

const (
	MiB          int64 = 1 << 20
	samplePeriod       = 200 * time.Millisecond
	maxWait            = 2 * time.Second
	// A small live HTTP request in the loopback measurements retains about
	// 70 KiB including both peers. Charge connection state even for empty bodies.
	requestBytes int64 = 64 << 10
)

var (
	ErrBusy     = errors.New("memory pressure: retry later")
	ErrTooLarge = errors.New("request exceeds single-request memory limit")
)

type Phase uint8

const (
	Upload Phase = iota + 1
	Decode
	Execute
	Cancel      // only an authenticated, empty native cancellation
	CancelProbe // bounded lookahead before a cancellation has been confirmed
)

// Plan contains absolute bytes, excluding the common HTTP request state.
// Held includes buffers being acquired now, Growth is additional headroom
// promised for the next step. Changing a plan replaces the previous one.
type Plan struct {
	Held, Growth int64
	build        int64 // portion of Growth for assembling and encoding an upstream request
}

type Options struct {
	LimitMiB int64 // 0 selects automatic sizing
	Sampler  func() Sample
	// Only the owner of the serving process supplies debug.SetMemoryLimit.
	// Embedded servers and tests do not mutate global runtime state.
	SetGoLimit func(int64) int64
}

type Snapshot struct {
	LimitMiB          int64   `json:"memory_limit_mib"`
	LimitBytes        int64   `json:"limit_bytes"`
	Source            string  `json:"source"`
	Clamped           bool    `json:"clamped"`
	SingleBytes       int64   `json:"single_request_bytes"`
	PressureGC        uint64  `json:"pressure_gc"`
	GoLimitBytes      int64   `json:"go_limit_bytes,omitempty"`
	HostBytes         int64   `json:"host_bytes,omitempty"`
	CgroupBytes       int64   `json:"cgroup_bytes,omitempty"`
	RSSBytes          int64   `json:"rss_bytes,omitempty"`
	WorkingBytes      int64   `json:"working_bytes"`
	HeldBytes         int64   `json:"held_bytes"`
	ReservedBytes     int64   `json:"reserved_bytes"`
	CommittedBytes    int64   `json:"committed_bytes"`
	ResponseBytes     int64   `json:"response_bytes"`
	PeakResponseBytes int64   `json:"peak_response_bytes"`
	PeakBytes         int64   `json:"peak_bytes"`
	QueueBytes        int64   `json:"queue_bytes"`
	Pressure          float64 `json:"pressure_percent"`
	State             string  `json:"state"`
	LastHighMS        int64   `json:"last_high_ms,omitempty"`
	Active            int     `json:"active"`
	Uploading         int     `json:"uploading"`
	Decoding          int     `json:"decoding"`
	Executing         int     `json:"executing"`
	Probing           int     `json:"probing"`
	Canceling         int     `json:"canceling"`
	Waiting           int     `json:"waiting"`
	PeakActive        int     `json:"peak_active"`
	PeakWaiting       int     `json:"peak_waiting"`
	Admitted          uint64  `json:"admitted"`
	Rejected          uint64  `json:"rejected"`
	TooLarge          uint64  `json:"too_large"`
	TimedOut          uint64  `json:"timed_out"`
	Canceled          uint64  `json:"canceled"`
	Waited            uint64  `json:"waited"`
	WaitMicros        uint64  `json:"wait_us"`
	MaxWaitMicros     uint64  `json:"max_wait_us"`
}

// One lock covers the grant decision and the entire ledger. Sampling the
// OS runs off the request path and outside this lock.
type Manager struct {
	mu                          sync.Mutex
	sample                      func() Sample
	obs                         Sample
	idle                        int64
	limit                       Limit
	level                       pressureLevel
	stats                       Snapshot
	epoch                       uint64
	fresh, sampling, retired    int64
	preparing, controls, probes int64
	pendingBodies               bodyHeap
	recovery                    recovery
	collecting                  bool
	queue                       []*waiter
	closed                      bool
	stop, done                  chan struct{}
	setGoLimit                  func(int64) int64
	originalGoLimit             int64
}

type Ticket struct {
	m         *Manager
	phase     Phase
	plan      Plan
	base      Plan
	attempt   attemptMemory
	fresh     int64
	epoch     uint64
	pending   *waiter
	bodyIndex int
	waited    time.Duration
	closed    bool
}

func New(opts Options) *Manager {
	m := &Manager{sample: opts.Sampler, stop: make(chan struct{}), done: make(chan struct{}), setGoLimit: opts.SetGoLimit}
	if m.sample == nil {
		m.sample = NewSampler()
		m.recovery.collect = runtime.GC
	}
	if m.setGoLimit != nil {
		m.originalGoLimit = m.setGoLimit(-1)
	}
	m.obs = m.sample()
	m.idle = m.working()
	m.stats.LimitMiB = opts.LimitMiB
	m.resolve()
	m.reassess()
	go m.watch()
	return m
}

func (m *Manager) Close() {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		close(m.stop)
		m.dispatch()
		if m.setGoLimit != nil && m.setGoLimit(-1) == m.stats.GoLimitBytes {
			m.setGoLimit(m.originalGoLimit)
		}
	}
	m.mu.Unlock()
	<-m.done
}

func (m *Manager) watch() {
	ticker := time.NewTicker(samplePeriod)
	defer ticker.Stop()
	defer close(m.done)
	for {
		select {
		case <-m.stop:
			return
		case <-ticker.C:
			if m.refresh() {
				// Never collect under the ledger lock or on a request goroutine.
				select {
				case <-m.stop:
					return
				default:
				}
				m.recovery.collect()
				m.mu.Lock()
				m.recovery.last = time.Now()
				m.stats.PressureGC++
				m.mu.Unlock()
				m.refresh()
			}
		}
	}
}

func (m *Manager) refresh() bool {
	m.mu.Lock()
	// Until the sample completes, keep charging allocations that may not yet
	// appear in it. No operation needs to walk all active requests.
	m.epoch++
	m.sampling, m.fresh = m.fresh, 0
	m.collecting = true
	m.mu.Unlock()
	sample := m.sample()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.sampling = 0
	m.collecting = false
	collected := sample.GCCycles != m.obs.GCCycles
	if collected {
		m.retired = 0
	}
	// A transient /proc read failure must not increase an existing budget.
	if sample.HostTotal == 0 {
		sample.HostTotal = m.obs.HostTotal
	}
	if sample.CgroupLimit == 0 && !sample.CgroupKnown && !sample.CgroupUnlimited {
		sample.CgroupLimit = m.obs.CgroupLimit
	}
	m.obs = sample
	// Keep the low-water observation separate from transient resident
	// memory. Traffic and uncollected garbage cannot lower the 413 ceiling.
	m.idle = min(m.idle, m.working())
	m.resolve()
	m.reassess()
	m.dispatch()
	return m.shouldCollect(collected)
}

// SetLimit changes the target in place. Existing leases keep their charges,
// including when a lower target forces new admissions to wait for drainage.
func (m *Manager) SetLimit(mib int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.stats.LimitMiB = mib
	m.resolve()
	m.reassess()
	m.dispatch()
}

func (m *Manager) resolve() {
	l := ResolveLimit(m.stats.LimitMiB, m.obs)
	if l == m.limit {
		return
	}
	m.limit = l
	if m.setGoLimit != nil {
		// Leave space for SQLite, cgo and other non-runtime allocations. Never
		// raise a more conservative GOMEMLIMIT inherited at process startup.
		target := min(m.originalGoLimit, max(8*MiB, l.Bytes-l.Bytes/5))
		if target != m.stats.GoLimitBytes {
			m.setGoLimit(target)
		}
		m.stats.GoLimitBytes = target
	}
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.stats
	s.LimitBytes, s.Source, s.Clamped = m.limit.Bytes, m.limit.Source, m.limit.Clamped
	s.HostBytes, s.CgroupBytes, s.RSSBytes = m.obs.HostTotal, m.obs.CgroupLimit, m.obs.RSS
	s.WorkingBytes = m.working()
	s.SingleBytes = m.single()
	s.State = m.level.String()
	s.Pressure = m.pressure(0, 0, 0)
	s.Waiting = len(m.queue)
	s.CommittedBytes = s.HeldBytes + s.ReservedBytes + s.QueueBytes
	return s
}

func (m *Manager) Begin(ctx context.Context, phase Phase, plan Plan) (*Ticket, error) {
	t := &Ticket{m: m}
	if err := t.Update(ctx, phase, plan); err != nil {
		return nil, err
	}
	return t, nil
}

// Read charges each allocation before copying or reading into it. Waiting
// consumes the same cumulative wait allowance across all growth steps.
func (t *Ticket) Read(ctx context.Context, r io.Reader, declared, limit int64) ([]byte, error) {
	return ReadBody(ctx, r, declared, limit, func(peak, retained int64) error {
		return t.Update(ctx, Upload, Plan{Held: peak})
	})
}

func (t *Ticket) Release() {
	m := t.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if !t.closed {
		t.release()
		m.dispatch()
	}
}

func (t *Ticket) release() {
	t.closed = true
	t.m.stats.ResponseBytes -= t.attempt.response.Held
	t.attempt = attemptMemory{}
	if t.phase != 0 {
		t.apply(0, Plan{})
	}
}

func plus(a, b int64) int64 {
	if a < 0 || b < 0 || a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func (m *Manager) count(p Phase, delta int) {
	switch p {
	case Upload:
		m.stats.Uploading += delta
	case Decode:
		m.stats.Decoding += delta
	case Execute:
		m.stats.Executing += delta
	case Cancel:
		m.stats.Canceling += delta
	case CancelProbe:
		m.stats.Probing += delta
	}
}

// Explicit stage changes replace the baseline. Observations only
// consume that baseline and must not change it for the next update.
func (t *Ticket) grant(phase Phase, p Plan) {
	if phase == Execute || phase == Cancel {
		t.m.stats.ResponseBytes -= t.attempt.response.Held
		t.attempt = attemptMemory{}
		t.base = p
	}
	t.apply(phase, p)
}
func (t *Ticket) apply(phase Phase, p Plan) {
	m := t.m
	s := &m.stats
	if t.phase == 0 {
		s.Admitted++
		s.Active++
		s.PeakActive = max(s.PeakActive, s.Active)
	}
	if phase == 0 {
		s.Active--
	}
	if t.phase == CancelProbe {
		m.probes -= t.plan.Held + t.plan.Growth
	}
	if phase == CancelProbe {
		m.probes += p.Held + p.Growth
	}
	if t.phase == Cancel {
		m.controls -= t.plan.Held + t.plan.Growth
	}
	if phase == Cancel {
		m.controls += p.Held + p.Growth
	}
	m.count(t.phase, -1)
	m.count(phase, 1)
	change := p.Held - t.plan.Held
	if t.epoch != m.epoch {
		t.epoch = m.epoch
		t.fresh = 0
	}
	delta := max(-t.fresh, change)
	t.fresh += delta
	m.fresh += delta
	// A grant returned before a sample never contributed to that sample.
	// It must not discount another request's observed working set.
	if change < delta && !m.collecting {
		m.retired = plus(m.retired, delta-change)
	}
	s.HeldBytes += change
	s.ReservedBytes += p.Growth - t.plan.Growth
	s.PeakBytes = max(s.PeakBytes, s.HeldBytes+s.ReservedBytes+s.QueueBytes)
	oldPhase, oldPlan := t.phase, t.plan
	t.phase, t.plan = phase, p
	m.trackBody(t, oldPhase, oldPlan)
	m.reassess()
}
