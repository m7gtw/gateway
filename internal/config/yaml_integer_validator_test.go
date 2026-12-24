package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

const integerValidatorBase = `version: 1
keys:
 - id: local
   kind: virtual
   principal: application
   team: platform
   sha256_env: INTEGER_VALIDATOR_HASH
   allowed_models: [model]
providers:
 - id: upstream
   protocol: openai
   base_url: https://provider.example.test/v1
   api_key_env: INTEGER_VALIDATOR_PROVIDER
models:
 - id: model
   targets:
    - provider: upstream
      model: upstream-model
`

func integerValidatorEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("INTEGER_VALIDATOR_HASH", strings.Repeat("cd", 32))
	t.Setenv("INTEGER_VALIDATOR_PROVIDER", "synthetic-only")
	t.Setenv(config.DefaultDatabaseURLEnv, "postgres://127.0.0.1:1/gateway")
}

func loadIntegerValidatorYAML(t *testing.T, extra string) (*config.Config, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, []byte(integerValidatorBase+extra+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return config.Load(file)
}

// Validate what yaml.v3 actually consumes: earlier merge-sequence entries win,
// and a local field shadows every merged value, wherever the field is written.
func TestYAMLIntegerValidatorEffectiveMergePrecedence(t *testing.T) {
	integerValidatorEnvironment(t)
	for _, tc := range []struct {
		name, body string
		valid      bool
		count      int
	}{
		{"sequence first integer wins", "network: {<<: [{max_relay_streams: 2}, {max_relay_streams: 1.5}]}", true, 2},
		{"sequence first fraction wins", "network: {<<: [{max_relay_streams: 1.5}, {max_relay_streams: 2}]}", false, 0},
		{"local before merge wins", "network: {max_relay_streams: 3, <<: {max_relay_streams: 1.5}}", true, 3},
		{"local shadows sequence", "network: {<<: [{max_relay_streams: 1.5}, {max_relay_streams: 2.5}], max_relay_streams: 4}", true, 4},
		{"nested integer", "network: {<<: {<<: {max_relay_streams: 2}}}", true, 2},
		{"nested fraction", "network: {<<: {<<: {max_relay_streams: 2.5}}}", false, 0},
		{"nested shadow", "network: {<<: {<<: {max_relay_streams: 2.5}, max_relay_streams: 5}}", true, 5},
		{"alias reused by integer fields", "network: {max_relay_streams: &n 2, max_inflight_requests: *n}", true, 2},
		{"fractional alias", "network: {max_relay_streams: &n 2.5, max_inflight_requests: *n}", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := loadIntegerValidatorYAML(t, tc.body)
			if (err == nil) != tc.valid {
				t.Fatalf("expected valid=%v; got valid=%v", tc.valid, err == nil)
			}
			if err == nil && c.Network.MaxRelayStreams != tc.count {
				t.Fatalf("effective count=%d; want %d", c.Network.MaxRelayStreams, tc.count)
			}
		})
	}
}

func TestYAMLIntegerValidatorDiagnosticsHideDynamicValues(t *testing.T) {
	integerValidatorEnvironment(t)
	const private = "INTEGER_VALIDATOR_PRIVATE_SENTINEL"
	for _, tc := range []struct{ name, body string }{
		{"dynamic key and fraction", "realtime: {key_session_limits: {" + private + ": 1.5}}"},
		{"dynamic key and invalid integer tag", "realtime: {key_session_limits: {" + private + ": !!int " + private + "}}"},
		{"unresolved alias", "network: {max_relay_streams: *" + private + "}"},
		{"second document", "network: {max_relay_streams: 2}\n---\n" + private + ": 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadIntegerValidatorYAML(t, tc.body)
			if err == nil {
				t.Fatal("invalid integer/document was accepted")
			}
			if strings.Contains(err.Error(), private) {
				t.Fatal("configuration diagnostic disclosed a scalar, dynamic key or alias")
			}
		})
	}
}

func TestYAMLIntegerValidatorPreservesRawDefaultProvenance(t *testing.T) {
	integerValidatorEnvironment(t)
	for _, tc := range []struct{ name, body, source string }{
		{"omitted", "network: {}", config.LimitFromDefault},
		{"zero sentinel", "network: {admission_memory_percent: 0, stream_reservation_kib: 0}", config.LimitFromDefault},
		{"explicit defaults", "network: {admission_memory_percent: 50, stream_reservation_kib: 80}", config.LimitFromYAML},
		{"merged defaults", "network: {<<: {admission_memory_percent: 50, stream_reservation_kib: 80}}", config.LimitFromYAML},
		{"local reset shadows fractions", "network: {<<: {admission_memory_percent: 1.5, stream_reservation_kib: 3.5}, admission_memory_percent: 0, stream_reservation_kib: 0}", config.LimitFromDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := loadIntegerValidatorYAML(t, tc.body)
			if err != nil {
				t.Fatal("valid effective integer settings were rejected")
			}
			limits, err := c.Network.Admission(384<<20, true)
			if err != nil {
				t.Fatal(err)
			}
			if limits.MemoryPercent != 50 || limits.StreamReservationBytes != 80<<10 || limits.MemoryPercentSource != tc.source || limits.StreamReservationSource != tc.source {
				t.Fatal("effective default values or provenance changed")
			}
			wantPercent, wantReservation := 0, 0
			if tc.source == config.LimitFromYAML {
				wantPercent, wantReservation = 50, 80
			}
			if c.Network.AdmissionMemoryPercent != wantPercent || c.Network.StreamReservationKiB != wantReservation {
				t.Fatal("raw settings were normalized, losing omission/default provenance")
			}
		})
	}
}
