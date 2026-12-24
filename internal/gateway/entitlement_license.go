package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func entitlementLicenseGuard(c *config.Config, catalog config.EnterpriseCatalog) store.EntitlementGrantGuard {
	return func(before, after []string) error {
		if c.LicenseView(time.Now()).EnterpriseAvailable {
			return nil
		}
		existing := map[string]bool{}
		for _, right := range before {
			existing[right] = true
		}
		for _, right := range after {
			if _, classified := catalog.Features[right]; classified && !existing[right] {
				return store.ErrEntitlementLicense
			}
		}
		return nil
	}
}
func (s *Server) entitlementWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool) {
	bounded := promptFieldScopedRoute(r.Pattern) || namedOIDCMutationRoute(r.Pattern) || federatedMFAMutationRoute(r.Pattern)
	catalog, err := config.CompiledEnterpriseCatalog()
	if err != nil {
		s.fail(w, r, 503, "license_unavailable", "Enterprise policy unavailable", err)
		return nil, func() {}, false
	}
	if len(catalog.Features) > 0 && !bounded {
		refresh, cancelRefresh := s.adminStoreContext(r.Context(), 5*time.Second)
		err = s.RefreshControl(refresh)
		cancelRefresh()
		if err != nil {
			s.fail(w, r, 503, "license_unavailable", "Enterprise activation unavailable", err)
			return nil, func() {}, false
		}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	var current *config.Config
	var version int64
	if bounded {
		if e := ctx.Err(); (namedOIDCMutationRoute(r.Pattern) || federatedMFAMutationRoute(r.Pattern)) && e != nil {
			cancel()
			s.fail(w, r, 503, "configuration_unavailable", "Configuration request cancelled", e)
			return nil, func() {}, false
		}
		current = s.current(r)
		version, err = s.resilienceVersion(current)
		if err != nil {
			cancel()
			problem(w, 409, "version_conflict", "Current prompt authority changed; refresh before saving")
			return nil, func() {}, false
		}
	} else {
		s.controlMu.Lock()
		current, version = s.config.Load(), s.version.Load()
		s.controlMu.Unlock()
	}
	if len(catalog.Features) > 0 || bounded {
		trial := ""
		if len(catalog.Features) > 0 {
			trial = current.License.Trial.LicenseID
		}
		// Keep the full catalog: only the pre-body gate defers field classification.
		ctx = store.WithEntitlementGrantVersion(ctx, version, trial, enterpriseRights(catalog)...)
	}
	return store.WithEntitlementGrantGuard(ctx, entitlementLicenseGuard(current, catalog)), cancel, true
}
func (s *Server) approveEntitlementBase(ctx context.Context, c *config.Config, version int64) error {
	if s.store == nil {
		return nil
	}
	catalog, err := config.CompiledEnterpriseCatalog()
	if err != nil {
		return err
	}
	if !c.Features["plan_entitlements"] && len(catalog.Features) == 0 {
		return nil
	}
	if len(catalog.Features) > 0 {
		ctx = store.WithEntitlementGrantVersion(ctx, version, c.License.Trial.LicenseID, enterpriseRights(catalog)...)
	}
	base := c.EntitlementPolicy()
	if !c.Features["plan_entitlements"] {
		base = config.PlanEntitlementsConfig{}
	}
	return s.store.ApproveEntitlementBase(store.WithEntitlementGrantGuard(ctx, entitlementLicenseGuard(c, catalog)), base, classifiedActiveFeatures(c, catalog)...)
}

func enterpriseRights(catalog config.EnterpriseCatalog) []string {
	ids := make([]string, 0, len(catalog.Features))
	for id := range catalog.Features {
		ids = append(ids, id)
	}
	return ids
}

func classifiedActiveFeatures(c *config.Config, catalog config.EnterpriseCatalog) []string {
	ids := []string{}
	for id := range catalog.Features {
		if c.FeatureOn(id) {
			ids = append(ids, id)
		}
	}
	return ids
}
