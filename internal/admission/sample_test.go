package admission

import (
	"math"
	"testing"
)

func TestResolveLimit(t *testing.T) {
	const unit = 1 << 20
	both := Sample{HostTotal: 2000 * unit, CgroupLimit: 1500 * unit}
	for _, tc := range []struct {
		name   string
		manual int64
		sample Sample
		want   Limit
	}{
		{"auto fallback", 0, Sample{}, Limit{256 * unit, "fallback", false}},
		{"auto host", 0, both, Limit{800 * unit, "host", false}},
		{"auto cgroup", 0, Sample{HostTotal: 4000 * unit, CgroupLimit: 1000 * unit}, Limit{800 * unit, "cgroup", false}},
		{"only cgroup", 0, Sample{CgroupLimit: 101}, Limit{80, "cgroup", false}},
		{"manual without data", 900, Sample{}, Limit{900 * unit, "manual", false}},
		{"manual beyond auto", 1200, both, Limit{1200 * unit, "manual", false}},
		{"manual at edge", 1350, both, Limit{1350 * unit, "manual", false}},
		{"manual clamped to container", 1351, both, Limit{1350 * unit, "cgroup", true}},
		{"manual clamped to host", 3000, Sample{HostTotal: 2000 * unit}, Limit{1800 * unit, "host", true}},
		{"no multiplication overflow", math.MaxInt64, both, Limit{1350 * unit, "cgroup", true}},
		{"saturated manual", math.MaxInt64, Sample{}, Limit{math.MaxInt64, "manual", true}},
		{"no ratio overflow", 0, Sample{HostTotal: math.MaxInt64}, Limit{3689348814741910322, "host", false}},
		{"sub-page capacity", 0, Sample{CgroupLimit: 1}, Limit{1, "cgroup", false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveLimit(tc.manual, tc.sample); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSampleRuntime(t *testing.T) {
	// Do not assume GC has completed or that there are any free, unreturned pages.
	read := newSampler(func(s *Sample) { s.HostTotal = 1000 })
	s := read()
	if s.HostTotal != 1000 || s.GoBytes <= 0 || s.HeapObjects <= 0 || s.HeapFree < 0 || s.GoBytes < s.HeapObjects+s.HeapFree {
		t.Fatalf("unexpected runtime reading: %+v", s)
	}
	t.Run("concurrent", func(t *testing.T) {
		for range 8 {
			t.Run("sample", func(t *testing.T) {
				t.Parallel()
				if got := read(); got.GCCycles < s.GCCycles || got.GoBytes <= 0 {
					t.Errorf("unexpected repeated reading: %+v", got)
				}
			})
		}
	})
}
