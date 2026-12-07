package config

import (
	"encoding/json"
	"go.yaml.in/yaml/v3"
	"strings"
	"testing"
)

func TestPromptDelegationStrictOwnedProfile(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `[{"team":"team-one","actions":null}]`, `[{"team":"team-one","actions":["prompts:manage"]}]`, `[{"team":"team-one","actions":[],"Team":"other"}]`, `[{"team":"team-one","team":"team-two","actions":[]}]`, `[{"team":"team-one","actions":["prompts:write","prompts:write"]}]`, `[{"team":"team-one","actions":[]},{"team":"team-one","actions":[]}]`} {
		var v PromptDelegations
		if json.Unmarshal([]byte(raw), &v) == nil {
			t.Fatal("accepted invalid authority", raw)
		}
	}
	for _, raw := range []string{"prompt_delegations: null", "prompt_delegations:\n - team: true\n   actions: []", "prompt_delegations:\n - team: team-one\n   actions: null", "prompt_delegations:\n - team: team-one\n   Team: other\n   actions: []"} {
		var doc yaml.Node
		if yaml.Unmarshal([]byte(raw), &doc) != nil {
			t.Fatal("fixture")
		}
		var c Config
		if validatePromptDelegationPresence(&doc) == nil && doc.Decode(&c) == nil {
			t.Fatal("accepted invalid YAML", raw)
		}
	}
	a := PromptDelegations{{Team: "team-two", Actions: []string{"prompts:publish", "prompts:write"}}, {Team: "team-one", Actions: []string{}}}
	if a.Validate() != nil {
		t.Fatal("valid policy")
	}
	b := a.Clone()
	b[0].Actions[0] = "prompts:delete"
	if a[0].Actions[0] != "prompts:publish" {
		t.Fatal("shared actions")
	}
	ordered := PromptDelegations{a[1], {Team: "team-two", Actions: []string{"prompts:write", "prompts:publish"}}}
	if a.Fingerprint() != ordered.Fingerprint() {
		t.Fatal("order changed semantic identity")
	}
	invalid := PromptDelegations{{Team: "team-one"}}
	if invalid.Clone().Validate() == nil {
		t.Fatal("clone normalized missing actions into authority")
	}
	var empty PromptDelegations
	if json.Unmarshal([]byte(`[]`), &empty) != nil || empty == nil {
		t.Fatal("empty explicit policy")
	}
	for _, base := range []string{"user", "team_admin"} {
		for _, a := range PromptDelegationActions() {
			if !CustomRolePermissionAllowed(base, a) {
				t.Fatal("missing restrictive fine action", base, a)
			}
		}
	}
	for _, base := range []string{"viewer", "operator", "team_viewer", "admin"} {
		for _, a := range PromptDelegationActions() {
			if CustomRolePermissionAllowed(base, a) {
				t.Fatal("widened base", base, a)
			}
		}
	}
	for _, p := range CustomRolePermissionCatalog() {
		if strings.HasPrefix(p.ID, "prompts:") && p.ID != "prompts:read" {
			if p.Kind != "prompt_action" || !p.RequiresDelegation || len(p.BaseRoles) != 2 {
				t.Fatal("wrong prompt action descriptor", p)
			}
		}
	}
}
func TestPromptDelegationFlagDependenciesAndBounds(t *testing.T) {
	c := Config{Features: map[string]bool{"prompt_scoped_publish": true}}
	if c.ValidatePromptDelegations() == nil {
		t.Fatal("publish parent absent")
	}
	c.Features = map[string]bool{"prompt_scoped_write": true}
	if c.ValidatePromptDelegations() == nil {
		t.Fatal("write foundations absent")
	}
	c.Features = map[string]bool{"prompt_delegation_management": true, "prompt_management": true, "console_users": true, "granular_rbac": true}
	if c.ValidatePromptDelegations() != nil {
		t.Fatal("staging incorrectly requires runtimewrite")
	}
	v := make(PromptDelegations, MaxPromptDelegationTeams+1)
	if v.Validate() == nil {
		t.Fatal("overbound admitted")
	}
}
