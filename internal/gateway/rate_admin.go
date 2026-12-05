package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func (s *Server) ratePolicyStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	version, ok := rateStatusVersion(r.URL.RawQuery)
	if !ok {
		problem(w, 400, "invalid_request", "status_version must be 1 or 2 and appear once")
		return
	}
	if version == 2 {
		s.ratePolicyStatusV2(w, r)
		return
	}
	c := s.current(r)
	if !c.Features["rate_limits"] && !c.Features["concurrency_limits"] {
		problem(w, 404, "feature_disabled", "Rate limits are disabled")
		return
	}
	// The minute counters are shared in the database; the concurrency
	// slots are this process's own, and say so.
	out := struct {
		store.RatePolicyStatus
		Concurrency *rateConcurrencyStatus `json:"concurrency,omitempty"`
	}{RatePolicyStatus: store.RatePolicyStatus{Items: []store.RatePolicyCounter{}}}
	if c.Features["rate_limits"] {
		if s.store == nil {
			s.fail(w, r, 503, "storage_unavailable", "Rate policy storage unavailable", errNoStorage)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		policies := make([]config.RatePolicy, 0, len(c.RatePolicies))
		for _, p := range c.RatePolicies {
			if p.RPM > 0 {
				policies = append(policies, p)
			}
		}
		status, err := s.store.CurrentRPM(ctx, policies)
		if err != nil {
			s.failAs(w, r, "rate_status_query_failed", 503, "storage_unavailable", "Rate policy status unavailable", err)
			return
		}
		out.RatePolicyStatus = status
	}
	if c.Features["concurrency_limits"] {
		out.Concurrency = &rateConcurrencyStatus{Scope: "process", ProcessInstanceID: s.breakers.instanceID, Items: s.concurrencyStatuses(c)}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// rateConcurrencyStatus is what this process holds of each max_concurrent
// cap; another replica holds its own.
type rateConcurrencyStatus struct {
	Scope             string              `json:"scope"`
	ProcessInstanceID string              `json:"process_instance_id"`
	Items             []concurrencyStatus `json:"items"`
}

func (s *Server) ratePolicyWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if !s.requireSession(w, r, true) {
		return false
	}
	if !s.current(r).Features["rate_policy_management"] {
		problem(w, 404, "feature_disabled", "Rate policy management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Rate policy storage unavailable", errNoStorage)
		return false
	}
	return true
}

func (s *Server) upsertRatePolicy(w http.ResponseWriter, r *http.Request) {
	if !s.ratePolicyWriteReady(w, r) {
		return
	}
	input, ok := decodeRatePolicyInput(w, r)
	if !ok {
		return
	}
	if input.Version == nil || input.Policy.ID == "" || input.Policy.ID != r.PathValue("id") {
		problem(w, 400, "invalid_rate_policy", "Version and matching policy ID are required")
		return
	}
	snapshot, ok := s.ratePolicyWriteContext(w, r, input.Policy.ID)
	if !ok {
		return
	}
	defer snapshot.Cancel()
	ctx := snapshot.Context
	if *input.Version != snapshot.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if !snapshot.Config.Features["rate_policy_management"] {
		problem(w, 404, "feature_disabled", "Rate policy management is disabled")
		return
	}
	c, err := cloneConfig(snapshot.Config)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	for _, prior := range c.RatePolicies {
		if prior.ID == input.Policy.ID && prior.IsModelRatePolicy() && !input.Policy.IsModelRatePolicy() && !input.explicitLegacyConversion {
			problem(w, 422, "rate_profile_required", "Current policy requires an explicit model-window profile or explicit conversion fields")
			return
		}
	}
	// An organization admin names only its organization's teams and keys,
	// within its tenant rate ceilings; the store checks the subject's stored
	// organization, before and after.
	if sessionOrganization(r) != "" && (!scopedRateSubject(input.Policy.Subject) || s.baseRatePolicy(input.Policy.ID)) {
		problem(w, 403, "organization_forbidden", "An organization admin sets rate limits only on its organization's teams and keys, never on YAML policies")
		return
	}
	input.Policy.Source = ""
	found := false
	for i := range c.RatePolicies {
		if c.RatePolicies[i].ID == input.Policy.ID {
			c.RatePolicies[i] = input.Policy
			found = true
			break
		}
	}
	if !found {
		c.RatePolicies = append(c.RatePolicies, input.Policy)
	}
	if err := c.Validate(); err != nil {
		problem(w, 422, "invalid_rate_policy", err.Error())
		return
	}
	if org := sessionOrganization(r); org != "" && organizationBudgetProblem(w, tenantRateCeiling(c.RatePolicies, org, input.Policy)) {
		return
	}
	// The store checks an organization admin's subject as stored.
	exists := sessionOrganization(r) != ""
	if input.Policy.Subject == "model" {
		exists = c.ValidModelRateReference(input.Policy.SubjectID)
	}
	if input.Policy.Subject == "key" || input.Policy.Subject == "key_model" {
		for _, k := range c.Keys {
			if k.ID == input.Policy.SubjectID {
				exists = true
				break
			}
		}
	}
	if !exists {
		subject := input.Policy.Subject
		if subject == "key_model" {
			subject = "key"
		}
		if subject == "end_user" {
			subject = "team"
		}
		if subject == config.TenantSubject {
			exists, err = s.store.TenantExists(ctx, input.Policy.SubjectID)
		} else {
			exists, err = s.store.RateSubjectExists(ctx, subject, input.Policy.SubjectID)
		}
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Cannot verify policy subject", err)
			return
		}
	}
	if !exists && !input.Policy.Disabled {
		problem(w, 422, "unknown_rate_subject", "Policy subject must be an active key, team or configured canonical model")
		return
	}
	version, err := s.store.UpsertRatePolicy(ctx, input.Policy, *input.Version, telemetry.FromContext(r.Context()).RequestID)
	if organizationBudgetProblem(w, err) {
		return
	}
	if errors.Is(err, store.ErrTeamForbidden) {
		problem(w, 403, "organization_forbidden", "Only an active organization admin of this organization can change its rate limits")
		return
	}
	if errors.Is(err, store.ErrEntitlementLicense) {
		problem(w, 403, "license_read_only", "Enterprise rate policy configuration is read only; activate a valid license")
		return
	}
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if err != nil {
		s.failAs(w, r, "rate_policy_update_failed", 503, "storage_unavailable", "Rate policy update failed", err, slog.String("policy", input.Policy.ID))
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.log.InfoContext(r.Context(), "admin_rate_policy_updated", "policy", input.Policy.ID, "version", version, "request_id", telemetry.FromContext(r.Context()).RequestID)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"version": version, "policy": input.Policy})
}

func (s *Server) deleteRatePolicy(w http.ResponseWriter, r *http.Request) {
	if !s.ratePolicyWriteReady(w, r) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	if input.Version == nil {
		problem(w, 400, "invalid_version", "Version is required")
		return
	}
	id := r.PathValue("id")
	snapshot, ok := s.ratePolicyWriteContext(w, r, id)
	if !ok {
		return
	}
	defer snapshot.Cancel()
	ctx := snapshot.Context
	if *input.Version != snapshot.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if !snapshot.Config.Features["rate_policy_management"] {
		problem(w, 404, "feature_disabled", "Rate policy management is disabled")
		return
	}
	c, err := cloneConfig(snapshot.Config)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	found := false
	for i := range c.RatePolicies {
		if c.RatePolicies[i].ID == id {
			c.RatePolicies = append(c.RatePolicies[:i], c.RatePolicies[i+1:]...)
			found = true
			break
		}
	}
	if !found {
		problem(w, 404, "rate_policy_not_found", "Rate policy not found")
		return
	}
	for _, base := range s.base.RatePolicies {
		if base.ID == id {
			c.RatePolicies = append(c.RatePolicies, base)
			break
		}
	}
	if err := c.Validate(); err != nil {
		problem(w, 422, "invalid_rate_policy", err.Error())
		return
	}
	version, err := s.store.DeleteRatePolicyOverride(ctx, id, *input.Version, telemetry.FromContext(r.Context()).RequestID)
	if organizationBudgetProblem(w, err) {
		return
	}
	switch {
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "organization_forbidden", "Only an active organization admin of this organization can change its rate limits")
		return
	case errors.Is(err, store.ErrEntitlementLicense):
		problem(w, 403, "license_read_only", "Enterprise rate policy configuration is read only; activate a valid license")
		return
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	case errors.Is(err, store.ErrRatePolicyNotFound):
		problem(w, 404, "rate_policy_not_found", "Rate policy has no console override")
		return
	case err != nil:
		s.failAs(w, r, "rate_policy_delete_failed", 503, "storage_unavailable", "Rate policy update failed", err, slog.String("policy", id))
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.log.InfoContext(r.Context(), "admin_rate_policy_deleted", "policy", id, "version", version, "request_id", telemetry.FromContext(r.Context()).RequestID)
	w.WriteHeader(http.StatusNoContent)
}
