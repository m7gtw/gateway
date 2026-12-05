package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"slices"
	"time"
)

func resilienceFieldScopedCatalog(c config.EnterpriseCatalog, pattern string) config.EnterpriseCatalog {
	if pattern != "PUT /api/admin/resiliency" && pattern != "DELETE /api/admin/resiliency" {
		return c
	}
	out := config.EnterpriseCatalog{Version: c.Version, Features: map[string][]string{}}
	for id, rights := range c.Features {
		if id != "active_health_checks" && id != "health_based_routing" && id != "shared_circuit_breaker" {
			out.Features[id] = rights
		}
	}
	return out
}

type resilienceAccess struct {
	HealthWrite bool `json:"health_write"`
	SharedWrite bool `json:"shared_write"`
}

func resilienceAccessFor(c *config.Config, catalog config.EnterpriseCatalog, manage bool) resilienceAccess {
	available := c.LicenseView(time.Now()).EnterpriseAvailable
	allowed := func(ids ...string) bool {
		if !manage || !c.Features["resilience_management"] || !available && resilienceFieldScopedCatalog(catalog, "PUT /api/admin/resiliency").Protects("resilience:manage") {
			return false
		}
		for _, id := range ids {
			if _, classified := catalog.Features[id]; classified && !available {
				return false
			}
		}
		return true
	}
	return resilienceAccess{allowed("active_health_checks", "health_based_routing"), allowed("shared_circuit_breaker")}
}
func (s *Server) resilienceAccessView(r *http.Request, c *config.Config, session adminSession) resilienceAccess {
	catalog, e := config.CompiledEnterpriseCatalog()
	if e != nil || validateEnterpriseCatalog(catalog) != nil {
		return resilienceAccess{}
	}
	return resilienceAccessFor(c, catalog, (session.Role == "admin" || session.Role == "operator") && slices.Contains(s.sessionPermissions(r.Context(), c, session), "resilience:manage"))
}
func (s *Server) targetHealthAccessView(r *http.Request, c *config.Config, session adminSession) map[string]bool {
	catalog, e := config.CompiledEnterpriseCatalog()
	if e != nil || validateEnterpriseCatalog(catalog) != nil {
		return map[string]bool{"write": false}
	}
	available := c.LicenseView(time.Now()).EnterpriseAvailable
	allowed := (session.Role == "admin" || session.Role == "operator") && c.Features["admin_model_editor"] && slices.Contains(s.sessionPermissions(r.Context(), c, session), "models:manage") && (available || !targetConditionScopedCatalog(catalog, "PUT /api/admin/models/{id}").Protects("models:manage"))
	for _, id := range []string{"active_health_checks", "health_based_routing"} {
		if _, classified := catalog.Features[id]; classified && !available {
			allowed = false
		}
	}
	return map[string]bool{"write": allowed}
}
func resiliencePolicyPresence(p config.ResiliencyConfig) store.ResiliencePolicyPresence {
	return store.ResiliencePolicyPresence{HealthChecks: p.HealthChecks != nil, SharedCircuit: p.SharedCircuit != nil, StateRetention: p.StateRetention != "", StateTimeout: p.StateTimeout != ""}
}
