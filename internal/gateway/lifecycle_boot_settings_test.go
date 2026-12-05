package gateway

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestLifecycleSettingsUncapturedAndVisibility(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["boot_settings_view"] = true
	view := infrastructureView(c, s.limits)
	rows, ok := view["lifecycle_settings"].([]config.BootSetting)
	if !ok || len(rows) != 2 {
		t.Fatal("missing separate lifecycle rows")
	}
	for _, row := range rows {
		if row.Value != nil || row.Source != nil {
			t.Fatal("uncaptured metadata fabricated")
		}
	}
	if len(view["settings"].([]config.BootSetting)) != 4 {
		t.Fatal("HTTP cardinality changed")
	}
	c.Features["boot_settings_view"] = false
	if _, ok := infrastructureView(c, s.limits)["lifecycle_settings"]; ok {
		t.Fatal("disabled view exposed lifecycle")
	}
}

// In a Kubernetes Pod the drain row reports the 10s default it applied;
// the console and the OpenAPI schema accept exactly 2s or 10s for it.
func TestLifecycleSettingsReportPodDefault(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["boot_settings_view"] = true
	captured, err := (config.LifecycleConfig{}).Capture(func(name string) string {
		if name == "KUBERNETES_SERVICE_HOST" {
			return "10.0.0.1"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	c.Lifecycle = captured
	rows := infrastructureView(c, s.limits)["lifecycle_settings"].([]config.BootSetting)
	if rows[0].Default != "10s" || *rows[0].Value != "10s" || *rows[0].Source != "default" || rows[1].Default != "2m10s" {
		t.Fatalf("pod rows %+v", rows)
	}
}

func TestLifecycleSettingsVersionedVisibilityPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	t.Setenv("LIFECYCLE_DATABASE_FIXTURE", dsn)
	s.base.Storage.DatabaseURLEnv = "LIFECYCLE_DATABASE_FIXTURE"
	s.base.Features["boot_settings_view"], s.base.Features["feature_management"] = true, true
	captured, err := (config.LifecycleConfig{DrainDelay: "0s", ShutdownTimeout: "11s"}).Capture(func(name string) string {
		if name == "GATEWAY_SHUTDOWN_TIMEOUT" {
			return "13s"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	s.base.Lifecycle = captured
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(visible bool) {
		t.Helper()
		res := adminGet(s, "/api/v1/admin/config", cookie)
		if res.Code != 200 {
			t.Fatal("admin read failed")
		}
		var payload struct {
			Infrastructure map[string]json.RawMessage `json:"infrastructure"`
		}
		if json.Unmarshal(res.Body.Bytes(), &payload) != nil {
			t.Fatal("invalid config response")
		}
		raw, ok := payload.Infrastructure["lifecycle_settings"]
		if ok != visible {
			t.Fatal("visibility mismatch")
		}
		if visible {
			var rows []config.BootSetting
			if json.Unmarshal(raw, &rows) != nil || !reflect.DeepEqual(rows, captured.Settings()) {
				t.Fatal("applied/source reset")
			}
			for _, private := range []string{"GATEWAY_", "LIFECYCLE_DATABASE_FIXTURE", "http://"} {
				if strings.Contains(string(raw), private) {
					t.Fatal("private input disclosed")
				}
			}
		}
		if !reflect.DeepEqual(s.config.Load().Lifecycle, captured) {
			t.Fatal("refresh changed consumed lifecycle capture")
		}
	}
	read(true)
	if adminGet(s, "/api/v1/admin/config", "").Code != 401 {
		t.Fatal("unauthorized metadata read")
	}
	csrf := strings.Split(cookie, ".")[1]
	for _, visible := range []bool{false, true} {
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "enabled": visible})
		res := adminProviderRequest(s, "PUT", "/api/v1/admin/features/boot_settings_view", cookie, csrf, string(body))
		if res.Code != 200 {
			t.Fatal("versioned flag mutation failed")
		}
		read(visible)
	}
	clone, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	clone.Lifecycle.DrainDelay = "private-raw-edit-canary"
	if !reflect.DeepEqual(clone.Lifecycle.Settings(), captured.Settings()) || s.base.Lifecycle.DrainDelay != "0s" {
		t.Fatal("clone/reset of lifecycle capture")
	}
}
