package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// A ceiling (the team policy, then the organization) intersects the key's
// models; either side may hold a "prefix/*" entry, and the key may hold "*".
// The result is what both sides allow: the narrower entry of each pair.
func TestModelCeilingsIntersectWildcards(t *testing.T) {
	cases := []struct {
		name               string
		key, ceiling, want []string
	}{
		{"key wildcard takes the ceiling", []string{"*"}, []string{"public", "groq/*"}, []string{"public", "groq/*"}},
		{"concrete key entry under a ceiling prefix", []string{"groq/llama"}, []string{"groq/*"}, []string{"groq/llama"}},
		{"key prefix over concrete ceiling entries", []string{"groq/*"}, []string{"groq/llama", "public"}, []string{"groq/llama"}},
		{"the same prefix on both sides", []string{"groq/*"}, []string{"groq/*"}, []string{"groq/*"}},
		{"narrower key prefix under a ceiling prefix", []string{"groq/eu/*"}, []string{"groq/*"}, []string{"groq/eu/*"}},
		{"narrower ceiling prefix under a key prefix", []string{"groq/*"}, []string{"groq/eu/*"}, []string{"groq/eu/*"}},
		{"mixed", []string{"public", "groq/llama", "other/x"}, []string{"groq/*", "public"}, []string{"public", "groq/llama"}},
		{"nothing in common", []string{"public", "other/x"}, []string{"groq/*"}, []string{}},
		{"empty ceiling allows nothing", []string{"*"}, []string{}, []string{}},
		{"empty key allows nothing", []string{}, []string{"groq/*", "public"}, []string{}},
		// A stored ceiling never holds "*" (validation refuses it); the
		// intersection still treats it as "everything".
		{"ceiling wildcard takes the key", []string{"public", "groq/*"}, []string{"*"}, []string{"public", "groq/*"}},
		{"wildcard on both sides", []string{"*"}, []string{"*"}, []string{"*"}},
	}
	probes := []string{"public", "groq/llama", "groq/eu/llama", "groq/eu/x/y", "other/x", "other", "groq", "groq/", "*", "groq/*"}
	ceilings := map[string]func(*config.Key, []string) *config.Key{
		"organization": restrictKeyToOrganization,
		"team policy": func(k *config.Key, ceiling []string) *config.Key {
			return restrictKeyToTeamPolicy(k, &config.TeamPolicy{AllowedModels: ceiling, Scopes: []string{"route:chat"}})
		},
	}
	for layer, restrict := range ceilings {
		for _, tc := range cases {
			name := layer + ": " + tc.name
			k := &config.Key{ID: "k", Team: "team", AllowedModels: tc.key, Scopes: []string{"route:chat"}}
			got := restrict(k, tc.ceiling)
			if !slices.Equal(got.AllowedModels, tc.want) {
				t.Errorf("%s: got %v, want %v", name, got.AllowedModels, tc.want)
			}
			if !slices.Equal(k.AllowedModels, tc.key) || !slices.Equal(got.Scopes, k.Scopes) {
				t.Errorf("%s: the key itself or its scopes changed", name)
			}
			// Exactly what both sides allow: never wider than the ceiling
			// or the key, and nothing both allow is lost.
			ceiling := &config.Key{AllowedModels: tc.ceiling}
			for _, model := range probes {
				if allowed(got, model) != (allowed(k, model) && allowed(ceiling, model)) {
					t.Errorf("%s: %q allowed=%v, key=%v, ceiling=%v", name, model, allowed(got, model), allowed(k, model), allowed(ceiling, model))
				}
			}
		}
	}
	// No policy yet allows nothing, whatever the key names.
	if got := restrictKeyToTeamPolicy(&config.Key{AllowedModels: []string{"*", "groq/eu/*"}}, nil); len(got.AllowedModels) != 0 {
		t.Error("a key kept models without a team policy", got.AllowedModels)
	}
}

// On the request path, with two organizations: a key that names one model
// of a provider prefix its organization allows is served, and neither the
// prefix nor a key wildcard reaches past the organization's own ceiling.
func TestOrganizationWildcardCeilingPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["wildcard_aliases"] = true
		c.Models = append(c.Models, config.Model{ID: "wild/*", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "*"}}})
	})
	for org, ceiling := range map[string]string{l.acme: `["wild/*"]`, l.globex: `["public"]`} {
		name := map[string]string{l.acme: "Acme", l.globex: "Globex"}[org]
		if got := l.asAdmin("PUT", "/api/admin/organizations/"+org, `{"name":"`+name+`","allowed_models":`+ceiling+`,"version":0}`); got.Code != 200 {
			t.Fatal("ceiling", got.Code, got.Body.String())
		}
	}
	// Declared keys: only they name one model under a prefix (the console
	// takes declared model IDs and "*").
	key := func(team, id string, models ...string) string {
		token := "gw_" + id + "_token_with_enough_entropy_" + corekit.RandomHex(8)
		hash := sha256.Sum256([]byte(token))
		editLiveConfig(l.s, func(c *config.Config) {
			c.Keys = append(c.Keys, config.Key{ID: id, Principal: id + "-app", Kind: "service_account", Team: team, SHA256: hex.EncodeToString(hash[:]), AllowedModels: models, Scopes: []string{"route:chat"}})
		})
		return token
	}
	acmeOne := key(l.acmeTeam, "acme-one", "wild/small", "public")
	acmeAny := key(l.acmeTeam, "acme-any", "*")
	globexAny := key(l.globTeam, "globex-any", "*")
	globexOne := key(l.globTeam, "globex-one", "wild/small", "public")
	chat := func(token, model string) int {
		return call(l.s, "POST", "/v1/chat/completions", token, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`).Code
	}
	for _, tc := range []struct {
		what, token, model string
		want               int
	}{
		{"acme key naming one model under the prefix", acmeOne, "wild/small", 200},
		{"acme key, another model under the prefix it does not name", acmeOne, "wild/large", 403},
		{"acme key, a model outside the acme ceiling", acmeOne, "public", 403},
		{"acme wildcard key under the prefix", acmeAny, "wild/large", 200},
		{"acme wildcard key outside the acme ceiling", acmeAny, "public", 403},
		{"globex wildcard key inside the globex ceiling", globexAny, "public", 200},
		{"globex wildcard key on acme's prefix", globexAny, "wild/small", 403},
		{"globex key naming a model only acme's ceiling allows", globexOne, "wild/small", 403},
		{"globex key inside the globex ceiling", globexOne, "public", 200},
	} {
		if got := chat(tc.token, tc.model); got != tc.want {
			t.Errorf("%s: %s answered %d, want %d", tc.what, tc.model, got, tc.want)
		}
	}
}

// The team policy on the request path, two organizations: a key's narrower
// prefix or single model under a policy prefix is served, and nothing
// reaches past the policy of the key's own team.
func TestTeamPolicyWildcardCeilingPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["wildcard_aliases"], c.Features["team_policy_enforcement"] = true, true
		c.Models = append(c.Models, config.Model{ID: "wild/*", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "*"}}})
		c.TeamPolicies = append(c.TeamPolicies,
			config.TeamPolicy{Team: l.acmeTeam, AllowedModels: []string{"wild/*"}, Scopes: []string{"route:chat"}},
			config.TeamPolicy{Team: l.globTeam, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}})
	})
	key := func(team, id string, models ...string) string {
		token := "gw_" + id + "_token_with_enough_entropy_" + corekit.RandomHex(8)
		hash := sha256.Sum256([]byte(token))
		editLiveConfig(l.s, func(c *config.Config) {
			c.Keys = append(c.Keys, config.Key{ID: id, Principal: id + "-app", Kind: "service_account", Team: team, SHA256: hex.EncodeToString(hash[:]), AllowedModels: models, Scopes: []string{"route:chat"}})
		})
		return token
	}
	acmeRegion := key(l.acmeTeam, "acme-region", "wild/eu/*", "public")
	acmeOne := key(l.acmeTeam, "acme-one", "wild/small")
	globexAny := key(l.globTeam, "globex-any", "*")
	globexRegion := key(l.globTeam, "globex-region", "wild/eu/*", "public")
	for _, tc := range []struct {
		what, token, model string
		want               int
	}{
		{"acme key with a narrower prefix under the policy prefix", acmeRegion, "wild/eu/small", 200},
		{"acme key, under the policy prefix but outside its own", acmeRegion, "wild/us/small", 403},
		{"acme key, a model outside the acme policy", acmeRegion, "public", 403},
		{"acme key naming one model under the policy prefix", acmeOne, "wild/small", 200},
		{"acme key, another model under the prefix it does not name", acmeOne, "wild/large", 403},
		{"globex wildcard key inside the globex policy", globexAny, "public", 200},
		{"globex wildcard key on acme's prefix", globexAny, "wild/small", 403},
		{"globex key with a prefix only acme's policy allows", globexRegion, "wild/eu/small", 403},
		{"globex key inside the globex policy", globexRegion, "public", 200},
	} {
		got := call(l.s, "POST", "/v1/chat/completions", tc.token, `{"model":"`+tc.model+`","messages":[{"role":"user","content":"hi"}]}`)
		if got.Code != tc.want {
			t.Errorf("%s: %s answered %d, want %d: %s", tc.what, tc.model, got.Code, tc.want, got.Body.String())
		}
	}
}
