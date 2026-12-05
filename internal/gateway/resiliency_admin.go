package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"net/http"
	"time"
)

func (s *Server) resiliencyReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["resilience_management"] {
		problem(w, 404, "feature_disabled", "Resilience management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) getResiliency(w http.ResponseWriter, r *http.Request) {
	if !s.resiliencyReady(w, r, false) {
		return
	}
	schema, ok := resilienceAPIVersion(w, r)
	if !ok {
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
	if !c.Features["resilience_management"] {
		problem(w, 404, "feature_disabled", "Resilience management is disabled")
		return
	}
	source := "yaml"
	if c.ResiliencySource == "console" {
		source = "console"
	}
	threshold, duration := c.Resiliency.CircuitBreaker.Settings()
	w.Header().Set("Content-Type", "application/json")
	view := map[string]any{"version": version, "source": source, "resiliency": legacyResiliencyPolicy(c.Resiliency), "effective": map[string]any{"failure_threshold": threshold, "open_duration_ms": duration.Milliseconds()}}
	if c.Features["boot_settings_view"] {
		view["settings"] = c.Resiliency.Settings(c.ResiliencySource)
	}
	if schema == 2 {
		view = s.resiliencyV2View(r, c, version, source)
	}
	_ = json.NewEncoder(w).Encode(view)
}
func (s *Server) putResiliency(w http.ResponseWriter, r *http.Request) {
	s.writeResiliency(w, r, false)
}
func (s *Server) revertResiliency(w http.ResponseWriter, r *http.Request) {
	s.writeResiliency(w, r, true)
}
func (s *Server) writeResiliency(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.resiliencyReady(w, r, true) {
		return
	}
	input, ok := decodeResiliencyWriteInput(w, r, revert)
	if !ok {
		return
	}
	budget, budgetCancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer budgetCancel()
	bounded := r.WithContext(budget)
	if err := s.RefreshControl(budget); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	ctx, cancel, ok := s.entitlementWriteContext(w, bounded)
	if !ok {
		return
	}
	defer cancel()
	s.controlMu.Lock()
	base, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if !base.Features["resilience_management"] {
		problem(w, 404, "feature_disabled", "Resilience management is disabled")
		return
	}
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if !revert {
		preserveResiliencyProfiles(&input, base.Resiliency)
	}
	candidate, err := cloneConfig(base)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	candidate.Resiliency = s.base.Resiliency
	if !revert {
		candidate.Resiliency = *input.Resiliency
	}
	if err = candidate.Validate(); err != nil {
		problem(w, 400, "invalid_resiliency", "Resilience policy is outside its accepted bounds or incompatible with the current configuration")
		return
	}
	ctx = store.WithResiliencePolicyMutation(ctx, version, resiliencePolicyPresence(s.base.Resiliency))
	_, err = s.store.SetResiliency(ctx, input.Resiliency, *input.Version, telemetry.FromContext(r.Context()).RequestID)
	if errors.Is(err, store.ErrTeamForbidden) {
		problem(w, 403, "forbidden", "Resilience manager authority changed")
		return
	}
	if errors.Is(err, store.ErrEntitlementLicense) {
		problem(w, 403, "license_read_only", "Health and shared circuit configuration is read only; activate a valid license")
		return
	}
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrResiliencyNotFound) {
		problem(w, 404, "not_found", "No resilience override exists")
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
