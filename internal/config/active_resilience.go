package config

import (
	"errors"
	"slices"
	"time"
)

type TargetHealthCheck struct {
	Method          string `yaml:"method,omitempty" json:"method,omitempty"`
	Path            string `yaml:"path" json:"path"`
	SuccessStatuses []int  `yaml:"success_statuses,omitempty" json:"success_statuses,omitempty"`
}

func CloneTargetHealthCheck(v *TargetHealthCheck) *TargetHealthCheck {
	if v == nil {
		return nil
	}
	out := *v
	if v.SuccessStatuses != nil {
		out.SuccessStatuses = append([]int{}, v.SuccessStatuses...)
	}
	return &out
}
func (v TargetHealthCheck) EffectiveMethod() string {
	if v.Method == "" {
		return "GET"
	}
	return v.Method
}
func (v TargetHealthCheck) EffectiveSuccessStatuses() []int {
	if v.SuccessStatuses == nil {
		return []int{200}
	}
	return append([]int{}, v.SuccessStatuses...)
}
func ValidateTargetHealthCheck(v *TargetHealthCheck) error {
	if v == nil {
		return nil
	}
	if (v.EffectiveMethod() != "GET" && v.EffectiveMethod() != "HEAD") || !ValidPassthroughPath(v.Path) {
		return errors.New("invalid target health check")
	}
	statuses := v.EffectiveSuccessStatuses()
	if len(statuses) < 1 || len(statuses) > 16 {
		return errors.New("invalid target health statuses")
	}
	seen := map[int]bool{}
	for _, s := range statuses {
		if s < 200 || s > 299 || seen[s] {
			return errors.New("invalid target health statuses")
		}
		seen[s] = true
	}
	return nil
}
func (v TargetHealthCheck) Successful(status int) bool {
	return slices.Contains(v.EffectiveSuccessStatuses(), status)
}

type HealthChecksConfig struct {
	Interval         string `yaml:"interval,omitempty" json:"interval,omitempty"`
	Timeout          string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	StaleAfter       string `yaml:"stale_after,omitempty" json:"stale_after,omitempty"`
	MaxConcurrent    *int   `yaml:"max_concurrent,omitempty" json:"max_concurrent,omitempty"`
	FailureThreshold *int   `yaml:"failure_threshold,omitempty" json:"failure_threshold,omitempty"`
	SuccessThreshold *int   `yaml:"success_threshold,omitempty" json:"success_threshold,omitempty"`
	UnknownPolicy    string `yaml:"unknown_policy,omitempty" json:"unknown_policy,omitempty"`
}
type SharedCircuitConfig struct {
	HalfOpenLease string `yaml:"half_open_lease,omitempty" json:"half_open_lease,omitempty"`
}
type HealthCheckSettings struct {
	StateTimeout     time.Duration
	Interval         time.Duration
	Timeout          time.Duration
	StaleAfter       time.Duration
	MaxConcurrent    int
	FailureThreshold int
	SuccessThreshold int
	UnknownPolicy    string
}

func CloneHealthChecksConfig(v *HealthChecksConfig) *HealthChecksConfig {
	if v == nil {
		return nil
	}
	out := *v
	for _, pair := range []struct {
		src *int
		dst **int
	}{{v.MaxConcurrent, &out.MaxConcurrent}, {v.FailureThreshold, &out.FailureThreshold}, {v.SuccessThreshold, &out.SuccessThreshold}} {
		if pair.src != nil {
			x := *pair.src
			*pair.dst = &x
		}
	}
	return &out
}
func CloneSharedCircuitConfig(v *SharedCircuitConfig) *SharedCircuitConfig {
	if v == nil {
		return nil
	}
	out := *v
	return &out
}
func activeDuration(value string, fallback time.Duration) time.Duration {
	if value == "" {
		return fallback
	}
	d, e := time.ParseDuration(value)
	if e != nil {
		return -1
	}
	return d
}
func (c ResiliencyConfig) HealthSettings() HealthCheckSettings {
	out := HealthCheckSettings{StateTimeout: c.StateTimeoutDuration(), Interval: 30 * time.Second, Timeout: 5 * time.Second, StaleAfter: 90 * time.Second, MaxConcurrent: 4, FailureThreshold: 2, SuccessThreshold: 1, UnknownPolicy: "deny"}
	p := c.HealthChecks
	if p == nil {
		return out
	}
	out.Interval = activeDuration(p.Interval, out.Interval)
	out.Timeout = activeDuration(p.Timeout, out.Timeout)
	out.StaleAfter = activeDuration(p.StaleAfter, out.StaleAfter)
	if p.MaxConcurrent != nil {
		out.MaxConcurrent = *p.MaxConcurrent
	}
	if p.FailureThreshold != nil {
		out.FailureThreshold = *p.FailureThreshold
	}
	if p.SuccessThreshold != nil {
		out.SuccessThreshold = *p.SuccessThreshold
	}
	if p.UnknownPolicy != "" {
		out.UnknownPolicy = p.UnknownPolicy
	}
	return out
}
func (c ResiliencyConfig) SharedCircuitLease() time.Duration {
	if c.SharedCircuit == nil {
		return 30 * time.Second
	}
	return activeDuration(c.SharedCircuit.HalfOpenLease, 30*time.Second)
}
func (c *Config) ValidateActiveResilience() error {
	h := c.Resiliency.HealthSettings()
	if timeout := c.Resiliency.StateTimeoutDuration(); timeout < 100*time.Millisecond || timeout > time.Minute || timeout%time.Millisecond != 0 {
		return errors.New("invalid resilience state timeout")
	}
	retention := c.Resiliency.StateRetentionDuration()
	_, open := c.Resiliency.CircuitBreaker.Settings()
	if retention < 10*time.Minute || retention > 30*24*time.Hour || retention%time.Millisecond != 0 || retention < max(h.StaleAfter, c.Resiliency.SharedCircuitLease(), open) {
		return errors.New("invalid resilience state retention")
	}
	for _, v := range []struct{ d, min, max time.Duration }{{h.Interval, time.Second, time.Hour}, {h.Timeout, 100 * time.Millisecond, time.Minute}, {h.StaleAfter, time.Second, 24 * time.Hour}, {c.Resiliency.SharedCircuitLease(), time.Second, 10 * time.Minute}} {
		if v.d < v.min || v.d > v.max || v.d%time.Millisecond != 0 {
			return errors.New("invalid active resilience duration")
		}
	}
	if h.StaleAfter < h.Interval+h.Timeout || h.MaxConcurrent < 1 || h.MaxConcurrent > 64 || h.FailureThreshold < 1 || h.FailureThreshold > 100 || h.SuccessThreshold < 1 || h.SuccessThreshold > 100 || (h.UnknownPolicy != "deny" && h.UnknownPolicy != "allow") {
		return errors.New("invalid active health policy")
	}
	for _, m := range c.Models {
		for _, t := range m.Targets {
			if e := ValidateTargetHealthCheck(t.HealthCheck); e != nil {
				return e
			}
		}
	}
	return nil
}

func (c ResiliencyConfig) StateRetentionDuration() time.Duration {
	return activeDuration(c.StateRetention, 24*time.Hour)
}

func (c ResiliencyConfig) StateTimeoutDuration() time.Duration {
	return activeDuration(c.StateTimeout, 2*time.Second)
}
