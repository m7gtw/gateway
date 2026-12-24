package config

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func cachePolicyYAML(threshold, extra string, embedding bool) []byte {
	reference := ""
	if embedding {
		reference = "      embedding_model: embed\n"
	}
	return []byte(fmt.Sprintf(`version: 1
providers:
 - id: p
   protocol: openai
   base_url: https://example.org/v1
   api_key_env: CACHE_POLICY_SYNTHETIC_KEY
keys:
 - id: k
   principal: test
   team: platform
   kind: virtual
   sha256: "%s"
   allowed_models: [chat, embed]
models:
 - id: embed
   capabilities: [embeddings]
   targets: [{provider: p, model: embed}]
 - id: chat
   capabilities: [chat]
   targets: [{provider: p, model: chat}]
   semantic_cache:
      enabled: false
      ttl: 1h
%s      threshold: %s
%s`, strings.Repeat("a", 64), reference, threshold, extra))
}
func cachePolicyEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("CACHE_POLICY_SYNTHETIC_KEY", "synthetic")
	t.Setenv(DefaultDatabaseURLEnv, "postgres://127.0.0.1:1/gateway")
}

func TestSemanticCacheRegistryFiniteYAMLAndConditionalPresence(t *testing.T) {
	cachePolicyEnvironment(t)
	for _, embedded := range []bool{false, true} {
		for _, tc := range []struct {
			raw  string
			want bool
		}{{".nan", false}, {".inf", false}, {"-.inf", false}, {"0.5", embedded}, {"1", embedded}, {"0.955", embedded}, {"0", !embedded}, {"0.4999", false}, {"1.0001", false}} {
			_, err := LoadRaw(cachePolicyYAML(tc.raw, "", embedded))
			if (err == nil) != tc.want {
				t.Fatalf("embedded=%v threshold=%s valid=%v err=%v", embedded, tc.raw, tc.want, err)
			}
		}
	}
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if validSemanticThreshold(v, true) || validSemanticThreshold(v, false) {
			t.Fatal("nonfinite accepted")
		}
	}
	for _, n := range []int{0, 1, 8000} {
		if _, err := LoadRaw(cachePolicyYAML("0.955", fmt.Sprintf("      max_input_chars: %d\n", n), true)); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int{-1, 8001} {
		if _, err := LoadRaw(cachePolicyYAML("0.955", fmt.Sprintf("      max_input_chars: %d\n", n), true)); err == nil {
			t.Fatal("invalid input ceiling accepted")
		}
	}
	if (SemanticCachePolicy{}).EffectiveMaxInputChars() != 2000 || (SemanticCachePolicy{}).EffectiveScope() != "key" || (SemanticCachePolicy{}).Duration() != 0 {
		t.Fatal("defaults/presets confused")
	}
}

// A cache group name (cache_groups) follows one rule wherever it is
// written: a declared key's cache_group is checked at load, whatever the
// flag says, so turning the flag on never activates a name that was never
// valid; and the flag needs the cache it adds groups to.
func TestCacheGroupNamesAndFlag(t *testing.T) {
	cachePolicyEnvironment(t)
	for name, want := range map[string]bool{
		"a": true, "ci/nightly-2.suite_1": true, strings.Repeat("a", 100): true, "A.Z/0-9_": true,
		"": false, strings.Repeat("a", 101): false, "two words": false, "suite:a": false, "s\u00fcite": false, "a\tb": false, "a\\b": false, "a?b": false, "a,b": false,
	} {
		if got := ValidCacheGroup(name); got != want {
			t.Fatalf("ValidCacheGroup(%q) = %v", name, got)
		}
	}
	declared := func(group string) error {
		raw := strings.Replace(string(cachePolicyYAML("0.955", "", true)), "   kind: virtual\n", "   kind: virtual\n   cache_group: \""+group+"\"\n", 1)
		c, err := LoadRaw([]byte(raw))
		if err == nil && (len(c.Keys) != 1 || c.Keys[0].CacheGroup != group) {
			t.Fatalf("declared cache_group %q was not loaded on the declared key", group)
		}
		return err
	}
	if err := declared("ci/nightly"); err != nil {
		t.Fatal(err)
	}
	if err := declared("two words"); err == nil || !strings.Contains(err.Error(), "cache_group") {
		t.Fatalf("an invalid declared cache_group: %v", err)
	}
	c := &Config{Features: map[string]bool{"cache_groups": true}}
	if err := c.ValidateCacheBackend(); err == nil || !strings.Contains(err.Error(), "cache_groups requires semantic_cache") {
		t.Fatalf("cache_groups without semantic_cache: %v", err)
	}
}
