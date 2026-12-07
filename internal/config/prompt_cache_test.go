package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// promptCacheConfig adds an Anthropic and a Bedrock provider to the shipped
// configuration, with one alias per provider.
func promptCacheConfig(t *testing.T) *Config {
	t.Helper()
	c := extensionConfig(t)
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-provider")
	t.Setenv("BEDROCK_API_KEY", "synthetic-provider")
	c.Providers = append(c.Providers,
		Provider{ID: "anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "ANTHROPIC_API_KEY"},
		Provider{ID: "bedrock", Protocol: "bedrock", BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com", APIKeyEnv: "BEDROCK_API_KEY"})
	c.Models = append(c.Models,
		Model{ID: "claude", Capabilities: []string{"chat"}, Targets: []Target{{Provider: "anthropic", Model: "claude-haiku-5-5"}}},
		Model{ID: "claude-aws", Capabilities: []string{"chat"}, Targets: []Target{{Provider: "bedrock", Model: "us.anthropic.claude-haiku-4-5-20251001-v1:0"}}})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPromptCacheYAMLAndAPIShapesValidate(t *testing.T) {
	c := promptCacheConfig(t)
	var target Target
	if err := yaml.Unmarshal([]byte(`
provider: anthropic
model: claude-haiku-5-5
prompt_cache:
  mode: auto
  ttl: 1h
  points: [system, tools]
  min_prefix_tokens: 2048
`), &target); err != nil {
		t.Fatal(err)
	}
	i := len(c.Models) - 2
	c.Models[i].Targets = []Target{target}
	if err := c.Validate(); err != nil {
		t.Fatal("YAML:", err)
	}
	raw, _ := json.Marshal(c.Models[i])
	if !strings.Contains(string(raw), `"prompt_cache":{"mode":"auto","ttl":"1h","points":["system","tools"],"min_prefix_tokens":2048}`) {
		t.Fatalf("API shape %s", raw)
	}
	var fromAPI Model
	if err := json.Unmarshal(raw, &fromAPI); err != nil {
		t.Fatal(err)
	}
	c.Models[i] = fromAPI
	if err := c.Validate(); err != nil {
		t.Fatal("JSON round trip:", err)
	}
	p := fromAPI.Targets[0].PromptCache
	// Points come back in prompt order; the explicit minimum wins.
	if !p.Auto() || p.EffectiveTTL() != "1h" || !reflect.DeepEqual(p.EffectivePoints(), []string{"tools", "system"}) || p.EffectiveMinPrefixTokens("claude-haiku-5-5", false) != 2048 {
		t.Fatalf("effective %+v", p)
	}
	// Defaults: off, 5m, tools + system + history, the model's minimum.
	var none *PromptCache
	if none.Auto() || none.EffectiveTTL() != "5m" || !reflect.DeepEqual(none.EffectivePoints(), []string{"tools", "system", "history"}) || none.EffectiveMinPrefixTokens("claude-haiku-5-5", false) != 512 {
		t.Fatal("defaults")
	}
}

func TestPromptCacheValidationRefusals(t *testing.T) {
	for _, tc := range []struct {
		model          int // 0 openai alias, 1 anthropic, 2 bedrock
		cache          PromptCache
		upstream, want string
	}{
		{0, PromptCache{Mode: "auto"}, "", "applies to anthropic and bedrock targets"},
		{1, PromptCache{Mode: "always"}, "", "mode must be off or auto"},
		{1, PromptCache{Mode: "auto", TTL: "24h"}, "", "ttl must be 5m or 1h"},
		{1, PromptCache{Mode: "auto", Points: []string{"system", "messages"}}, "", "points must be tools, system, history or last_message"},
		{1, PromptCache{Mode: "auto", Points: []string{"system", "system"}}, "", "points repeats system"},
		{1, PromptCache{Mode: "auto", MinPrefixTokens: -1}, "", "min_prefix_tokens must be 0-1000000"},
		{1, PromptCache{Mode: "auto", MinPrefixTokens: 1_000_001}, "", "min_prefix_tokens must be 0-1000000"},
		{2, PromptCache{Mode: "auto"}, "amazon.nova-pro-v1:0", "auto needs a Claude model on Bedrock"},
	} {
		c := promptCacheConfig(t)
		index := map[int]int{0: 0, 1: len(c.Models) - 2, 2: len(c.Models) - 1}[tc.model]
		cache := tc.cache
		c.Models[index].Targets[0].PromptCache = &cache
		if tc.upstream != "" {
			c.Models[index].Targets[0].Model = tc.upstream
		}
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.cache, err, tc.want)
		}
	}
	// Off is accepted on a non-Claude Bedrock model: nothing is placed.
	c := promptCacheConfig(t)
	c.Models[len(c.Models)-1].Targets[0].Model = "amazon.nova-pro-v1:0"
	c.Models[len(c.Models)-1].Targets[0].PromptCache = &PromptCache{Mode: PromptCacheOff}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeCacheMinimums(t *testing.T) {
	for model, want := range map[string][2]int{
		"claude-haiku-5-5":                            {512, 512},
		"claude-opus-5":                               {512, 512},
		"claude-opus-5-5":                             {512, 512},
		"claude-sonnet-5":                             {1024, 1024},
		"claude-sonnet-5-5":                           {512, 512},
		"claude-opus-4-7":                             {2048, 4096},
		"claude-opus-4-5-20251101":                    {4096, 4096},
		"anthropic.claude-opus-4-5-20251101-v1:0":     {4096, 4096},
		"us.anthropic.claude-haiku-4-5-20251001-v1:0": {4096, 4096},
		"anthropic.claude-opus-4-6-v1":                {4096, 4096},
		"claude-opus-4-1@20250805":                    {1024, 1024},
		"claude-opus-4":                               {1024, 1024},
		"claude-sonnet-4-6[1m]":                       {1024, 1024},
		"claude-opus-4-8":                             {1024, 1024},
	} {
		api, known := ClaudeCacheMinimum(model, false)
		aws, _ := ClaudeCacheMinimum(model, true)
		if !known || api != want[0] || aws != want[1] {
			t.Errorf("%s: %d/%d known=%v, want %v", model, api, aws, known, want)
		}
	}
	// A family never matches a longer one, and an unknown model takes the
	// largest documented minimum.
	for _, model := range []string{"claude-opus-5-6", "claude-3-5-haiku-20241022", "gpt-5", "claude-opus-4-9"} {
		if n, known := ClaudeCacheMinimum(model, false); known || n != PromptCacheUnknownMinimum {
			t.Errorf("%s: %d known=%v", model, n, known)
		}
	}
}
