// Package organizations is the Enterprise management of organizations
// (organizations, organization_management, organization_admins,
// organization_plan_entitlements), under the m7gtw Enterprise License:
// the organizations above teams and their model ceiling, moving a
// team between them, an organization admin's read-only view of its own
// organization, and the plan an organization is bound to. The ceiling and
// the organization scope of every request and read stay in the core.
package organizations

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

type module struct{ h eehooks.OrganizationAdminHost }

var errNoStorage = errors.New("no database configured")

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.OrganizationAdminRoute {
		return eehooks.OrganizationAdminRoute{Pattern: pattern, Handler: func(h eehooks.OrganizationAdminHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.OrganizationAdminRoutes = append(eehooks.OrganizationAdminRoutes,
		route("GET /api/admin/organizations", func(m *module) http.HandlerFunc { return m.listOrganizations }),
		route("GET /api/admin/organization", func(m *module) http.HandlerFunc { return m.ownOrganization }),
		route("POST /api/admin/organizations", func(m *module) http.HandlerFunc { return m.createOrganization }),
		route("PUT /api/admin/organizations/{id}", func(m *module) http.HandlerFunc { return m.updateOrganization }),
		route("DELETE /api/admin/organizations/{id}", func(m *module) http.HandlerFunc { return m.deleteOrganization }),
		route("PUT /api/admin/teams/{id}/organization", func(m *module) http.HandlerFunc { return m.moveTeamOrganization }),
		route("PUT /api/admin/entitlements/organizations", func(m *module) http.HandlerFunc { return m.putOrganizationEntitlement }),
		route("DELETE /api/admin/entitlements/organizations", func(m *module) http.HandlerFunc { return m.revertOrganizationEntitlement }),
	)
}

func (m *module) organizationsEnabled(w http.ResponseWriter, r *http.Request, write bool) bool {
	c := m.h.Config(r)
	if !c.Features["organizations"] || (write && !c.Features["organization_management"]) {
		m.h.Problem(w, 404, "feature_disabled", "Organizations are disabled")
		return false
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Organization storage unavailable", errNoStorage)
		return false
	}
	return m.h.RequireSession(w, r, write)
}

// organizationInput carries the ceiling as a pointer: absent or null means no
// ceiling, an array (even empty) restricts the organization to it.
type organizationInput struct {
	Name          string    `json:"name"`
	AllowedModels *[]string `json:"allowed_models"`
	Version       *int64    `json:"version"`
	// JITEmailDomains routes new JIT users to this organization
	// (organization_admins); omitted on update keeps the stored ones.
	JITEmailDomains *[]string `json:"jit_email_domains"`
}

// organizationWriteContext carries the JIT routing domains of a write.
func organizationWriteContext(ctx context.Context, in organizationInput) context.Context {
	if in.JITEmailDomains == nil {
		return ctx
	}
	return store.WithOrganizationJITDomains(ctx, *in.JITEmailDomains)
}

func (m *module) validOrganizationInput(w http.ResponseWriter, r *http.Request, in organizationInput) bool {
	c := m.h.Config(r)
	if !config.ValidOrganizationName(in.Name) {
		m.h.Problem(w, 400, "invalid_organization", "Name must be 1-80 printable characters")
		return false
	}
	if in.AllowedModels != nil {
		aliases := map[string]bool{}
		for _, m := range c.Models {
			aliases[m.ID] = true
		}
		if err := c.ValidateOrganizationModels(*in.AllowedModels, aliases); err != nil {
			m.h.Problem(w, 400, "invalid_organization", err.Error())
			return false
		}
	}
	if in.JITEmailDomains != nil {
		if len(*in.JITEmailDomains) > 0 && !m.h.OrganizationAdmins(c) {
			m.h.Problem(w, 400, "invalid_organization", "jit_email_domains requires organization_admins")
			return false
		}
		if err := config.ValidateJITEmailDomains(*in.JITEmailDomains); err != nil {
			m.h.Problem(w, 400, "invalid_organization", err.Error())
			return false
		}
	}
	return true
}

func (m *module) listOrganizations(w http.ResponseWriter, r *http.Request) {
	if !m.organizationsEnabled(w, r, false) {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	orgs, err := m.h.Store().ListOrganizations(ctx)
	if err != nil {
		m.h.OrganizationProblem(w, r, err)
		return
	}
	m.h.OrganizationJSON(w, 200, map[string]any{"data": orgs})
}

func (m *module) createOrganization(w http.ResponseWriter, r *http.Request) {
	if !m.organizationsEnabled(w, r, true) {
		return
	}
	var in organizationInput
	if !m.h.DecodeJSON(w, r, &in) || !m.validOrganizationInput(w, r, in) {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	var models []string
	if in.AllowedModels != nil {
		models = *in.AllowedModels
	}
	o, err := m.h.Store().CreateOrganization(organizationWriteContext(ctx, in), in.Name, in.AllowedModels != nil, models, m.h.RequestID(r))
	if err != nil {
		m.h.OrganizationProblem(w, r, err)
		return
	}
	m.h.OrganizationJSON(w, 201, o)
}

func (m *module) updateOrganization(w http.ResponseWriter, r *http.Request) {
	if !m.organizationsEnabled(w, r, true) {
		return
	}
	var in organizationInput
	if !m.h.DecodeJSON(w, r, &in) || !m.validOrganizationInput(w, r, in) {
		return
	}
	if in.Version == nil {
		m.h.Problem(w, 400, "invalid_organization", "version is required")
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	var models []string
	if in.AllowedModels != nil {
		models = *in.AllowedModels
	}
	o, err := m.h.Store().UpdateOrganization(organizationWriteContext(ctx, in), r.PathValue("id"), in.Name, in.AllowedModels != nil, models, *in.Version, m.h.RequestID(r))
	if err != nil {
		m.h.OrganizationProblem(w, r, err)
		return
	}
	m.h.OrganizationJSON(w, 200, o)
}

func (m *module) deleteOrganization(w http.ResponseWriter, r *http.Request) {
	if !m.organizationsEnabled(w, r, true) {
		return
	}
	var in struct {
		Version *int64 `json:"version"`
	}
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	if in.Version == nil {
		m.h.Problem(w, 400, "invalid_organization", "version is required")
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err := m.h.Store().DeleteOrganization(ctx, r.PathValue("id"), *in.Version, m.h.RequestID(r)); err != nil {
		m.h.OrganizationProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (m *module) moveTeamOrganization(w http.ResponseWriter, r *http.Request) {
	if !m.organizationsEnabled(w, r, true) {
		return
	}
	var in struct {
		OrganizationID string `json:"organization_id"`
		Version        *int64 `json:"version"`
	}
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	if !m.h.ValidOrganizationID(in.OrganizationID) || in.Version == nil {
		m.h.Problem(w, 400, "invalid_organization", "organization_id and the team version are required")
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	t, err := m.h.Store().MoveTeam(ctx, r.PathValue("id"), in.OrganizationID, *in.Version, m.h.RequestID(r))
	if err != nil {
		m.h.OrganizationProblem(w, r, err)
		return
	}
	m.h.OrganizationJSON(w, 200, t)
}

// ownOrganization is an organization admin's read-only view of its
// organization: the organization, its tenant ceilings (model
// ceiling, tenant budgets and tenant rate limits, all owned by the global
// administrator) and its teams. Any other session answers 404.
func (m *module) ownOrganization(w http.ResponseWriter, r *http.Request) {
	if !m.organizationsEnabled(w, r, false) {
		return
	}
	own := m.h.SessionOrganization(r)
	if own == "" {
		m.h.Problem(w, 404, "organization_not_found", "Only an organization admin has an own organization; use /organizations")
		return
	}
	c := m.h.Config(r)
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	org, err := m.h.Store().GetOrganization(ctx, own)
	if err != nil {
		m.h.OrganizationProblem(w, r, err)
		return
	}
	teams, err := m.h.Store().ListTeamsInScope(ctx, m.h.SessionTeams(r))
	if err != nil {
		m.h.OrganizationProblem(w, r, err)
		return
	}
	policies := c.Quotas.Policies
	var quotaVersion int64
	fingerprint := ""
	if catalog, e := m.h.Store().QuotaCatalog(ctx, c.Quotas); e == nil {
		policies, quotaVersion, fingerprint = catalog.Policies, catalog.Version, catalog.BaseFingerprint
	}
	quotas := []config.QuotaPolicy{}
	for _, p := range policies {
		if p.Subject == config.TenantSubject && p.SubjectID == org.ID {
			quotas = append(quotas, p)
		}
	}
	rates := []config.RatePolicy{}
	for _, p := range c.RatePolicies {
		if p.Subject == config.TenantSubject && p.SubjectID == org.ID {
			rates = append(rates, p)
		}
	}
	budgets, err := m.h.OrganizationBudgets(ctx, c, org.ID, policies, quotaVersion, fingerprint)
	if err != nil {
		m.h.OrganizationProblem(w, r, err)
		return
	}
	var aliases any
	if c.Features["organization_model_aliases"] {
		stored, err := m.h.Store().ListOrganizationModelAliases(ctx, org.ID)
		if err != nil {
			m.h.OrganizationProblem(w, r, err)
			return
		}
		if eehooks.OrganizationAliasViews != nil {
			aliases = eehooks.OrganizationAliasViews(c, stored)
		}
	}
	m.h.OrganizationJSON(w, 200, map[string]any{
		"budgets":       budgets,
		"model_aliases": aliases,
		"organization":  org,
		"ceilings": map[string]any{
			"restricted":     org.Restricted,
			"allowed_models": org.AllowedModels,
			"quota_policies": quotas,
			"rate_policies":  rates,
			"read_only":      true,
		},
		"teams": teams,
	})
}

type organizationEntitlementMutation struct {
	BaseFingerprint string                          `json:"base_fingerprint"`
	Version         *int64                          `json:"version"`
	Binding         *config.OrganizationPlanBinding `json:"binding,omitempty"`
	OrganizationID  string                          `json:"organization_id,omitempty"`
}

func (m *module) putOrganizationEntitlement(w http.ResponseWriter, r *http.Request) {
	m.changeOrganizationEntitlement(w, r, false)
}
func (m *module) revertOrganizationEntitlement(w http.ResponseWriter, r *http.Request) {
	m.changeOrganizationEntitlement(w, r, true)
}
func (m *module) changeOrganizationEntitlement(w http.ResponseWriter, r *http.Request, revert bool) {
	if !m.h.EntitlementsEnabled(w, r, true) {
		return
	}
	if !m.h.Config(r).Features["organization_plan_entitlements"] {
		m.h.Problem(w, 404, "feature_disabled", "Organization plan entitlements are disabled")
		return
	}
	var in organizationEntitlementMutation
	member := "binding"
	if revert {
		member = "organization_id"
	}
	allowed := map[string]bool{"organization_id": true, "plan_id": true, "disabled": true}
	raw, ok := m.h.DecodeEntitlementResource(w, r, member, allowed, revert)
	if !ok {
		return
	}
	if !m.h.DecodeJSONBytes(w, raw, &in) {
		return
	}
	if in.Version == nil || *in.Version < 0 {
		m.h.Problem(w, 400, "invalid_entitlement", "A nonnegative entity version is required")
		return
	}
	base := m.h.Config(r).EntitlementPolicy()
	if in.BaseFingerprint != base.Fingerprint() {
		m.h.Problem(w, 409, "base_changed", "YAML entitlement base changed; reload and review")
		return
	}
	var binding config.OrganizationPlanBinding
	if revert {
		binding.OrganizationID = in.OrganizationID
	} else if in.Binding != nil {
		binding = *in.Binding
	}
	if !config.ValidEntitlementTeamID(binding.OrganizationID) || !revert && binding.Validate() != nil {
		m.h.Problem(w, 400, "invalid_entitlement", "Invalid organization or plan ID")
		return
	}
	userID, _, _ := m.h.Session(r)
	ctx, cancel, ready := m.h.EntitlementWriteContext(w, r)
	if !ready {
		return
	}
	defer cancel()
	_, err := m.h.Store().SetOrganizationEntitlement(ctx, base, binding, *in.Version, revert, userID, m.h.RequestID(r))
	switch {
	case errors.Is(err, store.ErrEntitlementLicense):
		m.h.Problem(w, 403, "license_read_only", "New enterprise plan grants require a valid license")
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrEntitlementReferenced), errors.Is(err, store.ErrEntitlementLimit), errors.Is(err, store.ErrEntitlementUnavailable):
		m.h.Problem(w, 409, "entitlement_conflict", "Version, reference or capacity conflict; reload and review")
	case errors.Is(err, store.ErrTeamForbidden):
		m.h.Problem(w, 403, "role_forbidden", "Global administrator required")
	case errors.Is(err, store.ErrIdentityNotFound):
		m.h.Problem(w, 404, "not_found", "Active organization or entitlement override unavailable")
	case err != nil:
		m.h.Fail(w, r, 503, "storage_unavailable", "Organization entitlement could not be saved", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
