package app

import (
	"runtime"
	"syscall"
)

func (s *Server) resourceSnapshot(m *runtime.MemStats) map[string]any {
	stats := s.store.DB().Stats()
	snap := s.memory.Snapshot()
	out := map[string]any{
		"admission": snap,
		"sqlite": map[string]any{
			"open": stats.OpenConnections, "in_use": stats.InUse, "idle": stats.Idle,
			"max_open": stats.MaxOpenConnections, "wait_count": stats.WaitCount, "wait_us": stats.WaitDuration.Microseconds(),
			"log_write_wait_count": s.store.logWriter.waits.Load(), "log_write_wait_us": s.store.logWriter.waitNS.Load() / 1000,
		},
		"goroutines": runtime.NumGoroutine(), "heap_in_use_bytes": m.HeapInuse, "total_alloc_bytes": m.TotalAlloc,
		"gc_cycles": m.NumGC, "gc_pause_ns": m.PauseTotalNs,
	}
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		out["cpu_user_us"] = usage.Utime.Nano() / 1000
		out["cpu_system_us"] = usage.Stime.Nano() / 1000
	}
	if snap.RSSBytes > 0 {
		out["rss_bytes"] = snap.RSSBytes
	}
	return out
}
