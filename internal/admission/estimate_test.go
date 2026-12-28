package admission

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestMaterializationCountsAndSaturation(t *testing.T) {
	raw := []byte(`{"k":{},"k":[1,true,null,"x"]}`)
	got, err := scanJSON(raw)
	if err != nil || got.Objects != 2 || got.Arrays != 1 || got.Members != 2 || got.Elements != 4 || got.Strings != 3 || got.Scalars != 3 {
		t.Fatalf("all fields and duplicates: %+v", got)
	}
	if got.materialized() <= 0 || (shape{Objects: math.MaxInt64}).materialized() != math.MaxInt64 ||
		plus(math.MaxInt64, 1) != math.MaxInt64 || times(math.MaxInt64, 2) != math.MaxInt64 || plus(-1, 2) != math.MaxInt64 || times(-1, 2) != math.MaxInt64 || times(0, math.MaxInt64) != 0 {
		t.Fatal("cost overflow")
	}
	if n := testing.AllocsPerRun(100, func() { _, _ = EstimateJSON(raw, Chat, 0) }); n != 0 {
		t.Fatalf("estimated by allocating %v objects", n)
	}
}

func TestStructuralPreflightBeforeGraph(t *testing.T) {
	raw := []byte(`{"unknown":[` + strings.Repeat("{},", 99999) + "{}]}")
	normal, err := EstimateJSON(raw, Chat, 0)
	if err != nil || normal.Decode.Growth < 48*MiB {
		t.Fatal("tiny objects not charged")
	}
	m := New(Options{LimitMiB: 64, Sampler: func() Sample { return Sample{} }})
	defer m.Close()
	if _, err := m.Begin(t.Context(), Decode, normal.Decode); !errors.Is(err, ErrTooLarge) {
		t.Fatal("accepted oversized graph", err)
	}
	if _, err := EstimateJSON(append(raw, 'x'), Chat, 0); !errors.Is(err, ErrInvalidJSON) {
		t.Fatal("syntax hidden by complexity")
	}
	if n := testing.AllocsPerRun(10, func() { _, _ = EstimateJSON(raw, Chat, 0) }); n > 1 {
		t.Fatal("allocated graph during rejection")
	}
	a, _ := EstimateJSON([]byte(`{"unknown":[`+strings.Repeat("0,", 9999)+"0]}"), Chat, 0)
	b, _ := EstimateJSON([]byte(`{"unknown":[]}`), Chat, 0)
	if a.Decode.Growth <= b.Decode.Growth {
		t.Fatal("scalar and array pressure missing")
	}
	long := []byte(`{"messages":[{"content":"` + strings.Repeat("<", 4<<20) + `"}]}`)
	html, err := EstimateJSON(long, Chat, 0)
	if err != nil || html.Execute.Growth < 72*MiB {
		t.Fatal("escaped output not budgeted")
	}
	if _, err := m.Begin(t.Context(), Decode, html.Decode); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
}
func TestEstimatesRespectContentAndCapacity(t *testing.T) {
	for _, c := range []struct {
		key   string
		media bool
	}{
		{"image_url", true}, {"input_audio", true}, {"INPUT_IMAGE", true}, {`\u0069mage_url`, true}, {`m\u006fdel`, false},
		{`unknown\u0062lock`, false}, {"image_urls", false}, {"image", false},
	} {
		b := []byte(`{"` + c.key + `":"text"}`)
		shape, err := scanJSON(b)
		if err != nil || shape.Media != c.media {
			t.Fatal(c.key, shape.Media)
		}
	}
	raw := make([]byte, len(`{"model":"m"}`), 32<<10)
	copy(raw, `{"model":"m"}`)
	for _, kind := range []Kind{Chat, Native, Decisions, Images, AudioJSON} {
		e, err := EstimateJSON(raw, kind, 400)
		if err != nil || e.Decode.Held != int64(cap(raw))+400 || e.Execute.Held < 400 || e.Decode.Growth <= 0 || e.Execute.Growth <= 0 {
			t.Fatal(kind, e)
		}
		if kind == Images && e.Execute.Growth < ImageWorkspace {
			t.Fatal("missing workspace")
		}
	}
	if _, err := EstimateJSON(raw, Kind(42), 0); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
	if _, err := EstimateJSON(raw, Chat, -1); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
}

func TestInFlightObservationProtectsAdmittedWork(t *testing.T) {
	m := New(Options{LimitMiB: 64, Sampler: func() Sample { return Sample{} }})
	defer m.Close()
	lease, err := m.Begin(t.Context(), Execute, Plan{Held: MiB, Growth: 4 * MiB})
	if err != nil {
		t.Fatal(err)
	}
	ctx := lease.Bind(t.Context())
	defer lease.Release()
	Observe(ctx, MiB, 0)
	if err := lease.Update(t.Context(), Execute, Plan{Held: MiB, Growth: 6 * MiB}); err != nil {
		t.Fatal(err)
	}
	Observe(ctx, 0, 0)
	if s := m.Snapshot(); s.ReservedBytes != 6*MiB || s.ResponseBytes != 0 {
		t.Fatal("stale response resurrected", s)
	}
	if err := lease.Update(t.Context(), Execute, Plan{Held: MiB, Growth: 4 * MiB}); err != nil {
		t.Fatal(err)
	}
	original := m.Snapshot().CommittedBytes
	Observe(ctx, 3*MiB, 0)
	if s := m.Snapshot(); s.CommittedBytes != original || s.ResponseBytes != 3*MiB || s.ReservedBytes != MiB {
		t.Fatal("charged actual plus entire forecast", s)
	}
	Observe(ctx, 18*MiB, 54*MiB)
	if s := m.Snapshot(); s.State != "critical" || s.Active != 1 || s.ResponseBytes != 18*MiB {
		t.Fatal(s)
	}
	control, err := m.Begin(t.Context(), Cancel, Plan{Growth: 256 << 10})
	if err != nil {
		t.Fatal("could not cancel after response grew", err)
	}
	control.Release()
	Observe(ctx, 0, 0)
	if s := m.Snapshot(); s.CommittedBytes != original || s.State != "normal" {
		t.Fatal(s)
	}
	lease.Release()
	Observe(ctx, 3*MiB, 0)
	if s := m.Snapshot(); s.ResponseBytes != 0 || s.CommittedBytes != 0 {
		t.Fatal("late observation revived a lease")
	}
}
