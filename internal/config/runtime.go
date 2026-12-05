package config

import (
	"errors"
	"math"
	"strconv"
)

const (
	DefaultGCPercent              = 200
	DefaultMemoryLimitShare       = 0.9
	MaxRuntimeMemoryMiB     int64 = math.MaxInt64 >> 20
)

// RuntimeConfig is operator policy. Presence distinguishes actual GC0 from
// omission; its three scalar pointers and observed boot state are privately owned.
type RuntimeConfig struct {
	GCPercent        *int     `yaml:"gc_percent"`
	MemoryLimitShare *float64 `yaml:"memory_limit_share"`
	MemoryLimitMiB   *int64   `yaml:"memory_limit_mib"`
	boot             runtimeBoot
}

type RuntimePolicy struct {
	GCPercent        int
	MemoryLimitShare float64
	MemoryLimitMiB   int64
}
type runtimeBoot struct {
	captured               bool
	policy                 RuntimePolicy
	explicit               [3]bool
	gcPercent              int
	memoryLimitBytes       int64
	gcSource, memorySource string
}
type RuntimeApplied struct {
	GCPercent        *int    `json:"gc_percent"`
	GCSource         *string `json:"gc_source"`
	MemoryLimitBytes *string `json:"memory_limit_bytes"`
	MemorySource     *string `json:"memory_source"`
}
type RuntimeBootSummary struct {
	Configured      []BootSetting  `json:"configured"`
	Applied         RuntimeApplied `json:"applied"`
	RestartRequired bool           `json:"restart_required"`
}

func (r RuntimeConfig) Policy() RuntimePolicy {
	p := RuntimePolicy{GCPercent: int(runtimeIntegerParameters[runtimeGCParameter].fallback), MemoryLimitShare: runtimeShareParameter.fallback, MemoryLimitMiB: runtimeIntegerParameters[runtimeMemoryParameter].fallback}
	if r.GCPercent != nil {
		p.GCPercent = *r.GCPercent
	}
	if r.MemoryLimitShare != nil {
		p.MemoryLimitShare = *r.MemoryLimitShare
	}
	if r.MemoryLimitMiB != nil {
		p.MemoryLimitMiB = *r.MemoryLimitMiB
	}
	return p
}
func (r RuntimeConfig) Validate() error {
	p := r.Policy()
	if !validRuntimeInteger(runtimeGCParameter, int64(p.GCPercent)) {
		return errors.New("runtime.gc_percent must be -1 to 2147483647")
	}
	if !validRuntimeShare(p.MemoryLimitShare) {
		return errors.New("runtime.memory_limit_share must be finite, greater than 0 and at most 1")
	}
	if !validRuntimeInteger(runtimeMemoryParameter, p.MemoryLimitMiB) {
		return errors.New("runtime.memory_limit_mib must be -1, 0 or 1 to 8796093022207")
	}
	return nil
}
func (r RuntimeConfig) Clone() RuntimeConfig {
	if r.GCPercent != nil {
		v := *r.GCPercent
		r.GCPercent = &v
	}
	if r.MemoryLimitShare != nil {
		v := *r.MemoryLimitShare
		r.MemoryLimitShare = &v
	}
	if r.MemoryLimitMiB != nil {
		v := *r.MemoryLimitMiB
		r.MemoryLimitMiB = &v
	}
	return r
}

// WithApplied records actual runtime observation, not a parse of environment
// text. The caller owns applying policy and observing the runtime once.
func (r RuntimeConfig) WithApplied(gc int, memory int64, gcSource, memorySource string) (RuntimeConfig, error) {
	if err := r.Validate(); err != nil {
		return RuntimeConfig{}, err
	}
	validGCSource := gcSource == "default" || gcSource == "yaml" || gcSource == "environment" || gcSource == "runtime"
	validMemorySource := memorySource == "yaml" || memorySource == "derived" || memorySource == "environment" || memorySource == "runtime"
	if gc < -1 || int64(gc) > math.MaxInt32 || memory < 0 || !validGCSource || !validMemorySource {
		return RuntimeConfig{}, errors.New("runtime observation is unavailable")
	}
	r = r.Clone()
	r.boot = runtimeBoot{captured: true, policy: r.Policy(), explicit: [3]bool{r.GCPercent != nil, r.MemoryLimitShare != nil, r.MemoryLimitMiB != nil}, gcPercent: gc, memoryLimitBytes: memory, gcSource: gcSource, memorySource: memorySource}
	return r, nil
}

func (r RuntimeConfig) Summary() RuntimeBootSummary {
	p := r.boot.policy
	values := [3]string{strconv.Itoa(p.GCPercent), strconv.FormatFloat(p.MemoryLimitShare, 'g', -1, 64), strconv.FormatInt(p.MemoryLimitMiB, 10)}
	definitions := runtimeParameterDefinitions()
	out := RuntimeBootSummary{Configured: make([]BootSetting, 3), RestartRequired: true}
	for i, definition := range definitions {
		key, fallback := definition.bootSpec()
		out.Configured[i] = BootSetting{Key: key, Group: "runtime", Default: fallback, RestartRequired: true}
		if r.boot.captured {
			value, source := values[i], "default"
			if r.boot.explicit[i] {
				source = "yaml"
			}
			out.Configured[i].Value, out.Configured[i].Source = &value, &source
		}
	}
	if r.boot.captured {
		gc, gcSource := r.boot.gcPercent, r.boot.gcSource
		memory, memorySource := strconv.FormatInt(r.boot.memoryLimitBytes, 10), r.boot.memorySource
		out.Applied = RuntimeApplied{GCPercent: &gc, GCSource: &gcSource, MemoryLimitBytes: &memory, MemorySource: &memorySource}
	}
	return out
}
