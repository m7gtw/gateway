package main

import (
	"math"
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestGCPacingKeepsTheOperatorsSettings(t *testing.T) {
	limited := func() (int64, bool) { return 384 << 20, true }
	unlimited := func() (int64, bool) { return 0, false }
	env := func(values map[string]string) func(string) string {
		return func(name string) string { return values[name] }
	}
	cases := []struct {
		name  string
		env   map[string]string
		limit func() (int64, bool)
		want  gcPacing
	}{
		{"defaults in a container", nil, limited, gcPacing{percent: 200, memoryLimit: 384 << 20 * 9 / 10, applyGC: true, applyMemory: true, gcSource: "default", memorySource: "derived"}},
		{"defaults without a cgroup limit", nil, unlimited, gcPacing{percent: 200, applyGC: true, gcSource: "default", memorySource: "runtime"}},
		{"operator GOGC wins", map[string]string{"GOGC": "100"}, limited, gcPacing{memoryLimit: 384 << 20 * 9 / 10, applyMemory: true, gcSource: "environment", memorySource: "derived"}},
		{"operator GOGC=off wins", map[string]string{"GOGC": "off"}, unlimited, gcPacing{gcSource: "environment", memorySource: "runtime"}},
		{"operator GOMEMLIMIT wins", map[string]string{"GOMEMLIMIT": "200MiB"}, limited, gcPacing{percent: 200, applyGC: true, gcSource: "default", memorySource: "environment"}},
		{"both set by the operator", map[string]string{"GOGC": "50", "GOMEMLIMIT": "1GiB"}, limited, gcPacing{gcSource: "environment", memorySource: "environment"}},
	}
	for _, c := range cases {
		if got, err := chooseGCPacing(env(c.env), c.limit, config.RuntimeConfig{}); err != nil || got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func runtimeTestPtr[T any](v T) *T { return &v }

func TestGCPacingExplicitZeroOffAndFinitePolicy(t *testing.T) {
	for _, percent := range []int{-1, 0, 2147483647} {
		p, err := chooseGCPacing(func(string) string { return "" }, func() (int64, bool) { return 0, false }, config.RuntimeConfig{GCPercent: runtimeTestPtr(percent), MemoryLimitMiB: runtimeTestPtr(int64(-1))})
		if err != nil || !p.applyGC || p.percent != percent || !p.applyMemory || p.memoryLimit != int64(^uint64(0)>>1) || p.gcSource != "yaml" || p.memorySource != "yaml" {
			t.Fatal("explicit zero/off policy not selected")
		}
	}
	p, err := chooseGCPacing(func(string) string { return "" }, func() (int64, bool) { t.Fatal("fixed memory inspected cgroup"); return 0, false }, config.RuntimeConfig{MemoryLimitMiB: runtimeTestPtr(config.MaxRuntimeMemoryMiB)})
	if err != nil || p.memoryLimit != config.MaxRuntimeMemoryMiB<<20 {
		t.Fatal("fixed MiB overflow or lost exactness")
	}
	calls := map[string]int{}
	p, err = chooseGCPacing(func(name string) string { calls[name]++; return "private-not-reparsed-canary" }, func() (int64, bool) { t.Fatal("ENV override inspected cgroup"); return 0, false }, config.RuntimeConfig{})
	if err != nil || p.applyGC || p.applyMemory || calls["GOGC"] != 1 || calls["GOMEMLIMIT"] != 1 {
		t.Fatal("premain ENV was parsed/reapplied or reread")
	}
	_, err = chooseGCPacing(func(string) string { return "valid-override" }, func() (int64, bool) { return 0, false }, config.RuntimeConfig{GCPercent: runtimeTestPtr(-2)})
	if err == nil {
		t.Fatal("raw invalid policy bypassed by ENV")
	}
}

func TestParseMemoryLimit(t *testing.T) {
	for raw, want := range map[string]int64{"402653184\n": 402653184, "max\n": 0, "": 0, "-1": 0, "0": 0, "9223372036854771712\n": 0, "abc": 0} {
		got, ok := parseMemoryLimit(raw)
		if got != want || ok != (want > 0) {
			t.Errorf("parseMemoryLimit(%q) = %d, %v; want %d", raw, got, ok, want)
		}
	}
}

func TestGCPacingDerivedIntegerBoundaryAndTinyFraction(t *testing.T) {
	for _, tc := range []struct {
		limit int64
		share float64
		want  int64
	}{
		{(1 << 60) - 1, 1, (1 << 60) - 1},
		{10, .3, 3},
		{384 << 20, math.SmallestNonzeroFloat64, 1},
	} {
		p, err := chooseGCPacing(func(string) string { return "" }, func() (int64, bool) { return tc.limit, true }, config.RuntimeConfig{MemoryLimitShare: &tc.share})
		if err != nil || !p.applyMemory || p.memoryLimit != tc.want || p.memorySource != "derived" {
			t.Fatal("automatic policy lost exact bounded cap")
		}
	}
}

var bootGarbage [][]byte

// Boot garbage must neither set the first heap goal nor stay
// resident. After releaseBootMemory the goal follows what is still
// reachable and the freed pages are back with the OS.
func TestReleaseBootMemoryDropsBootGarbage(t *testing.T) {
	previous := debug.SetGCPercent(200)
	defer debug.SetGCPercent(previous)
	const garbageBytes = 32 << 20
	var base, before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&base) // what the test binary itself keeps
	kept := make([]byte, 1<<20)
	bootGarbage = make([][]byte, garbageBytes/(512<<10))
	for i := range bootGarbage {
		bootGarbage[i] = make([]byte, 512<<10)
	}
	runtime.GC() // a collection during boot, with the garbage still reachable
	bootGarbage = nil
	runtime.ReadMemStats(&before)
	releaseBootMemory()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(kept)
	// At gc_percent 200 the garbage alone adds 3x its size to the goal; after
	// the release the goal must have lost at least 2x of it.
	if before.NextGC < base.HeapAlloc+2*garbageBytes || after.NextGC+2*garbageBytes > before.NextGC {
		t.Fatalf("heap goal %d -> %d (base live %d): boot garbage still sets it", before.NextGC, after.NextGC, base.HeapAlloc)
	}
	if retained := after.HeapIdle - after.HeapReleased; retained > 8<<20 {
		t.Fatalf("%d bytes of freed heap still resident", retained)
	}
	t.Logf("heap goal %d -> %d MB; idle resident %d MB", before.NextGC>>20, after.NextGC>>20, (after.HeapIdle-after.HeapReleased)>>20)
}
