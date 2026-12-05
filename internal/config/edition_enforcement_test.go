package config

import "testing"

func TestSuspendEnterpriseOnlyWithoutALicence(t *testing.T) {
	mk := func() *Config {
		return &Config{Features: map[string]bool{"scim": true, "evals": true, "alert_rules": true, "usage_analytics": true, "organizations": false}}
	}
	c := mk()
	if got := suspendEnterprise(c, true, func() bool { return false }); len(got) != 2 || got[0] != "evals" || got[1] != "scim" {
		t.Fatalf("suspended %v", got)
	}
	if c.Features["scim"] || c.Features["evals"] || !c.Features["alert_rules"] || !c.Features["usage_analytics"] {
		t.Fatalf("features after suspension %v", c.Features)
	}
	c = mk()
	if got := suspendEnterprise(c, true, func() bool { return true }); got != nil || !c.Features["scim"] {
		t.Fatal("a licence keeps the Enterprise features", got)
	}
	c = mk()
	if got := suspendEnterprise(c, false, func() bool { return false }); got != nil || !c.Features["evals"] {
		t.Fatal("a build without vendor keys enforces nothing", got)
	}
}

func TestNoCommunityFlagNeedsEnterprise(t *testing.T) {
	for _, f := range FeatureCatalog {
		if FeatureEdition(f.ID) != "community" {
			continue
		}
		for _, r := range EditionDependencies(f.ID) {
			if FeatureEdition(r) == "enterprise" {
				t.Errorf("community flag %s requires enterprise flag %s: suspending it would leave an invalid configuration", f.ID, r)
			}
		}
		for _, group := range EditionAnyDependencies(f.ID) {
			all := len(group) > 0
			for _, r := range group {
				all = all && FeatureEdition(r) == "enterprise"
			}
			if all {
				t.Errorf("community flag %s needs one of %v, all enterprise", f.ID, group)
			}
		}
	}
}
