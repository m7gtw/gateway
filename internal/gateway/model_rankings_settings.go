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

func (s *Server) modelRankingsSettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["model_rankings_management"] {
		problem(w, 404, "feature_disabled", "ModelRankings policy management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) getModelRankingsSettings(w http.ResponseWriter, r *http.Request) {
	if !s.modelRankingsSettingsReady(w, r, false) {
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
	if !c.Features["model_rankings_management"] {
		problem(w, 404, "feature_disabled", "ModelRankings policy management is disabled")
		return
	}
	adminJSONResponse(w, map[string]any{"version": version, "override": c.ModelRankings.Override(), "effective": c.ModelRankings.Effective(), "sources": c.ModelRankings.Sources(), "restart_required": false, "applies_to": "new_fetches_and_cache_lookups"})
}
func (s *Server) putModelRankingsSettings(w http.ResponseWriter, r *http.Request) {
	s.writeModelRankingsSettings(w, r, false)
}
func (s *Server) revertModelRankingsSettings(w http.ResponseWriter, r *http.Request) {
	s.writeModelRankingsSettings(w, r, true)
}
func (s *Server) writeModelRankingsSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.modelRankingsSettingsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "model_rankings") {
			problem(w, 400, "invalid_model_rankings_policy", "ModelRankings fields must use exact canonical names for this mutation")
			return
		}
	}
	var input struct {
		Version       *int64                      `json:"version"`
		ModelRankings *config.ModelRankingsPolicy `json:"model_rankings"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.ModelRankings == nil {
		problem(w, 400, "invalid_model_rankings_policy", "Version required; PUT requires complete model_rankings policy; DELETE accepts version only")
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
	if !base.Features["model_rankings_management"] {
		problem(w, 404, "feature_disabled", "ModelRankings policy management is disabled")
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
	candidate.ModelRankings, err = s.base.ModelRankings.WithPolicy(input.ModelRankings)
	if err != nil {
		problem(w, 400, "invalid_model_rankings_policy", "Invalid ModelRankings policy")
		return
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 400, "invalid_model_rankings_policy", "ModelRankings policy is not valid within configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetModelRankingsPolicy(store.WithAuditActor(ctx, actor.UserID), input.ModelRankings, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrModelRankingsPolicyNotFound) {
		problem(w, 404, "not_found", "No ModelRankings policy override exists")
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
