package admission

import (
	"errors"
	"math"
	"os"
	"strconv"
	"testing"
	"testing/fstest"
	"testing/synctest"
)

func procFiles(entries map[string]string) fstest.MapFS {
	files := fstest.MapFS{}
	for name, value := range entries {
		files[name] = &fstest.MapFile{Data: []byte(value)}
	}
	return files
}

// Aggregate fields are a public summary. Per-level decisions have a separate regression.
func summaryOf(s Sample) Sample { s.groups = nil; return s }

func TestLinuxMemoryV2(t *testing.T) {
	files := procFiles(map[string]string{
		"proc/meminfo":     "MemTotal:     10000 kB\nMemFree: 10 kB\nMemAvailable:  200 kB\n",
		"proc/self/statm":  "987 77 12 0 0 0 0\n",
		"proc/self/cgroup": "1:cpu:/host\n0::/team one/app:worker/batch\n",
		"proc/self/mountinfo": "1 2 0:12 / / rw - other cgroup2 ro\n" +
			"2 3 0:15 /team /wrong rw - cgroup2 cgroup rw\n" +
			"3 4 0:16 /team\\040one /sys/mem\\040controller ro shared:3 - cgroup2 cgroup rw\n",
		"wrong/memory.max":                                   "10",
		"sys/memory.max":                                     "11",
		"sys/mem controller/memory.max":                      "8000\n",
		"sys/mem controller/memory.current":                  "7900\n",
		"sys/mem controller/app:worker/memory.max":           "max\n",
		"sys/mem controller/app:worker/batch/memory.max":     "5000\n",
		"sys/mem controller/app:worker/batch/memory.current": "1700\n",
	})
	read := linuxSampler(files)
	var got Sample
	read(&got)
	want := Sample{
		HostTotal: 10000 << 10, HostAvailable: 200 << 10, HostKnown: true,
		RSS:         int64(77 * os.Getpagesize()),
		CgroupLimit: 5000, CgroupAvailable: 100, CgroupKnown: true,
	}
	if summaryOf(got) != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// A lower limit can take effect while current usage is above it.
	files["sys/mem controller/memory.max"].Data = []byte("4000")
	files["proc/meminfo"].Data = []byte("MemAvailable: 0 kB\nMemTotal: 10000 kB")
	got = Sample{}
	read(&got)
	want.CgroupLimit, want.CgroupAvailable, want.HostAvailable = 4000, 0, 0
	if summaryOf(got) != want {
		t.Fatalf("after shrink: got %+v, want %+v", got, want)
	}
	// Moving to a different mount should drop all the old constraints.
	files["proc/self/cgroup"].Data = []byte("0::/team")
	mounts := files["proc/self/mountinfo"]
	delete(files, "proc/self/mountinfo")
	got = Sample{}
	read(&got)
	if got.CgroupLimit != 0 || got.CgroupKnown {
		t.Fatalf("stale after migration: %+v", got)
	}
	files["proc/self/mountinfo"] = mounts
	got = Sample{}
	read(&got)
	want.CgroupLimit, want.CgroupKnown = 10, false
	if summaryOf(got) != want {
		t.Fatalf("after migration: got %+v, want %+v", got, want)
	}
}

func TestLinuxMemoryV1Hybrid(t *testing.T) {
	files := procFiles(map[string]string{
		"proc/self/cgroup": "0::/\n1:cpu:/test\n3:cpuacct,memory,devices:/parent/test\n",
		"proc/self/mountinfo": "1 2 0:11 / /unified rw - cgroup2 cgroup rw\n" +
			"2 3 0:12 / /cpu rw - cgroup cgroup rw,cpu\n" +
			"3 4 0:13 / /mem rw - cgroup cgroup rw,cpuacct,memory,devices\n",
		"unified/memory.max":                    "1",
		"cpu/memory.limit_in_bytes":             "2",
		"mem/memory.limit_in_bytes":             "9223372036854771712\n",
		"mem/parent/memory.limit_in_bytes":      "500\n",
		"mem/parent/memory.usage_in_bytes":      "420\n",
		"mem/parent/test/memory.limit_in_bytes": "700\n",
		"mem/parent/test/memory.usage_in_bytes": "640\n",
	})
	read := linuxSampler(files)
	var got Sample
	read(&got)
	if want := (Sample{CgroupLimit: 500, CgroupAvailable: 60, CgroupKnown: true}); summaryOf(got) != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// A missing parent's usage must not erase its limit or the child's reading.
	delete(files, "mem/parent/memory.usage_in_bytes")
	got = Sample{}
	read(&got)
	if got.CgroupLimit != 500 || got.CgroupAvailable != 60 || !got.CgroupKnown {
		t.Fatalf("partly readable hierarchy: %+v", got)
	}
	delete(files, "mem/parent/memory.limit_in_bytes")
	got = Sample{}
	read(&got)
	if summaryOf(got) != (Sample{CgroupLimit: 500, CgroupAvailable: 60, CgroupKnown: true}) {
		t.Fatalf("missing parent should preserve tighter prior limit: %+v", got)
	}
	files["mem/parent/test/memory.limit_in_bytes"].Data = []byte("-1")
	got = Sample{}
	read(&got)
	if summaryOf(got) != (Sample{CgroupLimit: 500}) {
		t.Fatalf("missing controller is not proof of unlimited capacity: %+v", got)
	}
	files["mem/parent/memory.limit_in_bytes"] = &fstest.MapFile{Data: []byte("18446744073709551615\n")}
	got = Sample{}
	read(&got)
	if summaryOf(got) != (Sample{CgroupUnlimited: true}) {
		t.Fatalf("unlimited v1 hierarchy: %+v", got)
	}
}

func TestLinuxZeroLimit(t *testing.T) {
	files := procFiles(map[string]string{
		"proc/self/cgroup":        "0::/leaf\n",
		"proc/self/mountinfo":     "1 2 0:11 / /mem rw - cgroup2 cgroup rw\n",
		"mem/memory.max":          "100",
		"mem/leaf/memory.max":     "0",
		"mem/leaf/memory.current": "100000",
		"mem/leaf/memory.stat":    "inactive_file 100000\n",
	})
	var got Sample
	linuxSampler(files)(&got)
	if summaryOf(got) != (Sample{CgroupLimit: 1, CgroupKnown: true}) || ResolveLimit(0, got).Bytes != 1 {
		t.Fatalf("zero limit should have zero headroom: %+v", got)
	}
}

func TestLinuxLimitTransitions(t *testing.T) {
	files := procFiles(map[string]string{
		"proc/self/cgroup":        "0::/leaf\n",
		"proc/self/mountinfo":     "1 2 0:11 / /mem rw - cgroup2 cgroup rw\n",
		"mem/memory.max":          "max",
		"mem/leaf/memory.max":     "100",
		"mem/leaf/memory.current": "100",
	})
	read := linuxSampler(files)
	check := func(want Sample) {
		t.Helper()
		var got Sample
		read(&got)
		if summaryOf(got) != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	check(Sample{CgroupLimit: 100, CgroupKnown: true})
	files["mem/leaf/memory.max"].Data = []byte("max\n")
	check(Sample{CgroupUnlimited: true})
	files["mem/memory.max"].Data = []byte("bad")
	check(Sample{})
	delete(files, "mem/memory.max")
	check(Sample{})
	// The actual v2 hierarchy root has no memory.max. A namespace rooted
	// at a non-root cgroup has cgroup.type and cannot use this exception.
	files["mem/cgroup.controllers"] = &fstest.MapFile{Data: []byte("cpu memory pids\n")}
	files["mem/cgroup.type"] = &fstest.MapFile{Data: []byte("domain\n")}
	check(Sample{})
	delete(files, "mem/cgroup.type")
	check(Sample{CgroupUnlimited: true})
	files["mem/leaf/memory.max"].Data = []byte("200")
	check(Sample{CgroupLimit: 200, CgroupKnown: true, CgroupAvailable: 100})
}

func TestLinuxCacheCredit(t *testing.T) {
	files := procFiles(map[string]string{
		"proc/self/cgroup":        "0::/leaf\n",
		"proc/self/mountinfo":     "1 2 0:11 / /mem rw - cgroup2 cgroup rw\n",
		"mem/memory.max":          "2000",
		"mem/memory.current":      "2000",
		"mem/memory.stat":         "inactive_file 500\nfile_dirty 100\nfile_writeback 40\nshmem 60\n",
		"mem/leaf/memory.max":     "1000",
		"mem/leaf/memory.current": "1000",
		"mem/leaf/memory.stat":    "inactive_file 800\nactive_file 150\ninactive_anon 50\n",
	})
	read := linuxSampler(files)
	for _, tc := range []struct {
		stat string
		want int64
	}{
		{string(files["mem/memory.stat"].Data), 150},
		{"inactive_file 1600\n", 418}, // the leaf is now tighter
		{"inactive_file 100\nfile_dirty 110\n", 0},
		{"inactive_file 100\nshmem 9223372036854775807\nfile_writeback 1\n", 0},
		{"inactive_file 800\nfile_dirty invalid\n", 0},
		{"active_file 2000\n", 200},
		{"active_file 400\ninactive_file 300\nfile_dirty 100\n", 150},
		{"active_file 400\ninactive_file 100\nfile_writeback 300\n", 25},
		{"active_file 400\ninactive_file 100\nfile 180\n", 60},
		{"active_file 400\ninactive_file 100\nfile 0\n", 0},
		{"active_file 400\ninactive_file invalid\n", 0},
		{"active_file -1\ninactive_file 800\n", 0},
		{"active_file 9223372036854775807\ninactive_file 100\nshmem 9223372036854775807\n", 0},
		{"", 0},
	} {
		files["mem/memory.stat"].Data = []byte(tc.stat)
		var got Sample
		read(&got)
		if summaryOf(got) != (Sample{CgroupLimit: 1000, CgroupKnown: true, CgroupAvailable: tc.want}) {
			t.Errorf("stat %q got %+v, want remaining %d", tc.stat, got, tc.want)
		}
	}
	// v1's local counters omit descendant pages.
	v1 := "inactive_file 500\ntotal_inactive_file 300\ntotal_dirty 40\ntotal_writeback 20\ntotal_shmem 20\n"
	if got := cacheCredit(v1, 1000, 1000, true); got != 110 {
		t.Fatalf("v1 cache credit: got %d, want 110", got)
	}
	v1 += "active_file 500\ntotal_active_file 160\ntotal_cache 380\n"
	if got := cacheCredit(v1, 1000, 1000, true); got != 120 {
		t.Fatalf("v1 active credit: got %d, want 120", got)
	}
	if got := cacheCredit("active_file 68719476736", 64<<30, 64<<30, false); got != 512*MiB {
		t.Fatalf("active credit above cap: %d", got)
	}
}

func TestLinuxMemoryUnknown(t *testing.T) {
	for name, entries := range map[string]map[string]string{
		"missing procfs": {},
		"overflow": {
			"proc/meminfo":    "MemTotal: 9223372036854775807 kB\nMemAvailable: -1 kB\n",
			"proc/self/statm": "100 9223372036854775807",
		},
		"unusable": {
			"proc/meminfo":            "MemTotal: 8 MB\nMemAvailable: 2\n",
			"proc/self/statm":         "100",
			"proc/self/cgroup":        "0::/self",
			"proc/self/mountinfo":     "1 2 0:11 / /mem rw - cgroup2 cgroup rw\n",
			"mem/memory.max":          "max",
			"mem/self/memory.max":     "bad",
			"mem/self/memory.current": "40",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var got Sample
			linuxSampler(procFiles(entries))(&got)
			if summaryOf(got) != (Sample{}) {
				t.Fatalf("unavailable data: %+v", got)
			}
		})
	}
}

func TestLinuxMountBoundary(t *testing.T) {
	for _, tc := range []struct {
		root, member string
		want         int64
	}{
		{"/", "/", 100},
		{"/private", "/", 100},
		{"/", "/../../private", 100},
		{"/", "/a/../../private", 0},
		{"/a", "/ab", 0},
		{"/a", "/a/b", 50},
		{"/../a", "/../a/b", 50},
		{"/a", "/a", 100},
		{"/a", "b", 0},
	} {
		t.Run(tc.root+" "+tc.member, func(t *testing.T) {
			files := procFiles(map[string]string{
				"proc/self/cgroup":       "0::" + tc.member + "\n",
				"proc/self/mountinfo":    "1 2 0:11 " + tc.root + " /sys/mem rw - cgroup2 cgroup rw\n",
				"sys/mem/memory.max":     "100",
				"sys/mem/b/memory.max":   "50",
				"sys/private/memory.max": "1",
				"private/memory.max":     "2",
			})
			var got Sample
			linuxSampler(files)(&got)
			if got.CgroupLimit != tc.want || got.CgroupKnown {
				t.Fatalf("unexpected hierarchy: %+v", got)
			}
		})
	}
}

// Two reads of the same file can move almost all clean cache to active_file.
// Admission should see some reclaimable space even if no new allocations
// are driving kernel reclaim, without treating the whole file as free RAM.
func TestLinuxActiveCacheAdmission(t *testing.T) {
	const limit = 1024 * MiB
	const used = 1006 * MiB
	const cached = 921 * MiB
	n := func(b int64) string { return strconv.FormatInt(b, 10) }
	files := procFiles(map[string]string{
		"proc/self/cgroup":        "0::/leaf\n",
		"proc/self/mountinfo":     "1 2 0:11 / /mem rw - cgroup2 cgroup rw\n",
		"mem/memory.max":          "max",
		"mem/leaf/memory.max":     n(limit),
		"mem/leaf/memory.current": n(used),
		"mem/leaf/memory.stat":    "active_file " + n(cached) + "\nfile " + n(cached) + "\n",
	})
	read := linuxSampler(files)
	var got Sample
	read(&got)
	if want := limit - used + limit/10; got.CgroupAvailable != want {
		t.Fatalf("active cache leaves %d bytes, want %d", got.CgroupAvailable, want)
	}
	synctest.Test(t, func(t *testing.T) {
		m := New(Options{Sampler: func() Sample { return got }})
		defer m.Close()
		if s := m.Snapshot(); s.Source != "cgroup" || s.LimitBytes != limit*8/10 {
			t.Fatal(s)
		}
		small, err := m.Begin(t.Context(), Execute, Plan{Growth: MiB})
		if err != nil {
			t.Fatal(err)
		}
		small.Release()
		if m.Snapshot().Waited != 0 {
			t.Fatal("small request waited for reclaim")
		}
		if x, err := m.Begin(t.Context(), Execute, Plan{Growth: 256 * MiB}); x != nil || !errors.Is(err, ErrBusy) {
			t.Fatal("overcredited hot cache", err)
		}
	})
	for _, key := range []string{"file_dirty", "file_writeback", "shmem"} {
		files["mem/leaf/memory.stat"].Data = []byte("active_file " + n(cached) + "\n" + key + " " + n(cached) + "\n")
		var s Sample
		read(&s)
		if s.CgroupAvailable != limit-used {
			t.Fatalf("credited %s: %+v", key, s)
		}
	}
	files["mem/leaf/memory.stat"].Data = []byte("active_file " + n(cached) + "\n")
	files["mem/memory.max"].Data = []byte(n(2 * limit))
	files["mem/memory.current"] = &fstest.MapFile{Data: []byte(n(2*limit - 2*MiB))}
	var tight Sample
	read(&tight)
	if tight.CgroupAvailable != 2*MiB {
		t.Fatalf("ignored parent: %+v", tight)
	}
}

func TestLinuxGroupPressureUsesEachLimit(t *testing.T) {
	const gib = 1024 * MiB
	n := func(b int64) string { return strconv.FormatInt(b, 10) }
	files := procFiles(map[string]string{
		"proc/self/cgroup":    "0::/leaf\n",
		"proc/self/mountinfo": "1 2 0:11 / /mem rw - cgroup2 cgroup rw\n",
		"mem/memory.max":      n(8 * gib), "mem/memory.current": n(8 * gib),
		"mem/memory.stat":     "active_file " + n(gib) + "\n",
		"mem/leaf/memory.max": n(gib), "mem/leaf/memory.current": n(80 * MiB),
	})
	read := linuxSampler(files)
	sample := func() Sample { var s Sample; read(&s); return s }
	m := New(Options{Sampler: sample})
	s := m.Snapshot()
	m.Close()
	if s.CgroupBytes != gib || s.Pressure != 92.5 || s.State != "high" {
		t.Fatalf("parent pressure lost: %+v", s)
	}
	// A larger ancestor can dominate at rest but the leaf may exhaust
	// first when a request reserves additional memory.
	files["mem/leaf/memory.current"].Data = []byte(n(gib - 64*MiB))
	both := sample()
	p := &Manager{obs: both, limit: Limit{Bytes: gib}}
	if got := p.pressure(0, 0, 0); got != 92.5 {
		t.Errorf("idle pressure %v", got)
	}
	if got := p.pressure(0, 64*MiB, 0); got != 100 {
		t.Errorf("leaf commitment pressure %v", got)
	}
	files["mem/memory.current"].Data = []byte(n(8*gib + MiB))
	p.obs = sample()
	if got, want := p.pressure(0, 0, 0), 100-30*127.0/512; got != want {
		t.Errorf("parent overrun not deducted: got %v, want %v", got, want)
	}
	files["mem/memory.current"].Data = []byte(n(8*gib + 8*gib/10))
	if s := sample(); s.CgroupAvailable != 0 {
		t.Errorf("credited cache above a newly reduced limit: %+v", s)
	}
	// The child's own 1% threshold is smaller than the parent's.
	files["mem/memory.current"].Data = []byte(n(gib))
	files["mem/leaf/memory.current"].Data = []byte(n(gib + 16*MiB))
	files["mem/leaf/memory.stat"] = &fstest.MapFile{Data: []byte("inactive_file " + n(512*MiB) + "\n")}
	if s := sample(); s.CgroupAvailable != 0 {
		t.Errorf("ignored child overrun: %+v", s)
	}
}

// Sampling can catch usage just over the limit even with a large clean
// file cache. Only the credit that remains after the excess is usable.
func TestLinuxCacheNearLimit(t *testing.T) {
	const limit = 512 * MiB
	const over = 64 << 10
	const cache = 420 * MiB
	n := func(b int64) string { return strconv.FormatInt(b, 10) }
	for _, v1 := range []bool{false, true} {
		level := memoryLevel{limit: "limit", usage: "used", stat: "stat", v1: v1}
		prefix, dirty, writeback := "", "file_dirty", "file_writeback"
		if v1 {
			prefix, dirty, writeback = "total_", "total_dirty", "total_writeback"
		}
		sample := func(used int64, stat string) Sample {
			t.Helper()
			var s Sample
			level.read(procFiles(map[string]string{"limit": n(limit), "used": n(used), "stat": stat}), &s)
			return s
		}
		clean := prefix + "inactive_file " + n(cache) + "\n"
		for _, tc := range []struct {
			extra int64
			stat  string
			want  int64
		}{
			{-over, clean, cache/2 + over},
			{0, clean, cache / 2},
			{over, clean, cache/2 - over},
			{limit / 100, clean, cache/2 - limit/100},
			{limit/100 + 1, clean, 0},
			{over, "", 0},
			{over, prefix + "inactive_file " + n(over) + "\n", 0},
			{over, clean + dirty + " " + n(cache) + "\n", 0},
			{over, clean + writeback + " " + n(cache) + "\n", 0},
			{over, clean + prefix + "shmem " + n(cache) + "\n", 0},
			{over, clean + dirty + " invalid\n", 0},
		} {
			s := sample(limit+tc.extra, tc.stat)
			if !s.CgroupKnown || s.CgroupLimit != limit || s.CgroupAvailable != tc.want {
				t.Errorf("v1=%t over=%d stat=%q: available=%d want=%d", v1, tc.extra, tc.stat, s.CgroupAvailable, tc.want)
			}
		}
	}
}

func TestLinuxCacheOverrunArithmetic(t *testing.T) {
	// Neither the threshold comparison nor the credit calculation should
	// add to a limit near MaxInt64 before subtracting usage.
	files := procFiles(map[string]string{
		"limit": strconv.FormatInt(math.MaxInt64-1, 10),
		"used":  strconv.FormatInt(math.MaxInt64, 10),
		"stat":  "active_file " + strconv.FormatInt(math.MaxInt64, 10) + "\n",
	})
	level := memoryLevel{limit: "limit", usage: "used", stat: "stat"}
	var s Sample
	level.read(files, &s)
	if !s.CgroupKnown || s.CgroupAvailable != 512*MiB-1 {
		t.Fatalf("unexpected credit: %+v", s)
	}
}

func TestLinuxSmallOverrunStillAdmitsWithCleanCache(t *testing.T) {
	files := procFiles(map[string]string{
		"proc/self/cgroup":        "0::/leaf\n",
		"proc/self/mountinfo":     "1 2 0:11 / /mem rw - cgroup2 cgroup rw\n",
		"mem/memory.max":          "max",
		"mem/leaf/memory.max":     strconv.FormatInt(512*MiB, 10),
		"mem/leaf/memory.current": strconv.FormatInt(512*MiB+(64<<10), 10),
		"mem/leaf/memory.stat":    "inactive_file " + strconv.FormatInt(420*MiB, 10) + "\n",
	})
	var s Sample
	linuxSampler(files)(&s)
	s.RSS = 88 * MiB
	synctest.Test(t, func(t *testing.T) {
		m := New(Options{Sampler: func() Sample { return s }})
		defer m.Close()
		x, err := m.Begin(t.Context(), Upload, Plan{})
		if err != nil {
			t.Fatal("cache-backed upload refused", err)
		}
		defer x.Release()
		if err := x.Update(t.Context(), Upload, Plan{Held: 200 << 10}); err != nil {
			t.Fatal(err)
		}
		if err := x.Update(t.Context(), Execute, Plan{Held: 200 << 10, Growth: MiB}); err != nil {
			t.Fatal(err)
		}
		if got := m.Snapshot(); got.Waited != 0 || got.State != "normal" || got.LimitBytes != 512*MiB*8/10 {
			t.Fatal(got)
		}
	})
}
