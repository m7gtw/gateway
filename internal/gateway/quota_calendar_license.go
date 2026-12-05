package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"slices"
	"time"
)

type quotaPolicyAccess struct {
	CalendarWrite  bool `json:"calendar_write"`
	LifetimeWrite  bool `json:"lifetime_write"`
	TemporaryWrite bool `json:"temporary_write"`
	GlobalWrite    bool `json:"global_write"`
	ProviderWrite  bool `json:"provider_write"`
}

func quotaCalendarScopedCatalog(catalog config.EnterpriseCatalog, pattern string) config.EnterpriseCatalog {
	if pattern != "PUT /api/admin/quota-policies/{id}" && pattern != "DELETE /api/admin/quota-policies/{id}" && pattern != "POST /api/admin/quota-policies/adopt-base" {
		return catalog
	}
	out := config.EnterpriseCatalog{Version: catalog.Version, Features: map[string][]string{}}
	for id, p := range catalog.Features {
		if id != "calendar_budget_periods" && id != "lifetime_budget_limits" && id != "temporary_budget_increases" && id != "global_budget_limits" && id != "provider_budget_limits" {
			out.Features[id] = p
		}
	}
	return out
}
func quotaPolicyAccessFor(c *config.Config, catalog config.EnterpriseCatalog, manage bool) quotaPolicyAccess {
	available := c.LicenseView(time.Now()).EnterpriseAvailable
	_, classified := catalog.Features["calendar_budget_periods"]
	broad := available || !quotaCalendarScopedCatalog(catalog, "PUT /api/admin/quota-policies/{id}").Protects("quotas:manage")
	_, lifeClassified := catalog.Features["lifetime_budget_limits"]
	_, tempClassified := catalog.Features["temporary_budget_increases"]
	_, globalClassified := catalog.Features["global_budget_limits"]
	_, providerClassified := catalog.Features["provider_budget_limits"]
	return quotaPolicyAccess{CalendarWrite: manage && broad && (!classified || available), LifetimeWrite: manage && broad && (!lifeClassified || available), TemporaryWrite: manage && broad && (!tempClassified || available), GlobalWrite: manage && broad && (!globalClassified || available), ProviderWrite: manage && broad && (!providerClassified || available)}
}
func (s *Server) quotaPolicyAccessView(r *http.Request, c *config.Config, session adminSession, versions ...int) map[string]bool {
	caps := quotaPolicyAccess{}
	catalog, e := config.CompiledEnterpriseCatalog()
	if e == nil && validateEnterpriseCatalog(catalog) == nil {
		caps = quotaPolicyAccessFor(c, catalog, session.Role == "admin" && c.Features["quota_management"] && slices.Contains(s.sessionPermissions(r.Context(), c, session), "quotas:manage"))
	}
	out := map[string]bool{"calendar_write": caps.CalendarWrite}
	if len(versions) > 0 && versions[0] >= 16 {
		out["lifetime_write"] = caps.LifetimeWrite
	}
	if len(versions) > 0 && versions[0] >= 17 {
		out["temporary_write"] = caps.TemporaryWrite
	}
	if len(versions) > 0 && versions[0] >= 18 {
		out["global_write"] = caps.GlobalWrite
		out["provider_write"] = caps.ProviderWrite
	}
	return out
}

type quotaWriteSnapshot struct {
	context.Context
	Config         *config.Config
	ControlVersion int64
	Cancel         context.CancelFunc
}

func (s *Server) quotaCalendarWriteContext(w http.ResponseWriter, r *http.Request) (quotaWriteSnapshot, bool) {
	budget, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	bounded := r.WithContext(budget)
	if e := s.RefreshControl(budget); e != nil {
		cancel()
		s.fail(w, r, 503, "configuration_unavailable", "Quota configuration refresh failed", e)
		return quotaWriteSnapshot{}, false
	}
	ctx, licenseCancel, ok := s.entitlementWriteContext(w, bounded)
	if !ok {
		cancel()
		return quotaWriteSnapshot{}, false
	}
	s.controlMu.Lock()
	current, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	ids := make([]string, 0, len(current.Providers))
	for _, p := range current.Providers {
		ids = append(ids, p.ID)
	}
	return quotaWriteSnapshot{store.WithQuotaProviderRegistry(store.WithQuotaCalendarMutation(ctx, version), ids), current, version, func() { licenseCancel(); cancel() }}, true
}

type quotaBaseAccess struct {
	AdoptWrite bool `json:"adopt_write"`
}

func quotaBaseAccessFor(c *config.Config, catalog config.EnterpriseCatalog, manage bool, needsCalendar bool, needsLifetime ...bool) quotaBaseAccess {
	available := c.LicenseView(time.Now()).EnterpriseAvailable
	broad := available || !quotaCalendarScopedCatalog(catalog, "POST /api/admin/quota-policies/adopt-base").Protects("quotas:manage")
	_, classified := catalog.Features["calendar_budget_periods"]
	_, lifeClassified := catalog.Features["lifetime_budget_limits"]
	life := len(needsLifetime) > 0 && needsLifetime[0]
	temporary := len(needsLifetime) > 1 && needsLifetime[1]
	_, tempClassified := catalog.Features["temporary_budget_increases"]
	global := len(needsLifetime) > 2 && needsLifetime[2]
	provider := len(needsLifetime) > 3 && needsLifetime[3]
	_, globalClassified := catalog.Features["global_budget_limits"]
	_, providerClassified := catalog.Features["provider_budget_limits"]
	return quotaBaseAccess{manage && broad && (!needsCalendar || !classified || available) && (!life || !lifeClassified || available) && (!temporary || !tempClassified || available) && (!global || !globalClassified || available) && (!provider || !providerClassified || available)}
}
func (s *Server) quotaBaseAccessView(r *http.Request, c *config.Config, v store.QuotaCatalog) quotaBaseAccess {
	catalog, e := config.CompiledEnterpriseCatalog()
	if e != nil || validateEnterpriseCatalog(catalog) != nil {
		return quotaBaseAccess{}
	}
	needs := v.BaseCalendarPeriodsPresent
	life := v.BaseLifetimePeriodsPresent
	temporary := v.BaseTemporaryIncreasePresent
	global, provider := v.BaseGlobalBudgetsPresent, v.BaseProviderBudgetsPresent
	for _, ps := range [][]config.QuotaPolicy{v.Policies, c.Quotas.Policies} {
		for _, p := range ps {
			global = global || p.Subject == "global"
			provider = provider || p.Subject == "provider"
			if config.QuotaPolicyExtendedPeriod(p) {
				needs = true
			}
			if config.QuotaPolicyLifetimePeriod(p) {
				life = true
			}
			if p.TemporaryBudgetIncrease != nil {
				temporary = true
			}
		}
	}
	session, ok := s.readSession(r)
	if !ok {
		return quotaBaseAccess{}
	}
	manage := session.Role == "admin" && c.Features["quota_management"] && slices.Contains(s.sessionPermissions(r.Context(), c, session), "quotas:manage")
	return quotaBaseAccessFor(c, catalog, manage, needs, life, temporary, global, provider)
}
