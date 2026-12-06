package gateway

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

type ratePolicyAccess struct {
	ModelWrite    bool `json:"model_write"`
	KeyModelWrite bool `json:"keymodel_write"`
	WindowWrite   bool `json:"window_write"`
}

func rateFieldScopedCatalog(catalog config.EnterpriseCatalog, pattern string) config.EnterpriseCatalog {
	if pattern != "PUT /api/admin/rate-policies/{id}" && pattern != "DELETE /api/admin/rate-policies/{id}" {
		return catalog
	}
	out := config.EnterpriseCatalog{Version: catalog.Version, Features: map[string][]string{}}
	for id, p := range catalog.Features {
		if id != "model_rate_limits" && id != "key_model_rate_limits" && id != "long_window_rate_limits" {
			out.Features[id] = p
		}
	}
	return out
}
func ratePolicyAccessFor(c *config.Config, catalog config.EnterpriseCatalog, manage bool) ratePolicyAccess {
	available := c.LicenseView(time.Now()).EnterpriseAvailable
	broad := available || !rateFieldScopedCatalog(catalog, "PUT /api/admin/rate-policies/{id}").Protects("rates:manage")
	allowed := func(id string) bool {
		_, classified := catalog.Features[id]
		return manage && broad && (!classified || available)
	}
	return ratePolicyAccess{allowed("model_rate_limits"), allowed("key_model_rate_limits"), allowed("long_window_rate_limits")}
}
func (s *Server) ratePolicyAccessView(r *http.Request, c *config.Config, session adminSession) ratePolicyAccess {
	catalog, e := config.CompiledEnterpriseCatalog()
	if e != nil || validateEnterpriseCatalog(catalog) != nil {
		return ratePolicyAccess{}
	}
	return ratePolicyAccessFor(c, catalog, slices.Contains(s.sessionPermissions(r.Context(), c, session), "rates:manage"))
}

type rateWriteSnapshot struct {
	context.Context
	Config  *config.Config
	Version int64
	Cancel  context.CancelFunc
}

func (s *Server) ratePolicyWriteContext(w http.ResponseWriter, r *http.Request, id string) (rateWriteSnapshot, bool) {
	budget, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	bounded := r.WithContext(budget)
	if e := s.RefreshControl(budget); e != nil {
		cancel()
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", e)
		return rateWriteSnapshot{}, false
	}
	ctx, licenseCancel, ok := s.entitlementWriteContext(w, bounded)
	if !ok {
		cancel()
		return rateWriteSnapshot{}, false
	}
	s.controlMu.Lock()
	current, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	var base *config.RatePolicy
	for _, p := range s.base.RatePolicies {
		if p.ID == id {
			owned := p
			base = &owned
			break
		}
	}
	return rateWriteSnapshot{store.WithRatePolicyMutation(ctx, base, version), current, version, func() { licenseCancel(); cancel() }}, true
}
