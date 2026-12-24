package config

import (
	"encoding/json"
	"math/rand"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func followTarget(provider, model string) []Target {
	return []Target{{Provider: provider, Model: model}}
}

// followConfig declares a second provider and a family of models on both.
func followConfig(t *testing.T) *Config {
	t.Helper()
	c := extensionConfig(t)
	if len(c.Providers) == 0 {
		t.Fatal("shipped provider fixture is empty")
	}
	other := c.Providers[0]
	other.ID = "other"
	c.Providers = append(c.Providers, other)
	c.Features["model_aliases"] = true
	c.Features["model_follows"] = true
	c.Models = append(c.Models,
		Model{ID: "sonnet-4", Targets: followTarget("openai", "claude-sonnet-4-20250514")},
		Model{ID: "sonnet-4-5", Targets: followTarget("openai", "claude-sonnet-4-5-20250929")},
		Model{ID: "sonnet-5-5", Targets: followTarget("openai", "claude-sonnet-5-5"), Disabled: true},
		Model{ID: "sonnet-preview", Targets: followTarget("openai", "claude-sonnet-6-preview")},
		Model{ID: "sonnet-moving", Targets: followTarget("openai", "claude-sonnet-latest")},
		// Newer, but on another provider: never reachable by the alias.
		Model{ID: "sonnet-9-other", Targets: followTarget("other", "claude-sonnet-9")},
		// Newer, with a fallback that leaves the provider.
		Model{ID: "sonnet-8-mixed", Targets: []Target{{Provider: "openai", Model: "claude-sonnet-8"}, {Provider: "other", Model: "claude-sonnet-8"}}},
		Model{ID: "sonnet-latest", Follows: &ModelFollows{Family: "claude-sonnet", Provider: "openai"}},
	)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestFollowVersionParsingAndOrder(t *testing.T) {
	for _, tc := range []struct {
		family, upstream string
		ok               bool
	}{
		{"claude-sonnet", "claude-sonnet-4-5-20250929", true},
		{"claude-sonnet", "claude-sonnet-4-5", true},
		{"claude-sonnet", "claude-sonnet-latest", false},
		{"claude-sonnet", "claude-sonnet-4-5-preview", false},
		{"claude-sonnet", "claude-sonnet", false},
		{"claude-sonnet", "claude-sonnet-", false},
		{"gpt-4o-mini", "gpt-4o-mini-2024-07-18", true},
		{"gpt-4o", "gpt-4o-mini-2024-07-18", false},
		{"gemini-*-flash", "gemini-2.5-flash", true},
		{"gemini-*-flash", "gemini-2.5-flash-lite", false},
		{"anthropic.claude-sonnet", "anthropic.claude-sonnet-4-5-20250929-v1:0", true},
		{"claude-sonnet-*", "claude-sonnet-4-5@20250929", true},
		// Dates are calendar shapes; versions are bounded.
		{"gpt-4o-mini", "gpt-4o-mini-2025-13-45", false},
		{"gpt-4o-mini", "gpt-4o-mini-99999999", false},
		{"m", "m-1-2-3-4-5-6", true},
		{"m", "m-1-2-3-4-5-6-7", false},
	} {
		if _, ok := parseFollowVersion(tc.family, tc.upstream); ok != tc.ok {
			t.Errorf("%s in %s: got %v, want %v", tc.upstream, tc.family, ok, tc.ok)
		}
	}
	// Each entry is newer than the one before it.
	ordered := []string{
		"claude-sonnet-4-20250514",
		"claude-sonnet-4-5",
		"claude-sonnet-4-5-20250929",
		"claude-sonnet-4-5-20250929-v1:0",
		"claude-sonnet-4-5-20250929-v2:0",
		"claude-sonnet-5",
		"claude-sonnet-5-5",
		"claude-sonnet-10",
	}
	for i := 1; i < len(ordered); i++ {
		a, _ := parseFollowVersion("claude-sonnet", ordered[i-1])
		b, ok := parseFollowVersion("claude-sonnet", ordered[i])
		if !ok || b.compare(a) <= 0 || a.compare(b) >= 0 {
			t.Errorf("%s must be newer than %s", ordered[i], ordered[i-1])
		}
	}
	dated, _ := parseFollowVersion("gpt-4o-mini", "gpt-4o-mini-2024-07-18")
	later, _ := parseFollowVersion("gpt-4o-mini", "gpt-4o-mini-2025-01-02")
	if later.compare(dated) <= 0 {
		t.Fatal("a later date stamp must be newer")
	}
}

func TestModelFollowsResolvesNewestAllowedVersion(t *testing.T) {
	c := followConfig(t)
	served, ok := c.ResolveModel("sonnet-latest")
	if !ok || served.ID != "sonnet-4-5" {
		t.Fatalf("resolved %+v, %v; want sonnet-4-5", served, ok)
	}
	r, _ := c.FollowResolutionFor("sonnet-latest")
	if r.Model != "sonnet-4-5" || r.UpstreamModel != "claude-sonnet-4-5-20250929" || r.Version != "4-5-20250929" || !r.Serving || !r.Enabled {
		t.Fatalf("resolution %+v", r)
	}
	skipped := map[string]string{}
	for _, cand := range r.Candidates {
		skipped[cand.Model] = cand.Skipped
	}
	// Models of other providers are not even listed; preview and moving
	// names are not family versions; the rest are explained.
	for _, absent := range []string{"sonnet-9-other", "sonnet-preview", "sonnet-moving", "chat-default", "sonnet-latest"} {
		if _, listed := skipped[absent]; listed {
			t.Errorf("%s listed as a candidate", absent)
		}
	}
	if skipped["sonnet-5-5"] != "disabled" || skipped["sonnet-8-mixed"] != "targets_outside_provider_or_version" || skipped["sonnet-4"] != "" {
		t.Fatalf("candidates %+v", r.Candidates)
	}

	// The catalog moves: the newer declared model is enabled.
	for i := range c.Models {
		if c.Models[i].ID == "sonnet-5-5" {
			c.Models[i].Disabled = false
		}
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if served, _ := c.ResolveModel("sonnet-latest"); served == nil || served.ID != "sonnet-5-5" || len(served.Targets) != 1 || served.Targets[0].Model != "claude-sonnet-5-5" {
		t.Fatalf("after the update resolved %+v", served)
	}
	if got, ok := c.DeclaringModelID("sonnet-latest"); !ok || got != "sonnet-5-5" {
		t.Fatalf("declaring model %q", got)
	}
}

func TestModelFollowsNeverLeavesTheProvider(t *testing.T) {
	c := followConfig(t)
	// Remove every eligible model of the provider: the newer models of
	// another provider, or reaching it, still never qualify.
	kept := c.Models[:0]
	for _, m := range c.Models {
		if m.ID != "sonnet-4" && m.ID != "sonnet-4-5" {
			kept = append(kept, m)
		}
	}
	c.Models = kept
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if m, ok := c.ResolveModel("sonnet-latest"); ok || m != nil {
		t.Fatalf("resolved %+v outside the provider", m)
	}
	r, _ := c.FollowResolutionFor("sonnet-latest")
	if r.Model != "" || r.Reason != "no_eligible_model" || r.Serving || !r.Enabled {
		t.Fatalf("resolution %+v", r)
	}
	// A newer model of the provider whose semantic fallback could send a
	// refused request elsewhere is not eligible.
	c.Models = append(c.Models, Model{ID: "sonnet-7-fallback", Targets: followTarget("openai", "claude-sonnet-7"), ContextWindowFallback: "sonnet-9-other"})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if m, ok := c.ResolveModel("sonnet-latest"); ok || m != nil {
		t.Fatalf("resolved %+v through a semantic fallback", m)
	}
	r, _ = c.FollowResolutionFor("sonnet-latest")
	found := false
	for _, cand := range r.Candidates {
		found = found || cand.Model == "sonnet-7-fallback" && cand.Skipped == "semantic_fallback"
	}
	if !found {
		t.Fatalf("candidates %+v", r.Candidates)
	}
	// A follows entry of the other provider sees only that provider.
	c.Models = append(c.Models, Model{ID: "other-latest", Follows: &ModelFollows{Family: "claude-sonnet", Provider: "other"}})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if m, _ := c.ResolveModel("other-latest"); m == nil || m.ID != "sonnet-9-other" {
		t.Fatalf("other provider resolved %+v", m)
	}
}

func TestModelFollowsDeterministic(t *testing.T) {
	base := followConfig(t)
	// Two models of the same version: the lower ID wins, in any order.
	base.Models = append(base.Models, Model{ID: "a-sonnet-4-5", Targets: followTarget("openai", "claude-sonnet-4.5.20250929")})
	for i := 0; i < 20; i++ {
		c := *base
		c.Models = append([]Model(nil), base.Models...)
		rand.New(rand.NewSource(int64(i))).Shuffle(len(c.Models), func(a, b int) { c.Models[a], c.Models[b] = c.Models[b], c.Models[a] })
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		if m, _ := c.ResolveModel("sonnet-latest"); m == nil || m.ID != "a-sonnet-4-5" {
			t.Fatalf("order %d resolved %+v", i, m)
		}
	}
	// A JSON copy published without validation resolves the same.
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	var clone Config
	if err := json.Unmarshal(raw, &clone); err != nil {
		t.Fatal(err)
	}
	clone.Features = base.Features
	for _, m := range clone.Models {
		if m.ID == "sonnet-latest" && clone.CanonicalOf(m) != "a-sonnet-4-5" {
			t.Fatalf("clone resolved %q", clone.CanonicalOf(m))
		}
	}
}

func TestModelFollowsFlagOffServesNothing(t *testing.T) {
	for _, off := range []string{"model_follows", "model_aliases"} {
		c := followConfig(t)
		c.Features[off] = false
		if off == "model_aliases" {
			c.Features["model_follows"] = false
			c.Features["organization_model_aliases"] = false
		}
		if err := c.Validate(); err != nil {
			t.Fatal(off, err)
		}
		if m, ok := c.ResolveModel("sonnet-latest"); ok || m != nil {
			t.Fatalf("%s off: resolved %+v", off, m)
		}
		r, _ := c.FollowResolutionFor("sonnet-latest")
		if r.Model != "sonnet-4-5" || r.Serving || r.Enabled {
			t.Fatalf("%s off: resolution %+v", off, r)
		}
		// Canonical models are unchanged.
		if m, ok := c.ResolveModel("sonnet-4"); !ok || m.ID != "sonnet-4" {
			t.Fatalf("%s off: canonical model changed", off)
		}
	}
	// A disabled moving alias serves nothing either.
	c := followConfig(t)
	for i := range c.Models {
		if c.Models[i].ID == "sonnet-latest" {
			c.Models[i].Disabled = true
		}
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if m, ok := c.ResolveModel("sonnet-latest"); ok || m != nil {
		t.Fatal("disabled moving alias served")
	}
	// model_follows needs model_aliases.
	c = followConfig(t)
	c.Features["model_aliases"] = false
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "model_aliases") {
		t.Fatalf("dependency: %v", err)
	}
}

func TestModelFollowsYAMLAndAPIShapes(t *testing.T) {
	c := followConfig(t)
	var m Model
	if err := yaml.Unmarshal([]byte("id: chat-latest\nfollows: {family: claude-sonnet, provider: openai}\n"), &m); err != nil {
		t.Fatal(err)
	}
	var fromAPI Model
	if err := json.Unmarshal([]byte(`{"id":"api-latest","follows":{"family":"claude-sonnet","provider":"openai"},"targets":[],"capabilities":[],"disabled":false}`), &fromAPI); err != nil {
		t.Fatal(err)
	}
	c.Models = append(c.Models, m, fromAPI)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"chat-latest", "api-latest"} {
		if served, _ := c.ResolveModel(id); served == nil || served.ID != "sonnet-4-5" {
			t.Fatalf("%s resolved %+v", id, served)
		}
	}
}

func TestModelFollowsValidationRefusals(t *testing.T) {
	follows := func(family, provider string) *ModelFollows { return &ModelFollows{Family: family, Provider: provider} }
	for name, tc := range map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"both": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x", AliasOf: "sonnet-4", Follows: follows("claude-sonnet", "openai")})
		}, "both alias_of and follows"},
		"unknown provider": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x", Follows: follows("claude-sonnet", "missing")})
		}, "unknown provider"},
		"two stars": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x", Follows: follows("claude-*-sonnet-*", "openai")})
		}, "at most one"},
		"star inside a version": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x", Follows: follows("gpt-4*", "openai")})
		}, "stand alone"},
		"star before letters": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x", Follows: follows("gemini-*flash", "openai")})
		}, "stand alone"},
		"empty family": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x", Follows: follows("", "openai")})
		}, "follows.family"},
		"own targets": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x", Follows: follows("claude-sonnet", "openai"), Targets: followTarget("openai", "claude-sonnet-4")})
		}, "declares only id, follows and disabled"},
		"wildcard id": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x/*", Follows: follows("claude-sonnet", "openai")})
		}, "wildcard"},
		"bad id": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x y", Follows: follows("claude-sonnet", "openai")})
		}, "letters, digits"},
		"alias of moving alias": {func(c *Config) {
			c.Models = append(c.Models, Model{ID: "x", AliasOf: "sonnet-latest"})
		}, "moving alias"},
		"fallback names moving alias": {func(c *Config) {
			for i := range c.Models {
				if c.Models[i].ID == "sonnet-4" {
					c.Models[i].ContextWindowFallback = "sonnet-latest"
				}
			}
		}, "refers to model alias"},
		"quota names moving alias": {func(c *Config) {
			c.Quotas.Policies = append(c.Quotas.Policies, QuotaPolicy{ID: "q", Subject: "model", SubjectID: "sonnet-latest"})
		}, "names model alias"},
	} {
		t.Run(name, func(t *testing.T) {
			c := followConfig(t)
			tc.mutate(c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
