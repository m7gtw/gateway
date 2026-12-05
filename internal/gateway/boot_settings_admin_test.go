package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestBootSettingsManagementPostgresDesiredAppliedRestartAndGuards(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	one, cookie := adminFixture(t)
	c := one.base
	t.Setenv("TEST_BOOT_DATABASE", dsn)
	c.Storage.DatabaseURLEnv = "TEST_BOOT_DATABASE"
	c.Features["boot_settings_management"] = true
	var err error
	c.Server, err = (config.ServerConfig{ReadTimeout: "45s", ReadHeaderTimeout: "7s", IdleTimeout: "2m"}).Capture(nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Server, err = c.Server.CaptureHealthcheck(":8080", nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := c.Server.HealthcheckSummary()
	one.SetStore(db, 0)
	if err = one.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	original := one.base
	if _, err = one.AdoptBootSettings(); err != nil {
		t.Fatal(err)
	}
	if one.base == original || one.config.Load() == original {
		t.Fatal("startup mutated published baseline")
	}
	if _, err = one.AdoptBootSettings(); err == nil {
		t.Fatal("second adoption accepted")
	}
	csrf := strings.Split(cookie, ".")[1]
	write := func(method, body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/admin/boot-settings", strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("X-Request-Id", "boot-action")
		w := httptest.NewRecorder()
		one.Handler().ServeHTTP(w, r)
		return w
	}
	view := func(s *Server) map[string]json.RawMessage {
		w := adminGet(s, "/api/v1/admin/boot-settings?parameter_catalog_version=25", cookie)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("view %d %s", w.Code, w.Body.String())
		}
		var v map[string]json.RawMessage
		if json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v) != 9 {
			t.Fatal("closed nine-field DTO")
		}
		return v
	}
	initial := view(one)
	if string(initial["pending_restart"]) != "false" || string(initial["override"]) != "null" || len(initial["process_instance_id"]) < 3 {
		t.Fatal("initial state")
	}
	version := one.version.Load()
	body := fmt.Sprintf(`{"version":%d,"server":{"read_timeout":"30s","read_header_timeout":"5s","idle_timeout":"1m","listen_backlog":300}}`, version)
	for _, bad := range []string{strings.Replace(body, `300`, `199`, 1), strings.Replace(body, `300`, `65536`, 1), strings.Replace(body, `300`, `"300"`, 1), strings.Replace(body, `300`, `null`, 1), strings.Replace(body, `300`, `300.5`, 1), `{}`, `{"version":0,"server":null}`, strings.Replace(body, `"version":`, `"Version":`, 1), strings.Replace(body, `"idle_timeout":"1m"`, `"idle_timeout":"1m","idle_timeout":"2m"`, 1), strings.Replace(body, `"idle_timeout":"1m"`, `"idle_timeout":"0s"`, 1), strings.Replace(body, `"server":`, `"server":null,"server":`, 1), body + `{}`} {
		if w := write("PUT", bad, csrf); w.Code != 400 {
			t.Fatalf("invalid %d %s", w.Code, w.Body.String())
		}
	}
	if w := write("PUT", body, "invalid"); w.Code != 403 {
		t.Fatal("CSRF")
	}
	if one.version.Load() != version {
		t.Fatal("negative changed version")
	}
	applied, _ := one.config.Load().Server.HTTPBootState()
	if w := write("PUT", body, csrf); w.Code != 204 {
		t.Fatalf("save %d %s", w.Code, w.Body.String())
	}
	saved := view(one)
	if string(saved["pending_restart"]) != "true" || string(saved["applied"]) != string(initial["applied"]) || !strings.Contains(string(saved["desired_sources"]), "console") {
		t.Fatal("save changed active listener or failed desired")
	}
	if !strings.Contains(string(saved["override"]), `"listen_backlog":300`) || !strings.Contains(string(saved["desired"]), `"listen_backlog":300`) || !strings.Contains(string(initial["applied"]), `"listen_backlog":4096`) {
		t.Fatal("backlog choice not carried to the next startup", string(saved["desired"]))
	}
	// Without the V25 selector the restart DTO keeps its earlier members, so
	// a console from before the backlog still reads it; the stored override
	// is shown as stored. A malformed selector is refused.
	legacy := adminGet(one, "/api/v1/admin/boot-settings", cookie)
	var old map[string]json.RawMessage
	if legacy.Code != 200 || json.Unmarshal(legacy.Body.Bytes(), &old) != nil || len(old) != 9 {
		t.Fatal("legacy restart DTO", legacy.Code)
	}
	for _, k := range []string{"desired", "applied"} {
		if string(old[k]) != strings.Replace(string(saved[k]), `,"listen_backlog":`+map[string]string{"desired": "300", "applied": "4096"}[k], "", 1) {
			t.Fatal("legacy policy shape", k, string(old[k]))
		}
	}
	for _, k := range []string{"desired_sources", "applied_sources"} {
		var sources map[string]string
		if json.Unmarshal(old[k], &sources) != nil || len(sources) != 3 || sources["listen_backlog"] != "" {
			t.Fatal("legacy sources shape", k, string(old[k]))
		}
	}
	for _, q := range []string{"?parameter_catalog_version=28", "?parameter_catalog_version=25&parameter_catalog_version=25", "?parameter_catalog_version=x"} {
		if adminGet(one, "/api/v1/admin/boot-settings"+q, cookie).Code != 400 {
			t.Fatal("invalid restart selector accepted", q)
		}
	}
	if !reflect.DeepEqual(probe, one.config.Load().Server.HealthcheckSummary()) {
		t.Fatal("private healthcheck capture lost")
	}
	now, _ := one.config.Load().Server.HTTPBootState()
	if *now != *applied {
		t.Fatal("runtime HTTP capture changed")
	}
	if w := write("PUT", body, csrf); w.Code != 409 {
		t.Fatal("stale save accepted")
	}
	// An explicit default backlog is the same console choice as omission and
	// is stored without the field: a replica before this change refuses a
	// fourth field, and that would fail its whole control snapshot and boot.
	explicitDefault := strings.Replace(strings.Replace(body, `300`, `4096`, 1), fmt.Sprintf(`"version":%d`, version), fmt.Sprintf(`"version":%d`, one.version.Load()), 1)
	if w := write("PUT", explicitDefault, csrf); w.Code != 204 {
		t.Fatalf("explicit default save %d %s", w.Code, w.Body.String())
	}
	if got := view(one)["override"]; strings.Contains(string(got), "listen_backlog") {
		t.Fatal("explicit default backlog stored", string(got))
	}
	restore := strings.Replace(body, fmt.Sprintf(`"version":%d`, version), fmt.Sprintf(`"version":%d`, one.version.Load()), 1)
	if w := write("PUT", restore, csrf); w.Code != 204 {
		t.Fatal("restore backlog save", w.Code)
	}
	two := New(c, nil)
	two.SetStore(db, 0)
	if err = two.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = two.AdoptBootSettings(); err != nil {
		t.Fatal(err)
	}
	adopted := view(two)
	if string(adopted["pending_restart"]) != "false" || string(adopted["applied"]) != string(saved["desired"]) {
		t.Fatal("restart did not adopt")
	}
	for _, row := range two.config.Load().Server.Settings() {
		if row.Value != nil || row.Source != nil {
			t.Fatal("legacy source contract changed")
		}
	}
	version = one.version.Load()
	if w := write("DELETE", fmt.Sprintf(`{"version":%d,"server":null}`, version), csrf); w.Code != 400 {
		t.Fatal("DELETE extra accepted")
	}
	if w := write("DELETE", fmt.Sprintf(`{"version":%d}`, version), csrf); w.Code != 204 {
		t.Fatal("revert")
	}
	reverted := view(one)
	if string(reverted["pending_restart"]) != "false" || string(reverted["override"]) != "null" {
		t.Fatal("revert did not restore YAML desired")
	}
	if err = two.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	if string(view(two)["pending_restart"]) != "true" {
		t.Fatal("adopted process did not need revert restart")
	}
	if w := write("DELETE", fmt.Sprintf(`{"version":%d}`, one.version.Load()), csrf); w.Code != 404 {
		t.Fatal("missing revert")
	}
	// Unowned factories may inspect only paired unknowns, never claim a listener.
	unowned := New(c, nil)
	unowned.SetStore(db, 0)
	if err = unowned.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	unknown := view(unowned)
	for _, k := range []string{"desired", "desired_sources", "applied", "applied_sources", "pending_restart"} {
		if string(unknown[k]) != "null" {
			t.Fatal("unowned metadata invented", k)
		}
	}
	r := httptest.NewRequest("PUT", "/api/v1/admin/boot-settings", strings.NewReader(fmt.Sprintf(`{"version":%d,"server":{"read_timeout":"","read_header_timeout":"","idle_timeout":""}}`, unowned.version.Load())))
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-CSRF-Token", csrf)
	w := httptest.NewRecorder()
	unowned.Handler().ServeHTTP(w, r)
	if w.Code != 503 {
		t.Fatal("unowned write accepted")
	}
	for _, role := range []string{"viewer", "operator", "user", "team_admin", "team_viewer", "unknown"} {
		if consolePermissions(role)["boot_settings:manage"] || consolePermissions(role)["boot_settings:read"] != (role == "viewer") {
			t.Fatal("role ceiling", role)
		}
	}
	editLiveConfig(one, func(cfg *liveConfig) { cfg.Features["boot_settings_management"] = false })
	if adminGet(one, "/api/v1/admin/boot-settings", cookie).Code != 404 {
		t.Fatal("disabled feature available")
	}
}

func TestBootSettingsSourceOnlyPendingAndEnvironmentCapture(t *testing.T) {
	one, _ := adminFixture(t)
	var err error
	one.base.Server, err = (config.ServerConfig{}).Capture(func(k string) string {
		if k == "GATEWAY_HTTP_READ_TIMEOUT" {
			return "30s"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = one.AdoptBootSettings(); err != nil {
		t.Fatal(err)
	}
	applied, as := one.config.Load().Server.HTTPBootState()
	desired, err := one.base.Server.SelectHTTPBootPolicy(&config.HTTPBootPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	values, sources := desired.HTTPBootState()
	if *values != *applied || sources.ReadTimeout != "environment" || as.ReadTimeout != "environment" || *sources == *as {
		t.Fatal("source-only adoption must require restart while ENV stays captured")
	}
}

func TestBootSettingsPersistedFlagBootstrapPostgres(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	one, _ := adminFixture(t)
	c := one.base
	t.Setenv("TEST_BOOT_FLAG_DATABASE", dsn)
	c.Storage.DatabaseURLEnv = "TEST_BOOT_FLAG_DATABASE"
	c.Features["feature_management"] = true
	c.Features["boot_settings_management"] = false
	var err error
	c.Server, err = (config.ServerConfig{}).Capture(nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := db.ControlSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	enabled := true
	version, err := db.SetFeatureOverride(context.Background(), "boot_settings_management", &enabled, snap.Version, "flag-bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	policy := config.HTTPBootPolicy{ReadTimeout: "40s", ReadHeaderTimeout: "8s", IdleTimeout: "2m"}
	if _, err = db.SetBootSettings(context.Background(), &policy, version, "policy-bootstrap"); err != nil {
		t.Fatal(err)
	}
	one.SetStore(db, 0)
	if err = one.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	selected, err := one.AdoptBootSettings()
	if err != nil {
		t.Fatal(err)
	}
	values, sources := selected.HTTPBootState()
	// The stored override leaves the backlog at raw zero; the adopted state
	// reports the normalized default under console ownership.
	want := policy
	want.ListenBacklog = 4096
	if *values != want || sources.ReadTimeout != "console" || sources.ListenBacklog != "console" || c.Features["boot_settings_management"] {
		t.Fatal("persisted flag not consumed or raw YAML mutated")
	}
}

// The boot desired policy validates against the assembled snapshot, including
// later-managed cache fields; a memory YAML baseline is valid before a remote
// cache and its distributed flag are selected together in persisted control.
func TestBootSettingsManagedCacheSnapshotPostgres(t *testing.T) {
	original, cookie, redisURL, _ := cacheAdminFixture(t)
	c := original.base
	c.Features["boot_settings_management"] = true
	var err error
	c.Server, err = (config.ServerConfig{}).Capture(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := New(c, nil)
	s.SetStore(original.store, 0)
	t.Cleanup(func() {
		if active := s.exactCache.Load(); active != nil && active.remote != nil {
			if err := active.remote.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	ctx := context.Background()
	if err = s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AdoptBootSettings(); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	w := adminProviderRequest(s, "PUT", "/api/v1/admin/cache-backend", cookie, csrf, cacheBody(s.version.Load(), map[string]any{"backend": "redis", "namespace": "boot_coexist", "url": redisURL, "allow_insecure": true}))
	if w.Code != 200 {
		t.Fatalf("managed cache %d %s", w.Code, w.Body.String())
	}
	enabled := true
	version, err := s.store.SetFeatureOverride(ctx, "distributed_exact_cache", &enabled, s.version.Load(), "mixed-cache-flag")
	if err != nil {
		t.Fatal(err)
	}
	policy := config.HTTPBootPolicy{}
	if _, err = s.store.SetBootSettings(ctx, &policy, version, "mixed-boot-policy"); err != nil {
		t.Fatal(err)
	}
	if err = s.RefreshControl(ctx); err != nil {
		t.Fatalf("legal complete snapshot rejected: %v", err)
	}
	if s.config.Load().CacheBackend.Kind() != "redis" || !s.config.Load().Features["distributed_exact_cache"] || s.bootSettingsDesired == nil {
		t.Fatal("assembled desired snapshot incomplete")
	}
}
