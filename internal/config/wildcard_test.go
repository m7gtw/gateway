package config

import "testing"

// DeclaringModelID maps a served name to its models[] entry, whatever the
// serving flags say: per-model state is purged through it.
func TestDeclaringModelID(t *testing.T) {
	c := &Config{Features: map[string]bool{}, Models: []Model{{ID: "public"}, {ID: "public-alias", AliasOf: "public"}, {ID: "openai/*"}, {ID: "openai/gpt/*"}, {ID: "openai/exact"}}}
	for name, want := range map[string]string{
		"public": "public", "public-alias": "public", "openai/*": "openai/*", "openai/gpt-4o": "openai/*",
		"openai/gpt/4": "openai/gpt/*", "openai/exact": "openai/exact",
	} {
		if got, ok := c.DeclaringModelID(name); !ok || got != want {
			t.Fatalf("%s: %q %v, want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"nobody", "openai/../x", "other/gpt"} {
		if got, ok := c.DeclaringModelID(name); ok {
			t.Fatalf("%s resolved to %q", name, got)
		}
	}
}

func TestWildcardAliases(t *testing.T) {
	c := &Config{Models: []Model{
		{ID: "groq/*", Targets: []Target{{Provider: "groq", Model: "*"}}},
		{ID: "groq/llama-fixed", Targets: []Target{{Provider: "groq", Model: "llama-3.3-70b-versatile"}}},
		{ID: "or/meta/*", Targets: []Target{{Provider: "or", Model: "*"}}},
		{ID: "or/*", Targets: []Target{{Provider: "or", Model: "*"}}},
	}}
	m, ok := c.ResolveModel("groq/qwen/qwen3-32b")
	if !ok || m.ID != "groq/qwen/qwen3-32b" || m.Targets[0].Model != "qwen/qwen3-32b" || c.Models[0].Targets[0].Model != "*" {
		t.Fatal("resolve copies and fills the suffix", m)
	}
	if m, _ := c.ResolveModel("groq/llama-fixed"); m.Targets[0].Model != "llama-3.3-70b-versatile" {
		t.Fatal("exact alias must win")
	}
	if m, _ := c.ResolveModel("or/meta/llama"); m.Targets[0].Model != "llama" {
		t.Fatal("longest wildcard must win", m.Targets)
	}
	for _, bad := range []string{"groq/", "groq/../x", "groq/a\nb", "other/x"} {
		if _, ok := c.ResolveModel(bad); ok {
			t.Errorf("%q resolved", bad)
		}
	}
	if !AllowsModel("groq/*", "groq/x") || AllowsModel("groq/*", "groqx/y") || AllowsModel("groq/*", "groq/") || AllowsModel("groq/x", "groq/y") {
		t.Fatal("allowlist matching")
	}
}
