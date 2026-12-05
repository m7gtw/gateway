package config

import (
	"fmt"
	"time"
)

// LatencyRoutingPolicy is a process-local, passive header-latency preference.
// It neither adds provider calls nor changes authorization/admission.
type LatencyRoutingPolicy struct {
	MaxAge     string `yaml:"max_age" json:"max_age"`
	ProbeEvery int    `yaml:"probe_every" json:"probe_every"`
}

func (p LatencyRoutingPolicy) MaxAgeDuration() time.Duration {
	return managedDuration(latencyAgePolicy, p.MaxAge)
}
func LatencyRoutingCapability(capability string) bool {
	return capability == "chat" || capability == "embeddings" || capability == "moderations" || capability == "rerank"
}
func (c *Config) ValidateLatencyRouting() error {
	owners := 0
	for _, m := range c.Models {
		if m.LatencyRouting == nil {
			continue
		}
		p := m.LatencyRouting
		if !validManagedDuration(latencyAgePolicy, p.MaxAgeDuration()) || !validManagedInteger(latencyProbePolicy, p.ProbeEvery) {
			return fmt.Errorf("model %q latency routing requires max_age 1s..15m and probe_every 2..1000", m.ID)
		}
		eligible := false
		for _, cap := range m.Capabilities {
			if LatencyRoutingCapability(cap) {
				eligible = true
				owners++
			}
			if owners > MaxRoutingOwners {
				return fmt.Errorf("latency routing configuration exceeds %d alias/capability owners", MaxRoutingOwners)
			}
		}
		if !eligible || len(m.Targets) < 2 {
			return fmt.Errorf("model %q latency routing requires at least two targets and chat, embeddings, moderations or rerank", m.ID)
		}
		for _, target := range m.Targets {
			if target.Weight != nil {
				return fmt.Errorf("model %q latency routing cannot combine with target weights", m.ID)
			}
		}
	}
	return nil
}
