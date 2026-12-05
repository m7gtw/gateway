package config

import "testing"

func TestExactCachePolicyValidationIncludesLatentFlagOff(t *testing.T) {
	valid := func() *Config {
		return &Config{Features: map[string]bool{}, Models: []Model{{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []Target{{Provider: "a", Model: "m"}}, Cache: &ExactCachePolicy{Enabled: true, TTL: "30s"}}}}
	}
	for _, ttl := range []string{"1s", "300s", "5m"} {
		c := valid()
		c.Models[0].Cache.TTL = ttl
		if err := c.ValidateExactCache(); err != nil {
			t.Fatal(err)
		}
	}
	for _, ttl := range []string{"", "0s", "999ms", "301s", "bad"} {
		c := valid()
		c.Models[0].Cache.TTL = ttl
		if c.ValidateExactCache() == nil {
			t.Fatalf("accepted %q while flag off", ttl)
		}
	}
	c := valid()
	c.Models[0].Capabilities = []string{"moderations"}
	if err := c.ValidateExactCache(); err != nil {
		t.Fatal(err)
	}
	c = valid()
	c.Models[0].Capabilities = []string{"chat"}
	if c.ValidateExactCache() == nil {
		t.Fatal("chat-only cache accepted")
	}
	c = valid()
	c.Models[0].Targets = append(c.Models[0].Targets, c.Models[0].Targets[0])
	if c.ValidateExactCache() == nil {
		t.Fatal("multi-target cache accepted")
	}
	c = valid()
	c.Models[0].Cache.Enabled = false
	c.Models[0].Cache.TTL = "bad"
	if c.ValidateExactCache() == nil {
		t.Fatal("disabled latent policy skipped validation")
	}
}

func TestExactCacheRegistryRequiredTTLNoPresetFallback(t *testing.T) {
	if (ExactCachePolicy{}).Duration() != 0 {
		t.Fatal("draft TTL became fallback")
	}
	for _, raw := range []string{"1s", "5m", "000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000001s"} {
		if !validCacheDuration(exactTTLPolicy, (ExactCachePolicy{TTL: raw}).Duration()) {
			t.Fatal("raw Go duration capped")
		}
	}
}
