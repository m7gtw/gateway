package config

import "testing"

func oidcTestConfig(t *testing.T) *Config {
	t.Helper()
	t.Setenv("OIDC_TEST_SECRET", "very-long-client-secret")
	return &Config{Features: map[string]bool{"oidc_login": true, "ui": true, "console_users": true}, Admin: Admin{OIDC: &OIDC{Label: "Corporate", IssuerURL: "https://login.example.com/realms/test", ClientID: "gateway", ClientSecretEnv: "OIDC_TEST_SECRET", RedirectURL: "https://gateway.example.com/api/v1/admin/auth/oidc/callback", SubjectUsers: map[string]string{"subject-one": "usr_0123456789abcdef0123456789abcdef"}}}}
}
func TestOIDCConfigTrustBoundary(t *testing.T) {
	c := oidcTestConfig(t)
	if err := c.validateOIDC(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*Config){"missing named users": func(c *Config) { c.Features["console_users"] = false }, "insecure issuer": func(c *Config) { c.Admin.OIDC.IssuerURL = "http://keycloak.example.com/realms/a" }, "issuer credentials": func(c *Config) { c.Admin.OIDC.IssuerURL = "https://secret@login.example.com" }, "bad callback": func(c *Config) { c.Admin.OIDC.RedirectURL = "https://gateway.example.com/ui" }, "endpoint path": func(c *Config) { c.Admin.OIDC.AllowedEndpointOrigins = []string{"https://oauth.example.com/token"} }, "email auto grant": func(c *Config) { c.Admin.OIDC.SubjectUsers = map[string]string{"email@example.com": "admin"} }, "no mapping": func(c *Config) { c.Admin.OIDC.SubjectUsers = nil }, "insecure external redirect": func(c *Config) { c.Admin.OIDC.AllowLoopbackHTTP = true; c.Admin.AllowInsecureHTTP = true }}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			c := oidcTestConfig(t)
			change(c)
			if c.validateOIDC() == nil {
				t.Fatal("accepted unsafe OIDC config")
			}
		})
	}
	c = oidcTestConfig(t)
	c.Admin.OIDC.AllowLoopbackHTTP = true
	c.Admin.AllowInsecureHTTP = true
	c.Admin.OIDC.IssuerURL = "http://127.0.0.1:8180/realms/test"
	c.Admin.OIDC.RedirectURL = "http://localhost:8080/api/v1/admin/auth/oidc/callback"
	if err := c.validateOIDC(); err != nil {
		t.Fatal(err)
	}
	if RuntimeMutableFeature("oidc_login") {
		t.Fatal("OIDC must remain boot-only")
	}
}

func TestOIDCPostLogoutRedirectStaysOnConsoleOrigin(t *testing.T) {
	c := oidcTestConfig(t)
	c.Admin.OIDC.PostLogoutRedirectURL = "https://gateway.example.com/ui/"
	if err := c.validateOIDC(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"https://evil.example/ui/", "http://gateway.example.com/ui/", "https://gateway.example.com/ui/?next=x", "javascript:alert(1)"} {
		c.Admin.OIDC.PostLogoutRedirectURL = bad
		if c.validateOIDC() == nil {
			t.Fatal("accepted", bad)
		}
	}
}

// authentik and Auth0 publish issuers ending in "/"; the exact iss comparison
// keeps that safe, so the URL is accepted as published.
func TestOIDCIssuerWithTrailingSlash(t *testing.T) {
	for _, issuer := range []string{"https://login.example.com/application/o/gateway/", "https://tenant.example.com/"} {
		c := oidcTestConfig(t)
		c.Admin.OIDC.IssuerURL = issuer
		if err := c.validateOIDC(); err != nil {
			t.Fatalf("%s: %v", issuer, err)
		}
	}
}
