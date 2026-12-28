package admission

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"testing/synctest"
)

func TestEncodedRequestSurvivesResponseAndRetry(t *testing.T) {
	m := New(Options{LimitMiB: 128, Sampler: func() Sample { return Sample{} }})
	defer m.Close()
	// Six MiB of input, 22 MiB of build space, another eight for output.
	base := Plan{Held: 6 * MiB, Growth: 30 * MiB, build: 22 * MiB}
	x, err := m.Begin(t.Context(), Execute, base)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Release()
	ctx := x.Bind(t.Context())
	check := func(held, reserved, response int64) {
		t.Helper()
		snap := m.Snapshot()
		if snap.HeldBytes != held*MiB+requestBytes || snap.ReservedBytes != reserved*MiB || snap.ResponseBytes != response*MiB || snap.Admitted != 1 || snap.Waiting != 0 {
			t.Fatalf("want held=%d reserved=%d output=%d MiB, got %+v", held, reserved, response, snap)
		}
	}
	check(6, 30, 0)
	// A custom encoder without an observed body must retain the full allowance.
	Selected(ctx)
	check(6, 30, 0)
	Retry(ctx)
	Encoded(ctx, 4<<20)
	check(10, 26, 0)
	Observe(ctx, 2*MiB, MiB)
	check(12, 24, 2)
	Selected(ctx)
	Selected(ctx)
	check(12, 6, 2)
	Observe(ctx, 0, 0)
	check(10, 8, 0)
	Observe(ctx, 11*MiB, 7*MiB)
	check(21, 7, 11)
	Retry(ctx)
	check(6, 30, 0)
	Encoded(ctx, 5<<20)
	Observe(ctx, 3*MiB, 29*MiB)
	Selected(ctx)
	check(14, 29, 3)
	Retry(ctx)
	check(6, 30, 0)
	// A larger-than-predicted encoding cannot borrow other allowances.
	Encoded(ctx, 24<<20)
	check(30, 8, 0)
	Selected(ctx)
	check(30, 8, 0)
	if err := x.Update(ctx, Execute, base); err != nil {
		t.Fatal(err)
	}
	check(6, 30, 0)
	x.Release()
	Retry(ctx)
	Encoded(ctx, 1024)
	Selected(ctx)
	Observe(ctx, MiB, 0)
	if s := m.Snapshot(); s.Active != 0 || s.CommittedBytes != 0 || s.ResponseBytes != 0 {
		t.Fatal(s)
	}
}

func TestSelectionDispatchesOnlyWhenSpaceReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := parallelManager()
		defer m.Close()
		m.SetLimit(128)
		x, err := m.Begin(t.Context(), Execute, Plan{Held: 12 * MiB, Growth: 22 * MiB, build: 20 * MiB})
		if err != nil {
			t.Fatal(err)
		}
		ctx := x.Bind(t.Context())
		peer := beginHeld(t, m, Execute, 24*MiB)
		m.SetLimit(64) // keep all new requests above the elastic cutoff
		done := make(chan error, 1)
		go func() {
			v, e := m.Begin(context.Background(), Upload, Plan{})
			if v != nil {
				v.Release()
			}
			done <- e
		}()
		synctest.Wait()
		if s := m.Snapshot(); s.Waiting != 1 || s.State != "high" {
			t.Fatal(s)
		}
		Encoded(ctx, 3<<20)
		synctest.Wait()
		if s := m.Snapshot(); s.Waiting != 1 || s.ResponseBytes != 0 {
			t.Fatalf("premature release: %+v", s)
		}
		Selected(ctx)
		synctest.Wait()
		if len(done) != 1 || <-done != nil {
			t.Fatal("waiting upload missed the release")
		}
		peer.Release()
		x.Release()
		parallelDrained(t, m)
	})
}

func TestBuildSpaceIsSeparateFromOtherCommitments(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"user","content":"` + strings.Repeat("<", 4096) + `"}]}`)
	for _, kind := range []Kind{Chat, Images, Native, Decisions} {
		e, err := EstimateJSON(raw, kind, 0)
		if err != nil {
			t.Fatal(err)
		}
		p := e.Execute
		if p.build == 0 || p.build > p.Growth || p.build < int64(len(raw)*2) {
			t.Fatal(kind, p)
		}
		floor := int64(0)
		switch kind {
		case Images:
			floor = ImageWorkspace
		case Native, Decisions:
			floor = ResponsePlan().Growth
		}
		q := (attemptMemory{encoded: 16 << 10, selected: true}).plan(p)
		if q.Held != p.Held+16<<10 || q.Growth < floor {
			t.Fatal(kind, p, q)
		}
	}
	upload := Multipart(bytes.Repeat([]byte{'a'}, 1<<20)).Execute
	rebuilt := (attemptMemory{encoded: MiB + 1024, selected: true}).plan(upload)
	if rebuilt.Held != 2*MiB+1024 || rebuilt.Growth < MiB {
		t.Fatal(rebuilt)
	}
	// The discount applies only after validation and must not reduce the
	// pre-decode graph bound, encoded-body estimate or response headroom.
	e, err := EstimateJSON(raw, Chat, 0)
	if err != nil {
		t.Fatal(err)
	}
	p := e.Execute.CompactText(1)
	if e.Execute.Held-p.Held != 256 || p.Growth != e.Execute.Growth || p.build != e.Execute.build || e.Execute.CompactText(0) != e.Execute {
		t.Fatal(e, p)
	}
}
