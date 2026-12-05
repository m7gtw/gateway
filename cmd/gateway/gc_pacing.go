package main

import (
	"errors"
	"log/slog"
	"math"
	"math/big"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// gcPacing distinguishes an actual GC0 choice from leaving the runtime alone.
// The memory limit is soft and includes runtime-managed memory such as stacks;
// it excludes other memory and cannot guarantee RSS, cgroup safety or no OOM.
type gcPacing struct {
	percent                int
	memoryLimit            int64
	applyGC, applyMemory   bool
	gcSource, memorySource string
}

// chooseGCPacing never overrides an operator: GOGC or GOMEMLIMIT in the
// environment keep their meaning. Automatic memory derivation needs a known
// cgroup limit; explicit fixed or disabled soft limits do not.
func chooseGCPacing(getenv func(string) string, cgroupLimit func() (int64, bool), raw config.RuntimeConfig) (gcPacing, error) {
	if err := raw.Validate(); err != nil {
		return gcPacing{}, err
	}
	policy := raw.Policy()
	p := gcPacing{gcSource: "default", memorySource: "runtime"}
	if raw.GCPercent != nil {
		p.gcSource = "yaml"
	}
	if getenv("GOGC") != "" {
		p.gcSource = "environment"
	} else {
		p.percent, p.applyGC = policy.GCPercent, true
	}
	if getenv("GOMEMLIMIT") != "" {
		p.memorySource = "environment"
		return p, nil
	}
	switch {
	case policy.MemoryLimitMiB == -1:
		p.memoryLimit, p.applyMemory, p.memorySource = math.MaxInt64, true, "yaml"
	case policy.MemoryLimitMiB > 0:
		p.memoryLimit, p.applyMemory, p.memorySource = policy.MemoryLimitMiB<<20, true, "yaml"
	default:
		if limit, ok := cgroupLimit(); ok && limit > 0 && limit < 1<<60 {
			p.memoryLimit = fractionOfMemory(limit, policy.MemoryLimitShare)
			p.applyMemory, p.memorySource = true, "derived"
		}
	}
	return p, nil
}

func (p gcPacing) apply() {
	if p.applyGC {
		debug.SetGCPercent(p.percent)
	}
	if p.applyMemory {
		debug.SetMemoryLimit(p.memoryLimit)
	}
}

// gcPacingAttrs is the gc_pacing startup line: the observed percentage
// (-1 when percentage pacing is off) and soft limit in bytes
// (9223372036854775807 when there is none), with the source of each, the
// same values and sources as infrastructure.runtime_settings.applied.
func gcPacingAttrs(gc int, memory int64, p gcPacing) []slog.Attr {
	return []slog.Attr{slog.Int("gc_percent", gc), slog.String("gc_source", p.gcSource), slog.Int64("memory_limit_bytes", memory), slog.String("memory_source", p.memorySource), slog.Bool("restart_required", true)}
}

// releaseBootMemory collects the garbage boot leaves and returns its pages
// to the OS, so the first heap goal follows what the server keeps.
func releaseBootMemory() { debug.FreeOSMemory() }

// observeRuntime reads actual state without toggling GC as a getter. In
// particular Go may normalize an ENV value or reject it before main starts.
func observeRuntime() (int, int64, error) {
	samples := []metrics.Sample{{Name: "/gc/gogc:percent"}, {Name: "/gc/gomemlimit:bytes"}}
	metrics.Read(samples)
	if samples[0].Value.Kind() != metrics.KindUint64 || samples[1].Value.Kind() != metrics.KindUint64 {
		return 0, 0, errors.New("runtime observation is unavailable")
	}
	gc, memory := samples[0].Value.Uint64(), samples[1].Value.Uint64()
	percent := -1
	if gc != math.MaxUint64 {
		if gc > math.MaxInt32 {
			return 0, 0, errors.New("runtime observation is unavailable")
		}
		percent = int(gc)
	}
	if memory > math.MaxInt64 {
		return 0, 0, errors.New("runtime observation is unavailable")
	}
	return percent, int64(memory), nil
}

// Interpret the normalized policy's canonical decimal, not a rounded floating
// point product. In particular share=1 must never exceed the integer limit.
// A positive sub-byte result selects one byte instead of silently disabling
// the soft cap. Both inputs have already passed the policy/detector checks.
func fractionOfMemory(limit int64, share float64) int64 {
	fraction, ok := new(big.Rat).SetString(strconv.FormatFloat(share, 'g', -1, 64))
	if !ok || limit <= 0 || fraction.Sign() <= 0 || fraction.Cmp(big.NewRat(1, 1)) > 0 {
		return 0
	}
	numerator := new(big.Int).Mul(big.NewInt(limit), fraction.Num())
	bytes := numerator.Quo(numerator, fraction.Denom())
	return max(bytes.Int64(), 1)
}

func parseMemoryLimit(raw string) (int64, bool) {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || value <= 0 || value >= 1<<60 {
		return 0, false
	}
	return value, true
}
