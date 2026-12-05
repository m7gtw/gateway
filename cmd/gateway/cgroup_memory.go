package main

import (
	"os"
	"path"
	"strings"
)

// cgroupMemoryLimit observes only visible hard limits; it cannot see ancestors
// hidden by a cgroup namespace. It neither reads host RAM nor applies a policy.
func cgroupMemoryLimit() (int64, bool) { return readCgroupMemoryLimit(os.ReadFile) }

type memoryObservation struct {
	limit int64
	known bool
}

func captureMemory(probe func() (int64, bool)) memoryObservation {
	limit, known := probe()
	return memoryObservation{limit: limit, known: known}
}

func (m memoryObservation) lookup() (int64, bool) { return m.limit, m.known }

// The injected reader keeps topology and failure cases deterministic. Paths
// originate in kernel mount/membership metadata, never an operator endpoint.
func readCgroupMemoryLimit(read func(string) ([]byte, error)) (int64, bool) {
	membership, memberErr := read("/proc/self/cgroup")
	mounts, mountErr := read("/proc/self/mountinfo")
	var limit int64
	observe := func(file string) {
		if raw, err := read(file); err == nil {
			if n, ok := parseMemoryLimit(string(raw)); ok && (limit == 0 || n < limit) {
				limit = n
			}
		}
	}
	if memberErr == nil && mountErr == nil {
		for _, line := range strings.Split(string(mounts), "\n") {
			before, after, ok := strings.Cut(line, " - ")
			fields, fs := strings.Fields(before), strings.Fields(after)
			if !ok || len(fields) < 6 || len(fs) < 3 {
				continue
			}
			v2 := fs[0] == "cgroup2"
			if !v2 && (fs[0] != "cgroup" || !commaContains(fs[2], "memory")) {
				continue
			}
			root, rootOK := cgroupMountPath(fields[3])
			mount, mountOK := cgroupMountPath(fields[4])
			if !rootOK || !mountOK {
				continue
			}
			for _, member := range strings.Split(string(membership), "\n") {
				parts := strings.SplitN(member, ":", 3)
				if len(parts) != 3 || v2 && (parts[0] != "0" || parts[1] != "") || !v2 && !commaContains(parts[1], "memory") {
					continue
				}
				group, valid := cgroupAbsolutePath(parts[2])
				if !valid || group != root && !strings.HasPrefix(group, strings.TrimSuffix(root, "/")+"/") {
					continue
				}
				current := path.Join(mount, strings.TrimPrefix(group, root))
				for dir := current; ; dir = path.Dir(dir) {
					file := "memory.max"
					if !v2 {
						file = "memory.limit_in_bytes"
						// Older v1 hierarchies can disable descendant accounting.
						// A parent is applicable only if it enables hierarchy.
						if dir != current {
							raw, err := read(path.Join(dir, "memory.use_hierarchy"))
							if err != nil || strings.TrimSpace(string(raw)) != "1" {
								if dir == mount {
									break
								}
								continue
							}
						}
					}
					observe(path.Join(dir, file))
					if dir == mount {
						break
					}
				}
			}
		}
	}
	// Preserve the old fixed-root probe when proc metadata is unavailable. A
	// recognized unlimited hierarchy must not fall through to an unrelated mount.
	if memberErr != nil || mountErr != nil {
		observe("/sys/fs/cgroup/memory.max")
		observe("/sys/fs/cgroup/memory/memory.limit_in_bytes")
	}
	return limit, limit > 0
}

func commaContains(list, member string) bool {
	for _, value := range strings.Split(list, ",") {
		if value == member {
			return true
		}
	}
	return false
}

func cgroupMountPath(raw string) (string, bool) {
	// mountinfo uses these four octal escapes, including for a literal backslash.
	decoded := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(raw)
	return cgroupAbsolutePath(decoded)
}

// Unlike mountinfo, /proc/self/cgroup emits the literal membership path.
func cgroupAbsolutePath(raw string) (string, bool) {
	if !strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, 0) || path.Clean(raw) != raw {
		return "", false
	}
	return raw, true
}
