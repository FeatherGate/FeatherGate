package admission

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestAccountingSampleAndLiveLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rss atomic.Int64
		rss.Store(10 * MiB)
		m := New(Options{LimitMiB: 100, Sampler: func() Sample { return Sample{RSS: rss.Load()} }})
		defer m.Close()
		lease, err := m.Begin(t.Context(), Execute, Plan{Held: 12 * MiB, Growth: 24 * MiB})
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
		s := m.Snapshot()
		if s.ReservedBytes != 24*MiB || s.HeldBytes != 12*MiB+requestBytes || s.Pressure != 46.0625 || s.State != "normal" {
			t.Fatalf("before sampling: %+v", s)
		}
		rss.Store(22*MiB + requestBytes)
		time.Sleep(samplePeriod + time.Millisecond)
		synctest.Wait()
		if got := m.Snapshot(); got.Pressure != s.Pressure {
			t.Fatalf("charged visible buffers twice: %+v", got)
		}
		rss.Store(34 * MiB)
		time.Sleep(samplePeriod + time.Millisecond)
		synctest.Wait()
		s = m.Snapshot()
		if s.Pressure != 58 {
			t.Fatalf("unrelated growth or promised bytes disappeared %+v", s)
		}
		next, err := m.Begin(t.Context(), Upload, Plan{Held: 5 * MiB})
		if err != nil {
			t.Fatal(err)
		}
		if got := m.Snapshot(); got.Pressure != 63.0625 {
			t.Fatalf("new grant missing until sample: %+v", got)
		}
		next.Release()
		m.SetLimit(48)
		if got := m.Snapshot(); got.CommittedBytes != s.CommittedBytes || got.State != "critical" || got.Active != 1 || got.LastHighMS == 0 {
			t.Fatalf("lost in-flight state on shrink: %+v", got)
		}
		if err := lease.Update(t.Context(), Execute, Plan{Held: 12 * MiB, Growth: 20 * MiB}); err != nil {
			t.Fatal(err)
		}
		lease.Release()
		if got := m.Snapshot(); got.CommittedBytes != 0 || got.Active != 0 {
			t.Fatalf("leaked %+v", got)
		}
	})
}

func TestPressureHysteresis(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var current atomic.Int64
		m := New(Options{LimitMiB: 100, Sampler: func() Sample { return Sample{RSS: current.Load()} }})
		defer m.Close()
		for _, p := range []struct {
			value int64
			want  string
		}{
			{69, "normal"}, {70, "elevated"}, {65, "elevated"}, {64, "elevated"}, {63, "normal"},
			{85, "high"}, {80, "high"}, {77, "elevated"}, {94, "critical"}, {89, "critical"}, {86, "high"}, {55, "normal"},
		} {
			current.Store(p.value * MiB)
			time.Sleep(samplePeriod + time.Millisecond)
			synctest.Wait()
			if s := m.Snapshot(); s.State != p.want {
				t.Fatalf("at %d got %s want %s", p.value, s.State, p.want)
			}
		}
	})
}

func TestExternalPressureAndAutomaticWakeup(t *testing.T) {
	for _, name := range []string{"host", "group"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var free atomic.Int64
				m := New(Options{LimitMiB: 128, Sampler: func() Sample {
					s := Sample{HostTotal: 1 << 30, CgroupLimit: 512 * MiB}
					if name == "host" {
						s.HostKnown = true
						s.HostAvailable = free.Load()
					} else {
						s.CgroupKnown = true
						s.CgroupAvailable = free.Load()
					}
					return s
				}})
				defer m.Close()
				done := make(chan error, 1)
				go func() {
					lease, err := m.Begin(context.Background(), Upload, Plan{})
					if err == nil {
						lease.Release()
					}
					done <- err
				}()
				synctest.Wait()
				if s := m.Snapshot(); s.Waiting != 1 || s.State != "critical" || s.Active != 0 {
					t.Fatal(s)
				}
				cancel, err := m.Begin(t.Context(), Cancel, Plan{Growth: MiB})
				if err != nil {
					t.Fatal(err)
				}
				if s := m.Snapshot(); s.Canceling != 1 {
					t.Fatal(s)
				}
				cancel.Release()
				free.Store(300 * MiB)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if s := m.Snapshot(); s.Waiting != 0 || s.Active != 0 || s.Waited != 1 || s.QueueBytes != 0 || s.WaitMicros == 0 {
					t.Fatal(s)
				}
			})
		})
	}
}

func TestRuntimeLimitOwnership(t *testing.T) {
	var limit atomic.Int64
	limit.Store(160 * MiB)
	m := New(Options{LimitMiB: 256, Sampler: func() Sample { return Sample{} },
		SetGoLimit: func(n int64) int64 {
			if n < 0 {
				return limit.Load()
			}
			return limit.Swap(n)
		},
	})
	if limit.Load() != 160*MiB {
		t.Fatal("overrode stricter GOMEMLIMIT")
	}
	m.SetLimit(100)
	if limit.Load() != 80*MiB {
		t.Fatal("missing runtime headroom")
	}
	m.Close()
	m.Close()
	if limit.Load() != 160*MiB {
		t.Fatal("original setting was not restored")
	}
	if _, err := m.Begin(context.Background(), Upload, Plan{}); !errors.Is(err, context.Canceled) {
		t.Fatal("closed controller accepted new work")
	}
}

func TestRetiredBytesAreNotPermanentUsage(t *testing.T) {
	m := &Manager{obs: Sample{GoBytes: 160 * MiB, HeapFree: 40 * MiB, HeapObjects: 100 * MiB, HeapLive: 60 * MiB, RSS: 180 * MiB}}
	if m.working() != 140*MiB {
		t.Fatal("reusable memory blocked admission")
	}
	m.retired = 20 * MiB
	if m.working() != 120*MiB {
		t.Fatal("retired request charged twice")
	}
	m.retired = 90 * MiB
	if m.working() != 100*MiB {
		t.Fatal("ignored the live mark or native footprint")
	}
}
