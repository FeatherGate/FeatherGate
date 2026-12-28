package admission

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// The sample taken during decode already includes the resulting objects.
// The execution plan retains them and needs only another 512 KiB in total.
func TestDecodeCommitmentMovesToHeldWhileQueued(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var live atomic.Bool
			m := New(Options{LimitMiB: 64, Sampler: func() Sample {
				if !live.Load() {
					return Sample{}
				}
				return Sample{RSS: 41 * MiB, CgroupKnown: blocked, CgroupLimit: 256 * MiB}
			}})
			defer m.Close()
			x, err := m.Begin(t.Context(), Decode, Plan{Held: MiB, Growth: 21*MiB + MiB/2})
			if err != nil {
				t.Fatal(err)
			}
			defer x.Release()
			live.Store(true)
			time.Sleep(samplePeriod + time.Millisecond)
			synctest.Wait()
			before := m.Snapshot()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- x.Update(ctx, Execute, Plan{Held: 11*MiB + MiB/2, Growth: 11*MiB + MiB/2}) }()
			synctest.Wait()
			now := m.Snapshot()
			if now.Decoding != 1 || now.Waiting != 1 || now.HeldBytes != requestBytes+11*MiB+MiB/2 || now.ReservedBytes != 11*MiB || now.CommittedBytes-now.QueueBytes != before.CommittedBytes {
				t.Fatalf("failed to account for decoded objects: %+v", now)
			}
			time.Sleep(samplePeriod)
			synctest.Wait()
			if blocked {
				if s := m.Snapshot(); s.Waiting != 1 || s.Executing != 0 {
					t.Fatal("ignored cgroup", s)
				}
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else {
				if len(done) != 1 || <-done != nil {
					t.Fatalf("still waiting after next sample: %+v", m.Snapshot())
				}
				if s := m.Snapshot(); s.Executing != 1 || s.CommittedBytes != before.CommittedBytes+MiB/2 {
					t.Fatal(s)
				}
			}
			x.Release()
			parallelDrained(t, m)
		})
	}
}

// No collector runs inside the ledger lock. A collection is a request for
// a new sample, never permission to reuse the optimistic estimate.
func TestStalledDecodeRecovery(t *testing.T) {
	for _, tc := range []struct {
		name             string
		pressure         Sample
		collect, unblock bool
	}{
		{"recoverable", Sample{RSS: 41 * MiB, HeapObjects: 32 * MiB}, true, true},
		{"pinned", Sample{RSS: 41 * MiB, HeapObjects: 32 * MiB}, true, false},
		{"native", Sample{RSS: 56 * MiB, HeapObjects: 4 * MiB}, false, false},
		{"host", Sample{RSS: 41 * MiB, HeapObjects: 32 * MiB, HostTotal: 512 * MiB, HostAvailable: 20 * MiB, HostKnown: true}, false, false},
		{"cgroup", Sample{RSS: 41 * MiB, HeapObjects: 32 * MiB, CgroupLimit: 128 * MiB, CgroupAvailable: 20 * MiB, CgroupKnown: true}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				idle := Sample{RSS: 5 * MiB}
				var current atomic.Pointer[Sample]
				current.Store(&idle)
				m := New(Options{LimitMiB: 64, Sampler: func() Sample { return *current.Load() }})
				defer m.Close()
				var calls atomic.Int32
				m.mu.Lock()
				m.recovery.collect = func() {
					if s := m.Snapshot(); s.Waiting != 1 || s.Decoding != 0 {
						t.Error("granted before real measurement", s)
					}
					calls.Add(1)
					after := *current.Load()
					if tc.unblock {
						after = idle
					}
					after.GCCycles++
					current.Store(&after)
				}
				m.mu.Unlock()
				x := beginHeld(t, m, Upload, 0)
				defer x.Release()
				current.Store(&tc.pressure)
				time.Sleep(samplePeriod + time.Millisecond)
				synctest.Wait()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- x.Update(ctx, Decode, Plan{Growth: 22 * MiB}) }()
				synctest.Wait()
				if s := m.Snapshot(); s.Waiting != 1 || calls.Load() != 0 {
					t.Fatal("not queued", s)
				}
				time.Sleep(samplePeriod)
				synctest.Wait()
				if tc.unblock {
					if len(done) != 1 || <-done != nil {
						t.Fatal("legitimate wakeup missed", m.Snapshot())
					}
				} else {
					// Completions on the control path must not trigger repeated full
					// collections for this same blocked request.
					for range 2 {
						beginHeld(t, m, CancelProbe, 0).Release()
						time.Sleep(650 * time.Millisecond)
						synctest.Wait()
					}
					if len(done) != 0 || m.Snapshot().Waiting != 1 {
						t.Fatal("admitted against real pressure")
					}
					cancel()
					if err := <-done; !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				}
				want := uint64(0)
				if tc.collect {
					want = 1
				}
				if s := m.Snapshot(); s.PressureGC != want || uint64(calls.Load()) != want {
					t.Fatalf("pressure GC count=%d hook=%d want=%d", s.PressureGC, calls.Load(), want)
				}
				x.Release()
				parallelDrained(t, m)
			})
		})
	}
}

func TestNaturalCollectionAndCancelDuringRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cycles atomic.Uint64
		m := New(Options{LimitMiB: 64, Sampler: func() Sample {
			if cycles.Load() == 0 {
				return Sample{RSS: 5 * MiB}
			}
			return Sample{RSS: 41 * MiB, HeapObjects: 32 * MiB, GCCycles: cycles.Load()}
		}})
		defer m.Close()
		collecting, resume := make(chan struct{}), make(chan struct{})
		m.mu.Lock()
		m.recovery.collect = func() { close(collecting); <-resume }
		m.mu.Unlock()
		x := beginHeld(t, m, Upload, 0)
		defer x.Release()
		cycles.Store(1)
		time.Sleep(samplePeriod + time.Millisecond)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- x.Update(ctx, Decode, Plan{Growth: 22 * MiB}) }()
		synctest.Wait()
		cycles.Store(2)
		time.Sleep(samplePeriod)
		synctest.Wait()
		select {
		case <-collecting:
			close(resume)
			t.Fatal("forced collection just after natural GC")
		default:
		}
		time.Sleep(samplePeriod)
		synctest.Wait()
		select {
		case <-collecting:
		default:
			close(resume)
			t.Fatal("stalled queue not checked")
		}
		cancel()
		err := <-done
		s := m.Snapshot()
		close(resume)
		synctest.Wait()
		if !errors.Is(err, context.Canceled) || s.Waiting != 0 || s.QueueBytes != 0 || m.Snapshot().PressureGC != 1 {
			t.Fatal("cancel while collecting", err, s)
		}
		x.Release()
		parallelDrained(t, m)
	})
}
