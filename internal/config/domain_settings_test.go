package config

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"
)

func TestDomainSettingsOriginsAndDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      string
	}{
		{"omitted", "version: 1", "default"},
		{"null", "realtime: {max_session: null, max_sessions_per_key: null, key_session_limits: null, default_max_output_tokens: null}\nvector_stores: {max_documents: null}", "default"},
		{"explicit", "realtime: {max_session: 30m, max_sessions_per_key: 100, key_session_limits: {}, default_max_output_tokens: 4096}\nvector_stores: {max_stores_per_team: 20, max_documents: 1000, max_bytes: 52428800, max_chunks: 5000, chunk_chars: 1000, chunk_overlap: 150}", "yaml"},
		{"zero", "realtime: {max_session: '', max_sessions_per_key: 0, key_session_limits: {}, default_max_output_tokens: 0}\nvector_stores: {max_stores_per_team: 0, max_documents: 0, max_bytes: 0, max_chunks: 0, chunk_chars: 0, chunk_overlap: 0}", "yaml"},
		{"merged", "realtime:\n  <<: {max_session: &duration 30m, max_sessions_per_key: 1, key_session_limits: {}, default_max_output_tokens: 4096}\n  max_session: *duration\n  max_sessions_per_key: 100\nvector_stores:\n  <<: {max_stores_per_team: 20, max_documents: 1000, max_bytes: 52428800, max_chunks: 5000, chunk_chars: 1000, chunk_overlap: 150}", "yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := decodeConfig([]byte(tc.raw), true)
			if err != nil {
				t.Fatal(err)
			}
			for _, summary := range []DomainPolicySettings{c.Realtime.PolicySettings(c.FeatureOn("realtime")), c.VectorPolicySettings()} {
				for i, row := range summary.Settings {
					source := tc.want
					if tc.name == "zero" && row.Key == "realtime.max_session" {
						source = "default"
					}
					if row.Value == nil || row.Source == nil || *row.Source != source || !row.RestartRequired || !summary.Enabled {
						t.Fatalf("origin/default lost at %d: %+v", i, row)
					}
				}
			}
			realtime := c.Realtime.PolicySettings(true)
			vector := c.VectorPolicySettings()
			if len(realtime.Settings) != 4 || len(vector.Settings) != 6 {
				t.Fatalf("incomplete domain settings: realtime=%d vector=%d", len(realtime.Settings), len(vector.Settings))
			}
			*realtime.Settings[0].Value = "private-canary"
			*vector.Settings[0].Source = "private-canary"
			if *c.Realtime.PolicySettings(true).Settings[0].Value == "private-canary" || *c.VectorPolicySettings().Settings[0].Source == "private-canary" {
				t.Fatal("returned policy aliases origin")
			}
		})
	}
}

func TestDomainSettingsIntegrationPrivacyAndOrigins(t *testing.T) {
	raw := `realtime:
  key_session_limits: {private-key-id: 7}
vector_stores:
  ocr_model: private-ocr-alias
secret_manager:
  kind: hashicorp_vault
  address: https://private-host
  token_env: PRIVATE_ENV
  path_prefix: private-path
  refresh_seconds: 0
  names: [PRIVATE_NAME]
log_destinations:
  - id: private-id
    type: http
    endpoint: https://private-target
    auth_header_env: PRIVATE_AUTH
    flush_seconds: 0
    max_batch: 500
`
	c, err := decodeConfig([]byte(raw), true)
	if err != nil {
		t.Fatal(err)
	}
	s := c.IntegrationPolicySettings()
	if s.SecretManager.Configured == nil || !*s.SecretManager.Configured || s.SecretManager.Kind == nil || *s.SecretManager.Kind != "hashicorp_vault" ||
		len(s.SecretManager.Settings) != 1 || s.SecretManager.Settings[0].Value == nil || s.SecretManager.Settings[0].Source == nil ||
		*s.SecretManager.Settings[0].Value != "300" || *s.SecretManager.Settings[0].Source != "yaml" ||
		s.LogDestinations.ConfiguredCount == nil || *s.LogDestinations.ConfiguredCount != 1 || len(s.LogDestinations.Entries) != 1 {
		t.Fatal("declared policy or explicit zero origin lost")
	}
	for _, row := range s.LogDestinations.Entries[0].Settings {
		if row.Source == nil || *row.Source != "yaml" {
			t.Fatal("explicit defaults lost")
		}
	}
	encoded, _ := json.Marshal([]any{c.Realtime.PolicySettings(true), c.VectorPolicySettings(), s})
	for _, private := range []string{"private-", "PRIVATE_", "https://", "token_env", "endpoint", "ocr_model", "names"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("safe summary leaked %s", private)
		}
	}
	if settings := c.Realtime.PolicySettings(true).Settings; len(settings) != 4 || settings[2].Value == nil || *settings[2].Value != "1" {
		t.Fatal("per-key projection not count-only")
	}
	copy := Config{Features: maps.Clone(c.Features), Realtime: c.Realtime, SecretManager: c.SecretManager, VectorStores: c.VectorStores, LogDestinations: append([]LogDestination{}, c.LogDestinations...)}
	if !reflect.DeepEqual(c.IntegrationPolicySettings(), copy.IntegrationPolicySettings()) {
		t.Fatal("value copy dropped policy origins")
	}
	c, err = decodeConfig([]byte("version: 1"), true)
	if err != nil {
		t.Fatal(err)
	}
	s = c.IntegrationPolicySettings()
	if s.SecretManager.Configured == nil || *s.SecretManager.Configured || s.SecretManager.Kind != nil || s.LogDestinations.ConfiguredCount == nil || *s.LogDestinations.ConfiguredCount != 0 || len(s.LogDestinations.Entries) != 0 {
		t.Fatal("empty decoded defaults not known")
	}
}

func TestDomainSettingsUnknownInvalidAndStrictShape(t *testing.T) {
	c := &Config{}
	for _, s := range []DomainPolicySettings{c.Realtime.PolicySettings(false), c.VectorPolicySettings()} {
		for _, r := range s.Settings {
			if r.Value != nil || r.Source != nil {
				t.Fatal("programmatic factory invented source")
			}
		}
	}
	s := c.IntegrationPolicySettings()
	if s.SecretManager.Configured != nil || s.SecretManager.Kind != nil || s.LogDestinations.ConfiguredCount != nil {
		t.Fatal("unknown declaration invented")
	}
	c, err := decodeConfig([]byte("realtime: {max_sessions_per_key: -1}\nvector_stores: {chunk_chars: 200, chunk_overlap: 100}"), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []DomainPolicySettings{c.Realtime.PolicySettings(false), c.VectorPolicySettings()} {
		for _, r := range s.Settings {
			if r.Value != nil || r.Source != nil {
				t.Fatal("invalid inactive policy projected")
			}
		}
	}
	for _, raw := range []string{"realtime: {private-field: 1}", "vector_stores: {max_chunks: 1.0}", "secret_manager: {refresh_seconds: 0.0}", "log_destinations: [{max_batch: 0.0}]"} {
		if _, err := decodeConfig([]byte(raw), true); err == nil || strings.Contains(err.Error(), "private-field") {
			t.Fatal("strict/safe decode changed")
		}
	}
}

func TestApplicationVectorSummaryRejectsOddHalfEvenWhenDisabled(t *testing.T) {
	c, err := decodeConfig([]byte("vector_stores: {chunk_chars: 201, chunk_overlap: 100}"), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c.VectorPolicySettings().Settings {
		if r.Value != nil || r.Source != nil {
			t.Fatal("invalid applied policy advertised")
		}
	}
}
