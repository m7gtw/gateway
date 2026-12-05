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

func (s *Server) logDestinationPolicyReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["log_destination_management"] {
		problem(w, 404, "feature_disabled", "Log destination policy management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) getLogDestinationPolicy(w http.ResponseWriter, r *http.Request) {
	if !s.logDestinationPolicyReady(w, r, false) {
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
	if !c.Features["log_destination_management"] {
		problem(w, 404, "feature_disabled", "Log destination policy management is disabled")
		return
	}
	templates := make([]map[string]string, 0, len(s.base.LogDestinations))
	for _, d := range s.base.LogDestinations {
		templates = append(templates, map[string]string{"id": d.ID, "type": d.Type, "target": logTarget(d)})
	}
	adminJSONResponse(w, map[string]any{"version": version, "override": c.LogDestinationOverride(), "effective": c.EffectiveLogDestinationPolicy(), "templates": templates, "source": c.LogDestinationPolicySource(), "restart_required": false, "applies_to": "new_completions", "trust_requires_restart": true})
}
func (s *Server) putLogDestinationPolicy(w http.ResponseWriter, r *http.Request) {
	s.writeLogDestinationPolicy(w, r, false)
}
func (s *Server) revertLogDestinationPolicy(w http.ResponseWriter, r *http.Request) {
	s.writeLogDestinationPolicy(w, r, true)
}
func (s *Server) writeLogDestinationPolicy(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.logDestinationPolicyReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 1<<20)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "destinations") {
			problem(w, 400, "invalid_log_destination_policy", "Destination fields must use exact canonical names for this mutation")
			return
		}
	}
	var input struct {
		Version      *int64                       `json:"version"`
		Destinations *config.LogDestinationPolicy `json:"destinations"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.Destinations == nil {
		problem(w, 400, "invalid_log_destination_policy", "Version required; PUT requires complete destination array; DELETE accepts version only")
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
	if !base.Features["log_destination_management"] {
		problem(w, 404, "feature_disabled", "Log destination policy management is disabled")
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
	if err = candidate.ApplyLogDestinationPolicy(s.base, input.Destinations); err != nil {
		problem(w, 400, "invalid_log_destination_policy", "Destination policy must use valid operator-declared templates and tuning")
		return
	}
	if err = candidate.Validate(); err != nil {
		problem(w, 400, "invalid_log_destination_policy", "Log destination policy is not valid within configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetLogDestinationPolicy(store.WithAuditActor(ctx, actor.UserID), input.Destinations, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrLogDestinationPolicyNotFound) {
		problem(w, 404, "not_found", "No Log destination policy override exists")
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
