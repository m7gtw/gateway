package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

// A management flag turned off leaves only the YAML in force; the stored
// console override stays in the snapshot and applies again when the flag is
// turned back on.
func TestManagementFlagOffIgnoresStoredOverrideUntilTurnedBackOn(t *testing.T) {
	threshold := 9
	prices := []config.ManualPrice{{ProviderID: "console-provider", ModelID: "console-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	cacheBody, _ := json.Marshal(config.ManagedCacheBackend{Backend: "memory", MaxEntries: 7})
	cases := []struct {
		flag    string
		deps    []string
		set     func(*controlrepo.Snapshot)
		applied func(*config.Config) bool
	}{
		{"resilience_management", []string{"circuit_breaker", "ui"},
			func(s *controlrepo.Snapshot) {
				s.Resiliency = &config.ResiliencyConfig{CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: &threshold, OpenDuration: "45s"}}
			},
			func(c *config.Config) bool {
				n, _ := c.Resiliency.CircuitBreaker.Settings()
				return n == threshold && c.ResiliencySource == "console"
			}},
		{"price_book_management", []string{"ui", "manual_price_catalog"},
			func(s *controlrepo.Snapshot) { s.PriceBook = &prices },
			func(c *config.Config) bool { return c.PriceBookSource == "console" && len(c.PriceBook) == 1 }},
		{"cache_backend_management", []string{"ui", "exact_cache"},
			func(s *controlrepo.Snapshot) { s.CacheBackend = &controlrepo.CacheBackendRecord{Body: cacheBody} },
			func(c *config.Config) bool {
				return c.CacheBackend.Source == "console" && c.CacheBackend.MaxEntries == 7
			}},
		{"stream_timeout_management", []string{"stream_timeouts", "ui"},
			func(s *controlrepo.Snapshot) { s.StreamClocks = &config.StreamTimeouts{Idle: "17s"} },
			func(c *config.Config) bool { return c.StreamClocks(nil).Idle.String() == "17s" }},
		{"usage_tag_management", []string{"usage_analytics", "usage_tags", "ui"},
			func(s *controlrepo.Snapshot) {
				s.UsageTags = &config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod"}}}
			},
			func(c *config.Config) bool { return c.UsageTagsSource == "console" }},
		{"branding_management", []string{"console_branding", "ui"},
			func(s *controlrepo.Snapshot) { s.Branding = &config.Branding{ProductName: "Console Brand"} },
			func(c *config.Config) bool {
				return c.Branding.Source == "console" && c.Branding.ProductName == "Console Brand"
			}},
	}
	for _, tc := range cases {
		t.Run(tc.flag, func(t *testing.T) {
			s, _ := adminFixture(t)
			s.base.Storage.DatabaseURLEnv = "TEST_MANAGEMENT_OFF_DATABASE"
			t.Setenv("TEST_MANAGEMENT_OFF_DATABASE", "postgres://fixture@127.0.0.1/unused")
			s.base.Storage.ProviderEncryptionKeyEnv = "TEST_MANAGEMENT_OFF_KEY"
			t.Setenv("TEST_MANAGEMENT_OFF_KEY", strings.Repeat("ab", 32))
			for _, id := range append(tc.deps, tc.flag) {
				s.base.Features[id] = true
			}
			snapshot := controlrepo.Snapshot{Version: 1, Features: map[string]bool{}}
			tc.set(&snapshot)
			for _, step := range []struct {
				on   bool
				want bool
			}{{true, true}, {false, false}, {true, true}} {
				snapshot.Features[tc.flag] = step.on
				c, _, err := s.buildControlCandidate(snapshot)
				if err != nil {
					t.Fatalf("flag %v: %v", step.on, err)
				}
				if got := tc.applied(c); got != step.want {
					t.Fatalf("flag %v: stored override applied = %v, want %v", step.on, got, step.want)
				}
			}
		})
	}
}
