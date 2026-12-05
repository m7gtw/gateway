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

func (s *Server) modelRegistrySettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["model_registry_management"] {
		problem(w, 404, "feature_disabled", "ModelRegistry policy management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) getModelRegistrySettings(w http.ResponseWriter, r *http.Request) {
	if !s.modelRegistrySettingsReady(w, r, false) {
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
	if !c.Features["model_registry_management"] {
		problem(w, 404, "feature_disabled", "ModelRegistry policy management is disabled")
		return
	}
	adminJSONResponse(w, map[string]any{"version": version, "override": c.ModelRegistry.Override(), "effective": c.ModelRegistry.Effective(), "sources": c.ModelRegistry.PolicySources(), "restart_required": false, "applies_to": "new_fetches_and_cache_lookups"})
}
func (s *Server) putModelRegistrySettings(w http.ResponseWriter, r *http.Request) {
	s.writeModelRegistrySettings(w, r, false)
}
func (s *Server) revertModelRegistrySettings(w http.ResponseWriter, r *http.Request) {
	s.writeModelRegistrySettings(w, r, true)
}
func (s *Server) writeModelRegistrySettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.modelRegistrySettingsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "model_registry") {
			problem(w, 400, "invalid_model_registry_policy", "ModelRegistry fields must use exact canonical names for this mutation")
			return
		}
	}
	var input struct {
		Version       *int64                      `json:"version"`
		ModelRegistry *config.ModelRegistryPolicy `json:"model_registry"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.ModelRegistry == nil {
		problem(w, 400, "invalid_model_registry_policy", "Version required; PUT requires complete model_registry policy; DELETE accepts version only")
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
	if !base.Features["model_registry_management"] {
		problem(w, 404, "feature_disabled", "ModelRegistry policy management is disabled")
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
	candidate.ModelRegistry, err = s.base.ModelRegistry.WithPolicy(input.ModelRegistry)
	if err != nil {
		problem(w, 400, "invalid_model_registry_policy", "Invalid ModelRegistry policy")
		return
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 400, "invalid_model_registry_policy", "ModelRegistry policy is not valid within configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetModelRegistryPolicy(store.WithAuditActor(ctx, actor.UserID), input.ModelRegistry, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrModelRegistryPolicyNotFound) {
		problem(w, 404, "not_found", "No ModelRegistry policy override exists")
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
