package main

import (
	"errors"
	"math"
	"os"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestCgroupMemoryHierarchyAndFallback(t *testing.T) {
	v2 := "31 20 0:28 / /sys/fs/cgroup rw - cgroup2 cgroup rw\n"
	v1 := "32 20 0:29 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n"
	for _, tc := range []struct {
		name, members, mounts string
		files                 map[string]string
		want                  int64
	}{
		{"v2 nested leaf", "0::/pod/gateway\n", v2, map[string]string{"/sys/fs/cgroup/memory.max": "max", "/sys/fs/cgroup/pod/memory.max": "536870912", "/sys/fs/cgroup/pod/gateway/memory.max": "134217728"}, 128 << 20},
		{"v2 tighter parent", "0::/pod/gateway\n", v2, map[string]string{"/sys/fs/cgroup/memory.max": "max", "/sys/fs/cgroup/pod/memory.max": "134217728", "/sys/fs/cgroup/pod/gateway/memory.max": "536870912"}, 128 << 20},
		{"v2 unlimited child", "0::/pod/gateway\n", v2, map[string]string{"/sys/fs/cgroup/pod/memory.max": "268435456", "/sys/fs/cgroup/pod/gateway/memory.max": "max"}, 256 << 20},
		{"v2 root", "0::/\n", v2, map[string]string{"/sys/fs/cgroup/memory.max": "402653184"}, 384 << 20},
		{"v2 unknown no unrelated fallback", "0::/\n", v2, map[string]string{"/sys/fs/cgroup/memory.max": "max", "/sys/fs/cgroup/memory/memory.limit_in_bytes": "1"}, 0},
		{"v2 bind subtree", "0::/host/pod/leaf\n", "31 20 0:28 /host/pod /run/cgroups rw - cgroup2 cgroup rw\n", map[string]string{"/run/cgroups/leaf/memory.max": "268435456", "/run/cgroups/memory.max": "134217728", "/run/memory.max": "1"}, 128 << 20},
		{"v2 escaped mount", "0::/pod\n", "31 20 0:28 / /run/cgroup\\040space rw - cgroup2 cgroup rw\n", map[string]string{"/run/cgroup space/pod/memory.max": "268435456"}, 256 << 20},
		{"literal membership is not mount escaping", "0::/pod\\040name\n", v2, map[string]string{"/sys/fs/cgroup/pod\\040name/memory.max": "134217728", "/sys/fs/cgroup/pod name/memory.max": "536870912"}, 128 << 20},
		{"v1 nested", "8:cpu,cpuacct:/other\n7:memory:/pod/leaf\n", v1, map[string]string{"/sys/fs/cgroup/memory/pod/leaf/memory.limit_in_bytes": "536870912", "/sys/fs/cgroup/memory/pod/memory.limit_in_bytes": "134217728", "/sys/fs/cgroup/memory/pod/memory.use_hierarchy": "1", "/sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712", "/sys/fs/cgroup/memory/memory.use_hierarchy": "1"}, 128 << 20},
		{"v1 nonhierarchical parent ignored", "7:memory:/pod/leaf\n", v1, map[string]string{"/sys/fs/cgroup/memory/pod/leaf/memory.limit_in_bytes": "268435456", "/sys/fs/cgroup/memory/pod/memory.limit_in_bytes": "1", "/sys/fs/cgroup/memory/pod/memory.use_hierarchy": "0"}, 256 << 20},
		{"v1 unknown hierarchy not assumed", "7:memory:/pod/leaf\n", v1, map[string]string{"/sys/fs/cgroup/memory/pod/leaf/memory.limit_in_bytes": "268435456", "/sys/fs/cgroup/memory/pod/memory.limit_in_bytes": "1"}, 256 << 20},
		{"hybrid tighter controller", "0::/pod\n7:memory:/pod\n", v2 + v1, map[string]string{"/sys/fs/cgroup/pod/memory.max": "536870912", "/sys/fs/cgroup/memory/pod/memory.limit_in_bytes": "268435456"}, 256 << 20},
		{"fallback absent proc", "", "", map[string]string{"/sys/fs/cgroup/memory.max": "max", "/sys/fs/cgroup/memory/memory.limit_in_bytes": "402653184"}, 384 << 20},
		{"unmapped malformed proc not guessed", "invalid", "invalid", map[string]string{"/sys/fs/cgroup/memory.max": "134217728"}, 0},
		{"inherited namespace mount not guessed", "0::/\n", "31 20 0:28 /.. /sys/fs/cgroup rw - cgroup2 cgroup rw\n", map[string]string{"/sys/fs/cgroup/memory.max": "134217728"}, 0},
		{"controller component exact", "7:notmemory:/pod\n", v1, map[string]string{"/sys/fs/cgroup/memory/pod/memory.limit_in_bytes": "1"}, 0},
		{"mount root prefix boundary", "0::/host/pods-extra/leaf\n", "31 20 0:28 /host/pods /run/cgroup rw - cgroup2 cgroup rw\n", map[string]string{"/run/cgroup-extra/leaf/memory.max": "1"}, 0},
		{"no usable limit", "0::/pod\n", v2, map[string]string{"/sys/fs/cgroup/pod/memory.max": "garbage", "/sys/fs/cgroup/memory.max": "max"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{}
			for k, v := range tc.files {
				files[k] = v
			}
			if tc.members != "" {
				files["/proc/self/cgroup"] = tc.members
			}
			if tc.mounts != "" {
				files["/proc/self/mountinfo"] = tc.mounts
			}
			seen := map[string]int{}
			got, ok := readCgroupMemoryLimit(func(p string) ([]byte, error) {
				seen[p]++
				if seen[p] > 2 { // overlapping mounts can observe a file twice
					t.Fatal("unbounded traversal or duplicate probe")
				}
				if raw, found := files[p]; found {
					return []byte(raw), nil
				}
				return nil, os.ErrNotExist
			})
			if got != tc.want || ok != (tc.want > 0) {
				t.Fatalf("got %d/%v want %d", got, ok, tc.want)
			}
		})
	}
}

func TestMemoryObservationSharedBySizingConsumers(t *testing.T) {
	calls, current := 0, int64(128<<20)
	memory := captureMemory(func() (int64, bool) { calls++; return current, true })
	current = 512 << 20 // a later kernel change cannot split the startup snapshot
	pacing, err := chooseGCPacing(func(string) string { return "" }, memory.lookup, config.RuntimeConfig{})
	if err != nil {
		t.Fatal(err)
	}
	limits, err := (config.Network{}).Admission(memory.limit, true)
	if err != nil || calls != 1 || pacing.memoryLimit != 120795955 || limits.MemoryLimit != 128<<20 || limits.BufferedRequestBytes != 32<<20 || limits.RelayBufferBytes != 32<<20 {
		t.Fatal("sizing consumers did not share one immutable observation")
	}
	unknown := captureMemory(func() (int64, bool) { return 0, false })
	if n, known := unknown.lookup(); n != 0 || known {
		t.Fatal("unknown resource became a guessed limit")
	}
}

func TestCgroupMemoryMalformedPathsAndPermission(t *testing.T) {
	for _, invalid := range []string{"relative", "/pod/../escape", "/pod//leaf", "/pod/", "/pod\x00leaf"} {
		if _, ok := cgroupAbsolutePath(invalid); ok {
			t.Fatal("unsafe topology accepted")
		}
	}
	if got, ok := cgroupMountPath(`/x\040space\011tab\012line\134slash`); !ok || got != "/x space\ttab\nline\\slash" {
		t.Fatal("kernel mount escaping changed")
	}
	limit, known := readCgroupMemoryLimit(func(string) ([]byte, error) { return nil, errors.New("private path denied") })
	if limit != 0 || known {
		t.Fatal("unreadable hierarchy manufactured a limit")
	}
}

func TestMemoryFractionConservativeExactBounds(t *testing.T) {
	for _, tc := range []struct {
		limit int64
		share float64
		want  int64
	}{
		{(1 << 60) - 1, 1, (1 << 60) - 1},
		{(1 << 60) - 1, .9, 1037629354146162277},
		{10, .3, 3}, {100, .01, 1}, {3, .5, 1},
		{384 << 20, .9, 362387865},
		{1, math.SmallestNonzeroFloat64, 1},
		{384 << 20, math.SmallestNonzeroFloat64, 1},
		{1, 1, 1}, {math.MaxInt64, 1, math.MaxInt64},
		{100, 0, 0}, {100, math.NaN(), 0}, {100, math.Inf(1), 0}, {100, 1.1, 0}, {0, .9, 0},
	} {
		if got := fractionOfMemory(tc.limit, tc.share); got != tc.want {
			t.Fatalf("fraction(%d,%v)=%d want %d", tc.limit, tc.share, got, tc.want)
		}
	}
}
