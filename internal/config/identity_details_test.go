package config

import "testing"

func TestIdentityDetailsOptInRuntimeAndDependency(t *testing.T) {
	c := extensionConfig(t)
	if c.Features["identity_details"] || !KnownFeature("identity_details") || !RuntimeMutableFeature("identity_details") {
		t.Fatal("detail must be opt-in runtime")
	}
	c.Features["identity_details"] = true
	if c.Validate() == nil {
		t.Fatal("detail without inventory")
	}
	c.Features["identity_inventory"] = true
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
}
