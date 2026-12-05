package config

import (
	"strings"
	"testing"
)

func TestOIDCGroupPolicyValidationLatentAndBoot(t *testing.T) {
	good := func() *OIDCGroupPolicy {
		return &OIDCGroupPolicy{Claim: "groups", Match: "any", RequiredGroups: []string{"/engineering", "operators"}}
	}
	for _, change := range []func(*OIDCGroupPolicy){
		func(p *OIDCGroupPolicy) { p.Claim = "sub" }, func(p *OIDCGroupPolicy) { p.Claim = "realm_access" }, func(p *OIDCGroupPolicy) { p.Claim = "$.groups" }, func(p *OIDCGroupPolicy) { p.Match = "regex" }, func(p *OIDCGroupPolicy) { p.RequiredGroups = nil }, func(p *OIDCGroupPolicy) { p.RequiredGroups = []string{"same", "same"} }, func(p *OIDCGroupPolicy) { p.RequiredGroups = []string{"bad\nname"} }, func(p *OIDCGroupPolicy) { p.RequiredGroups = []string{strings.Repeat("a", 257)} }, func(p *OIDCGroupPolicy) { p.RequiredGroups = make([]string, 21) },
	} {
		p := good()
		change(p)
		c := &Config{Features: map[string]bool{}, Admin: Admin{OIDC: &OIDC{GroupPolicy: p}}}
		if c.ValidateOIDCGroups() == nil {
			t.Fatal("invalid latent policy accepted")
		}
	}
	c := &Config{Features: map[string]bool{"oidc_group_policy": true, "oidc_login": true}, Admin: Admin{OIDC: &OIDC{GroupPolicy: good(), SessionEpoch: "groups-v1"}}}
	if err := c.ValidateOIDCGroups(); err != nil {
		t.Fatal(err)
	}
	if RuntimeMutableFeature("oidc_group_policy") {
		t.Fatal("group trust is not a runtime toggle")
	}
	for _, change := range []func(*Config){func(c *Config) { c.Admin.OIDC.SessionEpoch = "" }, func(c *Config) { c.Features["oidc_login"] = false }, func(c *Config) { c.Admin.OIDC.GroupPolicy = nil }} {
		v := &Config{Features: map[string]bool{"oidc_group_policy": true, "oidc_login": true}, Admin: Admin{OIDC: &OIDC{GroupPolicy: good(), SessionEpoch: "groups-v1"}}}
		change(v)
		if v.ValidateOIDCGroups() == nil {
			t.Fatal("missing active dependency accepted")
		}
	}
	copy := CloneOIDCGroupPolicy(c.Admin.OIDC.GroupPolicy)
	copy.RequiredGroups[0] = "different"
	if c.Admin.OIDC.GroupPolicy.RequiredGroups[0] != "/engineering" {
		t.Fatal("group trust clone aliases source")
	}
}

func TestBootstrapGroupMatchRequiredEvenWhenFeatureOff(t *testing.T) {
	for _, match := range []string{"any", "all", ""} {
		p := &OIDCGroupPolicy{Claim: "groups", Match: match, RequiredGroups: []string{"engineering"}}
		c := Config{Admin: Admin{OIDC: &OIDC{GroupPolicy: p}}}
		if (c.ValidateOIDCGroups() == nil) != (match != "") {
			t.Fatal("latent required match")
		}
	}
}
