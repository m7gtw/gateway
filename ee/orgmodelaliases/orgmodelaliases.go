// Package orgmodelaliases is the Enterprise organization model aliases
// (organization_model_aliases): an organization's own names for gateway
// models, under the m7gtw Enterprise License.
package orgmodelaliases

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

var errNoStorage = errors.New("storage unavailable")

var aliasConfigs organizationAliasConfigs

type module struct{ h eehooks.OrganizationHost }

func init() {
	eehooks.OrganizationAliasConfig = organizationAliasConfig
	eehooks.WithoutUngrantedOrganizationAliases = withoutUngrantedOrganizationAliases
	eehooks.OrganizationAliasViews = func(c *config.Config, aliases []store.OrganizationModelAlias) any {
		return organizationAliasViews(c, aliases)
	}
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.OrganizationRoute {
		return eehooks.OrganizationRoute{Pattern: pattern, Handler: func(h eehooks.OrganizationHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.OrganizationRoutes = append(eehooks.OrganizationRoutes,
		route("GET /api/admin/organizations/{id}/model-aliases", func(m *module) http.HandlerFunc { return m.listOrganizationModelAliases }),
		route("PUT /api/admin/organizations/{id}/model-aliases/{alias}", func(m *module) http.HandlerFunc { return m.putOrganizationModelAlias }),
		route("DELETE /api/admin/organizations/{id}/model-aliases/{alias}", func(m *module) http.HandlerFunc { return m.deleteOrganizationModelAlias }),
	)
}

// allowed is the gateway's own rule: a key may call a model one of its
// allowed entries matches (config.AllowsModel, wildcards included).
func allowed(k *config.Key, model string) bool {
	for _, v := range k.AllowedModels {
		if config.AllowsModel(v, model) {
			return true
		}
	}
	return false
}

func containsString(list []string, v string) bool { return slices.Contains(list, v) }

// organizationAliasConfigs reuses one derived configuration per published
// configuration and alias set, so per-configuration memos keep hitting. A
// new publication starts a new set; the set is cleared when full.
type organizationAliasConfigs struct {
	mu      sync.Mutex
	base    *config.Config
	entries map[string]*config.Config
}

const maxOrganizationAliasConfigs = 256

func organizationAliasConfig(c *config.Config, org string, aliases []config.OrganizationModelAlias) *config.Config {
	var key strings.Builder
	key.WriteString(org)
	for _, a := range aliases {
		key.WriteString("\x00" + a.ID + "\x01" + a.AliasOf)
	}
	m := &aliasConfigs
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.base != c || m.entries == nil {
		m.base, m.entries = c, map[string]*config.Config{}
	}
	if derived, ok := m.entries[key.String()]; ok {
		return derived
	}
	derived := c.WithOrganizationModelAliases(aliases)
	if len(m.entries) >= maxOrganizationAliasConfigs {
		clear(m.entries)
	}
	m.entries[key.String()] = derived
	return derived
}

// withoutUngrantedOrganizationAliases keeps an organization alias only when
// the key may call its target: the alias grants nothing. A key that names
// the alias literally (for example the gateway-wide alias it shadows) but
// not its target loses that name.
func withoutUngrantedOrganizationAliases(c *config.Config, k *config.Key) *config.Key {
	var drop map[string]bool
	for _, m := range c.Models {
		if m.IsOrganizationAlias() && containsString(k.AllowedModels, m.ID) && !allowed(k, m.AliasOf) {
			if drop == nil {
				drop = map[string]bool{}
			}
			drop[m.ID] = true
		}
	}
	if drop == nil {
		return k
	}
	result := *k
	result.AllowedModels = []string{}
	for _, model := range k.AllowedModels {
		if !drop[model] {
			result.AllowedModels = append(result.AllowedModels, model)
		}
	}
	return &result
}

// organizationAliasView is an alias as the API shows it: what it shadows
// and whether it serves now.
type organizationAliasView struct {
	store.OrganizationModelAlias
	// Shadows is the canonical model of the gateway-wide alias of the same
	// name, which keys of this organization no longer reach by that name.
	Shadows string `json:"shadows,omitempty"`
	// Serving is false when the alias is disabled, the flag is off, or its
	// target no longer validates (removed, disabled or now an alias).
	Serving bool   `json:"serving"`
	Problem string `json:"problem,omitempty"`
}

func organizationAliasViews(c *config.Config, aliases []store.OrganizationModelAlias) []organizationAliasView {
	out := make([]organizationAliasView, 0, len(aliases))
	for _, a := range aliases {
		v := organizationAliasView{OrganizationModelAlias: a}
		for _, m := range c.Models {
			if m.ID == a.ID && m.IsAlias() {
				v.Shadows = c.CanonicalOf(m)
			}
		}
		err := c.ValidateOrganizationModelAlias(config.OrganizationModelAlias{ID: a.ID, AliasOf: a.AliasOf}, false, nil)
		if err != nil {
			v.Problem = err.Error()
		}
		v.Serving = err == nil && !a.Disabled && c.OrganizationModelAliasesActive()
		out = append(out, v)
	}
	return out
}

// organizationAliasesReady admits a session to the aliases of the
// organization in the path: the global administrator to any, an
// organization admin only to its own (any other answers 404).
func (m *module) organizationAliasesReady(w http.ResponseWriter, r *http.Request, write bool) (string, bool) {
	c := m.h.Config(r)
	if !c.Features["organizations"] || !c.Features["organization_model_aliases"] {
		m.h.Problem(w, 404, "feature_disabled", "Organization model aliases are disabled")
		return "", false
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Organization storage unavailable", errNoStorage)
		return "", false
	}
	if !m.h.RequireSession(w, r, write) {
		return "", false
	}
	org := r.PathValue("id")
	sessionOrg := m.h.SessionOrganization(r)
	if !m.h.ValidOrganizationID(org) || sessionOrg != "" && sessionOrg != org {
		m.h.Problem(w, 404, "organization_not_found", "Organization not found")
		return "", false
	}
	return org, true
}

func (m *module) organizationAliasProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrOrganizationScope):
		m.h.Problem(w, 404, "organization_not_found", "Organization not found")
	case errors.Is(err, store.ErrTeamForbidden):
		m.h.Problem(w, 403, "organization_forbidden", "Only an active organization admin of this organization or a global administrator can change its aliases")
	case errors.Is(err, store.ErrIdentityNotFound):
		m.h.Problem(w, 404, "model_alias_not_found", "Organization or alias not found")
	case errors.Is(err, store.ErrIdentityDeclared):
		m.h.Problem(w, 409, "model_alias_declared", "Declared in YAML; change it there")
	case errors.Is(err, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "Reload and retry with the current version")
	case errors.Is(err, store.ErrOrganizationAliasLimit):
		m.h.Problem(w, 422, "model_alias_limit", "An organization holds at most 200 model aliases")
	default:
		m.h.Fail(w, r, 503, "storage_unavailable", "Organization storage unavailable", err)
	}
}

func (m *module) listOrganizationModelAliases(w http.ResponseWriter, r *http.Request) {
	org, ok := m.organizationAliasesReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	aliases, err := m.h.Store().ListOrganizationModelAliases(ctx, org)
	if err != nil {
		m.organizationAliasProblem(w, r, err)
		return
	}
	m.h.JSON(w, http.StatusOK, map[string]any{"organization_id": org, "items": organizationAliasViews(m.h.Config(r), aliases), "active": m.h.Config(r).OrganizationModelAliasesActive()})
}

func (m *module) putOrganizationModelAlias(w http.ResponseWriter, r *http.Request) {
	org, ok := m.organizationAliasesReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		AliasOf  string `json:"alias_of"`
		Disabled bool   `json:"disabled"`
		Version  *int64 `json:"version"`
	}
	if !m.h.DecodeAdminJSON(w, r, &in, 4096) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	o, err := m.h.Store().GetOrganization(ctx, org)
	if err != nil {
		m.h.OrganizationProblem(w, r, err)
		return
	}
	alias := config.OrganizationModelAlias{ID: r.PathValue("alias"), AliasOf: in.AliasOf, Disabled: in.Disabled}
	if err := m.h.Config(r).ValidateOrganizationModelAlias(alias, o.Restricted, o.AllowedModels); err != nil {
		m.h.Problem(w, 422, "invalid_model_alias", err.Error())
		return
	}
	saved, err := m.h.Store().PutOrganizationModelAlias(ctx, store.OrganizationModelAlias{OrganizationID: org, ID: alias.ID, AliasOf: alias.AliasOf, Disabled: alias.Disabled}, in.Version, m.h.RequestID(r))
	if err != nil {
		m.organizationAliasProblem(w, r, err)
		return
	}
	status := http.StatusOK
	if in.Version == nil {
		status = http.StatusCreated
	}
	m.h.OrganizationJSON(w, status, organizationAliasViews(m.h.Config(r), []store.OrganizationModelAlias{saved})[0])
}

func (m *module) deleteOrganizationModelAlias(w http.ResponseWriter, r *http.Request) {
	org, ok := m.organizationAliasesReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Version *int64 `json:"version"`
	}
	if !m.h.DecodeAdminJSON(w, r, &in, 1024) {
		return
	}
	if in.Version == nil {
		m.h.Problem(w, 400, "invalid_version", "Version is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := m.h.Store().DeleteOrganizationModelAlias(ctx, org, r.PathValue("alias"), *in.Version, m.h.RequestID(r)); err != nil {
		m.organizationAliasProblem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
