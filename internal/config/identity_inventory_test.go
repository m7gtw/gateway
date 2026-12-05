package config

import "testing"

func TestIdentityInventoryRequiresAllAuthorityAndConsoleDependencies(t *testing.T) {
	c := extensionConfig(t)
	if c.Features["identity_inventory"] || !KnownFeature("identity_inventory") || !RuntimeMutableFeature("identity_inventory") {
		t.Fatal("inventory must be opt-in and runtime mutable")
	}
	c.Features["identity_inventory"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, dependency := range []string{"ui", "identity_management", "team_management", "console_users"} {
		c := extensionConfig(t)
		c.Features["identity_inventory"] = true
		c.Features[dependency] = false
		if err := c.Validate(); err == nil {
			t.Fatalf("accepted missing %s", dependency)
		}
	}
}
