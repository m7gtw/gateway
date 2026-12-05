package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestCacheSettingsOriginsDefaultsAndApplicability(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		source    [5]string
	}{
		{"omitted", "version: 1", [5]string{"default", "default", "default", "default", "default"}},
		{"null", "cache_backend: {timeout: null, max_entries: null, max_bytes: null, max_response_bytes: null, max_concurrency: null}", [5]string{"default", "default", "default", "default", "default"}},
		{"explicitdefaults", "cache_backend: {timeout: 250ms, max_entries: 256, max_bytes: 33554432, max_response_bytes: 65536, max_concurrency: 16}", [5]string{"yaml", "yaml", "yaml", "yaml", "yaml"}},
		{"explicitzeros", "cache_backend: {timeout: '', max_entries: 0, max_bytes: 0, max_response_bytes: 0, max_concurrency: 0}", [5]string{"default", "yaml", "yaml", "yaml", "yaml"}},
		{"mergealias", "cache_backend:\n  <<: {timeout: &duration 250ms, max_entries: 1, max_bytes: 2048, max_response_bytes: 256, max_concurrency: 1}\n  max_entries: 0\n  timeout: *duration\n", [5]string{"yaml", "yaml", "yaml", "yaml", "yaml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := decodeConfig([]byte(tc.raw), true)
			if err != nil {
				t.Fatal(err)
			}
			configured := c.CacheBackend.PolicySummary(false)
			installed := c.CacheBackend.PolicySummary(true)
			if configured.Backend == nil || *configured.Backend != "memory" || len(configured.Settings) != 5 {
				t.Fatal("known memory/default projection changed")
			}
			for i, row := range configured.Settings {
				if row.Source == nil || *row.Source != tc.source[i] || row.Value == nil || row.Group != "cache" || !row.RestartRequired || row.Applicable != (i != 0 && i != 4) {
					t.Fatal("explicit-default or applicability provenance lost")
				}
				if i == 0 || i == 4 {
					if installed.Settings[i].Value != nil || installed.Settings[i].Source != nil || installed.Settings[i].Applicable {
						t.Fatal("unused memory remote control invented application")
					}
				}
			}
			clone := c.CacheBackend.Clone()
			if !reflect.DeepEqual(configured, clone.PolicySummary(false)) {
				t.Fatal("clone dropped fixed origins")
			}
			clone.origins.explicit[0] = !clone.origins.explicit[0]
			if !reflect.DeepEqual(configured, c.CacheBackend.PolicySummary(false)) {
				t.Fatal("clone origin aliases source")
			}
			*configured.Settings[1].Value = "tampered"
			*configured.Settings[1].Source = "private-canary"
			if got := c.CacheBackend.PolicySummary(false); *got.Settings[1].Source != tc.source[1] || *got.Settings[1].Value == "tampered" {
				t.Fatal("returned DTO aliases policy")
			}
		})
	}
}

func TestCacheSettingsConsoleUnknownAndPrivateFields(t *testing.T) {
	for _, kind := range []string{"memory", "redis", "memcached"} {
		b := (ManagedCacheBackend{Backend: kind}).Config(nil)
		for _, row := range b.PolicySummary(false).Settings {
			if row.Value == nil || row.Source == nil || *row.Source != "console" || row.RestartRequired {
				t.Fatal("whole console block lost default origin/runtime boundary")
			}
		}
	}
	b := CacheBackendConfig{Backend: "redis", Namespace: "private-namespace", KeyEnv: "PRIVATE_KEY_ENV", URLEnv: "PRIVATE_URL_ENV", Addresses: []string{"private-host:1"}, Managed: &ManagedCacheSecrets{RedisURL: "redis://user:private-secret@private-host:1/0", ContentKey: []byte("private-key")}, Source: "console", TLS: CacheTLSConfig{CAFile: "private-path", ServerName: "private-sni", CAPEM: []byte("private-cert")}}
	raw, _ := json.Marshal(b.PolicySummary(false))
	for _, private := range []string{"private-", "PRIVATE_", "redis://", "Addresses", "Namespace"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("safe DTO exposed private connection fields")
		}
	}
	unknown := CacheBackendConfig{}
	for _, row := range unknown.PolicySummary(false).Settings {
		if row.Value != nil || row.Source != nil || !row.RestartRequired {
			t.Fatal("programmatic factory guessed origin")
		}
	}
	invalid := CacheBackendConfig{Backend: "private-canary", Source: "console"}.PolicySummary(false)
	if invalid.Backend != nil {
		t.Fatal("invalid custom backend echoed")
	}
	for _, row := range invalid.Settings {
		if row.Value != nil || row.Source != nil || row.Applicable || !row.RestartRequired {
			t.Fatal("invalid backend manufactured safe facts")
		}
	}
	for _, raw := range []string{"cache_backend: {max_entries: 0.0}", "cache_backend: {max_bytes: '0'}", "cache_backend: {private-canary: true}", "cache_backend: {}\n---\n{}"} {
		if _, err := decodeConfig([]byte(raw), true); err == nil || strings.Contains(err.Error(), "private-canary") {
			t.Fatal("strict known-field decoder weakened")
		}
	}
}

func TestCacheRegistrySummaryUnknownAndMemoryApplicability(t *testing.T) {
	b := CacheBackendConfig{}
	s := b.PolicySummary(true)
	if s.Backend == nil || *s.Backend != "memory" || len(s.Settings) != 5 {
		t.Fatal("summary identity")
	}
	for i, r := range s.Settings {
		if r.Value != nil || r.Source != nil {
			t.Fatal("unknown provenance fabricated")
		}
		if r.Applicable != (i != 0 && i != 4) {
			t.Fatal("memory applicability")
		}
	}
	if s.Settings[0].Default != "250ms" || s.Settings[1].Default != "256" || s.Settings[2].Default != "33554432" || s.Settings[3].Default != "65536" || s.Settings[4].Default != "16" {
		t.Fatal("shared defaults")
	}
}
