package config

import "testing"

func TestIdentityDetailsDefaultRuntimeAndDependency(t *testing.T) {
	c := extensionConfig(t)
	if !c.FeatureOn("identity_details") || !KnownFeature("identity_details") || !RuntimeMutableFeature("identity_details") {
		t.Fatal("detail must default on and be runtime mutable")
	}
	c.Features["identity_inventory"] = false
	if c.Validate() == nil {
		t.Fatal("detail without inventory")
	}
	c.Features["identity_inventory"] = true
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
}
