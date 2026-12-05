package config

import (
	"strings"
	"testing"
)

// Decided: pending by default, allowlist required, never a
// role or team from the identity provider, OIDC and SAML.
func TestJITPolicyDefaultsAndAllowlist(t *testing.T) {
	e := JITProvisioning{AllowedEmailDomains: []string{"example.com"}}.Effective()
	if e.MaxPending != 1000 {
		t.Fatal("pending cap default", e.MaxPending)
	}
	if e.RequireApproval == nil || !*e.RequireApproval || e.OIDCGroupsClaim != "groups" || e.SAMLEmailAttribute != "email" || e.SAMLGroupsAttribute != "groups" {
		t.Fatal("defaults", e)
	}
	j := JITProvisioning{AllowedEmailDomains: []string{"example.com"}, AllowedGroups: []string{"/gateway-users"}}
	for _, c := range []struct {
		email  string
		groups []string
		want   bool
	}{
		{"ana@example.com", nil, true},
		{"ANA@EXAMPLE.COM", nil, true},
		{"ana@sub.example.com", nil, false},
		{"ana@example.com.evil", nil, false},
		{"ana@\u212Aorp.example", nil, false}, // Kelvin sign: never folded onto "korp.example"
		{"ana@exam\u0131ple.com", nil, false},
		{"example.com", nil, false},
		{"@example.com", nil, false},
		{"", []string{"/gateway-users"}, true},
		{"", []string{"/Gateway-Users"}, false},
		{"bob@other.org", []string{"/other"}, false},
		{"", nil, false},
	} {
		if got := j.Admits(c.email, c.groups); got != c.want {
			t.Fatal(c.email, c.groups, got)
		}
	}
	if (JITProvisioning{AllowedEmailDomains: []string{"korp.example"}}).Admits("x@\u212Aorp.example", nil) {
		t.Fatal("Unicode case folding reached an ASCII domain")
	}
	clone := CloneJIT(&j)
	clone.AllowedGroups[0] = "changed"
	if j.AllowedGroups[0] != "/gateway-users" {
		t.Fatal("clone shares its lists")
	}
}

func TestJITValidation(t *testing.T) {
	t.Setenv("JIT_TEST_DB", "postgres://unopened.invalid/gateway")
	base := func() *Config {
		return &Config{Features: map[string]bool{"federated_jit": true, "console_users": true, "granular_rbac": true, "team_scoped_console": true, "oidc_login": true}, Storage: Storage{DatabaseURLEnv: "JIT_TEST_DB"}, Admin: Admin{JIT: &JITProvisioning{AllowedEmailDomains: []string{"example.com"}}}}
	}
	if err := base().ValidateJIT(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Config){
		"no allowlist":          func(c *Config) { c.Admin.JIT.AllowedEmailDomains = nil },
		"no policy":             func(c *Config) { c.Admin.JIT = nil },
		"oversized OIDC issuer": func(c *Config) { c.Admin.OIDC = &OIDC{IssuerURL: "https://idp.example/" + strings.Repeat("x", 2048)} },
		"no federated login":    func(c *Config) { c.Features["oidc_login"] = false },
		"no granular rbac":      func(c *Config) { c.Features["granular_rbac"] = false },
		"no team console":       func(c *Config) { c.Features["team_scoped_console"] = false },
		"verified = e-mail":     func(c *Config) { c.Admin.JIT.SAMLEmailVerifiedAttribute = "email" },
		"pending cap too low":   func(c *Config) { c.Admin.JIT.MaxPending = -1 },
		"pending cap too high":  func(c *Config) { c.Admin.JIT.MaxPending = 100001 },
		"no database":           func(c *Config) { c.Storage.DatabaseURLEnv = "JIT_TEST_MISSING_DB" },
		"uppercase domain":      func(c *Config) { c.Admin.JIT.AllowedEmailDomains = []string{"Example.com"} },
		"wildcard domain":       func(c *Config) { c.Admin.JIT.AllowedEmailDomains = []string{"*.example.com"} },
		"duplicate domain":      func(c *Config) { c.Admin.JIT.AllowedEmailDomains = []string{"example.com", "example.com"} },
		"control in group":      func(c *Config) { c.Admin.JIT.AllowedGroups = []string{"a\nb"} },
		"reserved claim":        func(c *Config) { c.Admin.JIT.OIDCGroupsClaim = "email" },
		"same SAML attributes":  func(c *Config) { c.Admin.JIT.SAMLEmailAttribute, c.Admin.JIT.SAMLGroupsAttribute = "mail", "mail" },
		"too many groups":       func(c *Config) { c.Admin.JIT.AllowedGroups = make([]string, 51) },
	} {
		c := base()
		mutate(c)
		if err := c.ValidateJIT(); err == nil {
			t.Fatal("accepted:", name)
		}
	}
	c := base()
	c.Features["oidc_login"], c.Features["saml_login"] = false, true
	if err := c.ValidateJIT(); err != nil {
		t.Fatal("SAML alone", err)
	}
	c = base()
	c.Storage.DatabaseURLEnv = "JIT_TEST_MISSING_DB"
	if err := c.ValidateJIT(); err == nil || !strings.Contains(err.Error(), "PostgreSQL is required") {
		t.Fatal("database message", err)
	}
}

// With JIT a first login creates the binding, so OIDC no longer needs a
// static subject map; without JIT (or SCIM) an empty map stays refused.
func TestOIDCSubjectMapMayBeEmptyOnlyWithJIT(t *testing.T) {
	t.Setenv("JIT_OIDC_SECRET", "synthetic")
	c := &Config{Features: map[string]bool{"oidc_login": true, "ui": true, "console_users": true}, Admin: Admin{SessionKeyEnv: "X", OIDC: &OIDC{Label: "SSO", IssuerURL: "https://idp.example.com/realms/corp", ClientID: "gateway", ClientSecretEnv: "JIT_OIDC_SECRET", RedirectURL: "https://gateway.example.com/api/v1/admin/auth/oidc/callback", SubjectUsers: map[string]string{}}}}
	if err := c.validateOIDC(); err == nil || !strings.Contains(err.Error(), "subject mappings") {
		t.Fatal("empty map accepted without JIT", err)
	}
	c.Features["federated_jit"] = true
	if err := c.validateOIDC(); err != nil {
		t.Fatal("empty map refused with JIT", err)
	}
}

// The new persistence bound applies only to active OIDC JIT, leaving static
// OIDC configuration unchanged when first-login provisioning is disabled.
func TestJITOIDCIssuerCapacity(t *testing.T) {
	t.Setenv("JIT_ISSUER_DB", "postgres://unopened.invalid/gateway")
	for _, tc := range []struct {
		size      int
		enabled   bool
		wantError bool
	}{
		{2048, true, false}, {2049, true, true}, {2049, false, false},
	} {
		c := &Config{
			Features: map[string]bool{"federated_jit": tc.enabled, "oidc_login": true, "console_users": true, "granular_rbac": true, "team_scoped_console": true},
			Storage:  Storage{DatabaseURLEnv: "JIT_ISSUER_DB"},
			Admin:    Admin{JIT: &JITProvisioning{AllowedGroups: []string{"gateway-users"}}, OIDC: &OIDC{IssuerURL: "https://idp.example/" + strings.Repeat("x", tc.size-len("https://idp.example/"))}},
		}
		if err := c.ValidateJIT(); (err != nil) != tc.wantError {
			t.Fatal("issuer boundary", tc.size, tc.enabled, err)
		}
	}
}
