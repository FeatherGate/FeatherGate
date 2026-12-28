package admission

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func parallelManager() *Manager {
	return New(Options{LimitMiB: 64, Sampler: func() Sample { return Sample{} }})
}

func parallelDrained(t *testing.T, m *Manager) {
	t.Helper()
	synctest.Wait()
	s := m.Snapshot()
	if s.Active != 0 || s.Uploading != 0 || s.Decoding != 0 || s.Executing != 0 || s.Canceling != 0 ||
		s.Waiting != 0 || s.HeldBytes != 0 || s.ReservedBytes != 0 || s.QueueBytes != 0 || s.CommittedBytes != 0 {
		t.Fatalf("requests or memory still charged: %+v", s)
	}
}

func parallelRun(n int, action func(int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { <-start; action(i) })
	}
	close(start)
	wg.Wait()
}

func TestParallelSmallRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		const n = 192
		var tickets [n]*Ticket
		for _, step := range []struct {
			phase Phase
			plan  Plan
		}{
			{Upload, Plan{}},
			{Decode, Plan{Held: 2 << 10, Growth: 12 << 10}},
			{Execute, Plan{Held: 4 << 10, Growth: 8 << 10}},
		} {
			parallelRun(n, func(i int) {
				var err error
				if step.phase == Upload {
					tickets[i], err = m.Begin(t.Context(), Upload, step.plan)
				} else {
					err = tickets[i].Update(t.Context(), step.phase, step.plan)
				}
				if err != nil {
					t.Errorf("phase %d request %d: %v", step.phase, i, err)
				}
			})
			if t.Failed() {
				t.FailNow()
			}
			s := m.Snapshot()
			if s.Active != n || s.Waiting != 0 || s.Waited != 0 || s.Admitted != n ||
				s.Uploading+s.Decoding+s.Executing != n ||
				(step.phase == Upload && s.Uploading != n) || (step.phase == Decode && s.Decoding != n) ||
				(step.phase == Execute && s.Executing != n) ||
				s.HeldBytes != n*(requestBytes+step.plan.Held) || s.ReservedBytes != n*step.plan.Growth {
				t.Fatalf("phase %d: %+v", step.phase, s)
			}
		}
		parallelRun(2*n, func(i int) { tickets[i%n].Release() })
		parallelDrained(t, m)
	})
}

func TestParallelBurstNeverOvercommits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		const n = 96
		type result struct {
			ticket *Ticket
			err    error
		}
		ready := make(chan result, n)
		start := make(chan struct{})
		for range n {
			go func() {
				<-start
				ticket, err := m.Begin(t.Context(), Execute, Plan{Growth: 4 * MiB})
				ready <- result{ticket, err}
			}()
		}
		close(start)
		// Hold every grant until all contenders have either queued or returned.
		// No simulated time elapses between waves of releases.
		for returned := 0; returned < n; {
			synctest.Wait()
			s := m.Snapshot()
			var granted []*Ticket
			for range len(ready) {
				r := <-ready
				returned++
				if r.err == nil {
					granted = append(granted, r.ticket)
				} else if !errors.Is(r.err, ErrBusy) {
					t.Fatal(r.err)
				}
			}
			if len(granted) == 0 || s.Active != len(granted) || s.Executing != s.Active || s.Waiting != n-returned ||
				s.ReservedBytes != int64(s.Active)*4*MiB || s.CommittedBytes != s.HeldBytes+s.ReservedBytes+s.QueueBytes ||
				s.CommittedBytes > s.LimitBytes || s.PeakBytes > s.LimitBytes || s.TimedOut != 0 {
				t.Fatalf("returned=%d grants=%d: %+v", returned, len(granted), s)
			}
			parallelRun(len(granted), func(i int) { granted[i].Release() })
		}
		if m.Snapshot().PeakWaiting == 0 {
			t.Fatal("burst did not exercise the queue")
		}
		parallelDrained(t, m)
	})
}

func TestParallelBurstIncludingCancellations(t *testing.T) {
	for _, controlsFirst := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			m := parallelManager()
			defer m.Close()
			m.SetLimit(128)
			a := parallelBegin(t, m, Execute, 32*MiB)
			b := parallelBegin(t, m, Execute, 28*MiB)
			m.SetLimit(64)
			// Ordinary work has just under 94% committed. Simultaneous empty
			// cancellations and queued starts must share the remaining space.
			var controls []*Ticket
			fillControls := func() {
				for range 64 {
					x, err := m.Begin(t.Context(), Cancel, Plan{})
					if errors.Is(err, ErrBusy) {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					controls = append(controls, x)
				}
			}
			if controlsFirst {
				fillControls()
			}
			ctx, cancel := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			for range 64 {
				wg.Go(func() {
					x, err := m.Begin(ctx, Execute, Plan{Growth: MiB})
					if err == nil {
						x.Release()
					}
					if !errors.Is(err, context.Canceled) && !errors.Is(err, ErrBusy) {
						t.Errorf("unexpected admission result: %v", err)
					}
				})
			}
			synctest.Wait()
			if !controlsFirst {
				fillControls()
			}
			s := m.Snapshot()
			cancel()
			wg.Wait()
			for _, x := range controls {
				x.Release()
			}
			a.Release()
			b.Release()
			parallelDrained(t, m)
			if s.Canceling == 0 || s.Waiting == 0 || s.CommittedBytes > s.LimitBytes || s.PeakBytes > s.LimitBytes {
				t.Fatalf("controls first=%t: %+v", controlsFirst, s)
			}
		})
	}
}

func parallelBegin(t *testing.T, m *Manager, phase Phase, growth int64) *Ticket {
	t.Helper()
	ticket, err := m.Begin(t.Context(), phase, Plan{Growth: growth})
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func parallelPending(t *testing.T, m *Manager, ctx context.Context, ticket *Ticket, phase Phase, growth int64) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- ticket.Update(ctx, phase, Plan{Held: 1024, Growth: growth}) }()
	synctest.Wait()
	if s := m.Snapshot(); s.Waiting != 1 || len(done) != 0 {
		t.Fatalf("expected one pending update: %+v", s)
	}
	return done
}

func TestParallelQueuedUpdateAfterLimitChange(t *testing.T) {
	for _, mib := range []int64{45, 32} {
		synctest.Test(t, func(t *testing.T) {
			m := parallelManager()
			defer m.Close()
			a := parallelBegin(t, m, Execute, 20*MiB)
			b := parallelBegin(t, m, Execute, 20*MiB)
			x := parallelBegin(t, m, Upload, 0)
			done := parallelPending(t, m, t.Context(), x, Decode, 26*MiB)
			m.SetLimit(mib)
			synctest.Wait()
			s := m.Snapshot()
			if s.LimitBytes != mib*MiB || s.Executing != 2 || s.ReservedBytes != 40*MiB {
				t.Fatalf("shrinking displaced existing work: %+v", s)
			}
			if mib == 32 {
				// A 26 MiB request can never fit the new per-request ceiling.
				if s.Waiting != 0 || len(done) != 1 || !errors.Is(<-done, ErrTooLarge) {
					t.Fatalf("impossible update left in queue: %+v", s)
				}
				a.Release()
				b.Release()
			} else {
				a.Release()
				synctest.Wait()
				if s := m.Snapshot(); s.Active != 2 || s.Uploading != 1 || s.Waiting != 1 || len(done) != 0 {
					t.Fatalf("granted before sufficient headroom: %+v", s)
				}
				b.Release()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if s := m.Snapshot(); s.Active != 1 || s.Decoding != 1 || s.Waiting != 0 || s.ReservedBytes != 26*MiB {
					t.Fatalf("update after drainage: %+v", s)
				}
			}
			x.Release()
			parallelDrained(t, m)
		})
	}
}

func TestParallelCancelAndRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		for i := range 64 {
			block := parallelBegin(t, m, Execute, 32*MiB)
			x := parallelBegin(t, m, Upload, 0)
			ctx, cancel := context.WithCancel(t.Context())
			done := parallelPending(t, m, ctx, x, Decode, 33*MiB)
			if i == 0 {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("withdrawal: %v", err)
				}
				block.Release()
				x.Release()
			} else {
				actions := []func(){block.Release, x.Release, cancel, x.Release}
				parallelRun(len(actions), func(j int) { actions[j]() })
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Fatalf("handoff %d: %v", i, err)
				}
			}
			parallelDrained(t, m)
		}
	})
}

func TestParallelCumulativeWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		block := parallelBegin(t, m, Execute, 32*MiB)
		x := parallelBegin(t, m, Upload, 0)
		first := parallelPending(t, m, t.Context(), x, Decode, 33*MiB)
		time.Sleep(1250 * time.Millisecond)
		block.Release()
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		if err := x.Update(t.Context(), Decode, Plan{Held: 1024}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(600 * time.Millisecond) // work outside the queue is free
		block = parallelBegin(t, m, Execute, 32*MiB)
		start := time.Now()
		second := parallelPending(t, m, t.Context(), x, Execute, 33*MiB)
		if err := <-second; !errors.Is(err, ErrBusy) || time.Since(start) != 750*time.Millisecond {
			t.Fatalf("second wait lasted %v, err=%v", time.Since(start), err)
		}
		if s := m.Snapshot(); s.TimedOut != 1 || s.Waiting != 0 {
			t.Fatalf("timeout accounting: %+v", s)
		}
		x.Release()
		block.Release()
		parallelDrained(t, m)
	})
}

func TestParallelSlowBodyGrowth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		sizes := []int{200 << 10, 200 << 10, 5 << 20, 5 << 20}
		body := strings.Repeat("a", 5<<20)
		resume := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(resume) })
		defer unblock()
		paused := make(chan struct{}, len(sizes))
		done := make(chan error, len(sizes))
		for _, size := range sizes {
			go func() {
				x, err := m.Begin(t.Context(), Upload, Plan{})
				if err != nil {
					done <- err
					return
				}
				defer x.Release()
				src := strings.NewReader(body[:size])
				stop := sync.OnceFunc(func() { paused <- struct{}{}; <-resume })
				reader := bodyReaderFunc(func(p []byte) (int, error) {
					stop()
					return src.Read(p)
				})
				r := http.MaxBytesReader(nil, io.NopCloser(reader), 64*MiB)
				got, err := x.Read(t.Context(), r, int64(size), 64*MiB)
				if err == nil && len(got) != size {
					err = io.ErrUnexpectedEOF
				}
				done <- err
			}()
		}
		synctest.Wait()
		if len(paused) != len(sizes) {
			t.Fatalf("only %d of %d uploads reached the reader", len(paused), len(sizes))
		}
		time.Sleep(800 * time.Millisecond)
		if s := m.Snapshot(); s.Uploading != len(sizes) || s.Waiting != 0 || s.HeldBytes > int64(len(sizes))*(requestBytes+4096) {
			t.Fatalf("stalled uploads: %+v", s)
		}
		parallelBegin(t, m, Execute, MiB).Release()
		unblock()
		for range sizes {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		parallelDrained(t, m)
	})
}

func TestParallelContendedGrowth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		type result struct {
			x   *Ticket
			err error
		}
		grown := make(chan result, 2)
		start := make(chan struct{})
		for range 2 {
			x, err := m.Begin(t.Context(), Upload, Plan{Held: 12 * MiB})
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				<-start
				grown <- result{x, x.Update(t.Context(), Upload, Plan{Held: 31 * MiB})}
			}()
		}
		close(start)
		synctest.Wait()
		// Both old buffers fit. Both growth peaks together do not. At least
		// one owner must be able to finish without waiting for its peer.
		if s := m.Snapshot(); len(grown) != 1 || s.Waiting != 1 || s.Uploading != 2 {
			t.Fatalf("growth contention: %+v", s)
		}
		for range 2 {
			r := <-grown
			if r.err != nil {
				t.Fatal(r.err)
			}
			if err := r.x.Update(t.Context(), Decode, Plan{Held: 19 * MiB, Growth: 15 * MiB}); err != nil {
				t.Fatal(err)
			}
			r.x.Release()
		}
		parallelDrained(t, m)
	})
}
