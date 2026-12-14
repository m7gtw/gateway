package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestHTTPBootSettingsUncapturedAndVisibility(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["boot_settings_view"] = true
	view := infrastructureView(c, s.limits)
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	rowsRaw, present := object["settings"]
	if !present {
		t.Fatal("enabled uncaptured factory lacks explicit unavailable settings")
	}
	var rows []map[string]any
	if err := json.Unmarshal(rowsRaw, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 || rows[3]["key"] != "server.listen_backlog" || rows[3]["default"] != "4096" || rows[3]["restart_required"] != true {
		t.Fatalf("settings rows %d", len(rows))
	}
	for _, row := range rows {
		if row["value"] != nil || row["source"] != nil {
			t.Fatal("factory fabricated applied provenance")
		}
	}
	var probe config.HealthcheckTargetSummary
	if err := json.Unmarshal(object["healthcheck_target"], &probe); err != nil || probe.Selection != nil || probe.Source != nil || !probe.RestartRequired {
		t.Fatal("uncaptured probe fabricated selection")
	}
	c.Features["boot_settings_view"] = false
	view = infrastructureView(c, s.limits)
	if _, ok := view["settings"]; ok {
		t.Fatal("disabled visibility exposed settings")
	}
	if _, ok := view["healthcheck_target"]; ok {
		t.Fatal("disabled visibility exposed probe metadata")
	}
}

func TestHTTPBootSettingsSurviveVersionedVisibilityPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	t.Setenv("HTTP_BOOT_DATABASE", dsn)
	s.base.Storage.DatabaseURLEnv = "HTTP_BOOT_DATABASE"
	s.base.Features["boot_settings_view"], s.base.Features["feature_management"] = true, true
	captured, err := (config.ServerConfig{ReadTimeout: "30s", ReadHeaderTimeout: "7s", IdleTimeout: "60s", ListenBacklog: 300}).Capture(func(k string) string {
		if k == "GATEWAY_HTTP_READ_TIMEOUT" {
			return "45s"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if row := captured.Settings()[3]; *row.Value != "300" || *row.Source != "yaml" {
		t.Fatal("captured backlog row", row)
	}
	captured, err = captured.CaptureHealthcheck(":8181", func(string) string { return "http://private-probe:8181/private-readiness" })
	if err != nil {
		t.Fatal(err)
	}
	// Validation normalizes trusted_proxies to its canonical list, as a
	// validated YAML boot already has it; nil and empty both trust no peer.
	if captured.TrustedProxies, err = config.NormalizeSourceCIDRs(captured.TrustedProxies); err != nil {
		t.Fatal(err)
	}
	s.base.Server = captured
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(visible bool) {
		t.Helper()
		response := adminGet(s, "/api/v1/admin/config", cookie)
		if response.Code != 200 {
			t.Fatal("admin settings unavailable")
		}
		if !strings.Contains(response.Body.String(), "Startup YAML / optional environment override / infrastructure rollout") {
			t.Fatal("HTTP source explanation is stale")
		}
		var body struct {
			Infrastructure map[string]json.RawMessage `json:"infrastructure"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		raw, ok := body.Infrastructure["settings"]
		if ok != visible {
			t.Fatal("visibility state not reflected")
		}
		probeRaw, probeVisible := body.Infrastructure["healthcheck_target"]
		if probeVisible != visible {
			t.Fatal("probe summary visibility diverges")
		}
		if probeVisible {
			var summary config.HealthcheckTargetSummary
			if json.Unmarshal(probeRaw, &summary) != nil || !reflect.DeepEqual(summary, captured.HealthcheckSummary()) {
				t.Fatal("probe summary/source changed across refresh")
			}
			for _, private := range []string{"private-probe", "private-readiness", "http://", "GATEWAY_"} {
				if strings.Contains(string(probeRaw), private) {
					t.Fatal("probe summary leaked destination")
				}
			}
		}
		if visible {
			var rows []config.BootSetting
			if err := json.Unmarshal(raw, &rows); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(rows, captured.SettingsForCatalog(1)) || len(rows) != 3 {
				t.Fatal("applied settings or source changed after refresh")
			}
			for _, private := range []string{"GATEWAY_HTTP_READ_TIMEOUT", "HTTP_BOOT_DATABASE"} {
				if strings.Contains(string(raw), private) {
					t.Fatal("private environment name in settings")
				}
			}
		}
		if !reflect.DeepEqual(s.config.Load().Server, captured) {
			t.Fatal("visibility change altered HTTP enforcement snapshot")
		}
	}
	read(true)
	// The listen backlog row is negotiated with metadata V25; every earlier
	// selector keeps exactly the three rows its contract and console expect.
	for version, want := range map[string]int{"1": 3, "24": 3, "25": 4} {
		response := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+version, cookie)
		var body struct {
			Infrastructure struct {
				Settings []config.BootSetting `json:"settings"`
			} `json:"infrastructure"`
		}
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body.Infrastructure.Settings) != want || !reflect.DeepEqual(body.Infrastructure.Settings, captured.Settings()[:want]) {
			t.Fatal("HTTP rows for catalog", version, len(body.Infrastructure.Settings))
		}
	}
	if adminGet(s, "/api/v1/admin/config", "").Code != 401 {
		t.Fatal("anonymous config read")
	}
	csrf := strings.Split(cookie, ".")[1]
	for _, visible := range []bool{false, true} {
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "enabled": visible})
		response := adminProviderRequest(s, "PUT", "/api/v1/admin/features/boot_settings_view", cookie, csrf, string(body))
		if response.Code != 200 {
			t.Fatalf("flag mutation %d %s", response.Code, response.Body.String())
		}
		read(visible)
	}
	clone, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	clone.Server.ReadTimeout = "99s"
	if !reflect.DeepEqual(clone.Server.Settings(), captured.Settings()) || s.base.Server.ReadTimeout != "30s" {
		t.Fatal("raw edit rewrote captured boot values or source")
	}
}
