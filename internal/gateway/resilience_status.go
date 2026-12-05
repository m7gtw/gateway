package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

type resilienceHealthView struct {
	Enabled        bool                       `json:"enabled"`
	RoutingEnabled bool                       `json:"routing_enabled"`
	UnknownPolicy  string                     `json:"unknown_policy"`
	Items          []store.TargetHealthStatus `json:"items"`
}
type resilienceCircuitView struct {
	Scope            string                      `json:"scope"`
	Enabled          bool                        `json:"enabled"`
	FailureThreshold int                         `json:"failure_threshold"`
	OpenDurationMS   int64                       `json:"open_duration_ms"`
	HalfOpenLeaseMS  int64                       `json:"half_open_lease_ms"`
	Items            []store.SharedCircuitStatus `json:"items"`
}
type resilienceStatusView struct {
	SchemaVersion        int                   `json:"schema_version"`
	ConfigurationVersion int64                 `json:"configuration_version"`
	ObservedAt           time.Time             `json:"observed_at"`
	Health               resilienceHealthView  `json:"health"`
	Circuit              resilienceCircuitView `json:"circuit"`
}

func logicalHealthID(d store.ResilienceDestination, t config.Target) string {
	raw, _ := json.Marshal([]any{d.ProviderID, d.ModelID, t.HealthCheck})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (s *Server) currentCircuitNamespaces(c *config.Config) ([]string, error) {
	ids := map[string]bool{}
	for _, m := range c.Models {
		if m.Disabled || m.IsAlias() {
			continue
		}
		for _, t := range m.Targets {
			original := s.providerByID(c, t.Provider)
			if original == nil {
				continue
			}
			if original.HasCredentialPool() {
				resolved, signature, e := resolveProviderCredentials(original)
				if e != nil {
					return nil, e
				}
				for _, entry := range resolved {
					if entry.secret != "" && !entry.policy.Disabled {
						p := credentialProvider(original, entry, signature[:])
						ids[s.resilienceDestination(c, t, p, "", signature[:]).Namespace] = true
					}
				}
			} else {
				p, pool, e := primaryCredentialCapture(original)
				if e != nil {
					return nil, e
				}
				ids[s.resilienceDestination(c, t, p, "", pool).Namespace] = true
			}
		}
	}
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}
func (s *Server) resilienceStatusV2(w http.ResponseWriter, r *http.Request) {
	c := s.config.Load()
	version, e := s.resilienceVersion(c)
	if e != nil {
		s.fail(w, r, 503, "resilience_state_unavailable", "Configuration is changing", safeResilienceCause(e))
		return
	}
	threshold, duration := c.Resiliency.CircuitBreaker.Settings()
	view := resilienceStatusView{SchemaVersion: 2, ConfigurationVersion: version, ObservedAt: time.Now().UTC(), Health: resilienceHealthView{Enabled: c.Features["active_health_checks"], RoutingEnabled: c.Features["health_based_routing"], UnknownPolicy: c.Resiliency.HealthSettings().UnknownPolicy, Items: []store.TargetHealthStatus{}}, Circuit: resilienceCircuitView{Scope: "process", Enabled: c.Features["circuit_breaker"], FailureThreshold: threshold, OpenDurationMS: duration.Milliseconds(), HalfOpenLeaseMS: c.Resiliency.SharedCircuitLease().Milliseconds(), Items: []store.SharedCircuitStatus{}}}
	if c.Features["active_health_checks"] || c.Features["health_based_routing"] || c.Features["shared_circuit_breaker"] {
		if s.store == nil {
			s.fail(w, r, 503, "resilience_state_unavailable", "Resilience storage unavailable", errNoStorage)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), c.Resiliency.StateTimeoutDuration())
		defer cancel()
		all := []store.ResilienceDestination{}
		logical := map[string]string{}
		for _, m := range c.Models {
			if m.Disabled || m.IsAlias() {
				continue
			}
			dest, index, e := s.healthDestinations(c, &m)
			if e != nil {
				s.fail(w, r, 503, "resilience_state_unavailable", "Resilience namespace unavailable", safeResilienceCause(e))
				return
			}
			for i, d := range dest {
				all = append(all, d)
				logical[d.ID] = logicalHealthID(d, m.Targets[index[i]])
			}
		}
		ids := make([]string, len(all))
		for i, d := range all {
			ids[i] = d.ID
		}
		now, health, e := s.store.TargetHealth(ctx, version, ids, c.Resiliency.HealthSettings().StaleAfter)
		if e != nil {
			s.fail(w, r, 503, "resilience_state_unavailable", "Resilience state unavailable", safeResilienceCause(e))
			return
		}
		view.ObservedAt = now
		seen := map[string]bool{}
		for _, v := range health {
			seen[v.ID] = true
		}
		for _, d := range all {
			if !seen[d.ID] {
				health = append(health, store.TargetHealthStatus{DestinationID: logical[d.ID], ProviderID: d.ProviderID, ModelID: d.ModelID, State: "unknown"})
				seen[d.ID] = true
			}
		}
		view.Health.Items = health
		if c.Features["shared_circuit_breaker"] {
			namespaces, e := s.currentCircuitNamespaces(c)
			if e != nil {
				s.fail(w, r, 503, "resilience_state_unavailable", "Resilience namespace unavailable", safeResilienceCause(e))
				return
			}
			now, items, e := s.store.SharedCircuitStatus(ctx, version, namespaces)
			if e != nil {
				s.fail(w, r, 503, "resilience_state_unavailable", "Circuit state unavailable", safeResilienceCause(e))
				return
			}
			view.ObservedAt = now
			view.Circuit.Scope = "postgres"
			view.Circuit.Items = items
		}
	}
	if view.Circuit.Scope == "process" {
		b := s.breakers
		b.mu.Lock()
		b.reconcileLocked(c, version)
		now := b.now()
		for id, e := range b.entries {
			v := store.SharedCircuitStatus{DestinationID: id, ProviderID: e.provider, ModelID: e.model, FailureCount: e.failures, ProbeInFlight: e.probing, State: "closed"}
			if !e.openUntil.IsZero() {
				v.State = "open"
				next := e.openUntil
				v.NextProbeAt = &next
				if !now.Before(next) {
					v.State = "half_open"
				}
			}
			view.Circuit.Items = append(view.Circuit.Items, v)
		}
		b.mu.Unlock()
	}
	sort.Slice(view.Health.Items, func(i, j int) bool { return view.Health.Items[i].DestinationID < view.Health.Items[j].DestinationID })
	sort.Slice(view.Circuit.Items, func(i, j int) bool { return view.Circuit.Items[i].DestinationID < view.Circuit.Items[j].DestinationID })
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, view)
}
