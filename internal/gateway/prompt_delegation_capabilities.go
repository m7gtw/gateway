package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

// The policy reader reflects both the retained endpoint-wide license ceiling
// and the new body-aware family ceilings. It never removes classifications
// from the transactional write context.
func promptDelegationCapabilities(c *config.Config, adoptRequiresPublish bool) map[string]bool {
	catalog, err := config.CompiledEnterpriseCatalog()
	if err != nil || validateEnterpriseCatalog(catalog) != nil {
		return map[string]bool{"write": false, "publish": false, "adopt": false}
	}
	return promptDelegationCapabilitiesFor(c, catalog, c.LicenseView(time.Now()).EnterpriseAvailable, adoptRequiresPublish)
}

func promptDelegationCapabilitiesFor(c *config.Config, catalog config.EnterpriseCatalog, enterprise, adoptRequiresPublish bool) map[string]bool {
	const route = "PUT /api/admin/prompt-delegations"
	retained := promptFieldScopedCatalog(catalog, route)
	coarse := enterprise || !retained.Protects(controlRoutePermissions[route])
	available := func(feature string) bool {
		_, classified := catalog.Features[feature]
		return enterprise || !classified
	}
	write := c.Features["prompt_delegation_management"] && coarse && available("prompt_delegation_management") && available("prompt_scoped_write")
	publish := write && available("prompt_scoped_publish")
	return map[string]bool{"write": write, "publish": publish, "adopt": write && (!adoptRequiresPublish || publish)}
}
