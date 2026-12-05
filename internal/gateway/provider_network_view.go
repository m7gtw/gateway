package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"slices"
	"time"
)

func providerNetworkAccessFor(c *config.Config, catalog config.EnterpriseCatalog, manage bool) bool {
	available := c.LicenseView(time.Now()).EnterpriseAvailable
	_, classified := catalog.Features["provider_network"]
	return manage && c.Features["provider_management"] && (available || !classified) && (available || !providerFieldScopedCatalog(catalog, "PUT /api/admin/providers/{id}").Protects("providers:manage"))
}
func (s *Server) providerNetworkCanWrite(r *http.Request, c *config.Config, session adminSession) bool {
	catalog, e := config.CompiledEnterpriseCatalog()
	return e == nil && validateEnterpriseCatalog(catalog) == nil && providerNetworkAccessFor(c, catalog, slices.Contains(s.sessionPermissions(r.Context(), c, session), "providers:manage"))
}
func (s *Server) providerNetworkAccessView(r *http.Request, c *config.Config, session adminSession) map[string]any {
	write := s.providerNetworkCanWrite(r, c, session)
	out := map[string]any{"write": write}
	if write {
		out["global_references"] = s.base.AdmittedProviderNetworkRefs("")
		// Boot-admitted pools a profile may require.
		out["proxy_pools"] = s.base.ProxyPoolIDs()
	}
	return out
}
func (s *Server) addProviderNetworkView(view map[string]any, p config.Provider, c *config.Config, write bool) {
	view["network_policy"] = c.ProviderNetworkPolicy(p)
	if write {
		view["network"] = config.CloneProviderNetwork(p.Network)
		view["network_references"] = s.base.AdmittedProviderNetworkRefs(p.ID)
		// The pools this provider may require: its boot pool and
		// pools that list it.
		view["network_proxy_pools"] = s.base.AdmittedProxyPools(p.ID)
	}
}
