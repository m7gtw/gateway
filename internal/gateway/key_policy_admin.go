package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func (s *Server) keySecurityWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool) {
	budget, cancelBudget := context.WithTimeout(r.Context(), s.config.Load().EffectiveKeySecurity().KeyLifecycle.StateTimeoutDuration())
	if err := s.RefreshControl(budget); err != nil {
		cancelBudget()
		s.fail(w, r, 503, "configuration_unavailable", "Current key policy unavailable", err)
		return nil, func() {}, false
	}
	ctx, cancel, ok := s.entitlementWriteContext(w, r.WithContext(budget))
	if !ok {
		cancelBudget()
		return nil, func() {}, false
	}
	current := s.config.Load()
	version, err := s.resilienceVersion(current)
	if err != nil {
		cancel()
		cancelBudget()
		problem(w, 409, "version_conflict", "Configuration changed; review before saving")
		return nil, func() {}, false
	}
	origin := telemetry.FromContext(r.Context())
	ctx = store.WithKeyLifecycleOrigin(ctx, origin.TraceID, origin.SpanID)
	return store.WithKeySecurityContext(ctx, current, version), func() { cancel(); cancelBudget() }, true
}
func (s *Server) keyPolicyReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	session, _ := s.readSession(r)
	if session.Role != "admin" && (write || session.Role != "viewer" && session.Role != "operator") {
		problem(w, 403, "forbidden", "Global key policy access required")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Key policy storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) getKeyPolicy(w http.ResponseWriter, r *http.Request) {
	if !s.keyPolicyReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.config.Load().EffectiveKeySecurity().KeyLifecycle.StateTimeoutDuration())
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Key policy unavailable", err)
		return
	}
	c := s.config.Load()
	version, err := s.resilienceVersion(c)
	if err != nil {
		problem(w, 409, "version_conflict", "Configuration changed; reload policy")
		return
	}
	source := c.KeySecuritySource
	if source == "" {
		source = "default"
		if s.base.Security.KeyPolicy != nil || s.base.Security.KeyLifecycle != nil {
			source = "yaml"
		}
	}
	session, _ := s.readSession(r)
	adminJSONResponse(w, map[string]any{"version": version, "base_fingerprint": s.base.Security.KeySecurityFingerprint(), "stored_base_fingerprint": c.KeySecurityStoredBase, "base_mismatch": c.KeySecurityOverride != nil && c.KeySecurityStoredBase != s.base.Security.KeySecurityFingerprint(), "source": source, "override": c.KeySecurityOverride, "effective": c.EffectiveKeySecurity(), "defaults": (&config.Config{}).EffectiveKeySecurity(), "enabled": map[string]bool{"key_policies": c.Features["key_policies"], "key_expiry_warnings": c.Features["key_expiry_warnings"]}, "access": map[string]bool{"write": session.Role == "admin" && keyPolicyLicenseAvailable(c, "key_policies") && keyPolicyLicenseAvailable(c, "key_expiry_warnings")}, "restart_required": false, "applies_to": "new_managed_issuance_rotation_and_metadata_changes"})
}
func keyPolicyLicenseAvailable(c *config.Config, feature string) bool {
	catalog, err := config.CompiledEnterpriseCatalog()
	if err != nil {
		return false
	}
	_, classified := catalog.Features[feature]
	return !classified || c.LicenseView(time.Now()).EnterpriseAvailable
}
func (s *Server) putKeyPolicy(w http.ResponseWriter, r *http.Request) { s.writeKeyPolicy(w, r, false) }
func (s *Server) revertKeyPolicy(w http.ResponseWriter, r *http.Request) {
	s.writeKeyPolicy(w, r, true)
}
func (s *Server) writeKeyPolicy(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.keyPolicyReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && name != "expected_base_fingerprint" && (revert || name != "key_policy" && name != "key_lifecycle") {
			problem(w, 400, "invalid_key_policy", "Unexpected key policy field")
			return
		}
	}
	var in struct {
		Version   *int64               `json:"version"`
		Base      *string              `json:"expected_base_fingerprint"`
		Policy    *config.KeyPolicy    `json:"key_policy"`
		Lifecycle *config.KeyLifecycle `json:"key_lifecycle"`
	}
	if !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	if in.Version == nil || *in.Version < 0 || in.Base == nil || !revert && (in.Policy == nil || in.Lifecycle == nil) {
		problem(w, 400, "invalid_key_policy", "Version, reviewed base and complete policies required")
		return
	}
	if !revert {
		for name, required := range map[string][]string{"key_policy": {"max_expiring_lifetime", "require_owner", "required_tags"}, "key_lifecycle": {"interval", "state_timeout", "batch_size", "warning_before"}} {
			nested, e := strictManagedCacheFields(fields[name])
			if e != nil || len(nested) != len(required) {
				problem(w, 400, "invalid_key_policy", "Complete canonical policy fields are required")
				return
			}
			for _, field := range required {
				if nested[field] == nil {
					problem(w, 400, "invalid_key_policy", "Complete canonical policy fields are required")
					return
				}
			}
		}
		if in.Policy.RequiredTags == nil || in.Lifecycle.WarningBefore == nil || in.Policy.Validate() != nil || in.Lifecycle.Validate() != nil {
			problem(w, 422, "invalid_key_policy", "Invalid prospective policy or lifecycle bounds")
			return
		}
	}
	ctx, cancel, ok := s.keySecurityWriteContext(w, r)
	if !ok {
		return
	}
	defer cancel()
	if *in.Base != s.base.Security.KeySecurityFingerprint() {
		problem(w, 409, "base_changed", "Key policy YAML changed; review before saving")
		return
	}
	current := s.config.Load()
	observed, proofErr := s.resilienceVersion(current)
	if proofErr != nil || observed != *in.Version {
		problem(w, 409, "version_conflict", "Configuration changed; review before saving")
		return
	}
	candidate, copyErr := cloneConfig(current)
	if copyErr != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy key policy configuration", copyErr)
		return
	}
	if revert {
		candidate.Security.KeyPolicy = s.base.Security.KeyPolicy
		candidate.Security.KeyLifecycle = s.base.Security.KeyLifecycle
	} else {
		candidate.Security.KeyPolicy = in.Policy
		candidate.Security.KeyLifecycle = in.Lifecycle
	}
	if candidate.ValidateCandidate() != nil {
		problem(w, 422, "invalid_key_policy", "Prospective policy is invalid in the current configuration")
		return
	}
	var value *config.KeySecurityPolicy
	if !revert {
		value = &config.KeySecurityPolicy{KeyPolicy: *in.Policy, KeyLifecycle: *in.Lifecycle}
	}
	session, _ := s.readSession(r)
	_, err := s.store.SetKeySecurityPolicy(store.WithAuditActor(ctx, session.UserID), value, *in.Base, *in.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; review before saving")
		return
	}
	if err != nil {
		if s.keyLifecycleProblem(w, r, err) {
			return
		}
		s.fail(w, r, 503, "storage_unavailable", "Key policy update unavailable", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_sync_pending", "Policy committed; reload before retrying", err)
		return
	}
	w.WriteHeader(204)
}
func (s *Server) keyPolicyProblem(w http.ResponseWriter, r *http.Request, err error) bool {
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Key policy changed; reload before retrying")
		return true
	}
	if notDelegated(w, err) {
		return true
	}
	return false
}

func keyApplicablePolicyView(c *config.Config) map[string]any {
	return map[string]any{"policy": c.EffectiveKeySecurity().KeyPolicy, "enabled": c.Features["key_policies"]}
}
func (s *Server) keyCoarseAccess(r *http.Request, c *config.Config, session adminSession, feature string) map[string]bool {
	allowed := c.Features[feature] && keyPolicyLicenseAvailable(c, feature)
	if session.Role != "admin" {
		allowed = false
		for _, team := range session.TeamIDs {
			if s.keyTeamAction(r, team, "keys:rotate") && s.keyTeamFeature(r, team, feature) {
				allowed = true
				break
			}
		}
	}
	return map[string]bool{"write": allowed}
}

func keyFieldScopedCatalog(catalog config.EnterpriseCatalog, pattern string) config.EnterpriseCatalog {
	switch pattern {
	case "POST /api/admin/keys", "POST /api/admin/keys/{id}/rotate", "PUT /api/admin/keys/{id}/tags", "PUT /api/admin/keys/{id}/owner", "POST /api/admin/keys/{id}/rotation-schedule", "POST /api/admin/keys/{id}/rotation-schedule/confirm", "DELETE /api/admin/keys/{id}/rotation-schedule", "PUT /api/admin/security/key-policy", "DELETE /api/admin/security/key-policy":
	default:
		return catalog
	}
	out := config.EnterpriseCatalog{Version: catalog.Version, Features: map[string][]string{}}
	for id, permissions := range catalog.Features {
		if id != "key_policies" && id != "key_expiry_warnings" && id != "scheduled_key_rotation" && id != "key_metadata_tags" {
			out.Features[id] = permissions
		}
	}
	return out
}
