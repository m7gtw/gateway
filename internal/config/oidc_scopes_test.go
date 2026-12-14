package config

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The scope list is bounded by RFC 6749's scope-token syntax, a count and a
// length, names openid, and refuses duplicates; empty keeps the request of
// every earlier release, openid alone.
func TestOIDCScopesBounds(t *testing.T) {
	for _, good := range [][]string{nil, {}, {"openid"}, {"openid", "profile", "email", "groups"}, {"offline_access", "openid", "https://graph.example/.default"}} {
		if err := ValidateOIDCScopes(good); err != nil {
			t.Errorf("%q refused: %v", good, err)
		}
	}
	many := []string{"openid"}
	for i := 1; i <= MaxOIDCScopes; i++ {
		many = append(many, "s"+strconv.Itoa(i))
	}
	for name, bad := range map[string][]string{
		"no openid":      {"profile", "groups"},
		"duplicate":      {"openid", "groups", "groups"},
		"space":          {"openid", "two words"},
		"quote":          {"openid", `a"b`},
		"backslash":      {"openid", `a\b`},
		"control":        {"openid", "a\tb"},
		"non-ASCII":      {"openid", "grüppen"},
		"empty":          {"openid", ""},
		"too long":       {"openid", strings.Repeat("x", OIDCScopeMaxBytes+1)},
		"too many":       many,
		"openid as case": {"OpenID"},
	} {
		if ValidateOIDCScopes(bad) == nil {
			t.Errorf("%s: %q accepted", name, bad)
		}
	}
	if ValidateOIDCScopes(many[:MaxOIDCScopes]) != nil {
		t.Error("the largest list refused")
	}
	if got := (OIDC{}).RequestedScopes(); !slices.Equal(got, []string{"openid"}) {
		t.Fatal("default request", got)
	}
	o := OIDC{Scopes: []string{"openid", "groups"}}
	got := o.RequestedScopes()
	got[1] = "changed"
	if o.Scopes[1] != "groups" {
		t.Fatal("the requested scopes share the configured list")
	}
}

// admin.oidc.scopes is read from YAML and validated with the block; a named
// provider carries its list in its policy, which the API edits, while a
// provider without one writes no scopes member, so the stored base and its
// fingerprint stay what a release before the setting wrote.
func TestOIDCScopesYAMLAndNamedPolicy(t *testing.T) {
	var a Admin
	if err := yaml.Unmarshal([]byte("oidc:\n  label: Dex\n  scopes: [openid, profile, email, groups]\n"), &a); err != nil || !slices.Equal(a.OIDC.Scopes, []string{"openid", "profile", "email", "groups"}) {
		t.Fatal("admin.oidc.scopes", a.OIDC, err)
	}
	c := oidcTestConfig(t)
	c.Admin.OIDC.Scopes = []string{"groups"}
	if c.validateOIDC() == nil {
		t.Fatal("admin.oidc.scopes without openid accepted")
	}
	c.Admin.OIDC.Scopes = []string{"openid", "groups"}
	if err := c.validateOIDC(); err != nil {
		t.Fatal(err)
	}

	p := namedOIDCConfig(t).Admin.OIDCProviders[0]
	before := NamedOIDCProvidersFingerprint([]NamedOIDCProvider{p})
	security := NamedOIDCSecurityFingerprint(p)
	for _, v := range []any{p, p.Policy()} {
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), "scopes") {
			t.Fatalf("a provider without scopes writes them: %s", raw)
		}
	}
	scoped := p.WithPolicy(func() OIDCProviderPolicy {
		v := p.Policy()
		v.Scopes = []string{"openid", "groups"}
		return v
	}())
	if !slices.Equal(scoped.RequestedScopes(), []string{"openid", "groups"}) || NamedOIDCSecurityFingerprint(scoped) == security || NamedOIDCProvidersFingerprint([]NamedOIDCProvider{scoped}) == before {
		t.Fatal("a scope change is not a security change of the provider")
	}
	raw, _ := json.Marshal(scoped)
	var round NamedOIDCProvider
	if err := json.Unmarshal(raw, &round); err != nil || !slices.Equal(round.Scopes, scoped.Scopes) {
		t.Fatal("stored provider round trip", err)
	}
	var fromYAML NamedOIDCProvider
	if err := yaml.Unmarshal(raw, &fromYAML); err != nil || !slices.Equal(fromYAML.Scopes, scoped.Scopes) {
		t.Fatal("YAML provider", err)
	}
	policy, _ := json.Marshal(scoped.Policy())
	var v OIDCProviderPolicy
	if err := json.Unmarshal(policy, &v); err != nil || !slices.Equal(v.Scopes, scoped.Scopes) {
		t.Fatal("policy round trip", err)
	}
	for _, bad := range []string{`"scopes":null`, `"scopes":["groups"]`, `"scopes":["openid","openid"]`, `"scopes":"openid"`} {
		body := strings.Replace(string(policy), `"scopes":["openid","groups"]`, bad, 1)
		if json.Unmarshal([]byte(body), &v) == nil {
			t.Fatal("policy accepted", bad)
		}
	}
	// An empty list is the default: stored, it is no list at all.
	empty := strings.Replace(string(policy), `"scopes":["openid","groups"]`, `"scopes":[]`, 1)
	if err := json.Unmarshal([]byte(empty), &v); err != nil || v.Scopes != nil {
		t.Fatal("empty scopes", v.Scopes, err)
	}
	if limits := OIDCProviderLimits(); limits.MaxScopes != MaxOIDCScopes || limits.ScopeMaxBytes != OIDCScopeMaxBytes {
		t.Fatal("limits", limits)
	}
}
