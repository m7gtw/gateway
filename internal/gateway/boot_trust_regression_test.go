package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"reflect"
	"strings"
	"testing"
)

func TestBootTrustReviewPlanRightsPrivateAndDeeplyCloned(t *testing.T) {
	s := fixture(t)
	c := s.config.Load()
	c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "private-plan", Name: "Private plan catalog", Rights: []string{"exact_cache"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "private-team", PlanID: "private-plan"}}}
	clone, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(clone.PlanEntitlements, c.PlanEntitlements) {
		t.Fatal("private plan config lost in clone")
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"plan_entitlements", "private-plan", "Private plan catalog", "private-team"} {
		if strings.Contains(string(raw), v) {
			t.Fatalf("private plan metadata escaped JSON: %s", v)
		}
	}
	clone.PlanEntitlements.Plans[0].Rights[0] = "mcp_execution"
	clone.PlanEntitlements.Plans[0].Name = "Changed"
	clone.PlanEntitlements.TeamBindings[0].PlanID = "changed-plan"
	if c.PlanEntitlements.Plans[0].Rights[0] != "exact_cache" || c.PlanEntitlements.Plans[0].Name != "Private plan catalog" || c.PlanEntitlements.TeamBindings[0].PlanID != "private-plan" {
		t.Fatal("mutating cloned plan configuration modified live boot trust")
	}
}
func TestBootTrustReviewPlanRightsSurviveControlRefreshPostgres(t *testing.T) {
	f := entitlementFixture(t)
	before := f.server.config.Load().PlanEntitlements
	fingerprint := before.Fingerprint()
	for range 2 {
		if err := f.server.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := f.server.config.Load().PlanEntitlements
		if !reflect.DeepEqual(got, before) || got.Fingerprint() != fingerprint {
			t.Fatal("refresh lost or mutated private plan base")
		}
		if entitlementCheck(f, "platform", "mcp_execution") != 200 || entitlementCheck(f, "platform", "exact_cache") != 403 {
			t.Fatal("refresh silently changed effective plan rights")
		}
	}
}
