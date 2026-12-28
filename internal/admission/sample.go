package admission

import (
	"math"
	"runtime/metrics"
	"sync"
)

// Sample reports memory in bytes. Zero capacities and RSS mean unknown.
// A hard cgroup limit of zero is represented by one byte and no headroom.
// The Known flags qualify Available, which can really be zero. A cgroup's
// tightest limit and smallest headroom may be at different hierarchy levels.
type Sample struct {
	HostTotal, HostAvailable        int64
	CgroupLimit, CgroupAvailable    int64
	HostKnown, CgroupKnown          bool
	CgroupUnlimited                 bool           // All visible limits were confirmed unlimited.
	groups                          *groupHeadroom // immutable level readings, with each limit paired to its own headroom
	RSS, GoBytes                    int64
	HeapLive, HeapObjects, HeapFree int64
	GCCycles                        uint64
}

// An ancestor can dominate at rest while a smaller child dominates
// after a reservation. The two aggregate minima cannot represent both.
type groupHeadroom struct {
	limit, available int64
	next             *groupHeadroom
}

func (s *Sample) addGroup(limit, available int64) {
	s.groups = &groupHeadroom{limit: limit, available: available, next: s.groups}
	if !s.CgroupKnown || available < s.CgroupAvailable {
		s.CgroupAvailable, s.CgroupKnown = available, true
	}
}

// NewSampler returns a reader for a background controller. It starts no
// timers, changes no runtime settings and does no work on the request path.
func NewSampler() func() Sample {
	return newSampler(newPlatformSampler())
}

func newSampler(platform func(*Sample)) func() Sample {
	var mu sync.Mutex
	m := []metrics.Sample{
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/free:bytes"},
		{Name: "/gc/heap/live:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
	}
	return func() Sample {
		mu.Lock()
		defer mu.Unlock()
		var s Sample
		platform(&s)
		// Read all runtime counters together without stopping the world.
		// HeapLive is from the last mark. HeapObjects includes unswept
		// objects and HeapFree excludes partly occupied and released spans.
		metrics.Read(m)
		s.GoBytes = int64(m[0].Value.Uint64()) - int64(m[1].Value.Uint64())
		s.HeapObjects = int64(m[2].Value.Uint64())
		s.HeapFree = int64(m[3].Value.Uint64())
		s.HeapLive = int64(m[4].Value.Uint64())
		s.GCCycles = m[5].Value.Uint64()
		return s
	}
}

// Limit describes the effective byte target and the constraint that set it.
// Clamped indicates that a requested manual target could not be used in full.
type Limit struct {
	Bytes   int64
	Source  string
	Clamped bool
}

// ResolveLimit derives a stable budget from capacities. Transient headroom
// belongs to the controller's pressure check, outside this calculation.
func ResolveLimit(manualMiB int64, s Sample) Limit {
	var l Limit
	host, group := int64(4), int64(8)
	if manualMiB > 0 {
		host, group = 9, 9
		l.Source = "manual"
		if manualMiB > math.MaxInt64>>20 {
			l.Bytes, l.Clamped = math.MaxInt64, true
		} else {
			l.Bytes = manualMiB << 20
		}
	}
	apply := func(capacity, tenths int64, source string) {
		if capacity <= 0 {
			return
		}
		// Divide before multiplying, retaining the remainder for small limits.
		b := max(1, capacity/10*tenths+capacity%10*tenths/10)
		if l.Bytes == 0 || b < l.Bytes {
			l = Limit{Bytes: b, Source: source, Clamped: manualMiB > 0}
		}
	}
	apply(s.HostTotal, host, "host")
	apply(s.CgroupLimit, group, "cgroup")
	if l.Bytes == 0 {
		return Limit{Bytes: 256 << 20, Source: "fallback"}
	}
	return l
}
