package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func aliasConfig(t *testing.T) *Config {
	t.Helper()
	c := extensionConfig(t)
	c.Features["model_aliases"] = true
	c.Models = append(c.Models, Model{ID: "chat-legacy", AliasOf: "chat-default"})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestModelAliasYAMLAndAPIShapesValidate(t *testing.T) {
	c := extensionConfig(t)
	var m Model
	if err := yaml.Unmarshal([]byte("id: chat-legacy\nalias_of: chat-default\n"), &m); err != nil {
		t.Fatal(err)
	}
	c.Models = append(c.Models, m)
	// Validated with the flag off, so a latent declaration is checked too.
	if err := c.Validate(); err != nil {
		t.Fatal("YAML alias:", err)
	}
	// The console sends targets: [] and capabilities: [] for an alias.
	var fromAPI Model
	if err := json.Unmarshal([]byte(`{"id":"chat-legacy","alias_of":"chat-default","targets":[],"capabilities":[],"disabled":false}`), &fromAPI); err != nil {
		t.Fatal(err)
	}
	c.Models[len(c.Models)-1] = fromAPI
	if err := c.Validate(); err != nil {
		t.Fatal("API alias:", err)
	}
}

func TestModelAliasValidationRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"unknown target": {func(c *Config) { c.Models = append(c.Models, Model{ID: "a", AliasOf: "missing"}) }, "unknown model"},
		"self":           {func(c *Config) { c.Models = append(c.Models, Model{ID: "a", AliasOf: "a"}) }, "itself"},
		"chain": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default"}, Model{ID: "b", AliasOf: "a"})
		}, "itself an alias"},
		"cycle": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "b"}, Model{ID: "b", AliasOf: "a"})
		}, "itself an alias"},
		"id collision": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "second", Targets: []Target{{Provider: "openai", Model: "gpt-4o"}}}, Model{ID: "chat-default", AliasOf: "second"})
		}, "duplicate model"},
		"alias collision": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default"}, Model{ID: "a", AliasOf: "chat-default"})
		}, "duplicate model"},
		"own targets": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default", Targets: []Target{{Provider: "openai", Model: "gpt-4o-mini"}}})
		}, "declares only"},
		"own capabilities": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default", Capabilities: []string{"chat"}})
		}, "declares only"},
		"own retry": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default", Retry: &RetryPolicy{MaxAttempts: 2, InitialBackoff: "100ms", MaxBackoff: "1s"}})
		}, "declares only"},
		"own fallback": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default", ContextWindowFallback: "chat-default"})
		}, "declares only"},
		"own hub": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default", Hub: &ModelHubPublication{}})
		}, "declares only"},
		"wildcard": {func(c *Config) { c.Models = append(c.Models, Model{ID: "x/*", AliasOf: "chat-default"}) }, "wildcard"},
		"wildcard canonical": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x/*", Targets: []Target{{Provider: "openai", Model: "*"}}}, Model{ID: "a", AliasOf: "x/*"})
		}, "wildcard model"},
		"group id": {func(c *Config) { c.Models = append(c.Models, Model{ID: "group:x", AliasOf: "chat-default"}) }, "group"},
		"fallback to alias": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default"})
			c.Models[0].ContextWindowFallback = "a"
		}, "name its canonical model"},
		"guardrail on alias": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default"})
			c.Guardrails = []Guardrail{{ID: "g", Name: "g", Mode: "block", Detectors: []string{"email"}, Models: []string{"a"}}}
		}, "canonical model"},
		"guardrail policy on alias": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default"})
			c.GuardrailPolicies = []GuardrailPolicy{{ID: "p", Name: "p", Guardrails: []string{}, Models: []string{"a"}}}
		}, "canonical model"},
		"model quota on alias": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "a", AliasOf: "chat-default"})
			c.Quotas.Policies = []QuotaPolicy{{ID: "model_limit", Subject: "model", SubjectID: "a", TPM: 10}}
		}, "canonical model"},
	} {
		t.Run(name, func(t *testing.T) {
			c := extensionConfig(t)
			tc.mutate(c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestModelAliasResolution(t *testing.T) {
	c := aliasConfig(t)
	m, ok := c.ResolveModel("chat-legacy")
	if !ok || m == nil || m.ID != "chat-default" || len(m.Targets) != 1 {
		t.Fatalf("alias must resolve to the canonical model itself, got %+v", m)
	}
	if m != &c.Models[0] {
		t.Fatal("alias must share the canonical model, not a copy")
	}
	served, ok := c.ServedModel(c.Models[len(c.Models)-1])
	if !ok || served.ID != "chat-legacy" || served.AliasOf != "" || !served.Supports("chat") || len(served.Targets) != 1 || served.Hub != nil {
		t.Fatalf("listing shape: %+v", served)
	}
	// A disabled alias or a disabled canonical model serves nothing.
	c.Models[len(c.Models)-1].Disabled = true
	if m, _ := c.ResolveModel("chat-legacy"); m != nil {
		t.Fatal("disabled alias resolved")
	}
	c.Models[len(c.Models)-1].Disabled = false
	c.Models[0].Disabled = true
	if m, _ := c.ResolveModel("chat-legacy"); m == nil || !m.Disabled {
		t.Fatal("a disabled canonical model must stay visible as disabled through its alias")
	}
	c.Models[0].Disabled = false
	// With the flag off the alias resolves to nothing, like an unknown name.
	c.Features["model_aliases"] = false
	if m, ok := c.ResolveModel("chat-legacy"); m != nil || ok {
		t.Fatal("alias resolved with model_aliases off")
	}
	if _, ok := c.ServedModel(c.Models[len(c.Models)-1]); ok {
		t.Fatal("alias listed with model_aliases off")
	}
	// Configuration references never resolve through an alias.
	if m, ok := c.resolveDeclaredModel("chat-legacy"); m != nil || ok {
		t.Fatal("declared resolution must not follow an alias")
	}
}

func TestModelAliasScopeExpansion(t *testing.T) {
	c := aliasConfig(t)
	for name, tc := range map[string]struct {
		list, want []string
	}{
		"canonical grants alias":  {[]string{"chat-default"}, []string{"chat-default", "chat-legacy"}},
		"alias grants only alias": {[]string{"chat-legacy"}, []string{"chat-legacy"}},
		"star":                    {[]string{"*"}, []string{"*", "chat-legacy"}},
		"unrelated":               {[]string{"other"}, []string{"other"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := c.ExpandModels(tc.list); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			if !c.ExpandsModels(tc.list) {
				t.Fatal("expansion must run while an alias is active")
			}
		})
	}
	// An access group that lists the canonical model grants the alias too.
	c.Features["access_groups"] = true
	c.AccessGroups = []AccessGroup{{ID: "chat", Name: "Chat", Models: []string{"chat-default"}}}
	if got := c.ExpandModels([]string{"group:chat"}); !slices.Equal(got, []string{"chat-default", "chat-legacy"}) {
		t.Fatalf("group expansion: %v", got)
	}
	// Flag off: nothing is added, and plain lists skip expansion entirely.
	c.Features["model_aliases"] = false
	if got := c.ExpandModels([]string{"chat-default"}); !slices.Equal(got, []string{"chat-default"}) {
		t.Fatalf("flag off: %v", got)
	}
	if c.ExpandsModels([]string{"chat-default"}) {
		t.Fatal("flag off must not force expansion")
	}
}

func TestModelAliasValidationMessagesAndLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*Config)
		want   string
	}{
		// A duplicate canonical ID before the alias is reported as a
		// duplicate, not as a chain through the later entry.
		"duplicate canonical": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "chat-default", AliasOf: "chat-default"}, Model{ID: "a", AliasOf: "chat-default"})
		}, "duplicate model"},
		"long id": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: strings.Repeat("a", 201), AliasOf: "chat-default"})
		}, "longer than 200"},
	} {
		t.Run(name, func(t *testing.T) {
			c := extensionConfig(t)
			tc.mutate(c)
			if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	c := extensionConfig(t)
	c.Models = append(c.Models, Model{ID: strings.Repeat("a", 200), AliasOf: "chat-default"})
	if err := c.Validate(); err != nil {
		t.Fatal("200 characters must be accepted:", err)
	}
}

// A ceiling that grants only an alias of an auto-routing model still
// reaches it, so the helper-gap check must see it.
func TestModelAliasRoutingHelperGap(t *testing.T) {
	c := &Config{Features: map[string]bool{"model_aliases": true}, Models: []Model{
		{ID: "auto", AutoRoute: &AutoRoute{EmbeddingModel: "embed"}},
		{ID: "auto-legacy", AliasOf: "auto"},
		{ID: "embed", Capabilities: []string{"embeddings"}},
	}}
	if err := c.RoutingHelperGap([]string{"auto-legacy"}, nil); err == nil || !strings.Contains(err.Error(), "embedding") {
		t.Fatal("alias-only ceiling without the embedding alias accepted", err)
	}
	if err := c.RoutingHelperGap([]string{"auto-legacy", "embed"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestModelAliasHasNoCapabilityOfItsOwn(t *testing.T) {
	m := Model{ID: "a", AliasOf: "b"}
	for _, capability := range []string{"chat", "embeddings", "responses"} {
		if m.Supports(capability) {
			t.Fatalf("alias entry supports %s", capability)
		}
	}
}
