package admission

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Enter a real high-pressure state through a live reduction. No objects
// are allocated for the synthetic background commitments.
func highLoad(t *testing.T, sample Sample, used int64) (*Manager, func()) {
	t.Helper()
	var live atomic.Bool
	m := New(Options{LimitMiB: 200, Sampler: func() Sample {
		if live.Load() {
			return sample
		}
		return Sample{}
	}})
	a := beginHeld(t, m, Execute, used/2-requestBytes)
	b := beginHeld(t, m, Execute, used-used/2-requestBytes)
	live.Store(true)
	m.refresh()
	m.SetLimit(100)
	return m, func() { a.Release(); b.Release(); m.Close() }
}

func TestSmallWorkUnderProcessPressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, cleanup := highLoad(t, Sample{}, 86*MiB)
		defer cleanup()
		if got := m.Snapshot(); got.State != "high" {
			t.Fatal(got)
		}
		// 86 + 3 is below 90, but not enough to leave the same growth
		// available again. A smaller offer can pass during the grace period.
		done := make(chan error, 1)
		go func() {
			x, e := m.Begin(t.Context(), Execute, Plan{Held: 3*MiB - requestBytes})
			if x != nil {
				x.Release()
			}
			done <- e
		}()
		synctest.Wait()
		if got := m.Snapshot(); got.Waiting != 1 {
			t.Fatalf("large offer did not wait: %+v", got)
		}
		x, e := m.Begin(t.Context(), Upload, Plan{})
		if e != nil {
			t.Fatalf("small upload refused at 86%%: %v", e)
		}
		if e = x.Update(t.Context(), Decode, Plan{Held: 2 << 10, Growth: 32 << 10}); e != nil {
			t.Fatal(e)
		}
		if e = x.Update(t.Context(), Execute, Plan{Held: 4 << 10, Growth: MiB}); e != nil {
			t.Fatal(e)
		}
		x.Release()
		if s := m.Snapshot(); s.Waiting != 1 || s.Waited != 0 {
			t.Fatal("small job waited", s)
		}
		// Explicit dispatch makes the priority boundary independent of the
		// sampler's 200ms tick, including immediately before the deadline.
		time.Sleep(250*time.Millisecond - time.Nanosecond)
		m.SetLimit(100)
		synctest.Wait()
		if len(done) > 0 {
			t.Fatal("aging protection started early")
		}
		time.Sleep(time.Nanosecond)
		m.SetLimit(100)
		synctest.Wait()
		if len(done) != 1 {
			t.Fatal("no priority at 250ms")
		}
		if e = <-done; e != nil {
			t.Fatal("large job never got its turn", e)
		}
		if s := m.Snapshot(); s.TimedOut != 0 || s.Waited != 1 || s.PeakBytes >= 90*MiB {
			t.Fatal(s)
		}
	})
}

func TestSmallWorkStillObeysRealLimits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sample Sample
		used   int64
	}{
		{"process", Sample{}, 90 * MiB},
		{"host", Sample{HostKnown: true, HostTotal: 1024 * MiB, HostAvailable: 70 * MiB}, 86 * MiB},
		{"cgroup", Sample{CgroupKnown: true, CgroupLimit: 1024 * MiB, CgroupAvailable: 80 * MiB}, 86 * MiB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, cleanup := highLoad(t, tc.sample, tc.used)
				defer cleanup()
				started := time.Now()
				x, err := m.Begin(t.Context(), Upload, Plan{})
				if x != nil || !errors.Is(err, ErrBusy) || time.Since(started) != maxWait {
					t.Fatal("admitted despite pressure", x, err, m.Snapshot())
				}
				cancel, err := m.Begin(t.Context(), Cancel, Plan{Growth: 256 << 10})
				if err != nil {
					t.Fatal(err)
				}
				cancel.Release()
				if s := m.Snapshot(); s.TimedOut != 1 || s.Rejected != 1 || s.QueueBytes != 0 {
					t.Fatal(s)
				}
			})
		})
	}
}

func TestCostlyUpgradeWaitsOnceAndCanFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The next decode would enter the margin in a single large step.
		m, cleanup := highLoad(t, Sample{}, 80*MiB)
		defer cleanup()
		x := beginHeld(t, m, Upload, MiB-requestBytes)
		defer x.Release()
		done := make(chan error, 1)
		go func() { done <- x.Update(t.Context(), Decode, Plan{Growth: 10*MiB - requestBytes}) }()
		synctest.Wait()
		if s := m.Snapshot(); s.Waiting != 1 || s.Decoding != 0 {
			t.Fatalf("a large decode jumped over the margin: %+v", s)
		}
		short := beginHeld(t, m, Execute, MiB)
		short.Release()
		if e := <-done; e != nil {
			t.Fatal("upload did not progress", e)
		}
		start := time.Now()
		if e := x.Update(t.Context(), Execute, Plan{Growth: 13*MiB - requestBytes}); e != nil {
			t.Fatal(e)
		}
		if time.Since(start) != 0 || m.Snapshot().Waited != 1 {
			t.Fatal("wait repeated at stage change", m.Snapshot())
		}
		if x2, e := m.Begin(t.Context(), Upload, Plan{}); x2 != nil || !errors.Is(e, ErrBusy) {
			t.Fatal("new job bypassed ceiling")
		}
	})
}

func TestFairnessWaitCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, cleanup := highLoad(t, Sample{}, 80*MiB)
		defer cleanup()
		x := beginHeld(t, m, Upload, 0)
		defer x.Release()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ch := make(chan error, 1)
		go func() { ch <- x.Update(ctx, Decode, Plan{Growth: 11 * MiB}) }()
		synctest.Wait()
		if m.Snapshot().Waiting != 1 {
			t.Fatal(m.Snapshot())
		}
		cancel()
		if e := <-ch; !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
		if s := m.Snapshot(); s.HeldBytes != 80*MiB+requestBytes || s.QueueBytes != 0 || s.Canceled != 1 || s.Waiting != 0 {
			t.Fatal(s)
		}
	})
}

func TestDeferralCannotCostMoreThanGrowth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(Options{LimitMiB: 128, Sampler: func() Sample { return Sample{} }})
		defer m.Close()
		target := int64(64*MiB*94/100 - 2048)
		e := beginHeld(t, m, Execute, 30*MiB-requestBytes)
		defer e.Release()
		a := beginHeld(t, m, Execute, target-30*MiB-2*requestBytes)
		defer a.Release()
		d := beginHeld(t, m, Upload, 0)
		defer d.Release()
		m.SetLimit(64)
		// The extra KiB fits; waiting would add four KiB and trip critical.
		if err := d.Update(t.Context(), Upload, Plan{Held: 1024}); err != nil {
			t.Fatal(err)
		}
		if s := m.Snapshot(); s.Waited != 0 || s.CommittedBytes != target+1024 || s.State != "high" {
			t.Fatal(s)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ch := make(chan error, 1)
		go func() { ch <- d.Update(ctx, Upload, Plan{Held: 3072}) }()
		synctest.Wait()
		if s := m.Snapshot(); s.Waiting != 1 || s.Admitted != 3 {
			t.Fatal("growth above hard cutoff was admitted", s)
		}
		cancel()
		if err := <-ch; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestFairnessDoesNotForceCollection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, cleanup := highLoad(t, Sample{RSS: 80 * MiB, HeapObjects: 35 * MiB}, 10*MiB)
		defer cleanup()
		m.mu.Lock()
		m.recovery.collect = func() { t.Error("a policy delay alone must not trigger GC") }
		m.mu.Unlock()
		x, err := m.Begin(t.Context(), Execute, Plan{Growth: 8 * MiB})
		if err != nil {
			t.Fatal(err)
		}
		defer x.Release()
		if s := m.Snapshot(); s.Waited != 1 || s.PressureGC != 0 || s.WaitMicros < 250000 || s.TimedOut != 0 {
			t.Fatal(s)
		}
	})
}

func TestParentPressureSuppressesElasticStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The leaf is comfortable; the parent enters the elevated range only
		// after adding this request's future commitment.
		var s Sample
		s.CgroupLimit = 1024 * MiB
		s.addGroup(s.CgroupLimit, 600*MiB)
		s.addGroup(8*1024*MiB, 513*MiB)
		m, cleanup := highLoad(t, s, 86*MiB)
		defer cleanup()
		x, err := m.Begin(t.Context(), Execute, Plan{Growth: MiB})
		if err != ErrBusy || x != nil {
			t.Fatal("ignored parent headroom", x, err)
		}
		// Queue overhead has drained and half a MiB stays below the boundary.
		y, err := m.Begin(t.Context(), Execute, Plan{Growth: MiB / 2})
		if err != nil {
			t.Fatal(err)
		}
		y.Release()
	})
}
