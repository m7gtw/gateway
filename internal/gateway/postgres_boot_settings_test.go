package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestPostgresBootSettingsUncaptured(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	view := infrastructureView(s.config.Load(), s.limits)
	settings, ok := view["database_settings"].(config.PostgresBootSummary)
	if !ok || len(settings.Configured) != 12 {
		t.Fatal("missing bounded PostgreSQL policy/startup-parameter metadata")
	}
	for _, row := range settings.Configured {
		if row.Value != nil || row.Source != nil {
			t.Fatal("unopened factory invented policy source")
		}
	}
	if settings.SessionDefaults.StatementTimeout.Value != nil || settings.SessionDefaults.StatementTimeout.Source != nil {
		t.Fatal("unopened factory invented selected session")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = false })
	if _, ok := infrastructureView(s.config.Load(), s.limits)["database_settings"]; ok {
		t.Fatal("disabled visibility leaked metadata")
	}
}

func TestPostgresBootSettingsRealRefreshAndClone(t *testing.T) {
	_, dsn := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// A pool with the shipped settings, as a replica opens it: the test
	// stores raise their connection bounds.
	db, err := store.OpenConfigured(ctx, dsn, config.Storage{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	loaded := poolLoadedFixture(t, 512)
	facts, known := db.PoolSettingsObservation()
	if !known {
		t.Fatal("real opened store settings unavailable")
	}
	p, err := loaded.Storage.Database.CaptureSettings(facts)
	if err != nil {
		t.Fatal(err)
	}
	s, cookie := adminFixture(t)
	defer s.CloseIdleConnections()
	s.base.Storage.Database = p
	s.base.Storage.DatabaseURLEnv = "POSTGRES_BOOT_TEST_URL"
	t.Setenv("POSTGRES_BOOT_TEST_URL", dsn)
	s.base.Features["feature_management"], s.base.Features["boot_settings_view"] = true, true
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(s.Handler())
	defer httpServer.Close()
	read := func() config.PostgresBootSummary {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, "GET", httpServer.URL+"/api/v1/admin/config", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Cookie", cookie)
		response, err := httpServer.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var body struct {
			Infrastructure struct {
				Postgres config.PostgresBootSummary `json:"database_settings"`
			} `json:"infrastructure"`
		}
		if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&body) != nil {
			t.Fatal("real admin HTTP metadata read failed")
		}
		return body.Infrastructure.Postgres
	}
	want := p.Settings()
	// The default catalog selector keeps the eleven pre-V26 rows.
	if !reflect.DeepEqual(p.SettingsForCatalog(1), read()) {
		t.Fatal("real HTTP lost startup metadata")
	}
	clone, err := cloneConfig(s.config.Load())
	if err != nil || !reflect.DeepEqual(clone.Storage.Database.Settings(), want) {
		t.Fatal("whole snapshot clone dropped PostgreSQL private capture")
	}
	replica, _ := adminFixture(t)
	defer replica.CloseIdleConnections()
	replica.base.Storage = s.base.Storage
	replica.base.Features["feature_management"], replica.base.Features["boot_settings_view"] = true, true
	replica.SetStore(db, 0)
	csrf := strings.Split(cookie, ".")[1]
	for _, method := range []string{"PUT", "DELETE"} {
		payload := fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load())
		if method == "DELETE" {
			payload = fmt.Sprintf(`{"version":%d}`, s.version.Load())
		}
		if response := adminProviderRequest(s, method, "/api/v1/admin/features/metrics_endpoint", cookie, csrf, payload); response.Code != 200 {
			t.Fatal("unrelated controlled feature change failed")
		}
		if err := replica.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(read(), p.SettingsForCatalog(1)) || !reflect.DeepEqual(replica.config.Load().Storage.Database.Settings(), want) {
			t.Fatal("replica/managed refresh rewrote boot policy provenance")
		}
	}
}
