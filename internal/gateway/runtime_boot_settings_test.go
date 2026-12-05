package gateway

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestRuntimeSettingsFactoryVisibilityAndAdjacentMetadata(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["boot_settings_view"] = true
	view := infrastructureView(c, s.limits)
	runtime, ok := view["runtime_settings"].(config.RuntimeBootSummary)
	if !ok || len(runtime.Configured) != 3 || !runtime.RestartRequired || runtime.Applied.GCPercent != nil || runtime.Applied.MemoryLimitBytes != nil {
		t.Fatal("uncaptured runtime invented applied state")
	}
	for _, row := range runtime.Configured {
		if row.Value != nil || row.Source != nil {
			t.Fatal("uncaptured policy invented provenance")
		}
	}
	if len(view["settings"].([]config.BootSetting)) != 4 || len(view["lifecycle_settings"].([]config.BootSetting)) != 2 {
		t.Fatal("existing row cardinality changed")
	}
	if _, ok := view["healthcheck_target"]; !ok {
		t.Fatal("existing health summary removed")
	}
	c.Features["boot_settings_view"] = false
	if _, ok := infrastructureView(c, s.limits)["runtime_settings"]; ok {
		t.Fatal("disabled view exposed runtime")
	}
}

func TestRuntimeSettingsCaptureSurvivesVersionedVisibilityPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	t.Setenv("RUNTIME_DATABASE_FIXTURE", dsn)
	s.base.Storage.DatabaseURLEnv = "RUNTIME_DATABASE_FIXTURE"
	s.base.Features["boot_settings_view"], s.base.Features["feature_management"] = true, true
	gc, share, mib := 0, 0.75, int64(0)
	captured, err := (config.RuntimeConfig{GCPercent: &gc, MemoryLimitShare: &share, MemoryLimitMiB: &mib}).WithApplied(100, math.MaxInt64, "environment", "environment")
	if err != nil {
		t.Fatal(err)
	}
	s.base.Runtime = captured
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(visible bool) {
		t.Helper()
		res := adminGet(s, "/api/v1/admin/config", cookie)
		if res.Code != 200 {
			t.Fatal("admin runtime read failed")
		}
		var body struct {
			Infrastructure map[string]json.RawMessage `json:"infrastructure"`
		}
		if json.Unmarshal(res.Body.Bytes(), &body) != nil {
			t.Fatal("invalid admin JSON")
		}
		raw, ok := body.Infrastructure["runtime_settings"]
		if ok != visible {
			t.Fatal("runtime view visibility mismatch")
		}
		if visible {
			var summary config.RuntimeBootSummary
			if json.Unmarshal(raw, &summary) != nil || !reflect.DeepEqual(summary, captured.Summary()) {
				t.Fatal("runtime capture reset/rounded")
			}
			if !strings.Contains(string(raw), `"memory_limit_bytes":"9223372036854775807"`) {
				t.Fatal("exact runtime bytes not JSON string")
			}
			for _, private := range []string{"GOGC", "GOMEMLIMIT", "RUNTIME_DATABASE_FIXTURE", "http://"} {
				if strings.Contains(string(raw), private) {
					t.Fatal("private input leaked")
				}
			}
		}
		if !reflect.DeepEqual(s.config.Load().Runtime, captured) {
			t.Fatal("control refresh changed runtime capture")
		}
	}
	read(true)
	if adminGet(s, "/api/v1/admin/config", "").Code != 401 {
		t.Fatal("unauthorized runtime metadata read")
	}
	csrf := strings.Split(cookie, ".")[1]
	for _, visible := range []bool{false, true} {
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "enabled": visible})
		if res := adminProviderRequest(s, "PUT", "/api/v1/admin/features/boot_settings_view", cookie, csrf, string(body)); res.Code != 200 {
			t.Fatal("runtime view flag mutation failed")
		}
		read(visible)
	}
	clone, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	*clone.Runtime.GCPercent = 1
	if *s.base.Runtime.GCPercent != 0 || !reflect.DeepEqual(clone.Runtime.Summary(), captured.Summary()) {
		t.Fatal("candidate raw policy aliases baseline or rewrites startup metadata")
	}
}
