package config

import (
	"encoding/json"
	"go.yaml.in/yaml/v3"
	"strings"
	"testing"
)

func namedOIDCConfig(t *testing.T) *Config {
	t.Helper()
	c := oidcTestConfig(t)
	p := NamedOIDCProvider{ID: "corporate", OIDC: *c.Admin.OIDC}
	p.SessionEpoch = "v1"
	p.RedirectURL = "https://gateway.example.com/api/v1/admin/auth/oidc/corporate/callback"
	c.Admin.OIDC = nil
	c.Admin.OIDCProviders = []NamedOIDCProvider{p}
	c.Features["oidc_providers"] = true
	return c
}
func TestNamedOIDCConfigurationAndOwnedTrust(t *testing.T) {
	c := namedOIDCConfig(t)
	if e := c.ValidateNamedOIDCProviders(); e != nil {
		t.Fatal(e)
	}
	if e := c.validateOIDC(); e != nil {
		t.Fatal("named-only engine rejected", e)
	}
	for name, change := range map[string]func(*Config){"reserved": func(c *Config) { c.Admin.OIDCProviders[0].ID = "oidc" }, "path": func(c *Config) {
		c.Admin.OIDCProviders[0].RedirectURL = "https://gateway.example.com/api/v1/admin/auth/oidc/callback"
	}, "empty_identity": func(c *Config) { c.Admin.OIDCProviders[0].SubjectUsers = nil }, "empty_epoch": func(c *Config) { c.Admin.OIDCProviders[0].SessionEpoch = "" }, "duplicate": func(c *Config) { c.Admin.OIDCProviders = append(c.Admin.OIDCProviders, c.Admin.OIDCProviders[0]) }, "duplicate_client": func(c *Config) {
		p := c.Admin.OIDCProviders[0]
		p.ID = "second"
		p.RedirectURL = "https://gateway.example.com/api/v1/admin/auth/oidc/second/callback"
		c.Admin.OIDCProviders = append(c.Admin.OIDCProviders, p)
	}, "legacy_duplicate": func(c *Config) { v := c.Admin.OIDCProviders[0].OIDC; c.Admin.OIDC = &v }, "unsafe_secret_reference": func(c *Config) { c.Admin.OIDCProviders[0].ClientSecretEnv = "PATH/ARBITRARY" }} {
		t.Run(name, func(t *testing.T) {
			v := namedOIDCConfig(t)
			change(v)
			if v.ValidateNamedOIDCProviders() == nil {
				t.Fatal("invalid profile admitted")
			}
		})
	}
	clone := CloneNamedOIDCProviders(c.Admin.OIDCProviders)
	clone[0].SubjectUsers["subject-one"] = "changed"
	clone[0].AllowedEndpointOrigins = append(clone[0].AllowedEndpointOrigins, "https://other.example")
	if c.Admin.OIDCProviders[0].SubjectUsers["subject-one"] == "changed" {
		t.Fatal("shared binding map")
	}
	p := c.Admin.OIDCProviders[0]
	fp := NamedOIDCSecurityFingerprint(p)
	p.Label = "Renamed"
	if NamedOIDCSecurityFingerprint(p) != fp {
		t.Fatal("label invalidates identity")
	}
	p.SessionEpoch = "v2"
	if NamedOIDCSecurityFingerprint(p) == fp {
		t.Fatal("epoch not bound")
	}
	raw, e := json.Marshal(c.Admin.OIDCProviders)
	if e != nil {
		t.Fatal(e)
	}
	var round []NamedOIDCProvider
	if e = json.Unmarshal(raw, &round); e != nil || NamedOIDCProvidersFingerprint(round) != NamedOIDCProvidersFingerprint(c.Admin.OIDCProviders) {
		t.Fatal("persisted boot context failed roundtrip", e)
	}
}
func TestNamedOIDCPolicyStrictJSONAndYAML(t *testing.T) {
	p := namedOIDCConfig(t).Admin.OIDCProviders[0]
	raw, _ := json.Marshal(p.Policy())
	for _, bad := range []string{strings.Replace(string(raw), `"disabled":false`, `"disabled":null`, 1), strings.Replace(string(raw), `"label":`, `"Label":`, 1), strings.Replace(string(raw), `"label":`, `"label":"one","label":`, 1), `null`} {
		var v OIDCProviderPolicy
		if json.Unmarshal([]byte(bad), &v) == nil {
			t.Fatal("ambiguous policy accepted")
		}
	}
	raw, _ = json.Marshal(p)
	var v NamedOIDCProvider
	if e := yaml.Unmarshal(raw, &v); e != nil {
		t.Fatal("JSON-as-YAML rejected", e)
	}
	if yaml.Unmarshal([]byte("id: true\nlabel: Corporate\n"), &v) == nil {
		t.Fatal("coerced YAML admitted")
	}
	p.Disabled = true
	p.SubjectUsers = nil
	if ValidateOIDCProviderPolicy(p.Policy()) != nil {
		t.Fatal("disabled empty staging rejected")
	}
}

func TestNamedOIDCStoredPolicyRequiresEveryAuthorityField(t *testing.T) {
	p := namedOIDCConfig(t).Admin.OIDCProviders[0].Policy()
	raw, _ := json.Marshal(p)
	for _, key := range []string{"label", "disabled", "session_epoch", "subject_users", "group_policy"} {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		delete(fields, key)
		bad, _ := json.Marshal(fields)
		var v OIDCProviderPolicy
		if json.Unmarshal(bad, &v) == nil {
			t.Fatal("incomplete persisted authority accepted", key)
		}
	}
	for _, bad := range []string{`{"label":"Policy","disabled":false,"session_epoch":"v1","subject_users":{"same":"usr_0123456789abcdef0123456789abcdef","same":"usr_ffffffffffffffffffffffffffffffff"},"group_policy":null}`, `{"label":"Policy","disabled":false,"session_epoch":"v1","subject_users":{"same":"usr_0123456789abcdef0123456789abcdef"},"group_policy":{"claim":"groups","Claim":"other","match":"all","required_groups":["one"]}}`} {
		var v OIDCProviderPolicy
		if json.Unmarshal([]byte(bad), &v) == nil {
			t.Fatal("ambiguous nested authority accepted")
		}
	}
	profile := namedOIDCConfig(t).Admin.OIDCProviders[0]
	profile.Disabled = true
	profile.SubjectUsers = nil
	raw, _ = json.Marshal(profile)
	var v NamedOIDCProvider
	if e := json.Unmarshal(raw, &v); e != nil || !v.Disabled || len(v.SubjectUsers) != 0 {
		t.Fatal("disabled empty boot staging failed roundtrip", e)
	}
}
