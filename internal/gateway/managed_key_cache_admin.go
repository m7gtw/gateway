package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) managedKeyCacheReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	session, _ := s.readSession(r)
	if session.Role != "admin" && (write || session.Role != "viewer" && session.Role != "operator") {
		problem(w, 403, "forbidden", "Global security policy access is required")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Security policy storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) getManagedKeyCachePolicy(w http.ResponseWriter, r *http.Request) {
	if !s.managedKeyCacheReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Security policy refresh unavailable", err)
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	p, active, reasons, _ := managedKeyCacheProfile(c, s.base)
	source := c.ManagedKeyCacheSource
	if source == "" {
		source = "default"
		if s.base.Security.ManagedKeyCache != nil {
			source = "yaml"
		}
	}
	adminJSONResponse(w, map[string]any{"version": version, "base_fingerprint": s.base.Security.ManagedKeyCacheFingerprint(), "stored_base_fingerprint": c.ManagedKeyCacheStoredBase, "base_mismatch": c.ManagedKeyCacheOverride != nil && c.ManagedKeyCacheStoredBase != s.base.Security.ManagedKeyCacheFingerprint(), "source": source, "override": c.ManagedKeyCacheOverride, "effective": p, "enabled": c.Features["managed_key_cache"], "active": active, "bypass_reasons": reasons, "restart_required": false, "applies_to": "new_managed_bearer_lookups", "cache": s.managedKeys.snapshot()})
}
func (s *Server) putManagedKeyCachePolicy(w http.ResponseWriter, r *http.Request) {
	s.writeManagedKeyCachePolicy(w, r, false)
}
func (s *Server) revertManagedKeyCachePolicy(w http.ResponseWriter, r *http.Request) {
	s.writeManagedKeyCachePolicy(w, r, true)
}
func (s *Server) writeManagedKeyCachePolicy(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.managedKeyCacheReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 4096)
	if !ok {
		return
	}
	fields, err := strictManagedCacheFields(raw)
	if err != nil {
		problem(w, 400, "invalid_managed_key_cache", "Security policy fields must be unique canonical names")
		return
	}
	for name := range fields {
		if name != "version" && name != "expected_base_fingerprint" && (revert || name != "managed_key_cache") {
			problem(w, 400, "invalid_managed_key_cache", "Unexpected security policy field")
			return
		}
	}
	var input struct {
		Version      *int64                        `json:"version"`
		ExpectedBase *string                       `json:"expected_base_fingerprint"`
		Policy       *config.ManagedKeyCachePolicy `json:"managed_key_cache"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || input.ExpectedBase == nil || (!revert && input.Policy == nil) {
		problem(w, 400, "invalid_managed_key_cache", "Version, expected_base_fingerprint and complete policy are required")
		return
	}
	if !revert {
		for _, name := range []string{"ttl", "stale_on_database_error", "max_entries", "max_bytes_mib"} {
			var nested map[string]json.RawMessage
			if json.Unmarshal(fields["managed_key_cache"], &nested) != nil || nested[name] == nil {
				problem(w, 400, "invalid_managed_key_cache", "PUT requires every policy field")
				return
			}
		}
		if err := input.Policy.Validate(); err != nil {
			problem(w, 422, "invalid_managed_key_cache", err.Error())
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Security policy refresh unavailable", err)
		return
	}
	if *input.ExpectedBase != s.base.Security.ManagedKeyCacheFingerprint() {
		problem(w, 409, "base_changed", "Security policy YAML changed; review the current base")
		return
	}
	if s.version.Load() != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	candidate, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	candidate.Security = s.base.Security
	if input.Policy != nil {
		policy := *input.Policy
		candidate.Security.ManagedKeyCache = &policy
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 422, "invalid_managed_key_cache", "Security policy is not valid within configuration")
		return
	}
	session, _ := s.readSession(r)
	_, err = s.store.SetManagedKeyCachePolicy(store.WithAuditActor(ctx, session.UserID), input.Policy, *input.ExpectedBase, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrManagedKeyCachePolicyNotFound) {
		problem(w, 404, "not_found", "No managed key cache override exists")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Security policy update unavailable", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_sync_pending", "Policy committed; refresh before retrying", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func strictManagedCacheFields(raw []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return nil, errors.New("object required")
	}
	out := map[string]json.RawMessage{}
	for d.More() {
		t, e = d.Token()
		name, ok := t.(string)
		if e != nil || !ok || out[name] != nil {
			return nil, errors.New("duplicate field")
		}
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, errors.New("non-null required")
		}
		out[name] = value
	}
	if _, e = d.Token(); e != nil {
		return nil, e
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, errors.New("trailing value")
	}
	return out, nil
}
