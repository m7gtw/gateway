package config

import (
	"bytes"
	"go.yaml.in/yaml/v3"
	"strings"
	"testing"
)

func TestProviderKeyringBootCaptureAndStagedPrevious(t *testing.T) {
	t.Setenv("TEST_RING_CURRENT", strings.Repeat("11", 32))
	t.Setenv("TEST_RING_PREVIOUS", strings.Repeat("22", 32))
	c := &Config{Features: map[string]bool{"provider_key_rotation": true}, Storage: Storage{ProviderEncryptionKeyEnv: "TEST_RING_CURRENT", ProviderEncryptionPreviousKeyEnv: "TEST_RING_PREVIOUS"}}
	if e := c.CaptureProviderKeyring(); e != nil {
		t.Fatal(e)
	}
	ring, e := c.ProviderSecretRing()
	if e != nil {
		t.Fatal(e)
	}
	ct, e := ring.Seal("p", []byte("synthetic"))
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("TEST_RING_CURRENT", strings.Repeat("33", 32))
	t.Setenv("TEST_RING_PREVIOUS", "")
	if e = c.ValidateProviderKeyring(); e != nil {
		t.Fatal("candidate reread environment", e)
	}
	if e = c.CaptureProviderKeyring(); e != nil {
		t.Fatal("capture not idempotent", e)
	}
	ring2, _ := c.ProviderSecretRing()
	if plain, e := ring2.Open("p", ct); e != nil || !bytes.Equal(plain, []byte("synthetic")) {
		t.Fatal("boot key mutated", e)
	}
	changed := *c
	changed.Storage.ProviderEncryptionKeyEnv = "OTHER"
	if changed.ValidateProviderKeyring() == nil {
		t.Fatal("reference changed without restart")
	}
	c.Features["provider_key_rotation"] = false
	if c.ValidateProviderKeyring() == nil {
		t.Fatal("activation changed without restart")
	}
	fresh := &Config{Features: map[string]bool{}, Storage: Storage{ProviderEncryptionKeyEnv: "TEST_RING_CURRENT", ProviderEncryptionPreviousKeyEnv: "TEST_RING_PREVIOUS"}}
	if fresh.CaptureProviderKeyring() == nil {
		t.Fatal("staged missing key accepted")
	}
	t.Setenv("TEST_RING_PREVIOUS", strings.Repeat("33", 32))
	if fresh.CaptureProviderKeyring() == nil {
		t.Fatal("staged duplicate accepted")
	}
	t.Setenv("TEST_RING_PREVIOUS", strings.Repeat("44", 32))
	if e = fresh.CaptureProviderKeyring(); e != nil {
		t.Fatal(e)
	}
	if fresh.ProviderPreviousKeyAvailable() {
		t.Fatal("flagoff previous activated")
	}
}
func TestProviderReencryptBounds(t *testing.T) {
	p := (ReencryptConfig{}).Effective()
	if p.PageSize != 256 || p.Timeout != "2m" || p.MaxCiphertextMiB != 128 || p.Validate() != nil {
		t.Fatal("defaults")
	}
	for _, p := range []ReencryptConfig{{PageSize: -1}, {PageSize: 1001}, {Timeout: "1ns"}, {Timeout: "30m1ms"}, {Timeout: "999ms"}, {MaxCiphertextMiB: -1}, {MaxCiphertextMiB: 1025}} {
		if p.Validate() == nil {
			t.Fatal("unsafe bound", p)
		}
	}
}

func TestProviderKeyringCandidateUsesCapturedTrustAfterSecretChange(t *testing.T) {
	t.Setenv("TEST_CAPTURE_PROVIDER", strings.Repeat("11", 32))
	t.Setenv("TEST_CAPTURE_ADMIN_HASH", strings.Repeat("22", 32))
	t.Setenv("TEST_CAPTURE_SESSION", strings.Repeat("session", 8))
	t.Setenv("TEST_CAPTURE_DATABASE", "postgres://example.invalid/synthetic")
	t.Setenv("TEST_CAPTURE_UPSTREAM", "synthetic-provider")
	c := &Config{Version: 1, Features: map[string]bool{"provider_key_rotation": true, "ui": true, "provider_management": true, "cache_backend_management": true, "exact_cache": true, "license_management": true, "enterprise_license": true}, Storage: Storage{DatabaseURLEnv: "TEST_CAPTURE_DATABASE", ProviderEncryptionKeyEnv: "TEST_CAPTURE_PROVIDER"}, Admin: Admin{TokenSHA256Env: "TEST_CAPTURE_ADMIN_HASH", SessionKeyEnv: "TEST_CAPTURE_SESSION"}, Keys: fixtureKeys(Key{ID: "synthetic", Kind: "virtual", Principal: "synthetic", SHA256: strings.Repeat("33", 32), AllowedModels: []string{"synthetic"}}), Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.invalid/v1", APIKeyEnv: "TEST_CAPTURE_UPSTREAM"}}, Models: []Model{{ID: "synthetic", Targets: []Target{{Provider: "p", Model: "upstream"}}}}}
	if e := c.Validate(); e != nil {
		t.Fatal("boot fixture", e)
	}
	t.Setenv("TEST_CAPTURE_PROVIDER", "")
	if e := c.ValidateCandidate(); e != nil {
		t.Fatal("candidate reread missing provider key", e)
	}
	t.Setenv("TEST_CAPTURE_PROVIDER", "malformed synthetic replacement")
	if e := c.ValidateCandidate(); e != nil {
		t.Fatal("candidate reread malformed provider key", e)
	}
}

func TestProviderKeyringNewYAMLFieldsRejectCoercion(t *testing.T) {
	for _, raw := range []string{"storage:\n  provider_encryption_previous_key_env: null", "storage:\n  provider_encryption_previous_key_env: true", "storage:\n  reencrypt: null", "storage:\n  reencrypt:\n    page_size: 1.0", "storage:\n  reencrypt:\n    page_size: 0400", "storage:\n  reencrypt:\n    max_ciphertext_mib: '128'", "storage:\n  reencrypt:\n    timeout: 120", "storage:\n  reencrypt:\n    timeout: null", "storage:\n  reencrypt:\n    page_size: 1\n    page_size: 2", "storage:\n  reencrypt:\n    Page_Size: 1"} {
		var doc yaml.Node
		if yaml.Unmarshal([]byte(raw), &doc) != nil {
			continue
		}
		if validateProviderKeyringYAML(&doc) == nil {
			t.Fatal("ambiguous new policy accepted")
		}
	}
	var doc yaml.Node
	if yaml.Unmarshal([]byte("storage:\n  provider_encryption_previous_key_env: TEST_PREVIOUS\n  reencrypt:\n    page_size: 0\n    timeout: 1.001s\n    max_ciphertext_mib: 0"), &doc) != nil || validateProviderKeyringYAML(&doc) != nil {
		t.Fatal("valid exact new fields")
	}
}
