package config

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestPlanEntitlementsExplicitRightsAndLatentValidation(t *testing.T) {
	good := PlanEntitlementsConfig{Plans: []EntitlementPlan{{ID: "starter", Name: "Starter", Rights: EntitlementRights()}}, TeamBindings: []TeamPlanBinding{{TeamID: "team_platform", PlanID: "starter"}}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]PlanEntitlementsConfig{
		"unknown right":    {Plans: []EntitlementPlan{{ID: "starter", Name: "Starter", Rights: []string{"route:*"}}}},
		"duplicated right": {Plans: []EntitlementPlan{{ID: "starter", Name: "Starter", Rights: []string{"mcp_execution", "mcp_execution"}}}},
		"unknown plan":     {TeamBindings: []TeamPlanBinding{{TeamID: "team_platform", PlanID: "missing"}}},
		"duplicate plan":   {Plans: []EntitlementPlan{good.Plans[0], good.Plans[0]}},
		"duplicate team":   {Plans: good.Plans, TeamBindings: []TeamPlanBinding{good.TeamBindings[0], good.TeamBindings[0]}},
		"unsafe ID":        {Plans: []EntitlementPlan{{ID: "../../admin", Name: "Unsafe"}}},
		"control name":     {Plans: []EntitlementPlan{{ID: "starter", Name: "Starter\nAdmin"}}},
	}
	for name, candidate := range cases {
		t.Run(name, func(t *testing.T) {
			if candidate.Validate() == nil {
				t.Fatal("invalid latent entitlement accepted")
			}
		})
	}
	changed := good
	changed.Plans = []EntitlementPlan{{ID: "starter", Name: "Starter", Rights: []string{"mcp_execution"}}}
	if good.Fingerprint() == changed.Fingerprint() {
		t.Fatal("right changed without base fingerprint change")
	}
	for _, right := range []string{"admin", "route:*", "playground", "unknown", ""} {
		if ValidEntitlementRight(right) {
			t.Fatalf("unexpected right %q", right)
		}
	}
}

func TestEntityEntitlementRightsRemainExplicitOwnedCeilings(t *testing.T) {
	want := []string{"mcp_execution", "exact_cache", "prompt_scoped_read", "skill_registry"}
	got := EntitlementRights()
	for i, right := range want {
		if got[i] != right || !ValidEntitlementRight(right) {
			t.Fatal("rights changed")
		}
	}
	got[0] = "route:*"
	if EntitlementRights()[0] != "mcp_execution" || ValidEntitlementRight("route:*") {
		t.Fatal("rights alias/grant")
	}
	for _, f := range FeatureCatalog {
		expected := TenantPlanFeature(f.ID)
		if ValidEntitlementRight(f.ID) != expected {
			t.Fatal("feature became automatic plan grant", f.ID)
		}
	}
}

func TestOrganizationPlanBindingValidationAndPolicyIsolation(t *testing.T) {
	base := PlanEntitlementsConfig{Plans: []EntitlementPlan{{ID: "base", Name: "Base", Rights: EntitlementRights()}}, OrganizationBindings: []OrganizationPlanBinding{{OrganizationID: "org_default", PlanID: "base"}}}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bindings := range [][]OrganizationPlanBinding{
		{{OrganizationID: "org_default", PlanID: "missing"}},
		{{OrganizationID: "../other", PlanID: "base"}},
		{base.OrganizationBindings[0], base.OrganizationBindings[0]},
		make([]OrganizationPlanBinding, MaxEntitlementBindings+1),
	} {
		bad := base
		bad.OrganizationBindings = bindings
		if bad.Validate() == nil {
			t.Fatal("invalid organization assignment accepted")
		}
	}
	c := &Config{PlanEntitlements: base, Features: map[string]bool{"organization_plan_entitlements": true, "plan_entitlements": true, "organizations": true}}
	c.Storage.DatabaseURLEnv = "DATABASE_URL"
	if err := c.ValidatePlanEntitlements(); err != nil {
		t.Fatal(err)
	}
	policy := c.EntitlementPolicy()
	if !policy.OrganizationCeilings || c.PlanEntitlements.OrganizationCeilings || policy.Fingerprint() != base.Fingerprint() {
		t.Fatal("operational policy altered base fingerprint")
	}
	for _, dependency := range []string{"organizations", "plan_entitlements"} {
		c.Features[dependency] = false
		if c.ValidatePlanEntitlements() == nil {
			t.Fatal("missing dependency accepted", dependency)
		}
		c.Features[dependency] = true
	}
	if !RuntimeMutableFeature("organization_plan_entitlements") {
		t.Fatal("missing operational flag contract")
	}
}

func TestOrganizationBindingsKeepLegacyFingerprintWhenAbsent(t *testing.T) {
	// Fixed legacy bytes predate the organization-binding extension.
	legacy := []byte(`{"plans":null,"team_bindings":null}`)
	sum := sha256.Sum256(legacy)
	for _, list := range [][]OrganizationPlanBinding{nil, {}} {
		base := PlanEntitlementsConfig{OrganizationBindings: list, OrganizationCeilings: true}
		if base.Fingerprint() != hex.EncodeToString(sum[:]) {
			t.Fatal("legacy empty fingerprint changed")
		}
	}
}

func TestFeaturePlanCatalogIsTotalAndDoesNotSellSafety(t *testing.T) {
	if err := ValidateFeaturePlanCatalog(); err != nil {
		t.Fatal(err)
	}
	catalog := FeaturePlanCatalog()
	if len(catalog) != len(FeatureCatalog) {
		t.Fatal("missing feature scope")
	}
	for _, id := range []string{"guardrails", "budget_limits", "tpm_limits", "tag_routing", "jwt_inference", "otlp_logs", "rate_limits", "feature_plan_entitlements"} {
		if ValidEntitlementRight(id) {
			t.Fatal("operator safety became a tenant grant", id)
		}
	}
	for _, id := range []string{"chat_completions", "openai_responses", "semantic_cache", "auto_routing", "usage_analytics"} {
		if !ValidEntitlementRight(id) {
			t.Fatal("missing real tenant action", id)
		}
	}
	catalog[0].ID = "changed"
	if FeaturePlanCatalog()[0].ID == "changed" {
		t.Fatal("catalog aliases global state")
	}
	c := &Config{Features: map[string]bool{"feature_plan_entitlements": true}}
	if c.ValidatePlanEntitlements() == nil {
		t.Fatal("mode without parent accepted")
	}
	if !RuntimeMutableFeature("feature_plan_entitlements") {
		t.Fatal("feature mode not runtime mutable")
	}
}
