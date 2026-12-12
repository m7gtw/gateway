package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/cachebackend"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type semanticCachePolicyStatus struct {
	Alias          string  `json:"alias"`
	Enabled        bool    `json:"enabled"`
	TTLMS          int64   `json:"ttl_ms"`
	Mode           string  `json:"mode"` // exact or semantic
	EmbeddingModel string  `json:"embedding_model,omitempty"`
	Threshold      float64 `json:"threshold,omitempty"`
	Scope          string  `json:"scope"`
	// Entries is -1 when the backend keeps no inventory (Redis).
	Entries int64 `json:"entries"`
}

type semanticCacheStatus struct {
	// Backend is postgres (shared by replicas), redis with
	// distributed_semantic_cache, or memory only for an in-process
	// test server built without a store.
	Backend string `json:"backend"`
	// EntriesKnown is false for redis: there is no reliable inventory
	// without scanning the server, so entries and purged are -1.
	EntriesKnown bool                        `json:"entries_known"`
	Policies     []semanticCachePolicyStatus `json:"policies"`
	Purged       *int64                      `json:"purged,omitempty"`
	// InactivePurge is "failed" when the purge did not reach the backend
	// the flag does not select; switching the flag later could bring
	// those answers back until they expire.
	InactivePurge string `json:"inactive_purge,omitempty"`
}

func (s *Server) adminSemanticCache(w http.ResponseWriter, r *http.Request) {
	s.semanticCacheAdmin(w, r, false)
}

func (s *Server) purgeSemanticCache(w http.ResponseWriter, r *http.Request) {
	s.semanticCacheAdmin(w, r, true)
}

// semanticPurgeTarget maps ?model= to what each backend purges. Answers are
// stored under the served name: the model itself, the canonical model of an
// alias_of name, or the concrete name a wildcard alias resolved.
//
//   - owner is the declared models[] entry, whose Redis generation every
//     served name of that entry shares: purging "openai/gpt-4o" or
//     "openai/*" both start a new generation for "openai/*".
//   - stored is what the PostgreSQL rows hold: the concrete name, the
//     canonical model, or the declared "prefix/*" (a prefix delete).
//
// A name no configured model serves purges nothing anywhere, so it is
// refused instead of reported as a success.
func semanticPurgeTarget(c *config.Config, model string) (owner, stored string, ok bool) {
	if model == "" {
		return "", "", true
	}
	owner, ok = c.DeclaringModelID(model)
	if !ok {
		return "", "", false
	}
	stored = model
	if !config.IsWildcardAlias(owner) {
		stored = owner
	}
	return owner, stored, true
}

// semanticPurgeGenerations are the Redis generations a purge of owner
// rotates. A declared "prefix/*" purges every name under its prefix, as the
// PostgreSQL prefix delete does, so every declared entry under it (a more
// specific wildcard, an exact model) is rotated too: the two backends must
// agree, or switching the flag later would serve what was purged.
func semanticPurgeGenerations(c *config.Config, owner string) []string {
	if !config.IsWildcardAlias(owner) {
		return []string{owner}
	}
	prefix := strings.TrimSuffix(owner, "*")
	out := []string{owner}
	for _, m := range c.Models {
		if !m.IsAlias() && m.ID != owner && strings.HasPrefix(m.ID, prefix) {
			out = append(out, m.ID)
		}
	}
	return out
}

// purgeSemanticGenerations rotates the generations a purge of model reaches:
// all of them for "", every entry under a declared "prefix/*" purged by
// that ID, and otherwise the one generation that holds the name (for a
// concrete wildcard name, the generation it shares with the other names of
// that wildcard). A failure part way leaves some rotated; the caller
// answers 503 and a retry completes it.
func purgeSemanticGenerations(r *http.Request, sem *cachebackend.Semantic, c *config.Config, owner, model string) error {
	if owner == "" {
		return sem.Purge(r.Context(), "")
	}
	ids := []string{owner}
	if model == owner {
		ids = semanticPurgeGenerations(c, owner)
	}
	for _, id := range ids {
		if err := sem.Purge(r.Context(), id); err != nil {
			return err
		}
	}
	return nil
}

// purgeSemanticGroup removes the entries of one cache group of one team
// (cache_groups): DELETE ?team=&group=, on every alias. The entries are
// found by the tag the team's requests stored them with, derived from the
// team's organization, the team and the name, so the purge reaches that
// team's group and nothing else. It keeps the cache purge's permission,
// which only global roles hold. Both backends are purged, as for a purge by
// model. ok is false when the request was answered here.
func (s *Server) purgeSemanticGroup(w http.ResponseWriter, r *http.Request, c *config.Config, shared *cachebackend.Semantic, status *semanticCacheStatus) (n int64, ok bool) {
	q := r.URL.Query()
	team, group := q.Get("team"), q.Get("group")
	if !c.Features[cacheGroupsFlag] {
		// Refused rather than ignored: without the filter this request
		// would purge every entry.
		problem(w, 404, "feature_disabled", "Cache groups are disabled")
		return 0, false
	}
	if q.Has("model") || !corekit.SafeIdentityID.MatchString(team) {
		problem(w, 400, "invalid_request", "A purge by cache group takes team and group, and no model: it removes the group's entries of that team on every alias")
		return 0, false
	}
	if !config.ValidCacheGroup(group) {
		problem(w, 400, cacheGroupInvalidCode, "A cache group is "+config.CacheGroupRule)
		return 0, false
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	// The organization a request of the team's keys is stamped with: the
	// one the cache key of its answers begins with.
	organization, err := s.stampedOrganization(ctx, c, team)
	if err != nil {
		s.fail(w, r, 503, "organization_unavailable", "Organization storage unavailable", err)
		return 0, false
	}
	tagFor := func(digestKey []byte) [32]byte { return cacheGroupTag(digestKey, organization, team, group) }
	requestID := telemetry.FromContext(r.Context()).RequestID
	// The backend the flag does not select is purged too, best effort, as
	// for a purge by model.
	if other := s.sharedSemantic(); shared == nil && other != nil {
		if err := other.PurgeGroup(ctx, tagFor(other.DigestKey())); err != nil {
			status.InactivePurge = "failed"
			s.log.WarnContext(r.Context(), "semantic_cache_inactive_purge_failed", "request_id", requestID, "backend", "redis", "error", err.Error())
		}
	}
	stored := s.semanticKey()
	if shared != nil && s.store != nil && len(stored) > 0 {
		tag := tagFor(stored)
		if _, err := s.store.PurgeSemanticCacheGroup(ctx, tag[:]); err != nil {
			status.InactivePurge = "failed"
			s.log.WarnContext(r.Context(), "semantic_cache_inactive_purge_failed", "request_id", requestID, "backend", "postgres", "error", err.Error())
		}
	}
	switch {
	case shared != nil:
		// A new generation of the group: its older entries are no longer
		// read and expire with their TTL.
		if err := shared.PurgeGroup(ctx, tagFor(shared.DigestKey())); err != nil {
			s.fail(w, r, 503, "cache_unavailable", "Semantic cache purge could not be confirmed", err)
			return 0, false
		}
		n = -1
	case len(stored) == 0:
		// No key to derive a tag with: nothing was stored under one.
	case s.store != nil:
		tag := tagFor(stored)
		if n, err = s.store.PurgeSemanticCacheGroup(ctx, tag[:]); err != nil {
			s.fail(w, r, 503, "cache_unavailable", "Semantic cache purge could not be confirmed", err)
			return 0, false
		}
	default:
		n = s.semanticMem.purgeGroup(tagFor(stored))
	}
	// The team is logged; the group's name is not, as the cache key is not.
	s.log.InfoContext(r.Context(), "semantic_cache_group_purged", "request_id", requestID, "team", team, "entries", n)
	return n, true
}

// semanticCacheAdmin reports policies and live entries per alias, and on
// DELETE removes every entry, those of ?model=, or those of one team's
// cache group (?team=&group=).
func (s *Server) semanticCacheAdmin(w http.ResponseWriter, r *http.Request, purge bool) {
	if !s.requireSession(w, r, purge) {
		return
	}
	c := s.config.Load()
	if !c.Features["semantic_cache"] {
		problem(w, 404, "feature_disabled", "Semantic cache is disabled")
		return
	}
	status := semanticCacheStatus{Backend: "postgres", EntriesKnown: true, Policies: []semanticCachePolicyStatus{}}
	var shared *cachebackend.Semantic
	if c.Features["distributed_semantic_cache"] {
		if shared = s.sharedSemantic(); shared == nil {
			s.fail(w, r, 503, "cache_unavailable", "Semantic cache is unavailable", errors.New("semantic cache backend is not installed"))
			return
		}
		status.Backend, status.EntriesKnown = "redis", false
	} else if s.store == nil {
		if s.semanticMem == nil {
			s.fail(w, r, 503, "cache_unavailable", "Semantic cache is unavailable", errors.New("semantic cache backend is not installed"))
			return
		}
		status.Backend = "memory"
	}
	if q := r.URL.Query(); purge && (q.Has("group") || q.Has("team")) {
		n, ok := s.purgeSemanticGroup(w, r, c, shared, &status)
		if !ok {
			return
		}
		status.Purged = &n
	} else if purge {
		model := r.URL.Query().Get("model")
		owner, stored, ok := semanticPurgeTarget(c, model)
		if !ok {
			problem(w, 404, "model_not_found", "No configured model serves this name; purge every alias to remove answers of a model that was removed")
			return
		}
		var n int64
		// The backend the flag does not select is purged too, best effort:
		// turning distributed_semantic_cache off or on later must not bring
		// back answers an operator purged.
		if other := s.sharedSemantic(); shared == nil && other != nil {
			if err := purgeSemanticGenerations(r, other, c, owner, model); err != nil {
				status.InactivePurge = "failed"
				s.log.WarnContext(r.Context(), "semantic_cache_inactive_purge_failed", "request_id", telemetry.FromContext(r.Context()).RequestID, "backend", "redis", "error", err.Error())
			}
		}
		if shared != nil && s.store != nil {
			if _, err := s.store.PurgeSemanticCache(r.Context(), stored); err != nil {
				status.InactivePurge = "failed"
				s.log.WarnContext(r.Context(), "semantic_cache_inactive_purge_failed", "request_id", telemetry.FromContext(r.Context()).RequestID, "backend", "postgres", "error", err.Error())
			}
		}
		switch {
		case shared != nil:
			// A new generation: every replica stops reading the old entries
			// on its next lookup, and they expire with their TTL.
			if err := purgeSemanticGenerations(r, shared, c, owner, model); err != nil {
				s.fail(w, r, 503, "cache_unavailable", "Semantic cache purge could not be confirmed", err)
				return
			}
			n = -1
		case s.store != nil:
			var err error
			if n, err = s.store.PurgeSemanticCache(r.Context(), stored); err != nil {
				s.fail(w, r, 503, "cache_unavailable", "Semantic cache purge could not be confirmed", err)
				return
			}
		default:
			n = s.semanticMem.purge(stored)
		}
		status.Purged = &n
		s.log.InfoContext(r.Context(), "semantic_cache_purged", "request_id", telemetry.FromContext(r.Context()).RequestID, "model", model, "entries", n)
	}
	var entries map[string]int64
	switch {
	case shared != nil:
		// Redis keeps no inventory: every count below is -1.
	case s.store != nil:
		var err error
		if entries, err = s.store.SemanticCacheEntries(r.Context()); err != nil {
			s.fail(w, r, 503, "cache_unavailable", "Semantic cache is unavailable", err)
			return
		}
	default:
		entries = s.semanticMem.counts(time.Now())
	}
	// Rows are counted under the served name; a policy reports every name
	// its model serves (a wildcard alias counts its concrete names).
	byOwner := map[string]int64{}
	for name, count := range entries {
		if owner, ok := c.DeclaringModelID(name); ok {
			byOwner[owner] += count
		}
	}
	for _, m := range c.Models {
		p := m.SemanticCache
		if m.Disabled || p == nil {
			continue
		}
		mode := "exact"
		if p.EmbeddingModel != "" {
			mode = "semantic"
		}
		count := byOwner[m.ID]
		if !status.EntriesKnown {
			count = -1
		}
		status.Policies = append(status.Policies, semanticCachePolicyStatus{Alias: m.ID, Enabled: p.Enabled, TTLMS: p.Duration().Milliseconds(), Mode: mode, EmbeddingModel: p.EmbeddingModel, Threshold: p.Threshold, Scope: p.EffectiveScope(), Entries: count})
	}
	sort.Slice(status.Policies, func(i, j int) bool { return status.Policies[i].Alias < status.Policies[j].Alias })
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(status)
}
