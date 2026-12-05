package config

import "testing"

func TestEveryFlagHasAnEdition(t *testing.T) {
	if err := ValidateFeatureEditions(); err != nil {
		t.Fatal(err)
	}
	enterprise := 0
	for _, f := range FeaturePlanCatalog() {
		if f.Enterprise != (FeatureEdition(f.ID) == "enterprise") {
			t.Fatalf("%s: plan catalog says enterprise=%v, edition %q", f.ID, f.Enterprise, FeatureEdition(f.ID))
		}
		if f.Enterprise {
			enterprise++
		}
	}
	// The licence flags themselves stay free: without them nobody could
	// enter a key.
	for _, id := range []string{"enterprise_license", "enterprise_trial", "license_management", "usage_valuation", "usage_analytics", "durable_usage", "stream_usage"} {
		if FeatureEdition(id) != "community" {
			t.Fatalf("%s must be community, got %q", id, FeatureEdition(id))
		}
	}
	if enterprise == 0 {
		t.Fatal("no enterprise flag")
	}
}
