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
func TestSemanticCacheRegistryFiniteYAMLAndConditionalPresence(t *testing.T) {
	t.Setenv("CACHE_POLICY_SYNTHETIC_KEY", "synthetic")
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
