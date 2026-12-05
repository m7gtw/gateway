package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditionManifestStrict(t *testing.T) {
	for _, raw := range []string{`{}`, `{"version":1}`, `{"version":1,"defaults":null}`, `{"version":1.0,"defaults":{}}`, `{"version":1,"defaults":{"ui":null}}`, `{"version":1,"defaults":{"ui":"false"}}`, `{"version":1,"defaults":{"ui":true,"ui":false}}`, `{"version":1,"defaults":{"unknown":false}}`, `{"version":1,"version":1,"defaults":{}}`, `{"version":1,"defaults":{},"other":false}`, `{"version":1,"defaults":{}} {}`, `{"version":1,"defaults":{"request_logs":true}}`} {
		if _, err := ParseEditionManifest([]byte(raw)); err == nil {
			t.Errorf("accepted invalid manifest %s", raw)
		}
	}
	for _, raw := range []string{`{"version":1,"defaults":{}}`, `{"version":1,"defaults":{"ui":true,"request_logs":true,"usage_analytics":true}}`, `{"version":1,"defaults":{"docs_site":false}}`} {
		if _, err := ParseEditionManifest([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	for child, parents := range editionDependencies {
		if !KnownFeature(child) {
			t.Errorf("unknown child %s", child)
		}
		for _, p := range parents {
			if !KnownFeature(p) {
				t.Errorf("unknown parent %s", p)
			}
		}
	}
}
func TestEditionProfilePreservesBaselineAndOverrides(t *testing.T) {
	base, err := os.ReadFile("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got, err := BundledProfileYAML(base)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(base, got) {
		t.Fatal("empty manifest changed baseline bytes")
	}
	edition := EditionManifest{Version: 1, Defaults: map[string]bool{"docs_site": false}}
	a, err := renderEditionProfile(base, edition)
	if err != nil {
		t.Fatal(err)
	}
	b, err := renderEditionProfile(base, edition)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatal("nondeterministic profile")
	}
	cfg, err := decodeConfig(a, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FeatureOn("docs_site") {
		t.Fatal("stale shipped flag masked selected defaults")
	}
	if !cfg.FeatureOn("chat_completions") {
		t.Fatal("unselected shipped feature changed")
	}
	if bytes.Contains(a, []byte("edition/defaults")) {
		t.Fatal("unexpected private path")
	}
}
func TestEditionExplicitOperatorAndFallback(t *testing.T) {
	old, oldErr := compiledEdition, compiledEditionError
	defer func() { compiledEdition, compiledEditionError = old, oldErr }()
	compiledEdition = EditionManifest{Version: 1, Defaults: map[string]bool{"docs_site": false, "embeddings": true}}
	compiledEditionError = nil
	cfg, err := decodeConfig([]byte("features:\n  docs_site: true\n  embeddings: false\n"), true)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.FeatureOn("docs_site") || cfg.FeatureOn("embeddings") {
		t.Fatal("explicit operator precedence changed")
	}
	fallback, err := decodeConfig([]byte("features: {}\n"), true)
	if err != nil {
		t.Fatal(err)
	}
	if fallback.FeatureOn("docs_site") || !fallback.FeatureOn("embeddings") {
		t.Fatal("compiled fallback not applied")
	}
	if fallback.DeclaredFeatures["embeddings"] {
		t.Fatal("compiled default falsely marked YAML")
	}
	if err := ValidateEditionDependencies(map[string]bool{"budget_limits": true}); err == nil || !strings.Contains(err.Error(), "durable_usage") {
		t.Fatal("missing actual dependency")
	}
}

// Every newly reconciled child rejects a missing direct parent,
// and a complete transitive flag closure is accepted without inventing resources.
func TestEditionExistingDependencyClosures(t *testing.T) {
	rules := map[string][]string{
		"model_rate_limits": {"rate_limits"}, "key_model_rate_limits": {"rate_limits"}, "long_window_rate_limits": {"rate_limits"},
		"provider_credential_cooldowns": {"provider_credential_pools"},
		"user_invitations":              {"console_users"}, "user_bulk_management": {"user_invitations"}, "membership_roles": {"team_admin_console"},
		"distributed_exact_cache": {"exact_cache"}, "identity_ownership": {"identity_management", "team_management", "console_users"}, "oidc_group_policy": {"oidc_login"},
	}
	for child, parents := range rules {
		t.Run(child, func(t *testing.T) {
			full := map[string]bool{}
			var enable func(string)
			enable = func(id string) {
				if full[id] {
					return
				}
				full[id] = true
				for _, p := range editionDependencies[id] {
					enable(p)
				}
			}
			enable(child)
			raw, err := json.Marshal(EditionManifest{Version: 1, Defaults: full})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseEditionManifest(raw); err != nil {
				t.Fatalf("complete closure rejected: %v", err)
			}
			for _, parent := range parents {
				broken := make(map[string]bool, len(full))
				for id, v := range full {
					broken[id] = v
				}
				broken[parent] = false
				raw, _ := json.Marshal(EditionManifest{Version: 1, Defaults: broken})
				if _, err := ParseEditionManifest(raw); err == nil {
					t.Errorf("accepted %s without %s", child, parent)
				}
			}
		})
	}
}

// An operator YAML that turns a flag on without the flags it needs is refused
// at load, naming both; before, only the bundled profile
// was checked and the feature silently did nothing.
func TestValidateRefusesFlagWithoutItsPrerequisites(t *testing.T) {
	base := `version: 1
features: {chat_completions: true, usage_analytics: true, span_store: false, trace_explorer: true}
keys: [{id: local, kind: virtual, principal: app, sha256: "` + strings.Repeat("c", 64) + `", allowed_models: [public]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: TEST_DEPENDENCY_PROVIDER}]
models: [{id: public, targets: [{provider: provider, model: exact-model}]}]
`
	// Storage is mandatory; the URL is only read, never dialled, at load.
	t.Setenv("GATEWAY_DATABASE_URL", "postgres://gateway:synthetic@127.0.0.1:1/gateway")
	t.Setenv("TEST_DEPENDENCY_PROVIDER", "synthetic-provider-key")
	file := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(file, []byte(base), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(file)
	if err == nil || !strings.Contains(err.Error(), "trace_explorer requires span_store") {
		t.Fatalf("want a refusal naming trace_explorer and span_store, got %v", err)
	}
	fixed := strings.Replace(base, "span_store: false", "span_store: true", 1)
	if err := os.WriteFile(file, []byte(fixed), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(file); err != nil && strings.Contains(err.Error(), "requires span_store") {
		t.Fatalf("still refused with span_store on: %v", err)
	}
}
