package config

import "testing"

func TestIdentityInventoryRequiresAllAuthorityAndConsoleDependencies(t *testing.T) {
	c := extensionConfig(t)
	if !c.FeatureOn("identity_inventory") || !KnownFeature("identity_inventory") || !RuntimeMutableFeature("identity_inventory") {
		t.Fatal("inventory must default on and be runtime mutable")
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	assertRequiredFeatureEdges(t, "identity_inventory", "ui", "identity_management", "team_management", "console_users")
}
