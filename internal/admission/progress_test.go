package admission

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestLiveReconfigurationAndUnobservedRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var stage atomic.Int32
		m := New(Options{LimitMiB: 100, Sampler: func() Sample {
			switch stage.Load() {
			case 0:
				return Sample{RSS: 5 * MiB, CgroupLimit: 512 * MiB}
			case 1:
				return Sample{RSS: 60 * MiB, GoBytes: 60 * MiB, HeapObjects: 55 * MiB, HeapLive: 5 * MiB, CgroupLimit: 512 * MiB}
			case 2:
				return Sample{RSS: 10 * MiB}
			default:
				return Sample{RSS: 10 * MiB, CgroupUnlimited: true}
			}
		}})
		defer m.Close()
		stage.Store(1)
		time.Sleep(samplePeriod + time.Millisecond)
		synctest.Wait()
		temp, err := m.Begin(t.Context(), Execute, Plan{Held: 25 * MiB})
		if err != nil {
			t.Fatal(err)
		}
		temp.Release()
		if got := m.Snapshot(); got.WorkingBytes != 60*MiB {
			t.Fatalf("unseen grant discounted unrelated heap %+v", got)
		}
		m.SetLimit(1024)
		stage.Store(2)
		time.Sleep(samplePeriod + time.Millisecond)
		synctest.Wait()
		if s := m.Snapshot(); !s.Clamped || s.Source != "cgroup" {
			t.Fatal("lost tighter cgroup on missing reading")
		}
		stage.Store(3)
		time.Sleep(samplePeriod + time.Millisecond)
		synctest.Wait()
		if s := m.Snapshot(); s.Clamped || s.LimitBytes != 1024*MiB {
			t.Fatal("failed to recognize explicitly unlimited cgroup")
		}
	})
}

func TestReserveCompletionCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(Options{LimitMiB: 100, Sampler: func() Sample { return Sample{} }})
		defer m.Close()
		a, err := m.Begin(t.Context(), Decode, Plan{Held: 40 * MiB})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Release()
		b, err := m.Begin(t.Context(), Upload, Plan{})
		if err != nil {
			t.Fatal("small reader displaced by large decoder", err)
		}
		defer b.Release()
		wait := make(chan error, 1)
		go func() { wait <- b.Update(context.Background(), Decode, Plan{Held: 40 * MiB}) }()
		synctest.Wait()
		if m.Snapshot().Waiting != 1 {
			t.Fatal("granted two incomplete graphs with no upgrade space")
		}
		if err := a.Update(t.Context(), Execute, Plan{Held: 55 * MiB}); err != nil {
			t.Fatal(err)
		}
		a.Release()
		if err := <-wait; err != nil {
			t.Fatal(err)
		}
		if err := b.Update(t.Context(), Execute, Plan{Held: 55 * MiB}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSmallRequestsWithNonzeroIdleFootprint(t *testing.T) {
	m := New(Options{LimitMiB: 64, Sampler: func() Sample { return Sample{GoBytes: 20 * MiB} }})
	defer m.Close()
	for range 32 {
		lease, err := m.Begin(t.Context(), Upload, Plan{Held: 128 << 10})
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
	}
	if s := m.Snapshot(); s.Waited != 0 || s.Uploading != 32 {
		t.Fatal(s)
	}
}

func TestOlderLargeWaiterAndConcurrentLimitRaise(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(Options{LimitMiB: 100, Sampler: func() Sample { return Sample{} }})
		defer m.Close()
		held, err := m.Begin(t.Context(), Execute, Plan{Growth: 50 * MiB})
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
		done := make(chan error, 2)
		start := func(size int64) {
			go func() {
				ticket, err := m.Begin(context.Background(), Execute, Plan{Growth: size})
				if err == nil {
					ticket.Release()
				}
				done <- err
			}()
			synctest.Wait()
		}
		start(50 * MiB)
		start(MiB)
		if len(done) != 1 || <-done != nil {
			t.Fatal("small request should use available space initially")
		}
		time.Sleep(300 * time.Millisecond)
		start(MiB)
		if len(done) != 0 || m.Snapshot().Waiting != 2 {
			t.Fatal("older waiter was bypassed without bound")
		}
		m.SetLimit(160)
		if <-done != nil || <-done != nil {
			t.Fatal("could not use additional memory immediately")
		}
		if m.Snapshot().Waiting != 0 {
			t.Fatal("queue did not drain")
		}
	})
}

func TestSaturateAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(Options{LimitMiB: 64, Sampler: func() Sample { return Sample{} }})
		defer m.Close()
		for _, plan := range []Plan{{Held: -1}, {Growth: -1}, {Held: math.MaxInt64}, {Held: 2, Growth: math.MaxInt64}} {
			if _, err := m.Begin(t.Context(), Upload, plan); !errors.Is(err, ErrTooLarge) {
				t.Fatalf("%v: %v", plan, err)
			}
		}
		held, err := m.Begin(t.Context(), Execute, Plan{Growth: 36 * MiB})
		if err != nil {
			t.Fatal(err)
		}
		wait := make(chan error, 1)
		go func() { _, err := m.Begin(context.Background(), Decode, Plan{Growth: 34 * MiB}); wait <- err }()
		synctest.Wait()
		m.Close()
		if err := <-wait; !errors.Is(err, context.Canceled) {
			t.Fatalf("shutdown: %v", err)
		}
		held.Release()
		if m.Snapshot().CommittedBytes != 0 {
			t.Fatal("memory retained after close")
		}
	})
}

func beginHeld(t *testing.T, m *Manager, phase Phase, n int64) *Ticket {
	t.Helper()
	x, err := m.Begin(t.Context(), phase, Plan{Held: n})
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestPreparingPlansMatchIndex(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		rng := rand.New(rand.NewPCG(42, 7))
		var slots [64]*Ticket
		for range 3000 {
			i := rng.IntN(len(slots))
			x := slots[i]
			switch {
			case x == nil:
				slots[i] = beginHeld(t, m, Upload, rng.Int64N(64<<10))
			case x.phase == Execute || rng.IntN(8) == 0:
				x.Release()
				slots[i] = nil
			default:
				phase := x.phase
				if rng.IntN(4) == 0 {
					phase++
				}
				if err := x.Update(t.Context(), phase, Plan{Held: rng.Int64N(64 << 10), Growth: rng.Int64N(64 << 10)}); err != nil {
					t.Fatal(err)
				}
			}
			var total, largest int64
			var count int
			for _, q := range slots {
				if q != nil && preparing(q.phase) {
					n := q.plan.Held + q.plan.Growth
					total += n
					largest = max(largest, n)
					count++
					if m.pendingBodies[q.bodyIndex] != q {
						t.Fatal("wrong ticket at heap index")
					}
				}
			}
			if m.preparing != total || len(m.pendingBodies) != count || m.pendingBodies.largest() != largest {
				t.Fatal("preparation index disagrees with outstanding plans")
			}
		}
		for _, q := range slots {
			if q != nil {
				q.Release()
			}
		}
		if m.preparing != 0 || len(m.pendingBodies) != 0 {
			t.Fatal("outstanding preparations")
		}
		for _, q := range m.pendingBodies[:cap(m.pendingBodies)] {
			if q != nil {
				t.Fatal("heap retained removed ticket")
			}
		}
	})
}

func TestLargestPreparationSurvivesResize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		// A second request temporarily becomes largest while both sides
		// of a buffer copy are charged. On shrink the first one leads again.
		b := beginHeld(t, m, Upload, 18*MiB)
		defer b.Release()
		a := beginHeld(t, m, Upload, 24*MiB)
		defer a.Release()
		if err := a.Update(t.Context(), Upload, Plan{Held: 16 * MiB}); err != nil {
			t.Fatal(err)
		}
		d := beginHeld(t, m, Upload, 0)
		defer d.Release()
		if err := d.Update(t.Context(), Upload, Plan{Held: 4 * MiB}); err != nil {
			t.Fatalf("free space lost after resize: %v", err)
		}
		if s := m.Snapshot(); s.Waited != 0 || s.Uploading != 3 {
			t.Fatal(s)
		}
	})
}

func TestReadyUploadReconsideredWhenLaterDecodeCompletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		ctx := t.Context()
		m.SetLimit(128) // prepare both decoders without using their wait allowance
		other := beginHeld(t, m, Execute, 13*MiB-requestBytes)
		defer other.Release()
		a := beginHeld(t, m, Upload, 0)
		defer a.Release()
		b := beginHeld(t, m, Upload, 0)
		defer b.Release()
		if err := a.Update(ctx, Decode, Plan{Held: 26*MiB - requestBytes}); err != nil {
			t.Fatal(err)
		}
		if err := b.Update(ctx, Decode, Plan{Held: 21*MiB - 2*requestBytes}); err != nil {
			t.Fatal(err)
		}
		m.SetLimit(64)
		first := make(chan error, 1)
		go func() {
			x, err := m.Begin(ctx, Upload, Plan{})
			if x != nil {
				x.Release()
			}
			first <- err
		}()
		synctest.Wait()
		later := make(chan error, 1)
		go func() { later <- b.Update(ctx, Execute, Plan{Growth: 24*MiB - requestBytes}) }()
		synctest.Wait()
		if s := m.Snapshot(); s.Waiting != 2 {
			t.Fatalf("expected two waiters: %+v", s)
		}
		// B can now enter execution. This returns preparation space for the
		// older waiter just before its deadline, with no time for a sample.
		time.Sleep(maxWait - 50*time.Millisecond)
		other.Release()
		synctest.Wait()
		if err := <-later; err != nil {
			t.Fatal(err)
		}
		if len(first) == 0 || <-first != nil {
			t.Fatalf("skipped ready upload: %+v", m.Snapshot())
		}
		if s := m.Snapshot(); s.TimedOut != 0 || s.Waiting != 0 || s.Waited != 2 {
			t.Fatal(s)
		}
	})
}

func TestReadyAfterReturningQueueOverhead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		ctx := t.Context()
		e := beginHeld(t, m, Execute, 20*MiB-requestBytes)
		defer e.Release()
		a := beginHeld(t, m, Execute, 20*MiB-requestBytes)
		defer a.Release()
		b := beginHeld(t, m, Upload, 0)
		defer b.Release()
		d := beginHeld(t, m, Upload, 0)
		defer d.Release()
		// B needs 2 KiB more than is available while D waits. D only needs
		// 1 KiB to grow, freeing the other 3 KiB of its queue overhead.
		extra := int64(64*MiB*94/100-2048) - m.Snapshot().CommittedBytes
		Observe(e.Bind(ctx), 23*MiB, 0)
		first := make(chan error, 1)
		go func() { first <- b.Update(ctx, Decode, Plan{Growth: extra}) }()
		synctest.Wait()
		later := make(chan error, 1)
		go func() { later <- d.Update(ctx, Upload, Plan{Held: 1024}) }()
		synctest.Wait()
		if s := m.Snapshot(); s.Waiting != 2 {
			t.Fatal(s)
		}
		time.Sleep(maxWait - 50*time.Millisecond)
		Observe(e.Bind(ctx), 0, 0)
		synctest.Wait()
		if err := <-later; err != nil {
			t.Fatal(err)
		}
		if len(first) == 0 || <-first != nil {
			t.Fatalf("queue overhead still blocking first waiter: %+v", m.Snapshot())
		}
	})
}
