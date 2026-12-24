package config

import "testing"

func TestAdvisoryCostCalculatorFeatureContract(t *testing.T) {
	if !(&Config{}).FeatureOn("advisory_cost_calculator") || !KnownFeature("advisory_cost_calculator") || !RuntimeMutableFeature("advisory_cost_calculator") {
		t.Fatal("calculator flag contract")
	}
	if TenantPlanFeature("advisory_cost_calculator") || ValidateFeaturePlanCatalog() != nil {
		t.Fatal("global advisory catalog became tenant inference grant")
	}
	if ValidateEditionDependencies(map[string]bool{"advisory_cost_calculator": true}) == nil {
		t.Fatal("calculator without external catalog accepted")
	}
}
