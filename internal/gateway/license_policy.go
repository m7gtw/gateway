package gateway

import (
	"context"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"strings"
	"time"
)

// License policy limits new administrative configuration, never inference,
// reads, renewal, logout or security-revocation/recovery operations.
func (s *Server) requireLicenseWrite(w http.ResponseWriter, r *http.Request) bool {
	catalog, err := config.CompiledEnterpriseCatalog()
	if err == nil {
		err = validateEnterpriseCatalog(catalog)
	}
	if err != nil {
		s.fail(w, r, 503, "license_unavailable", "Enterprise policy unavailable", err)
		return false
	}
	return s.requireLicenseCatalogWrite(w, r, catalog)
}

func (s *Server) requireLicenseCatalogWrite(w http.ResponseWriter, r *http.Request, catalog config.EnterpriseCatalog) bool {
	if strings.HasSuffix(r.Pattern, " /api/admin/license") {
		return true
	}
	permission := controlRoutePermissions[r.Pattern]
	if r.Pattern == "POST /api/admin/models/{id}/unpublish" || r.Pattern == "POST /api/admin/keys/{id}/revoke" || r.Pattern == "DELETE /api/admin/keys/{id}" || r.Pattern == "DELETE /api/admin/teams/{id}" || r.Pattern == "DELETE /api/admin/users/{id}" || r.Pattern == "POST /api/admin/users/{id}/reject" || r.Pattern == "DELETE /api/admin/keys/{id}/rotation-schedule" || r.Pattern == "POST /api/admin/panic" || r.Pattern == "DELETE /api/admin/panic" {
		return true
	}
	if !promptFieldScopedCatalog(keyFieldScopedCatalog(resilienceFieldScopedCatalog(targetConditionScopedCatalog(quotaCalendarScopedCatalog(rateFieldScopedCatalog(providerFieldScopedCatalog(catalog, r.Pattern), r.Pattern), r.Pattern), r.Pattern), r.Pattern), r.Pattern), r.Pattern).Protects(permission) {
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	refresh := s.RefreshControl
	if namedOIDCMutationRoute(r.Pattern) || federatedMFAMutationRoute(r.Pattern) {
		refresh = s.refreshPromptControl
	}
	if err := refresh(ctx); err != nil {
		s.fail(w, r, 503, "license_unavailable", "Enterprise activation refresh unavailable", err)
		return false
	}
	view := s.config.Load().LicenseView(time.Now())
	if !view.EnterpriseAvailable {
		problem(w, 403, "license_read_only", "Enterprise configuration is read only; activate a valid license")
		return false
	}
	return true
}

func validateEnterpriseCatalog(c config.EnterpriseCatalog) error {
	for _, permissions := range c.Features {
		for _, permission := range permissions {
			exists := false
			for route, action := range controlRoutePermissions {
				if action == permission && !strings.HasPrefix(route, "GET ") {
					exists = true
					break
				}
			}
			if !exists {
				return fmt.Errorf("enterprise build catalog references an unknown mutation action")
			}
		}
	}
	return nil
}

// suspendUnlicensedEnterprise switches the Enterprise features of a
// configuration about to run off when no licence or trial is available, in a
// build that can verify one. Only the running copy changes; the
// operator's YAML and stored overrides are untouched.
func (s *Server) suspendUnlicensedEnterprise(c *config.Config) {
	if off := config.SuspendUnlicensedEnterprise(c, time.Now()); len(off) > 0 {
		s.log.Warn("enterprise_features_suspended", "reason", "no available licence or trial", "features", off)
	}
}
