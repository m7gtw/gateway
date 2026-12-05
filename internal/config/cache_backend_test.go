package config

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestCacheBackendDeploymentTrustValidation(t *testing.T) {
	t.Setenv("TEST_CACHE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("TEST_CACHE_URL", "rediss://cache-user:private-cache-password@cache.example:6380/2")
	good := CacheBackendConfig{Backend: "redis", Namespace: "isolated_dev", KeyEnv: "TEST_CACHE_KEY", URLEnv: "TEST_CACHE_URL"}
	c := &Config{CacheBackend: good}
	if err := c.ValidateCacheBackend(); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(c)
	if strings.Contains(string(raw), "cache-user") || strings.Contains(string(raw), "TEST_CACHE_URL") || strings.Contains(string(raw), "isolated_dev") {
		t.Fatal("private backend settings serialized")
	}
	cases := []struct {
		name   string
		mutate func(*CacheBackendConfig)
	}{
		{"unknown", func(b *CacheBackendConfig) { b.Backend = "generic" }},
		{"namespace", func(b *CacheBackendConfig) { b.Namespace = "my namespace/credential" }},
		{"missing key", func(b *CacheBackendConfig) { b.KeyEnv = "MISSING_CACHE_KEY" }},
		{"timeout", func(b *CacheBackendConfig) { b.Timeout = "3s" }},
		{"unbounded concurrency", func(b *CacheBackendConfig) { b.MaxConcurrency = 999 }},
		{"body limit", func(b *CacheBackendConfig) { b.MaxResponseBytes = 1 << 20 }},
		{"bytes too small", func(b *CacheBackendConfig) { b.MaxBytes = 2048 }},
		{"cert pair", func(b *CacheBackendConfig) { b.TLS.CertFile = "client.pem" }},
		{"ambiguous", func(b *CacheBackendConfig) { b.Addresses = []string{"cache.example:11211"} }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			copy := good
			tt.mutate(&copy)
			if (&Config{CacheBackend: copy}).ValidateCacheBackend() == nil {
				t.Fatal("invalid trust accepted")
			}
		})
	}
	t.Setenv("TEST_CACHE_URL", "redis://cache.example:6379/0")
	if c.ValidateCacheBackend() == nil {
		t.Fatal("insecure Redis accepted implicitly")
	}
	c.CacheBackend.AllowInsecure = true
	if err := c.ValidateCacheBackend(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_CACHE_URL", "redis://cache.example:6379/0?skip_verify=true")
	if c.ValidateCacheBackend() == nil {
		t.Fatal("URL query accepted")
	}
	c.CacheBackend = CacheBackendConfig{Backend: "memcached", Namespace: "dev", KeyEnv: "TEST_CACHE_KEY", Addresses: []string{"cache.example:11211"}, TLS: CacheTLSConfig{Enabled: true}}
	if err := c.ValidateCacheBackend(); err != nil {
		t.Fatal(err)
	}
	c.CacheBackend.TLS.Enabled = false
	if c.ValidateCacheBackend() == nil {
		t.Fatal("insecure Memcached accepted implicitly")
	}
	c.CacheBackend = CacheBackendConfig{Backend: "memory", KeyEnv: "TEST_CACHE_KEY"}
	if c.ValidateCacheBackend() == nil {
		t.Fatal("irrelevant trust accepted")
	}
	c.CacheBackend = CacheBackendConfig{}
	c.Features = map[string]bool{"distributed_exact_cache": true}
	if c.ValidateCacheBackend() == nil {
		t.Fatal("shared flag with local backend")
	}
}

func TestRemoteCacheFlagRequiresExplicitParentFeature(t *testing.T) {
	t.Setenv("TEST_CACHE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("TEST_CACHE_URL", "rediss://cache.example:6380/0")
	c := &Config{CacheBackend: CacheBackendConfig{Backend: "redis", Namespace: "optin", KeyEnv: "TEST_CACHE_KEY", URLEnv: "TEST_CACHE_URL"}, Features: map[string]bool{"distributed_exact_cache": true}}
	if err := c.ValidateCacheBackend(); err == nil || !strings.Contains(err.Error(), "requires exact_cache") {
		t.Fatal("shared backend accepted without parent flag", err)
	}
	c.Features["exact_cache"] = true
	if err := c.ValidateCacheBackend(); err != nil {
		t.Fatal(err)
	}
	c.CacheBackend = CacheBackendConfig{Backend: "memory"}
	if err := c.ValidateCacheBackend(); err == nil || !strings.Contains(err.Error(), "requires a remote backend") {
		t.Fatal("shared flag accepted with memory", err)
	}
	c.Features["distributed_exact_cache"] = false
	if err := c.ValidateCacheBackend(); err != nil {
		t.Fatal(err)
	}
}

func TestCacheRegistryActualDefaultsAndRawZero(t *testing.T) {
	b := CacheBackendConfig{}
	if b.Kind() != "memory" || b.Duration() != 250000000 || b.EntryLimit() != 256 || b.ByteLimit() != 33554432 || b.BodyLimit() != 65536 || b.ConcurrencyLimit() != 16 {
		t.Fatal("actual defaults")
	}
	for _, n := range []int{-1, 257} {
		if (&Config{CacheBackend: CacheBackendConfig{MaxEntries: n}}).ValidateCacheBackend() == nil {
			t.Fatal("invalid count")
		}
	}
	if !cacheNamespacePattern.MatchString("a"+strings.Repeat("x", 47)) || cacheNamespacePattern.MatchString("a"+strings.Repeat("x", 48)) {
		t.Fatal("namespace boundary")
	}
}
