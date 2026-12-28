package admission

import (
	"errors"
	"io/fs"
	"math"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
)

func newPlatformSampler() func(*Sample) {
	return linuxSampler(os.DirFS("/"))
}

func linuxSampler(files fs.FS) func(*Sample) {
	var membership string
	var levels []memoryLevel
	return func(s *Sample) {
		readMeminfo(readText(files, "proc/meminfo"), s)
		if fields := strings.Fields(readText(files, "proc/self/statm")); len(fields) > 1 {
			s.RSS, _ = scaledBytes(fields[1], int64(os.Getpagesize()))
		}

		// Mount tables can be large. Rebuild the paths on migration, but
		// reread the limits themselves on every tick to pick up resizing.
		current := readText(files, "proc/self/cgroup")
		if current == "" {
			return
		}
		if current != membership {
			mounts := readText(files, "proc/self/mountinfo")
			if mounts == "" {
				return // Never attribute the previous group's usage to a new group.
			}
			levels = memoryLevels(current, mounts)
			membership = current
		}
		s.CgroupUnlimited = len(levels) > 0
		for i := range levels {
			if !levels[i].read(files, s) {
				s.CgroupUnlimited = false
			}
		}
	}
}

func readText(files fs.FS, name string) string {
	b, err := fs.ReadFile(files, name)
	if err != nil {
		return ""
	}
	return string(b)
}

func scaledBytes(value string, scale int64) (int64, bool) {
	n, err := strconv.ParseUint(value, 10, 63)
	if err != nil || int64(n) > math.MaxInt64/scale {
		return 0, false
	}
	return int64(n) * scale, true
}

func readMeminfo(data string, s *Sample) {
	for line := range strings.Lines(data) {
		key, value, _ := strings.Cut(line, ":")
		if key != "MemTotal" && key != "MemAvailable" {
			continue
		}
		fields := strings.Fields(value)
		if len(fields) != 2 || fields[1] != "kB" {
			continue
		}
		if key == "MemTotal" {
			s.HostTotal, _ = scaledBytes(fields[0], 1024)
		} else {
			s.HostAvailable, s.HostKnown = scaledBytes(fields[0], 1024)
		}
		if s.HostTotal > 0 && s.HostKnown {
			return
		}
	}
}

type memoryLevel struct {
	limit, usage, stat string
	v1, root           bool
	lastLimit          int64
}

// An explicit "max" or equivalent clears a previous limit. Keep the last
// finite value on read failure: another readable level might be much looser.
func (m *memoryLevel) read(files fs.FS, s *Sample) (unlimited bool) {
	limit, known := m.hardLimit(files)
	if known {
		if limit < 0 {
			m.lastLimit = 0
			return true
		}
		m.lastLimit = max(1, limit)
	}
	if m.lastLimit > 0 && (s.CgroupLimit == 0 || m.lastLimit < s.CgroupLimit) {
		s.CgroupLimit = m.lastLimit
	}
	if !known {
		return false
	}
	if limit == 0 {
		s.addGroup(1, 0)
		return false
	}
	used, ok := scaledBytes(strings.TrimSpace(readText(files, m.usage)), 1)
	if !ok {
		return false
	}
	// Usage can briefly cross the limit during reclaim. Keep charging
	// every excess byte against clean cache, but stop crediting cache
	// altogether above 1% overrun (for example after a limit reduction).
	over := used - limit
	if over > limit/100 {
		s.addGroup(limit, 0)
		return false
	}
	credit := cacheCredit(readText(files, m.stat), used, limit, m.v1)
	s.addGroup(limit, max(0, credit-over))
	return false
}

// A negative result denotes an explicitly unlimited controller.
func (m memoryLevel) hardLimit(files fs.FS) (int64, bool) {
	b, err := fs.ReadFile(files, m.limit)
	if err != nil {
		// At the v2 hierarchy root, memory.max and cgroup.type do not
		// exist. Require a visible controller and an actual absence of
		// both files, never treat permission errors as unlimited.
		if m.root && errors.Is(err, fs.ErrNotExist) {
			dir := path.Dir(m.limit)
			_, typeErr := fs.Stat(files, path.Join(dir, "cgroup.type"))
			if errors.Is(typeErr, fs.ErrNotExist) &&
				slices.Contains(strings.Fields(readText(files, path.Join(dir, "cgroup.controllers"))), "memory") {
				return -1, true
			}
		}
		return 0, false
	}
	raw := strings.TrimSpace(string(b))
	if (!m.v1 && raw == "max") || (m.v1 && raw == "-1") {
		return -1, true
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, false
	}
	// v1 commonly reports a page-aligned LONG_MAX for unlimited.
	if m.v1 && n >= 1<<60 {
		return -1, true
	}
	return int64(n), n <= math.MaxInt64
}

// Repeated reads move clean pages from inactive_file to active_file.
// Counting none of the latter can block all allocations that would have
// driven reclaim. Give those pages less credit and cap it at the pressure
// band of this particular ancestor. Never add the file total to LRU sizes.
func cacheCredit(stat string, used, limit int64, v1 bool) int64 {
	var inactive, active, excluded int64
	file := used
	for line := range strings.Lines(stat) {
		key, raw, _ := strings.Cut(line, " ")
		if v1 {
			var ok bool
			key, ok = strings.CutPrefix(key, "total_")
			if !ok {
				continue
			}
		}
		switch key {
		case "inactive_file", "active_file", "file", "cache", "file_dirty", "file_writeback", "dirty", "writeback", "shmem":
			n, ok := scaledBytes(strings.TrimSpace(raw), 1)
			if !ok {
				return 0
			}
			switch key {
			case "inactive_file":
				inactive = n
			case "active_file":
				active = n
			case "file", "cache":
				file = min(file, n)
			default:
				excluded += min(used-excluded, n)
			}
		}
	}
	// Usage and LRU counters are separate samples. Bound sums before
	// adding, then deduct dirty, writeback and shared bytes from the
	// higher-credit bucket first. Any excess applies to active pages.
	inactive = min(inactive, file)
	active = min(active, file-inactive)
	cold := max(0, inactive-excluded)
	hot := max(0, active-max(0, excluded-inactive))
	return cold/2 + min(hot/8, pressureBand(limit))
}

func hasOption(options, name string) bool {
	for item := range strings.SplitSeq(options, ",") {
		if item == name {
			return true
		}
	}
	return false
}

// In a hybrid hierarchy a v1 memory controller takes precedence over the
// unified entry. Split only twice because a cgroup name can contain colons.
func memoryMembership(data string) (member string, v1 bool) {
	for line := range strings.Lines(data) {
		id, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ":")
		controllers, memberPath, ok := strings.Cut(rest, ":")
		if !ok || !path.IsAbs(memberPath) {
			continue
		}
		if hasOption(controllers, "memory") {
			return memberPath, true
		}
		if id == "0" && controllers == "" {
			member = memberPath
		}
	}
	return member, false
}

var unescapeMount = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func memoryLevels(membership, mountinfo string) []memoryLevel {
	member, v1 := memoryMembership(membership)
	if member == "" {
		return nil
	}
	kind, limit, usage := "cgroup2", "memory.max", "memory.current"
	if v1 {
		kind, limit, usage = "cgroup", "memory.limit_in_bytes", "memory.usage_in_bytes"
	}
	level := func(dir string, root bool) memoryLevel {
		name := strings.TrimPrefix(dir, "/")
		return memoryLevel{
			limit: path.Join(name, limit),
			usage: path.Join(name, usage),
			stat:  path.Join(name, "memory.stat"),
			v1:    v1,
			root:  !v1 && root,
		}
	}
	var levels, roots []memoryLevel
	for line := range strings.Lines(mountinfo) {
		before, after, found := strings.Cut(line, " - ")
		if !found || !strings.HasPrefix(after, kind+" ") {
			continue
		}
		mount, info := strings.Fields(before), strings.Fields(after)
		if len(mount) < 6 || len(info) < 3 || (v1 && !hasOption(info[2], "memory")) {
			continue
		}
		root, point := unescapeMount.Replace(mount[3]), unescapeMount.Replace(mount[4])
		if !path.IsAbs(root) || !path.IsAbs(point) || path.Clean(point) != point {
			continue
		}
		rel, ok := relativeGroup(root, member)
		if !ok {
			// A distinct namespace can show "/" or leading "..". Use the
			// visible mount alone if there is no unambiguous matching path.
			if member == "/" || member == "/.." || strings.HasPrefix(member, "/../") {
				roots = append(roots, level(point, root == "/"))
			}
			continue
		}
		dir := path.Join(point, rel)
		for {
			levels = append(levels, level(dir, root == "/" && dir == point))
			if dir == point {
				break
			}
			dir = path.Dir(dir)
		}
	}
	if len(levels) == 0 && len(roots) == 1 {
		return roots
	}
	return levels
}

func relativeGroup(root, member string) (string, bool) {
	if root == member {
		return "", true
	}
	// Only use complete path components below the mount root. Never
	// resolve "." or ".." from procfs against the process filesystem.
	rel, ok := strings.CutPrefix(member, strings.TrimSuffix(root, "/")+"/")
	return rel, ok && fs.ValidPath(rel) && rel != "."
}
