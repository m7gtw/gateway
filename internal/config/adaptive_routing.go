package config

import (
	"fmt"
	"time"
)

// AdaptiveRoutingPolicy (adaptive_routing) orders an alias's targets
// by passive provider and key health: recent failures from a bounded
// per-target history, a cooldown after consecutive failures, credential
// pool availability, in-flight load and observed header latency. It learns
// only from real traffic and never sends a request of its own.
type AdaptiveRoutingPolicy struct {
	// History is how many recent outcomes each target keeps (10–1000).
	History int `yaml:"history" json:"history"`
	// FailureThreshold consecutive failures put a target in cooldown
	// (1–100).
	FailureThreshold int `yaml:"failure_threshold" json:"failure_threshold"`
	// Cooldown is how long a cooled target goes last (1s–10m); afterwards
	// one real request may try it again.
	Cooldown string `yaml:"cooldown" json:"cooldown"`
}

// CooldownDuration is the parsed cooldown; validation guarantees the bounds.
func (p AdaptiveRoutingPolicy) CooldownDuration() time.Duration {
	d, err := time.ParseDuration(p.Cooldown)
	if err != nil {
		return 0
	}
	return d
}

// AdaptiveNativeCapability names the native protocol routes adaptive
// routing also orders when adaptive_routing_native is on: Anthropic
// Messages, OpenAI Responses and Gemini generateContent. Stateful calls
// (a continued Responses, native skills) keep their single target.
func AdaptiveNativeCapability(capability string) bool {
	return capability == "messages" || capability == "responses" || capability == "generate_content"
}

// AdaptiveRoutingCapability is every capability an adaptive policy can
// order: the latency-routing set, plus the native routes.
func AdaptiveRoutingCapability(capability string) bool {
	return LatencyRoutingCapability(capability) || AdaptiveNativeCapability(capability)
}

// AdaptiveDecisionHistory bounds the decisions kept per alias.
const AdaptiveDecisionHistory = 64

func (c *Config) ValidateAdaptiveRouting() error {
	owners := 0
	for _, m := range c.Models {
		p := m.AdaptiveRouting
		if p == nil {
			continue
		}
		if IsWildcardAlias(m.ID) {
			// A wildcard serves client-chosen names; health would split
			// per name and grow with them.
			return fmt.Errorf("model %q adaptive routing cannot apply to a wildcard alias", m.ID)
		}
		d := p.CooldownDuration()
		if p.History < 10 || p.History > 1000 || p.FailureThreshold < 1 || p.FailureThreshold > 100 || d < time.Second || d > 10*time.Minute {
			return fmt.Errorf("model %q adaptive routing requires history 10..1000, failure_threshold 1..100 and cooldown 1s..10m", m.ID)
		}
		eligible := false
		for _, capability := range m.Capabilities {
			eligible = eligible || AdaptiveRoutingCapability(capability)
		}
		if !eligible || len(m.Targets) < 2 {
			return fmt.Errorf("model %q adaptive routing requires at least two targets and chat, embeddings, moderations, rerank, messages, responses or generate_content", m.ID)
		}
		for _, target := range m.Targets {
			if target.Weight != nil {
				return fmt.Errorf("model %q adaptive routing cannot combine with target weights", m.ID)
			}
		}
		if m.LatencyRouting != nil || m.AutoRoute != nil || (m.RoutingStrategy != "" && m.RoutingStrategy != "ordered") {
			return fmt.Errorf("model %q adaptive routing cannot combine with latency_routing, auto_route or another routing_strategy", m.ID)
		}
		if owners++; owners > MaxRoutingOwners {
			return fmt.Errorf("adaptive routing configuration exceeds %d aliases", MaxRoutingOwners)
		}
	}
	return nil
}
