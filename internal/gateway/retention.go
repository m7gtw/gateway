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

func (s *Server) retentionEnabled(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	session, ok := s.readSession(r)
	if !ok || session.Role != "admin" {
		problem(w, 403, "role_forbidden", "Global administrator required")
		return false
	}
	if !s.current(r).Features["metadata_retention"] {
		problem(w, 404, "feature_disabled", "Metadata retention is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Retention storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) retentionProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrRetentionBase):
		problem(w, 409, "retention_base_changed", "Retention YAML revision changed or conflicts across replicas; publish one higher revision and reload")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Retention policy changed; reload and review")
	case errors.Is(err, store.ErrRetentionConfirmation):
		problem(w, 400, "confirmation_required", "Explicit irreversible metadata deletion confirmation required")
	case errors.Is(err, store.ErrRetentionNoOverride):
		problem(w, 404, "not_found", "Retention override unavailable")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "role_forbidden", "Global administrator required")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Retention storage temporarily unavailable", err)
	}
}
func (s *Server) getRetention(w http.ResponseWriter, r *http.Request) {
	if !s.retentionEnabled(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := s.store.Retention(ctx, s.current(r).MetadataRetention)
	if err != nil {
		s.retentionProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
func (s *Server) previewRetention(w http.ResponseWriter, r *http.Request) {
	if !s.retentionEnabled(w, r, false) {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_query", "Preview uses only the current policy, without caller-selected filters")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := s.store.PreviewRetention(ctx, s.current(r).MetadataRetention)
	if err != nil {
		s.retentionProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
func (s *Server) putRetention(w http.ResponseWriter, r *http.Request) { s.changeRetention(w, r, false) }
func (s *Server) revertRetention(w http.ResponseWriter, r *http.Request) {
	s.changeRetention(w, r, true)
}
func (s *Server) changeRetention(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.retentionEnabled(w, r, true) {
		return
	}
	var input struct {
		BaseFingerprint string                  `json:"base_fingerprint"`
		Version         *int64                  `json:"version"`
		Policy          *config.RetentionPolicy `json:"policy,omitempty"`
		Confirm         bool                    `json:"confirm_delete_expired_metadata"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || revert && input.Policy != nil || !revert && input.Policy == nil {
		problem(w, 400, "invalid_retention", "Policy and nonnegative entity version are required for their operation")
		return
	}
	base := s.current(r).MetadataRetention
	if input.BaseFingerprint != base.Fingerprint() {
		problem(w, 409, "retention_base_changed", "YAML retention base changed; reload and review")
		return
	}
	if input.Policy != nil {
		if err := input.Policy.Validate(); err != nil {
			problem(w, 400, "invalid_retention", err.Error())
			return
		}
	}
	session, _ := s.readSession(r)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_, err := s.store.SetRetention(ctx, base, input.Policy, *input.Version, input.Confirm, session.UserID, requestIDOf(r))
	if err != nil {
		s.retentionProblem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
