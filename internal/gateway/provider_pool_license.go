package gateway

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

type providerCredentialAccess struct {
	PoolWrite     bool `json:"pool_write"`
	CooldownWrite bool `json:"cooldown_write"`
}

func providerCredentialAccessFor(c *config.Config, catalog config.EnterpriseCatalog, canManage bool) providerCredentialAccess {
	available := c.LicenseView(time.Now()).EnterpriseAvailable
	_, parent := catalog.Features["provider_credential_pools"]
	_, child := catalog.Features["provider_credential_cooldowns"]
	broadAvailable := available || !providerFieldScopedCatalog(catalog, "PUT /api/admin/providers/{id}").Protects("providers:manage")
	pool := canManage && broadAvailable && (!parent || available)
	return providerCredentialAccess{pool, pool && (!child || available)}
}
func (s *Server) providerCredentialAccessView(r *http.Request, c *config.Config, session adminSession) providerCredentialAccess {
	catalog, e := config.CompiledEnterpriseCatalog()
	if e != nil || validateEnterpriseCatalog(catalog) != nil {
		return providerCredentialAccess{}
	}
	return providerCredentialAccessFor(c, catalog, slices.Contains(s.sessionPermissions(r.Context(), c, session), "providers:manage"))
}
func providerFieldScopedCatalog(catalog config.EnterpriseCatalog, pattern string) config.EnterpriseCatalog {
	if pattern != "PUT /api/admin/providers/{id}" && pattern != "DELETE /api/admin/providers/{id}" && pattern != "POST /api/admin/catalog/models" {
		return catalog
	}
	out := config.EnterpriseCatalog{Version: catalog.Version, Features: map[string][]string{}}
	for id, permissions := range catalog.Features {
		if id != "provider_credential_pools" && id != "provider_credential_cooldowns" && id != "provider_network" {
			out.Features[id] = permissions
		}
	}
	return out
}
func (s *Server) providerPoolWriteContext(w http.ResponseWriter, r *http.Request, id string) (context.Context, context.CancelFunc, bool) {
	budget, budgetCancel := s.adminStoreContext(r.Context(), 5*time.Second)
	bounded := r.WithContext(budget)
	if err := s.RefreshControl(budget); err != nil {
		budgetCancel()
		s.fail(w, r, 503, "configuration_unavailable", "Current provider policy is unavailable", err)
		return nil, func() {}, false
	}
	ctx, cancel, ok := s.entitlementWriteContext(w, bounded)
	if !ok {
		budgetCancel()
		return ctx, cancel, false
	}
	var declared *config.Provider
	for _, v := range s.base.Providers {
		if v.ID == id {
			value := v
			declared = &value
			break
		}
	}
	s.controlMu.Lock()
	current, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	return store.WithProviderPoolMutation(ctx, declared, current.Features["provider_credential_cooldowns"], version), func() { cancel(); budgetCancel() }, true
}
