package gateway

import (
	"context"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func organizationEntitlementFixture(t *testing.T) rotationFixture {
	t.Helper()
	f := entitlementFixture(t)
	f.server.base.Features["organizations"] = true
	f.server.base.Features["organization_plan_entitlements"] = true
	f.server.base.PlanEntitlements.Plans = append(f.server.base.PlanEntitlements.Plans, config.EntitlementPlan{ID: "denied", Name: "Denied", Rights: []string{}})
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f
}
