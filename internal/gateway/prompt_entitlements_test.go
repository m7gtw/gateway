package gateway

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func promptEntitlementFixture(t *testing.T) promptScopedReviewFixture {
	t.Helper()
	f := newPromptScopedReviewFixture(t)
	c := f.s.config.Load()
	c.Features["plan_entitlements"] = true
	c.Features["prompt_entitlements"] = true
	c.PlanEntitlements = config.PlanEntitlementsConfig{
		Plans: []config.EntitlementPlan{
			{ID: "reader", Name: "Prompt reader", Rights: []string{"prompt_scoped_read"}},
			{ID: "other", Name: "Other rights", Rights: []string{"exact_cache", "mcp_execution"}},
		},
		TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "reader"}, {TeamID: "foreign", PlanID: "other"}},
	}
	return f
}
