package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"time"
)

func (s *Server) realtimePolicyReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["realtime_management"] {
		problem(w, 404, "feature_disabled", "Realtime policy management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) getRealtimePolicy(w http.ResponseWriter, r *http.Request) {
	if !s.realtimePolicyReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if !c.Features["realtime_management"] {
		problem(w, 404, "feature_disabled", "Realtime policy management is disabled")
		return
	}
	adminJSONResponse(w, map[string]any{"version": version, "override": c.Realtime.RuntimeOverride(), "effective": c.Realtime.EffectivePolicy(), "sources": c.Realtime.PolicySources(), "restart_required": false, "applies_to": "new_sessions"})
}
func (s *Server) putRealtimePolicy(w http.ResponseWriter, r *http.Request) {
	s.writeRealtimePolicy(w, r, false)
}
func (s *Server) revertRealtimePolicy(w http.ResponseWriter, r *http.Request) {
	s.writeRealtimePolicy(w, r, true)
}
func (s *Server) writeRealtimePolicy(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.realtimePolicyReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 1<<20)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "realtime") {
			problem(w, 400, "invalid_realtime_policy", "Realtime fields must use exact canonical names for this mutation")
			return
		}
	}
	var input struct {
		Version  *int64                 `json:"version"`
		Realtime *config.RealtimePolicy `json:"realtime"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.Realtime == nil {
		problem(w, 400, "invalid_realtime_policy", "Version required; PUT requires complete realtime policy; DELETE accepts version only")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	base, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if !base.Features["realtime_management"] {
		problem(w, 404, "feature_disabled", "Realtime policy management is disabled")
		return
	}
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	candidate, err := cloneConfig(base)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	candidate.Realtime, err = s.base.Realtime.WithRuntimePolicy(input.Realtime)
	if err != nil {
		problem(w, 400, "invalid_realtime_policy", "Invalid Realtime policy")
		return
	}
	if err = candidate.Validate(); err != nil {
		problem(w, 400, "invalid_realtime_policy", "Realtime policy is not valid within configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetRealtimePolicy(store.WithAuditActor(ctx, actor.UserID), input.Realtime, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrRealtimePolicyNotFound) {
		problem(w, 404, "not_found", "No Realtime policy override exists")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_sync_pending", "Update committed; refresh configuration before retrying", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
