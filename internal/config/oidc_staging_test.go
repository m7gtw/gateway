package config

import (
	"fmt"
	"testing"
)

func validateNamedOIDCProfileFamily(c *Config) error {
	for _, check := range []func() error{c.ValidateNamedOIDCProviders, c.validateOIDC, c.ValidateOIDCGroups, c.ValidateOIDCLogout} {
		if e := check(); e != nil {
			return e
		}
	}
	return nil
}
func TestNamedOIDCDeclaredTrustCanStageRuntimeFlagsIndependently(t *testing.T) {
	t.Setenv("NAMED_STAGING_DB", "postgres://synthetic-unused-database")
	for _, runtime := range []bool{false, true} {
		for _, groups := range []bool{false, true} {
			for _, logout := range []bool{false, true} {
				t.Run(fmt.Sprintf("runtime_%t_groups_%t_logout_%t", runtime, groups, logout), func(t *testing.T) {
					c := namedOIDCConfig(t)
					c.Storage.DatabaseURLEnv = "NAMED_STAGING_DB"
					c.Features["oidc_providers"], c.Features["oidc_group_policy"], c.Features["oidc_backchannel_logout"] = runtime, groups, logout
					if groups {
						c.Admin.OIDCProviders[0].GroupPolicy = &OIDCGroupPolicy{Claim: "groups", Match: "all", RequiredGroups: []string{"engineering"}}
					}
					if e := validateNamedOIDCProfileFamily(c); e != nil {
						t.Fatal("declared named trust could not stage/activate", e)
					}
					c.Features["oidc_providers"] = false
					if e := validateNamedOIDCProfileFamily(c); e != nil {
						t.Fatal("child-off transition rejected declared trust", e)
					}
				})
			}
		}
	}
	c := namedOIDCConfig(t)
	c.Features["oidc_providers"] = false
	c.Features["oidc_group_policy"] = true
	if e := validateNamedOIDCProfileFamily(c); e != nil {
		t.Fatal("staged group profile rejected before runtime enable", e)
	}
	c.Features["oidc_providers"] = true
	if e := validateNamedOIDCProfileFamily(c); e == nil {
		t.Fatal("runtime enable bypassed required named group policy")
	}
}
func TestNamedOIDCStagingKeepsMissingTrustAndFoundationDenials(t *testing.T) {
	t.Setenv("NAMED_STAGING_DB", "postgres://synthetic-unused-database")
	for _, runtime := range []bool{false, true} {
		c := namedOIDCConfig(t)
		c.Features["oidc_providers"] = runtime
		c.Features["oidc_group_policy"], c.Features["oidc_backchannel_logout"] = true, true
		c.Storage.DatabaseURLEnv = "NAMED_STAGING_DB"
		c.Admin.OIDCProviders = nil
		if c.validateOIDC() == nil || c.ValidateOIDCGroups() == nil || c.ValidateOIDCLogout() == nil {
			t.Fatal("nil legacy and absent named declaration bypassed validation")
		}
	}
	for _, flag := range []string{"oidc_login", "ui", "console_users"} {
		c := namedOIDCConfig(t)
		c.Storage.DatabaseURLEnv = "NAMED_STAGING_DB"
		c.Features["oidc_providers"] = false
		c.Features["oidc_group_policy"], c.Features["oidc_backchannel_logout"] = true, true
		c.Features[flag] = false
		if e := validateNamedOIDCProfileFamily(c); e == nil {
			t.Fatal("staging bypassed foundation", flag)
		}
	}
	c := namedOIDCConfig(t)
	c.Features["oidc_providers"] = false
	c.Features["oidc_backchannel_logout"] = true
	if e := c.ValidateOIDCLogout(); e == nil {
		t.Fatal("staging bypassed required logout storage")
	}
	legacy := oidcTestConfig(t)
	legacy.Admin.OIDCProviders = namedOIDCConfig(t).Admin.OIDCProviders
	legacy.Features["oidc_group_policy"], legacy.Features["oidc_backchannel_logout"] = true, true
	legacy.Storage.DatabaseURLEnv = "NAMED_STAGING_DB"
	if legacy.ValidateOIDCGroups() == nil || legacy.ValidateOIDCLogout() == nil {
		t.Fatal("named declarations bypassed legacy epoch/policy requirements")
	}
}
