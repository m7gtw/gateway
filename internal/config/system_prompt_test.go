package config

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestSystemPromptStrictInputAndNormalization(t *testing.T) {
	valid := `{"prompt_id":"safety","owner_team":"team-a","revision":1}`
	var p SystemPromptPolicy
	if json.Unmarshal([]byte(valid), &p) != nil || p.EffectivePosition() != "replace" {
		t.Fatal("default binding rejected")
	}
	explicit := p
	explicit.Position = "replace"
	if !EqualSystemPromptPolicy(&p, &explicit) {
		t.Fatal("default is not normalized")
	}
	copy := CloneSystemPromptPolicy(&p)
	copy.OwnerTeam = "other"
	if p.OwnerTeam != "team-a" {
		t.Fatal("clone aliases binding")
	}
	for _, raw := range []string{`null`, `{}`, strings.Replace(valid, `"revision":1`, `"revision":1.0`, 1), strings.Replace(valid, `"revision":1`, `"revision":null`, 1), strings.Replace(valid, `"revision":1`, `"revision":"1"`, 1), strings.Replace(valid, `"revision":1`, `"revision":01`, 1), strings.Replace(valid, `"revision":1`, `"revision":101`, 1), strings.Replace(valid, `"prompt_id":"safety"`, `"Prompt_ID":"safety"`, 1), strings.Replace(valid, `"revision":1`, `"revision":1,"revision":2`, 1), strings.TrimSuffix(valid, "}") + `,"position":""}`, strings.TrimSuffix(valid, "}") + `,"position":null}`, strings.TrimSuffix(valid, "}") + `,"variables":{}}`} {
		if json.Unmarshal([]byte(raw), new(SystemPromptPolicy)) == nil {
			t.Fatal("ambiguous input admitted", raw)
		}
	}
	prefix := "models:\n  - id: public\n    capabilities: [chat]\n    system_prompt: "
	for _, raw := range []string{"null", "{}", "[]", "{prompt_id: safety, owner_team: team-a, revision: 1.0}", "{prompt_id: safety, owner_team: team-a, revision: 01}", "{prompt_id: safety, owner_team: team-a, revision: 0x1}", "{prompt_id: safety, owner_team: team-a, revision: true}", "{prompt_id: safety, owner_team: team-a, revision: 1, position: ''}", "{prompt_id: safety, owner_team: team-a, revision: 1, revision: 2}", "{Prompt_ID: safety, owner_team: team-a, revision: 1}"} {
		if _, err := decodeConfig([]byte(prefix+raw+"\n"), true); err == nil {
			t.Fatal("ambiguous YAML admitted", raw)
		}
	}
	c, err := decodeConfig([]byte(prefix+"{prompt_id: safety, owner_team: team-a, revision: 1}\n"), true)
	if err != nil || c.Models[0].SystemPrompt == nil {
		t.Fatal("valid YAML rejected", err)
	}
}
func TestSystemPromptProfileFallbackAndClones(t *testing.T) {
	p := &SystemPromptPolicy{PromptID: "policy", OwnerTeam: "team-a", Revision: 1}
	base := Model{ID: "a", Capabilities: []string{"chat"}, SystemPrompt: p, ContextWindowFallback: "b"}
	other := base
	other.ID = "b"
	other.ContextWindowFallback = "c"
	other.SystemPrompt = CloneSystemPromptPolicy(p)
	other.SystemPrompt.Position = "replace"
	last := other
	last.ID = "c"
	last.ContextWindowFallback = ""
	c := &Config{Models: []Model{base, other, last}}
	if c.ValidateSystemPrompts() != nil {
		t.Fatal("normalized identical closure rejected")
	}
	c.Models[2].SystemPrompt = nil
	if c.ValidateSystemPrompts() == nil {
		t.Fatal("transitive bypass admitted")
	}
	for _, caps := range [][]string{nil, {"messages"}, {"chat", "responses"}, {"embeddings"}, {"realtime"}} {
		m := base
		m.Capabilities = caps
		if ValidateModelSystemPrompt(m) == nil {
			t.Fatal("unsupported capability admitted", caps)
		}
	}
	m := base
	m.AutoRoute = &AutoRoute{}
	if ValidateModelSystemPrompt(m) == nil {
		t.Fatal("bound autorouter admitted")
	}
	c = &Config{Features: map[string]bool{"model_aliases": true}, Models: []Model{base, {ID: "alias", AliasOf: "a"}}}
	served, ok := c.ServedModel(c.Models[1])
	if !ok || served.SystemPrompt == nil {
		t.Fatal("alias loses binding")
	}
	served.SystemPrompt.PromptID = "changed"
	if base.SystemPrompt.PromptID != "policy" {
		t.Fatal("alias shares mutable binding")
	}
	c = &Config{Features: map[string]bool{"wildcard_aliases": true}, Models: []Model{{ID: "prefix/*", Capabilities: []string{"chat"}, SystemPrompt: p, Targets: []Target{{Provider: "a", Model: "*"}}}}}
	resolved, ok := c.ResolveModel("prefix/name")
	if !ok || resolved.SystemPrompt == nil {
		t.Fatal("wildcard loses policy")
	}
	resolved.SystemPrompt.PromptID = "changed"
	if p.PromptID != "policy" {
		t.Fatal("wildcard aliases mutable policy")
	}
}
func TestSystemPromptMetadataAppendOnly(t *testing.T) {
	old, next := ParameterDefinitionsV19(), ParameterDefinitionsV20()
	a, _ := json.Marshal(old.Parameters)
	b, _ := json.Marshal(next.Parameters[:len(old.Parameters)])
	if next.Version != 20 || len(next.Parameters) != 108 || !bytes.Equal(a, b) {
		t.Fatal("old metadata changed")
	}
	raw, _ := json.Marshal(next.Parameters[len(next.Parameters)-1])
	if !bytes.Contains(raw, []byte(`"default":null`)) || !bytes.Contains(raw, []byte(`"revision":{"minimum":1,"maximum":100}`)) {
		t.Fatal("finite descriptor changed")
	}
}

func TestPlaygroundSystemPromptMCPPreferences(t *testing.T) {
	const prefix = `{"prompt_id":"policy","owner_team":"platform","revision":1,"playground_mcp_servers":`
	var policy SystemPromptPolicy
	if err := json.Unmarshal([]byte(prefix+`["reference","notes"]}`), &policy); err != nil {
		t.Fatal(err)
	}
	copied := CloneSystemPromptPolicy(&policy)
	copied.PlaygroundMCPServers[0] = "other"
	if policy.PlaygroundMCPServers[0] != "reference" || EqualSystemPromptPolicy(&policy, copied) {
		t.Fatal("copy or comparison lost the MCP selection")
	}
	for _, value := range []string{`null`, `"notes"`, `["../notes"]`, `["notes","notes"]`, `[null]`} {
		if err := json.Unmarshal([]byte(prefix+value+"}"), new(SystemPromptPolicy)); err == nil {
			t.Errorf("accepted invalid Playground MCP preferences %s", value)
		}
	}
}
