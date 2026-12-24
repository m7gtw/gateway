package config

import "testing"

func TestSkillEntitlementsDefaultAndRuntimeDependencies(t *testing.T) {
	c := extensionConfig(t)
	if !c.FeatureRequested("skill_entitlements") || !KnownFeature("skill_entitlements") || !RuntimeMutableFeature("skill_entitlements") {
		t.Fatal("skill entitlement ceiling must default on and be runtime mutable")
	}
	assertRequiredFeatureEdges(t, "skill_entitlements", "skill_registry", "plan_entitlements")
}
func TestSkillRegistryPlanRightIsFiniteAndDoesNotGrantLegacyPlans(t *testing.T) {
	for _, rights := range [][]string{{}, {"skill_registry"}, {"prompt_scoped_read", "skill_registry", "exact_cache", "mcp_execution"}} {
		if e := (EntitlementPlan{ID: "test", Name: "Test", Rights: rights}).Validate(); e != nil {
			t.Fatal(rights, e)
		}
	}
	for _, rights := range [][]string{{"skill_registry", "skill_registry"}, {"skills:read"}, {"skill_management"}, {"*"}} {
		if (EntitlementPlan{ID: "test", Name: "Test", Rights: rights}).Validate() == nil {
			t.Fatal("accepted unknown or duplicate right", rights)
		}
	}
	found := false
	for _, right := range EntitlementRights() {
		found = found || right == "skill_registry"
	}
	if !found {
		t.Fatal("right missing from public finite catalog")
	}
}
