package gateway

import (
	"fmt"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestSkillEntitlementMutationReviewRejectsAmbiguousBodiesBeforeStatePostgres(t *testing.T) {
	f := newRotationFixture(t)
	c := f.server.config.Load()
	c.Features["plan_entitlements"], c.Features["entitlement_management"] = true, true
	c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "review_paid", Name: "Paid", Rights: []string{"skill_registry"}}}}
	fp := c.PlanEntitlements.Fingerprint()
	for _, tc := range []struct{ path, body string }{
		{"/entitlements/plans", fmt.Sprintf(`{"version":0,"version":99,"base_fingerprint":%q,"plan":{"id":"review_paid","name":"Paid","rights":["skill_registry"]}}`, fp)},
		{"/entitlements/plans", fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"plan":{"id":"review_paid","name":"Paid","rights":["skill_registry"],"disabled":null}}`, fp)},
		{"/entitlements/plans", fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"plan":{"id":"review_paid","name":"Paid","rights":["skill_registry"],"disabled":true,"\u0064isabled":false}}`, fp)},
		{"/entitlements/plans", fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"plan":{"id":"review_paid","name":"Paid","rights":["skill_registry"]},"binding":null}`, fp)},
		{"/entitlements/plans", fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"plan":{"id":"review_paid","name":"Paid","rights":["skill_registry"]}} {}`, fp)},
		{"/entitlements/teams", fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"binding":{"team_id":"platform","plan_id":"review_paid","disabled":null}}`, fp)},
		{"/entitlements/teams", fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"binding":{"team_id":"platform","plan_id":"review_paid"},"plan":null}`, fp)},
	} {
		got := adminProviderRequest(f.server, "PUT", "/api/v1/admin"+tc.path, f.cookie, f.csrf, tc.body)
		if got.Code != 400 {
			t.Errorf("ambiguous %s body accepted or wrong validation stage: %d", tc.path, got.Code)
		}
	}
	// Neither a rejected malformed grant nor its version may be persisted.
	got := adminGet(f.server, "/api/v1/admin/entitlements", f.cookie)
	if got.Code != 200 || strings.Contains(got.Body.String(), `"source":"console"`) {
		t.Fatalf("malformed body changed plan/binding state: %d", got.Code)
	}
	for i, rights := range []string{"", `,"rights":null`, `,"rights":[]`} {
		body := fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"plan":{"id":"review_empty_%d","name":"No grant"%s}}`, fp, i, rights)
		if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/plans", f.cookie, f.csrf, body); got.Code != 204 {
			t.Fatal("legacy empty-deny rights rejected", got.Code)
		}
	}
}
