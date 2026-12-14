package sso

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func (m *module) oidcProviderReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if !m.h.RequireSession(w, r, write) {
		return false
	}
	if _, role, _ := m.h.Session(r); role != "admin" {
		m.h.Problem(w, 403, "role_forbidden", "Named OIDC management requires a global administrator")
		return false
	}
	if write && !m.h.Config(r).Features["oidc_provider_management"] {
		m.h.Problem(w, 404, "feature_disabled", "Named OIDC management is disabled")
		return false
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Named OIDC storage unavailable", errNoStorage)
		return false
	}
	if r.URL.RawQuery != "" {
		m.h.Problem(w, 400, "invalid_request", "Named OIDC management accepts no query parameters")
		return false
	}
	return true
}
func (m *module) oidcProviderAccess(c *config.Config) map[string]bool {
	catalog, e := config.CompiledEnterpriseCatalog()
	allowed := false
	if e == nil && m.h.ValidEnterpriseCatalog(catalog) == nil {
		enterprise := c.LicenseView(time.Now()).EnterpriseAvailable
		available := func(id string) bool { _, classified := catalog.Features[id]; return enterprise || !classified }
		allowed = c.Features["oidc_provider_management"] && available("oidc_provider_management") && available("oidc_providers") && (enterprise || !catalog.Protects("oidc_providers:manage"))
	}
	return map[string]bool{"write": allowed}
}
func (m *module) oidcProvidersGet(w http.ResponseWriter, r *http.Request) {
	if !m.oidcProviderReady(w, r, false) {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	// Read an already published immutable policy without contending with the
	// background refresher. The database version is the independent freshness
	// proof; a captured config alone never authorizes a stale policy view.
	current := m.h.Running()
	version, proof := m.h.ControlVersion(current)
	catalog, e := m.h.Store().OIDCProviderCatalog(ctx, m.h.Base().Admin.OIDCProviders)
	if e != nil {
		m.oidcProviderFailure(w, r, e)
		return
	}
	matches := func() bool {
		observed, err := m.h.ControlVersion(current)
		return proof == nil && err == nil && observed == version && catalog.Version == version
	}
	if !matches() {
		if e := m.h.RefreshPromptControl(ctx); e != nil {
			m.h.Fail(w, r, 503, "configuration_unavailable", "Current named OIDC policy unavailable", e)
			return
		}
		current = m.h.Running()
		version, proof = m.h.ControlVersion(current)
		catalog, e = m.h.Store().OIDCProviderCatalog(ctx, m.h.Base().Admin.OIDCProviders)
		if e != nil {
			m.oidcProviderFailure(w, r, e)
			return
		}
		if !matches() {
			m.h.Problem(w, 409, "version_conflict", "Configuration changed; reload current policy")
			return
		}
	}
	value := map[string]any{"version": catalog.Version, "base_fingerprint": catalog.BaseFingerprint, "stored_base_fingerprint": catalog.StoredBaseFingerprint, "base_mismatch": catalog.BaseMismatch, "limits": config.OIDCProviderLimits(), "enabled": map[string]bool{"runtime": current.Features["oidc_providers"], "management": current.Features["oidc_provider_management"]}, "access": m.oidcProviderAccess(current), "restart_required": false}
	if id := r.PathValue("id"); id != "" {
		for _, item := range catalog.Items {
			if item.ID == id {
				value["item"] = item
				m.h.AdminJSON(w, value)
				return
			}
		}
		m.h.Problem(w, 404, "oidc_provider_not_found", "Named OIDC provider not found")
		return
	}
	value["items"] = catalog.Items
	m.h.AdminJSON(w, value)
}

type oidcProviderInput struct {
	Version  *int64                     `json:"version"`
	Base     *string                    `json:"expected_base_fingerprint"`
	Provider *config.OIDCProviderPolicy `json:"provider"`
}

func (m *module) decodeOIDCProviderInput(w http.ResponseWriter, r *http.Request, replace bool) (oidcProviderInput, bool) {
	var in oidcProviderInput
	raw, ok := m.h.ReadAdminJSON(w, r, 1<<20)
	if !ok {
		return in, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return in, false
	}
	names := map[string]bool{"version": true, "expected_base_fingerprint": true}
	if replace {
		names["provider"] = true
	}
	if len(fields) != len(names) {
		m.h.Problem(w, 400, "invalid_request", "Complete canonical named OIDC fields are required")
		return in, false
	}
	for k, v := range fields {
		if !names[k] || string(v) == "null" {
			m.h.Problem(w, 400, "invalid_request", "Unexpected or null named OIDC field")
			return in, false
		}
	}
	if replace {
		var p map[string]json.RawMessage
		// scopes is optional: a client written before it existed sends the
		// five fields and keeps the default request (openid).
		if json.Unmarshal(fields["provider"], &p) != nil {
			m.h.Problem(w, 400, "invalid_request", "Complete named OIDC access policy is required")
			return in, false
		}
		scopes, hasScopes := p["scopes"]
		if len(p) != 5 && !(len(p) == 6 && hasScopes) || hasScopes && string(scopes) == "null" {
			m.h.Problem(w, 400, "invalid_request", "Complete named OIDC access policy is required")
			return in, false
		}
		for _, key := range []string{"label", "disabled", "session_epoch", "subject_users", "group_policy"} {
			v, present := p[key]
			if !present || key != "group_policy" && string(v) == "null" {
				m.h.Problem(w, 400, "invalid_request", "Canonical named OIDC policy fields are required")
				return in, false
			}
		}
		if string(p["group_policy"]) != "null" {
			var group map[string]json.RawMessage
			if json.Unmarshal(p["group_policy"], &group) != nil || len(group) != 3 {
				m.h.Problem(w, 400, "invalid_request", "Complete typed group policy is required")
				return in, false
			}
			for _, k := range []string{"claim", "match", "required_groups"} {
				v, present := group[k]
				if !present || string(v) == "null" {
					m.h.Problem(w, 400, "invalid_request", "Non-null canonical group policy fields are required")
					return in, false
				}
			}
		}
	}
	if !m.h.DecodeJSONBytes(w, raw, &in) {
		return in, false
	}
	if in.Version == nil || *in.Version < 0 || in.Base == nil || !lowerHex64(*in.Base) || replace && (in.Provider == nil || config.ValidateOIDCProviderPolicy(*in.Provider) != nil) {
		m.h.Problem(w, 400, "invalid_request", "Current version, YAML fingerprint and valid named OIDC policy are required")
		return in, false
	}
	return in, true
}
func (m *module) oidcProvidersPut(w http.ResponseWriter, r *http.Request) {
	m.oidcProvidersWrite(w, r, "replace")
}
func (m *module) oidcProvidersDelete(w http.ResponseWriter, r *http.Request) {
	m.oidcProvidersWrite(w, r, "revert")
}
func (m *module) oidcProvidersAdopt(w http.ResponseWriter, r *http.Request) {
	m.oidcProvidersWrite(w, r, "adopt")
}
func (m *module) oidcProvidersWrite(w http.ResponseWriter, r *http.Request, action string) {
	if !m.oidcProviderReady(w, r, true) {
		return
	}
	in, ok := m.decodeOIDCProviderInput(w, r, action == "replace")
	if !ok {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if e := m.h.RefreshPromptControl(ctx); e != nil {
		m.h.Fail(w, r, 503, "configuration_unavailable", "Current named OIDC policy unavailable", e)
		return
	}
	current := m.h.Running()
	version, e := m.h.ControlVersion(current)
	if e != nil || version != *in.Version {
		m.h.Problem(w, 409, "version_conflict", "Review current configuration before saving")
		return
	}
	if !current.Features["oidc_provider_management"] {
		m.h.Problem(w, 404, "feature_disabled", "Named OIDC management is disabled")
		return
	}
	guarded, stop, ok := m.h.EntitlementWriteContext(w, r.WithContext(ctx))
	if !ok {
		return
	}
	defer stop()
	guarded = store.WithOIDCProviderContext(guarded, current, version, m.h.Base().Admin.OIDCProviders)
	if action == "adopt" {
		_, e = m.h.Store().AdoptOIDCProviderBase(guarded, m.h.Base().Admin.OIDCProviders, *in.Version, *in.Base, m.h.RequestID(r))
	} else {
		_, e = m.h.Store().SetOIDCProvider(guarded, r.PathValue("id"), in.Provider, *in.Version, *in.Base, m.h.RequestID(r))
	}
	if e != nil {
		m.oidcProviderFailure(w, r, e)
		return
	}
	if e = m.h.RefreshPromptControl(ctx); e != nil {
		m.h.Fail(w, r, 503, "configuration_sync_pending", "OIDC policy committed; reload current configuration before retrying", e)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (m *module) oidcProviderFailure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "Review current named OIDC policy before retrying")
	case errors.Is(e, store.ErrOIDCProviderInvalid):
		m.h.Problem(w, 422, "invalid_oidc_policy", "Review the typed OIDC policy and existing local user references")
	case errors.Is(e, store.ErrOIDCProviderNotFound), errors.Is(e, store.ErrOIDCProviderOverrideNotFound):
		m.h.Problem(w, 404, "oidc_provider_not_found", "Named OIDC provider or override not found")
	case errors.Is(e, store.ErrOIDCProviderBaseChanged):
		m.h.Problem(w, 409, "base_changed", "Review and adopt the current named OIDC YAML base")
	case errors.Is(e, store.ErrOIDCProviderDisabled):
		m.h.Problem(w, 404, "feature_disabled", "Named OIDC management is disabled")
	case errors.Is(e, store.ErrTeamForbidden):
		m.h.Problem(w, 403, "role_forbidden", "Current administrator authority is required")
	case errors.Is(e, store.ErrEntitlementLicense):
		m.h.Problem(w, 403, "license_read_only", "Named OIDC configuration is read only")
	default:
		m.h.Fail(w, r, 503, "oidc_policy_unavailable", "Named OIDC policy unavailable", e)
	}
}
