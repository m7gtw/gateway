package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

type routingTargetStatus struct {
	Index      int    `json:"index"`
	ProviderID string `json:"provider_id"`
	ModelID    string `json:"model_id"`
	Weight     int64  `json:"weight"`
	// Selected counts the requests whose first provider send went to this
	// target on this replica, whatever the strategy, since the current
	// configuration was applied. Fallbacks and retries are not counted.
	Selected uint64 `json:"selected"`
	// InFlight is what least_busy ranks this target by: the requests in
	// flight to its destination, on this replica plus the other replicas'
	// share when the routing state is shared. Absent for other strategies.
	InFlight *int64 `json:"in_flight,omitempty"`
}
type routingAliasStatus struct {
	Alias            string                `json:"alias"`
	Strategy         string                `json:"strategy"`
	ResponsesOrdered bool                  `json:"responses_ordered"`
	Targets          []routingTargetStatus `json:"targets"`
}
type admissionStatus struct {
	Observed       bool           `json:"observed"`
	DestinationID  string         `json:"destination_id"`
	ProviderID     string         `json:"provider_id"`
	ModelID        string         `json:"model_id"`
	Retired        bool           `json:"retired"`
	MaxConcurrency int            `json:"max_concurrency"`
	QueueCapacity  int            `json:"queue_capacity"`
	QueueTimeoutMS int64          `json:"queue_timeout_ms"`
	InFlight       int            `json:"in_flight"`
	RemoteInFlight int            `json:"remote_in_flight"`
	Queued         int            `json:"queued"`
	Counters       map[string]any `json:"counters"`
	// FairnessBy and Tenants report a fairness policy
	// (admission_fairness): per tenant, its waiters now and its counters.
	FairnessBy string         `json:"fairness_by,omitempty"`
	Tenants    []tenantStatus `json:"tenants,omitempty"`
}

type tenantStatus struct {
	Tenant      string `json:"tenant"`
	Weight      int    `json:"weight"`
	Queued      int    `json:"queued"`
	Admitted    uint64 `json:"admitted"`
	QueuedTotal uint64 `json:"queued_total"`
	Overflow    uint64 `json:"overflow"`
	Displaced   uint64 `json:"displaced"`
	Timeouts    uint64 `json:"timeouts"`
	WaitTotalMS int64  `json:"wait_total_ms"`
	WaitMaxMS   int64  `json:"wait_max_ms"`
}

// tenantStatuses lists an entry's tenants, busiest first; the caller holds
// the admission lock.
func tenantStatuses(entry *admissionEntry) []tenantStatus {
	if entry.fair == nil {
		return nil
	}
	waiting := map[string]int{}
	for _, w := range entry.queue {
		waiting[w.tenant]++
	}
	out := []tenantStatus{}
	for tenant, row := range entry.tenants {
		out = append(out, tenantStatus{Tenant: tenant, Weight: entry.fair.WeightOf(tenant), Queued: waiting[tenant], Admitted: row.Admitted, QueuedTotal: row.Queued, Overflow: row.Overflow, Displaced: row.Displaced, Timeouts: row.Timeouts, WaitTotalMS: row.WaitTotalMS, WaitMaxMS: row.WaitMaxMS})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Admitted != out[j].Admitted {
			return out[i].Admitted > out[j].Admitted
		}
		return out[i].Tenant < out[j].Tenant
	})
	return out
}

func counterSnapshot(c destinationCounters) map[string]any {
	return map[string]any{"admitted": c.Admitted, "queued_total": c.Queued, "overflow": c.Overflow, "displaced": c.Displaced, "timeouts": c.Timeouts, "canceled": c.Canceled, "removed": c.Removed, "wait_total_ms": c.WaitTotalMS, "wait_max_ms": c.WaitMaxMS}
}

// aliasRoutingStrategy names how the alias orders its targets for a request
// that may be reordered, from the same configuration and flags the router
// reads (targetOrder, latencyEnabled, adaptiveEnabled): a strategy whose
// feature is off, or an alias with a single target, is ordered. Stateful
// calls keep the declared order whatever this says (responses_ordered).
func aliasRoutingStrategy(c *config.Config, alias *config.Model) string {
	if len(alias.Targets) < 2 {
		return "ordered"
	}
	switch {
	case c.Features["adaptive_routing"] && alias.AdaptiveRouting != nil:
		return "adaptive"
	case c.Features["latency_routing"] && alias.LatencyRouting != nil:
		return "latency"
	case c.Features["routing_strategies"] && (alias.RoutingStrategy == "cost" || alias.RoutingStrategy == "least_busy"):
		return alias.RoutingStrategy
	case c.Features["weighted_routing"] && weightedTargets(alias):
		return "smooth_weighted"
	}
	return "ordered"
}

func (s *Server) routingAliases(c *config.Config) []routingAliasStatus {
	items := []routingAliasStatus{}
	// In-flight counts are read before the routing lock: they take the
	// busy counter's and the shared state's own locks.
	inFlight := map[string][]int64{}
	for i := range c.Models {
		alias := &c.Models[i]
		if alias.Disabled || aliasRoutingStrategy(c, alias) != "least_busy" {
			continue
		}
		counts := make([]int64, len(alias.Targets))
		for j, target := range alias.Targets {
			if p := s.providerByID(c, target.Provider); p != nil {
				key := admissionIdentity(target, p)
				counts[j] = s.busy.get(key) + s.remoteInflight(c, key)
			}
		}
		inFlight[alias.ID] = counts
	}
	s.routing.mu.Lock()
	defer s.routing.mu.Unlock()
	firsts := map[string][]uint64{}
	if s.routing.firstsOf == c.Snapshot() {
		firsts = s.routing.firsts
	}
	for _, alias := range c.Models {
		if alias.Disabled {
			continue
		}
		item := routingAliasStatus{Alias: alias.ID, Strategy: aliasRoutingStrategy(c, &alias), ResponsesOrdered: alias.Supports("responses"), Targets: []routingTargetStatus{}}
		selection := firsts[alias.ID]
		if len(selection) != len(alias.Targets) {
			selection = nil
		}
		for i, target := range alias.Targets {
			row := routingTargetStatus{Index: i, ProviderID: target.Provider, ModelID: target.Model, Weight: targetWeight(target)}
			if selection != nil {
				row.Selected = selection[i]
			}
			if counts := inFlight[alias.ID]; counts != nil {
				n := counts[i]
				row.InFlight = &n
			}
			item.Targets = append(item.Targets, row)
		}
		items = append(items, item)
	}
	return items
}

func (s *Server) routingDestinations() ([]admissionStatus, map[string]any) {
	m := s.admission
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reconcileLocked(s.config.Load())
	items := []admissionStatus{}
	inflight, queued := 0, 0
	for key, entry := range m.entries {
		row := admissionStatus{DestinationID: key, ProviderID: entry.provider, ModelID: entry.model, Observed: true, Retired: !entry.active, MaxConcurrency: entry.policy.MaxConcurrency, QueueCapacity: entry.policy.QueueCapacity, QueueTimeoutMS: entry.policy.Timeout().Milliseconds(), InFlight: entry.inflight, RemoteInFlight: m.remoteLocked(key), Queued: len(entry.queue), Counters: counterSnapshot(entry.counters)}
		if entry.fair != nil {
			row.FairnessBy, row.Tenants = entry.fair.By, tenantStatuses(entry)
		}
		items = append(items, row)
		inflight += entry.inflight
		queued += len(entry.queue)
	}
	seen := map[string]bool{}
	for _, item := range items {
		seen[item.DestinationID] = true
	}
	providers := map[string]*config.Provider{}
	for i := range m.snapshot.Providers {
		providers[m.snapshot.Providers[i].ID] = &m.snapshot.Providers[i]
	}
	for _, alias := range m.snapshot.Models {
		if alias.Disabled {
			continue
		}
		for _, target := range alias.Targets {
			key := admissionIdentity(target, providers[target.Provider])
			policy, limited := m.policies[key]
			if !limited || seen[key] {
				continue
			}
			seen[key] = true
			items = append(items, admissionStatus{DestinationID: key, ProviderID: target.Provider, ModelID: target.Model, MaxConcurrency: policy.MaxConcurrency, QueueCapacity: policy.QueueCapacity, QueueTimeoutMS: policy.Timeout().Milliseconds(), Counters: counterSnapshot(destinationCounters{})})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].DestinationID < items[j].DestinationID })
	totals := counterSnapshot(m.totals)
	totals["in_flight"] = inflight
	totals["queued"] = queued
	return items, totals
}

func (s *Server) adminRoutingStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !routingStatusOn(c) {
		problem(w, 404, "feature_disabled", "Routing controls are disabled")
		return
	}
	destinations, totals := s.routingDestinations()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"scope": "process", "process_instance_id": s.breakers.instanceID, "observed_at": time.Now().UTC(), "weighted_routing": c.Features["weighted_routing"], "routing_strategies": c.Features["routing_strategies"], "destination_limits": c.Features["destination_limits"], "aliases": s.routingAliases(c), "latency_routing": c.Features["latency_routing"], "latency": s.latencyStatuses(c), "adaptive_routing": c.Features["adaptive_routing"], "adaptive": s.adaptiveStatuses(c), "routing_affinity": c.Features["routing_affinity"], "affinity": s.affinityStatuses(c), "canary_routing": c.Features["canary_routing"], "canary": s.canaryStatuses(c), "shared_routing_state": c.Features["shared_routing_state"], "shared_state": s.routingStateStatus(c), "tool_aware_routing": c.Features["tool_aware_routing"], "trajectory": s.trajectoryStatuses(c), "auto_route_session_hold": c.Features["auto_route_session_hold"], "session_holds": s.sessionHoldStatuses(c), "destinations": destinations, "totals": totals})
}

// Aggregates process-local observations; no model IDs, paths or request IDs are labels.
func (s *Server) writeRoutingMetrics(w io.Writer) {
	_, totals := s.routingDestinations()
	_, _ = fmt.Fprintln(w, "# HELP gateway_destination_in_flight Active admitted requests for limited destinations in this process, not global inference traffic.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_destination_in_flight gauge")
	_, _ = fmt.Fprintf(w, "gateway_destination_in_flight %v\n", totals["in_flight"])
	_, _ = fmt.Fprintln(w, "# HELP gateway_destination_queued Waiting requests for limited destinations in this process, not global traffic.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_destination_queued gauge")
	_, _ = fmt.Fprintf(w, "gateway_destination_queued %v\n", totals["queued"])
	_, _ = fmt.Fprintln(w, "# HELP gateway_destination_admission_total Admission decisions for limited destinations in this process, not responses, provider calls or billable usage.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_destination_admission_total counter")
	results := []string{"admitted", "overflow", "timeouts", "canceled", "removed"}
	if s.config.Load().Features["admission_fairness"] {
		// Waiters refused to make room for a tenant under its share.
		results = append(results, "displaced")
	}
	for _, result := range results {
		_, _ = fmt.Fprintf(w, "gateway_destination_admission_total{result=%q} %v\n", result, totals[result])
	}
}

// writeCanaryMetrics publishes the canary series while the flag is on; no
// alias, key or tenant is a label.
func (s *Server) writeCanaryMetrics(w io.Writer, c *config.Config) {
	if !c.Features["canary_routing"] {
		return
	}
	var stable, canary, rolled, sent, dropped, failed uint64
	for _, row := range s.canaryStatuses(c) {
		stable += row.StableRequests
		canary += row.CanaryRequests
		if row.RolledBack {
			rolled++
		}
		if row.Shadow != nil {
			sent += row.Shadow.Sent
			dropped += row.Shadow.Dropped
			failed += row.Shadow.Failed
		}
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_canary_requests_total Provider outcomes counted per canary side in this process.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_canary_requests_total counter")
	_, _ = fmt.Fprintf(w, "gateway_canary_requests_total{side=\"stable\"} %d\n", stable)
	_, _ = fmt.Fprintf(w, "gateway_canary_requests_total{side=\"canary\"} %d\n", canary)
	_, _ = fmt.Fprintln(w, "# HELP gateway_canary_rolled_back Aliases whose canary is rolled back on this replica.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_canary_rolled_back gauge")
	_, _ = fmt.Fprintf(w, "gateway_canary_rolled_back %d\n", rolled)
	_, _ = fmt.Fprintln(w, "# HELP gateway_canary_shadow_total Shadow copies in this process: sent, dropped at the concurrency bound, or answered with an error.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_canary_shadow_total counter")
	_, _ = fmt.Fprintf(w, "gateway_canary_shadow_total{result=\"sent\"} %d\n", sent)
	_, _ = fmt.Fprintf(w, "gateway_canary_shadow_total{result=\"dropped\"} %d\n", dropped)
	_, _ = fmt.Fprintf(w, "gateway_canary_shadow_total{result=\"failed\"} %d\n", failed)
}

// writeAffinityMetrics publishes the routing affinity series while the flag
// is on; no alias, key or session is a label.
func (s *Server) writeAffinityMetrics(w io.Writer, c *config.Config) {
	if !c.Features["routing_affinity"] {
		return
	}
	entries, affinity := s.affinityTotals()
	_, _ = fmt.Fprintln(w, "# HELP gateway_routing_affinity_entries Routing affinity pins held by this process.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_routing_affinity_entries gauge")
	_, _ = fmt.Fprintf(w, "gateway_routing_affinity_entries %d\n", entries)
	_, _ = fmt.Fprintln(w, "# HELP gateway_routing_affinity_total Routing affinity decisions in this process: a pinned target answered (hit), no usable pin (miss), a pin moved to another target, or a pin was evicted or expired.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_routing_affinity_total counter")
	for _, row := range []struct {
		result string
		value  uint64
	}{{"hit", affinity.Hits}, {"miss", affinity.Misses}, {"moved", affinity.Moves}, {"evicted", affinity.Evictions}, {"expired", affinity.Expired}} {
		_, _ = fmt.Fprintf(w, "gateway_routing_affinity_total{result=%q} %d\n", row.result, row.value)
	}
}

// writeRoutingStateMetrics publishes the shared routing state mode while the
// flag is on; no replica, alias or destination is a label.
func (s *Server) writeRoutingStateMetrics(w io.Writer, c *config.Config) {
	if !c.Features["shared_routing_state"] {
		return
	}
	st := s.routingStateStatus(c)
	shared := 0
	if st.Mode == routingStateShared {
		shared = 1
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_routing_state_shared 1 while this process routes with the shared routing state, 0 while it falls back to local state.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_routing_state_shared gauge")
	_, _ = fmt.Fprintf(w, "gateway_routing_state_shared %d\n", shared)
	_, _ = fmt.Fprintln(w, "# HELP gateway_routing_state_replicas Other replicas whose routing state this process read in its last cycle.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_routing_state_replicas gauge")
	_, _ = fmt.Fprintf(w, "gateway_routing_state_replicas %d\n", st.Replicas)
	_, _ = fmt.Fprintln(w, "# HELP gateway_routing_state_sync_total Shared routing state cycles of this process by result.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_routing_state_sync_total counter")
	_, _ = fmt.Fprintf(w, "gateway_routing_state_sync_total{result=\"ok\"} %d\n", st.Syncs)
	_, _ = fmt.Fprintf(w, "gateway_routing_state_sync_total{result=\"failed\"} %d\n", st.Failures)
}

// routingStatusOn reports whether GET /api/admin/routing-status answers:
// one of the routing controls it reports on is on.
func routingStatusOn(c *config.Config) bool {
	for _, f := range []string{"weighted_routing", "routing_strategies", "destination_limits", "latency_routing", "adaptive_routing", "routing_affinity", "shared_routing_state", "canary_routing", "tool_aware_routing", "auto_route_session_hold"} {
		if c.Features[f] {
			return true
		}
	}
	return false
}
