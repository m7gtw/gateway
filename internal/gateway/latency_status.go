package gateway

import (
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

type latencyTargetStatus struct {
	Index           int        `json:"index"`
	ProviderID      string     `json:"provider_id"`
	ModelID         string     `json:"model_id"`
	Known           bool       `json:"known"`
	HeaderLatencyMS *float64   `json:"header_latency_ms"`
	ObservedAt      *time.Time `json:"observed_at"`
	Samples         uint64     `json:"samples"`
	Selected        uint64     `json:"selected"`
}
type latencyAliasStatus struct {
	Alias      string                `json:"alias"`
	Capability string                `json:"capability"`
	MaxAge     string                `json:"max_age"`
	ProbeEvery int                   `json:"probe_every"`
	Selections uint64                `json:"selections"`
	Targets    []latencyTargetStatus `json:"targets"`
}

// Caller must enforce global providers:read. Do not expose connection/model
// inventory to team-scoped roles or present process observations as global HA.
func (s *Server) latencyStatuses(c *config.Config) []latencyAliasStatus {
	items := []latencyAliasStatus{}
	if s.latency == nil || s.config.Load() != c.Snapshot() || !c.Features["latency_routing"] {
		return items
	}
	manager := s.latency
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if s.config.Load() != c.Snapshot() {
		return items
	}
	manager.reconcileLocked(c)
	now := manager.now()
	for _, model := range c.Models {
		if model.Disabled || model.LatencyRouting == nil {
			continue
		}
		signature := latencySignature(c, &model)
		for _, capability := range model.Capabilities {
			if !config.LatencyRoutingCapability(capability) {
				continue
			}
			row := latencyAliasStatus{Alias: model.ID, Capability: capability, MaxAge: model.LatencyRouting.MaxAge, ProbeEvery: model.LatencyRouting.ProbeEvery, Targets: []latencyTargetStatus{}}
			owner := manager.entries[latencyOwnerKey(model.ID, capability)]
			if owner != nil && owner.signature != signature {
				owner = nil
			}
			if owner != nil {
				row.Selections = owner.selections
			}
			for i, target := range model.Targets {
				item := latencyTargetStatus{Index: i, ProviderID: target.Provider, ModelID: target.Model}
				if owner != nil {
					sample := owner.samples[i]
					item.Samples = sample.samples
					item.Selected = sample.selected
					if freshLatency(sample, now, model.LatencyRouting.MaxAgeDuration()) {
						value := float64(sample.score) / float64(time.Millisecond)
						at := sample.at.UTC()
						item.Known = true
						item.HeaderLatencyMS = &value
						item.ObservedAt = &at
					}
				}
				row.Targets = append(row.Targets, item)
			}
			items = append(items, row)
		}
	}
	return items
}
