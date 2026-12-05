package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) jwtBindingsEnabled(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	// Explicit defense alongside default-deny route permissions. A key manager by
	// team cannot create a new authentication method for any identity.
	session, ok := s.readSession(r)
	if !ok || session.Role != "admin" {
		problem(w, 403, "role_forbidden", "Global administrator required")
		return false
	}
	if !s.current(r).Features["jwt_inference"] || s.current(r).JWTAuth == nil {
		problem(w, 404, "feature_disabled", "Inference JWT authentication is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "JWT binding storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) listJWTBindings(w http.ResponseWriter, r *http.Request) {
	if !s.jwtBindingsEnabled(w, r, false) {
		return
	}
	trust := s.current(r).JWTAuth
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.JWTBindings(ctx, trust.TrustFingerprint(), trust.Bindings)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "JWT bindings temporarily unavailable", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"trust_fingerprint": trust.TrustFingerprint(), "issuer": trust.IssuerURL, "audience": trust.Audience, "bindings": items})
}
func (s *Server) putJWTBinding(w http.ResponseWriter, r *http.Request) {
	s.changeJWTBinding(w, r, false)
}
func (s *Server) revertJWTBinding(w http.ResponseWriter, r *http.Request) {
	s.changeJWTBinding(w, r, true)
}
func (s *Server) changeJWTBinding(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.jwtBindingsEnabled(w, r, true) {
		return
	}
	var input struct {
		TrustFingerprint string `json:"trust_fingerprint"`
		Subject          string `json:"subject"`
		KeyID            string `json:"key_id"`
		Disabled         bool   `json:"disabled"`
		Version          *int64 `json:"version"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	if !config.ValidJWTSubject(input.Subject) || input.Version == nil || *input.Version < 0 || !revert && !corekit.SafeIdentityID.MatchString(input.KeyID) {
		problem(w, 400, "invalid_binding", "Subject, managed key ID and binding version are required")
		return
	}
	trust := s.current(r).JWTAuth
	if input.TrustFingerprint != trust.TrustFingerprint() {
		problem(w, 409, "trust_changed", "JWT boot trust changed; reload and review the binding")
		return
	}
	session, _ := s.readSession(r)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_, err := s.store.SetJWTBinding(ctx, trust.TrustFingerprint(), store.JWTBinding{Subject: input.Subject, KeyID: input.KeyID, Disabled: input.Disabled, Version: *input.Version}, revert, session.UserID, requestIDOf(r), trust.Bindings)
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "JWT binding changed or capacity reached; reload before saving")
		return
	}
	if errors.Is(err, store.ErrTeamForbidden) {
		problem(w, 403, "role_forbidden", "Global administrator required")
		return
	}
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "not_found", "Active managed identity unavailable")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "JWT binding could not be saved", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
