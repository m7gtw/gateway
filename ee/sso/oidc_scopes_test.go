package sso

import (
	"slices"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The legacy provider's request: admin.oidc.scopes when set, openid alone
// when not, as before the setting; email is added once for a JIT that
// admits by e-mail domain, never twice. The scopes are part of the client's
// fingerprint, so changing them starts a new runtime and ends the sessions
// of the old one, while an unconfigured provider keeps its fingerprint.
func TestOIDCScopesRequestAndFingerprint(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}, Admin: config.Admin{OIDC: &config.OIDC{IssuerURL: "https://idp.example", ClientID: "gateway"}}}
	legacy := oidcConfigFingerprint(c)
	if got := oidcScopes(c); !slices.Equal(got, []string{"openid"}) || legacy != oidcFingerprint(c.Admin.OIDC) {
		t.Fatal("the default request changed", got)
	}
	c.Features["federated_jit"] = true
	c.Admin.JIT = &config.JITProvisioning{AllowedEmailDomains: []string{"example.com"}}
	if got := oidcScopes(c); !slices.Equal(got, []string{"openid", "email"}) {
		t.Fatal("JIT by e-mail domain", got)
	}
	c.Admin.OIDC.Scopes = []string{"openid", "profile", "email", "groups"}
	if got := oidcScopes(c); !slices.Equal(got, []string{"openid", "profile", "email", "groups"}) {
		t.Fatal("configured with email", got)
	}
	c.Admin.OIDC.Scopes = []string{"openid", "groups"}
	got := oidcScopes(c)
	if !slices.Equal(got, []string{"openid", "groups", "email"}) {
		t.Fatal("configured without email under JIT", got)
	}
	if c.Admin.OIDC.Scopes[len(c.Admin.OIDC.Scopes)-1] != "groups" || len(c.Admin.OIDC.Scopes) != 2 {
		t.Fatal("the request wrote into the configured list")
	}
	c.Features["federated_jit"] = false
	scoped := oidcConfigFingerprint(c)
	c.Admin.OIDC.Scopes = []string{"openid", "profile"}
	if scoped == legacy || oidcConfigFingerprint(c) == scoped {
		t.Fatal("scopes are not part of the client fingerprint")
	}
	c.Admin.OIDC.Scopes = []string{"openid"}
	if oidcConfigFingerprint(c) != legacy {
		t.Fatal("openid alone, written out, changed the fingerprint")
	}
}
