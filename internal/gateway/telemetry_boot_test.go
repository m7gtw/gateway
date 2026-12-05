package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func capturePrivateTelemetry() config.Telemetry {
	return (config.Telemetry{OTLP: config.OTLPEndpoints{LogsEndpoint: "https://otel-yaml.private.invalid/custom/logs", TracesEndpoint: "https://otel-yaml.private.invalid/custom/traces"}}).Capture(true, true, func(name string) string {
		if name == "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT" {
			return "https://otel-env.private.invalid/secret-marker/logs"
		}
		return ""
	})
}
func requireSafeTelemetry(t *testing.T, c *config.Config) {
	t.Helper()
	limits, err := c.Network.Admission(0, false)
	if err != nil {
		t.Fatal(err)
	}
	view := infrastructureView(c, limits)
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"otel-yaml.private.invalid", "otel-env.private.invalid", "secret-marker", "OTEL_EXPORTER_", "https://", "logs_endpoint", "traces_endpoint"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("private endpoint material escaped safe metadata: %s", private)
		}
	}
	var data struct {
		Telemetry config.TelemetryBootSummary `json:"telemetry"`
	}
	if json.Unmarshal(raw, &data) != nil {
		t.Fatal("invalid infrastructure JSON")
	}
	if !data.Telemetry.Logs.Enabled || !data.Telemetry.Logs.Configured || data.Telemetry.Logs.Source == nil || *data.Telemetry.Logs.Source != "environment" || !data.Telemetry.Logs.RestartRequired {
		t.Fatal("captured logs metadata lost")
	}
	if !data.Telemetry.Traces.Enabled || !data.Telemetry.Traces.Configured || data.Telemetry.Traces.Source == nil || *data.Telemetry.Traces.Source != "yaml" || !data.Telemetry.Traces.RestartRequired {
		t.Fatal("captured traces metadata lost")
	}
}

func TestTelemetryBootCloneAndSafeAdminProjection(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.base
	c.Features["otlp_logs"], c.Features["otlp_traces"] = true, true
	c.Telemetry = capturePrivateTelemetry()
	clone, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := clone.Telemetry.LogsEndpoint()
	if err != nil || got != "https://otel-env.private.invalid/secret-marker/logs" {
		t.Fatal("private boot endpoint lost on configuration clone")
	}
	clone.Telemetry.OTLP.LogsEndpoint = "https://changed.private.invalid/latent"
	if c.Telemetry.OTLP.LogsEndpoint == clone.Telemetry.OTLP.LogsEndpoint {
		t.Fatal("declared clone mutated source")
	}
	requireSafeTelemetry(t, c)
	requireSafeTelemetry(t, clone)
	response := adminGet(s, "/api/v1/admin/config", cookie)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"telemetry"`) {
		t.Fatal("global admin lacks safe telemetry metadata")
	}
	for _, private := range []string{"otel-yaml.private.invalid", "otel-env.private.invalid", "secret-marker", "OTEL_EXPORTER_"} {
		if strings.Contains(response.Body.String(), private) {
			t.Fatal("admin configuration exposed private telemetry")
		}
	}
	if adminGet(s, "/api/v1/admin/config", "").Code != 401 {
		t.Fatal("anonymous access to boot configuration allowed")
	}
	// A programmatic factory that skipped main's capture may know the flags,
	// but it has no proof of an applied destination or environment provenance.
	plain := fixture(t).base
	plain.Features["otlp_logs"] = true
	summary := plain.Telemetry.Summary(true, false, false)
	if !summary.Logs.Enabled || summary.Logs.Configured || summary.Logs.Source != nil {
		t.Fatal("factory fabricated applied telemetry")
	}
}

func TestTelemetryBootSurvivesFeatureAndModelRefreshPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, _ := adminFixture(t)
	s.base.Storage.DatabaseURLEnv = "TEST_TELEMETRY_BOOT_DB"
	t.Setenv("TEST_TELEMETRY_BOOT_DB", url)
	s.base.Features["otlp_logs"], s.base.Features["otlp_traces"] = true, true
	s.base.Telemetry = capturePrivateTelemetry()
	s.SetStore(db, 0)
	ctx := context.Background()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	requireSafeTelemetry(t, s.config.Load())
	enabled := true
	if _, err := db.SetFeatureOverride(ctx, "stream_usage", &enabled, s.version.Load(), "telemetry-feature-refresh"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	requireSafeTelemetry(t, s.config.Load())
	model := s.config.Load().Models[0]
	model.RequestTimeout = "3s"
	if _, err := db.UpsertModel(ctx, model, s.version.Load(), "telemetry-model-refresh"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	requireSafeTelemetry(t, s.config.Load())
	got, err := s.config.Load().Telemetry.LogsEndpoint()
	if err != nil || got != "https://otel-env.private.invalid/secret-marker/logs" {
		t.Fatal("applied endpoint replaced during model refresh")
	}
}
