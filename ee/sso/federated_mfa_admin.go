package sso

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func (m *module) federatedMFAReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if !m.h.RequireSession(w, r, write) {
		return false
	}
	if _, role, _ := m.h.Session(r); role != "admin" {
		m.h.Problem(w, 403, "role_forbidden", "Federated MFA management requires a global administrator")
		return false
	}
	if r.URL.RawQuery != "" {
		m.h.Problem(w, 400, "invalid_request", "Federated MFA management accepts no query parameters")
		return false
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Federated MFA storage unavailable", errNoStorage)
		return false
	}
	return true
}
func (m *module) federatedMFAAccess(c *config.Config) map[string]bool {
	catalog, e := config.CompiledEnterpriseCatalog()
	allowed := false
	if e == nil && m.h.ValidEnterpriseCatalog(catalog) == nil {
		enterprise := c.LicenseView(time.Now()).EnterpriseAvailable
		_, classified := catalog.Features["federated_mfa"]
		allowed = (enterprise || !classified) && (enterprise || !catalog.Protects("federated_mfa:manage"))
	}
	return map[string]bool{"write": allowed}
}
func (m *module) federatedMFAGet(w http.ResponseWriter, r *http.Request) {
	if !m.federatedMFAReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	current := m.h.Running()
	version, proof := m.h.ControlVersion(current)
	catalog, e := m.h.Store().FederatedMFACatalog(ctx, m.h.Base().Admin.FederatedMFA)
	if e != nil {
		m.federatedMFAFailure(w, r, e)
		return
	}
	matches := func() bool {
		observed, err := m.h.ControlVersion(current)
		return proof == nil && err == nil && observed == version && catalog.Version == version
	}
	if !matches() {
		if e = m.h.RefreshPromptControl(ctx); e != nil {
			m.h.Fail(w, r, 503, "configuration_unavailable", "Current federated MFA policy unavailable", e)
			return
		}
		current = m.h.Running()
		version, proof = m.h.ControlVersion(current)
		catalog, e = m.h.Store().FederatedMFACatalog(ctx, m.h.Base().Admin.FederatedMFA)
		if e != nil {
			m.federatedMFAFailure(w, r, e)
			return
		}
		if !matches() {
			m.h.Problem(w, 409, "version_conflict", "Configuration changed; reload current MFA policy")
			return
		}
	}
	m.h.AdminJSON(w, map[string]any{"version": catalog.Version, "base_fingerprint": catalog.BaseFingerprint, "stored_base_fingerprint": catalog.StoredBaseFingerprint, "base_mismatch": catalog.BaseMismatch, "source": catalog.Source, "declared": config.CloneFederatedMFAPolicies(catalog.Declared), "effective": config.CloneFederatedMFAPolicies(catalog.Effective), "override": catalog.Override, "epochs": catalog.Epochs, "providers": config.FederatedMFAProviders(current), "limits": config.FederatedMFALimits(), "defaults": config.FederatedMFADefaults(), "enabled": current.FeatureOn("federated_mfa"), "access": m.federatedMFAAccess(current), "restart_required": false})
}

type federatedMFAInput struct {
	Version  *int64                      `json:"version"`
	Base     *string                     `json:"expected_base_fingerprint"`
	Policies config.FederatedMFAPolicies `json:"federated_mfa"`
}

func (m *module) decodeFederatedMFAInput(w http.ResponseWriter, r *http.Request, replace bool) (federatedMFAInput, bool) {
	var in federatedMFAInput
	raw, ok := m.h.ReadAdminJSON(w, r, 256<<10)
	if !ok {
		return in, false
	}
	bad := func() (federatedMFAInput, bool) {
		m.h.Problem(w, 400, "invalid_request", "Complete canonical MFA fields, current version and YAML fingerprint are required")
		return in, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return bad()
	}
	names := map[string]bool{"version": true, "expected_base_fingerprint": true}
	if replace {
		names["federated_mfa"] = true
	}
	if len(fields) != len(names) {
		return bad()
	}
	for k, v := range fields {
		if !names[k] || string(v) == "null" {
			return bad()
		}
	}
	if replace {
		var policies []map[string]json.RawMessage
		if json.Unmarshal(fields["federated_mfa"], &policies) != nil {
			return bad()
		}
		for _, p := range policies {
			if len(p) != 2 || p["provider_id"] == nil || string(p["provider_id"]) == "null" {
				return bad()
			}
			proof, oidc := p["oidc"]
			keys := []string{"context_claim", "allowed_acr", "required_amr", "max_auth_age_seconds"}
			if !oidc {
				var found bool
				proof, found = p["saml"]
				if !found {
					return bad()
				}
				keys = []string{"allowed_authn_contexts", "max_auth_age_seconds"}
			}
			var value map[string]json.RawMessage
			if json.Unmarshal(proof, &value) != nil || len(value) != len(keys) {
				return bad()
			}
			if oidc {
				var claim string
				if json.Unmarshal(value["context_claim"], &claim) != nil || (claim != "acr" && claim != "acrs") {
					return bad()
				}
			}
			for _, key := range keys {
				v, present := value[key]
				if !present || (key != "max_auth_age_seconds" && string(v) == "null") {
					return bad()
				}
			}
		}
	}
	if !m.h.DecodeJSONBytes(w, raw, &in) {
		return in, false
	}
	if in.Version == nil || *in.Version < 0 || in.Base == nil || !lowerHex64(*in.Base) || (replace && config.ValidateFederatedMFAPolicies(in.Policies) != nil) {
		return bad()
	}
	return in, true
}
func (m *module) federatedMFAPut(w http.ResponseWriter, r *http.Request) {
	m.federatedMFAWrite(w, r, "replace")
}
func (m *module) federatedMFADelete(w http.ResponseWriter, r *http.Request) {
	m.federatedMFAWrite(w, r, "revert")
}
func (m *module) federatedMFAAdopt(w http.ResponseWriter, r *http.Request) {
	m.federatedMFAWrite(w, r, "adopt")
}
func (m *module) federatedMFAWrite(w http.ResponseWriter, r *http.Request, action string) {
	if !m.federatedMFAReady(w, r, true) {
		return
	}
	in, ok := m.decodeFederatedMFAInput(w, r, action == "replace")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if e := m.h.RefreshPromptControl(ctx); e != nil {
		m.h.Fail(w, r, 503, "configuration_unavailable", "Current federated MFA policy unavailable", e)
		return
	}
	current := m.h.Running()
	version, e := m.h.ControlVersion(current)
	if e != nil || version != *in.Version {
		m.h.Problem(w, 409, "version_conflict", "Review current MFA configuration before saving")
		return
	}
	guarded, stop, ok := m.h.EntitlementWriteContext(w, r.WithContext(ctx))
	if !ok {
		return
	}
	defer stop()
	guarded = store.WithFederatedMFAContext(guarded, current, version, m.h.Base().Admin.FederatedMFA)
	if action == "adopt" {
		_, e = m.h.Store().AdoptFederatedMFABase(guarded, m.h.Base().Admin.FederatedMFA, *in.Version, *in.Base, m.h.RequestID(r))
	} else {
		var value *[]config.FederatedMFAPolicy
		if action == "replace" {
			p := config.CloneFederatedMFAPolicies(in.Policies)
			value = &p
		}
		_, e = m.h.Store().SetFederatedMFA(guarded, value, *in.Version, *in.Base, m.h.RequestID(r))
	}
	if e != nil {
		m.federatedMFAFailure(w, r, e)
		return
	}
	if e = m.h.RefreshPromptControl(ctx); e != nil {
		m.h.Fail(w, r, 503, "configuration_sync_pending", "MFA policy committed; reload current configuration before retrying", e)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (m *module) federatedMFAFailure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "Review current MFA policy before retrying")
	case errors.Is(e, store.ErrFederatedMFAInvalid):
		m.h.Problem(w, 422, "invalid_mfa_policy", "Review exact proof requirements and configured provider references")
	case errors.Is(e, store.ErrFederatedMFABaseChanged):
		m.h.Problem(w, 409, "base_changed", "Review and adopt the current federated MFA YAML base")
	case errors.Is(e, store.ErrFederatedMFAOverrideNotFound):
		m.h.Problem(w, 404, "mfa_override_not_found", "No federated MFA override exists")
	case errors.Is(e, store.ErrTeamForbidden):
		m.h.Problem(w, 403, "role_forbidden", "Current administrator authority is required")
	case errors.Is(e, store.ErrEntitlementLicense):
		m.h.Problem(w, 403, "license_read_only", "Federated MFA configuration is read only")
	default:
		m.h.Fail(w, r, 503, "mfa_policy_unavailable", "Federated MFA policy unavailable", e)
	}
}
