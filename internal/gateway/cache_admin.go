package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type cachePolicyStatus struct {
	Alias   string `json:"alias"`
	Enabled bool   `json:"enabled"`
	TTLMS   int64  `json:"ttl_ms"`
}
type exactCacheStatus struct {
	Backend           string              `json:"backend"`
	CapacityStrategy  string              `json:"capacity_strategy"`
	UsageKnown        bool                `json:"usage_known"`
	Available         bool                `json:"available"`
	Scope             string              `json:"scope"`
	ProcessInstanceID string              `json:"process_instance_id"`
	ObservedAt        time.Time           `json:"observed_at"`
	Entries           int                 `json:"entries"`
	AccountedBytes    int                 `json:"accounted_bytes"`
	MaxBytes          int                 `json:"max_bytes"`
	MaxEntries        int                 `json:"max_entries"`
	MaxResponseBytes  int                 `json:"max_response_bytes"`
	Counters          exactCacheCounters  `json:"counters"`
	Policies          []cachePolicyStatus `json:"policies"`
}

func (s *Server) cacheStatusContext(ctx context.Context, c *config.Config, purge bool) (exactCacheStatus, error) {
	m := s.exactCache.Load()
	if m.remote != nil {
		return s.remoteCacheStatus(ctx, c, purge)
	}
	identity := m.snapshotIdentity(c)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reconcileLocked(c, identity)
	if purge {
		m.clearLocked()
		m.counters.Purges++
	}
	policies := []cachePolicyStatus{}
	for _, model := range c.Models {
		if !model.Disabled && model.Cache != nil {
			policies = append(policies, cachePolicyStatus{Alias: model.ID, Enabled: model.Cache.Enabled, TTLMS: model.Cache.Duration().Milliseconds()})
		}
	}
	sort.Slice(policies, func(i, j int) bool { return policies[i].Alias < policies[j].Alias })
	return exactCacheStatus{Backend: "memory", CapacityStrategy: "lru", UsageKnown: true, Available: true, Scope: "process", ProcessInstanceID: s.breakers.instanceID, ObservedAt: m.now().UTC(), Entries: len(m.entries), AccountedBytes: m.bytes, MaxBytes: m.limits.ByteLimit(), MaxEntries: m.limits.EntryLimit(), MaxResponseBytes: m.limits.BodyLimit(), Counters: m.counters, Policies: policies}, nil
}

func (s *Server) adminCacheStatus(w http.ResponseWriter, r *http.Request) {
	s.adminExactCache(w, r, false)
}
func (s *Server) purgeExactCache(w http.ResponseWriter, r *http.Request) {
	s.adminExactCache(w, r, true)
}
func (s *Server) adminExactCache(w http.ResponseWriter, r *http.Request, purge bool) {
	if !s.requireSession(w, r, purge) {
		return
	}
	c := s.config.Load()
	if !c.Features["exact_cache"] {
		problem(w, 404, "feature_disabled", "Exact inference cache is disabled")
		return
	}
	status, err := s.cacheStatusContext(r.Context(), c, purge)
	if err != nil && purge {
		s.fail(w, r, 503, "cache_unavailable", "Shared cache purge could not be confirmed", err)
		return
	}
	if purge {
		s.log.InfoContext(r.Context(), "exact_cache_purged", "request_id", telemetry.FromContext(r.Context()).RequestID, "scope", status.Scope, "process_instance_id", status.ProcessInstanceID)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(status)
}

func (s *Server) remoteCacheStatus(ctx context.Context, c *config.Config, purge bool) (exactCacheStatus, error) {
	m := s.exactCache.Load()
	identity := m.snapshotIdentity(c)
	var err error
	if purge {
		err = s.cacheBackendCall("purge", func() error { return m.remote.Purge(ctx, identity) })
	} else {
		err = m.remote.Ping(ctx)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if purge && err == nil {
		m.epoch++
		m.counters.Purges++
	}
	policies := []cachePolicyStatus{}
	for _, model := range c.Models {
		if !model.Disabled && model.Cache != nil {
			policies = append(policies, cachePolicyStatus{Alias: model.ID, Enabled: model.Cache.Enabled, TTLMS: model.Cache.Duration().Milliseconds()})
		}
	}
	sort.Slice(policies, func(i, j int) bool { return policies[i].Alias < policies[j].Alias })
	return exactCacheStatus{Backend: m.remote.Kind(), Scope: "shared", CapacityStrategy: "fixed_slots", UsageKnown: false, Available: err == nil, ProcessInstanceID: s.breakers.instanceID, ObservedAt: m.now().UTC(), Entries: -1, AccountedBytes: -1, MaxBytes: m.limits.ByteLimit(), MaxEntries: m.remote.Capacity(), MaxResponseBytes: m.limits.BodyLimit(), Counters: m.counters, Policies: policies}, err
}
