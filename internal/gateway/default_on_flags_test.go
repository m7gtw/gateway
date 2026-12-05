package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The default-on flags gate behavior every install already had: omitted,
// the routes answer as before; turned off, each answers 404
// feature_disabled.
func TestDefaultOnFlagsGateTheirRoutes(t *testing.T) {
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	routes := []struct{ flag, method, path string }{
		{"emergency_stop", "POST", "/api/admin/panic"},
		{"model_test", "POST", "/api/admin/models/public/test"},
		{"provider_presets", "GET", "/api/admin/provider-presets"},
	}
	for _, route := range routes {
		if got := adminProviderRequest(s, route.method, route.path, cookie, csrf, `{}`); got.Code == 404 && strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatalf("%s %s refused with the flag omitted: %s", route.method, route.path, got.Body.String())
		}
	}
	for _, route := range routes {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[route.flag] = false })
		if got := adminProviderRequest(s, route.method, route.path, cookie, csrf, `{}`); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatalf("%s %s with %s off = %d %s", route.method, route.path, route.flag, got.Code, got.Body.String())
		}
	}
	// With emergency_stop off a stop engaged before stays visible and can
	// be released, never engaged again.
	for _, method := range []string{"GET", "DELETE"} {
		if got := adminProviderRequest(s, method, "/api/admin/panic", cookie, csrf, `{}`); got.Code != 200 {
			t.Fatalf("%s /panic with the flag off = %d %s", method, got.Code, got.Body.String())
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["ui"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["docs_site"] = false })
	for _, path := range []string{"/docs/", "/docs/swagger/", "/llms.txt"} {
		if got := call(s, "GET", path, "", ""); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatalf("%s with docs_site off = %d %s", path, got.Code, got.Body.String())
		}
	}
}

// Off, a wildcard alias stays declared and valid, but no request resolves
// through it, its literal ID included, and /v1/models does not list it.
func TestWildcardAliasesFlag(t *testing.T) {
	c := &config.Config{Models: []config.Model{{ID: "openai/*", Targets: []config.Target{{Provider: "openai", Model: "*"}}}, {ID: "plain"}}}
	if m, ok := c.ResolveModel("openai/gpt-x"); !ok || m == nil {
		t.Fatal("omitted flag must keep wildcard aliases working")
	}
	c.Features = map[string]bool{"wildcard_aliases": false}
	for _, alias := range []string{"openai/gpt-x", "openai/*"} {
		if _, ok := c.ResolveModel(alias); ok {
			t.Fatalf("%s resolved with the flag off", alias)
		}
	}
	if m, ok := c.ResolveModel("plain"); !ok || m.ID != "plain" {
		t.Fatal("plain aliases must keep resolving")
	}
	s := fixture(t, "http://127.0.0.1:1/v1")
	live := s.config.Load()
	live.Features["chat_completions"] = true
	live.Models = append(live.Models, config.Model{ID: "public/*", Targets: []config.Target{{Provider: live.Providers[0].ID, Model: "*"}}})
	live.Keys[0].AllowedModels = append(live.Keys[0].AllowedModels, "public/*")
	listed := func() string { return call(s, "GET", "/v1/models", testToken, "").Body.String() }
	if !strings.Contains(listed(), `"public/*"`) {
		t.Fatalf("wildcard not listed with the flag omitted: %s", listed())
	}
	live.Features["wildcard_aliases"] = false
	if body := listed(); strings.Contains(body, `"public/*"`) || !strings.Contains(body, `"public"`) {
		t.Fatalf("listing with the flag off: %s", body)
	}
	if body := call(s, "GET", "/v1/model/info", testToken, "").Body.String(); strings.Contains(body, `"public/*"`) {
		t.Fatalf("model info lists a wildcard with the flag off: %s", body)
	}
}

// The catalog says where each flag comes from, including "default" for a
// flag the YAML omits. Operators read it (features:read); scoped roles keep
// their allowlisted flag map and no global catalog.
func TestFeatureCatalogSourcesAndReadOnlyRoles(t *testing.T) {
	s, cookie := adminFixture(t)
	s.base.DeclaredFeatures = map[string]bool{"ui": true}
	got := adminGet(s, "/api/admin/config", cookie)
	var out struct {
		Catalog []struct {
			ID      string `json:"id"`
			Source  string `json:"source"`
			Enabled bool   `json:"enabled"`
		} `json:"feature_catalog"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	enabled := map[string]bool{}
	for _, f := range out.Catalog {
		sources[f.ID], enabled[f.ID] = f.Source, f.Enabled
	}
	if sources["ui"] != "yaml" || sources["otlp_logs"] != "default" || sources["docs_site"] != "default" || !enabled["docs_site"] {
		t.Fatalf("sources: ui=%s otlp_logs=%s docs_site=%s(%v)", sources["ui"], sources["otlp_logs"], sources["docs_site"], enabled["docs_site"])
	}
	for _, f := range config.FeatureCatalog {
		if f.ID == "auto_routing" && !strings.Contains(f.Description, "complexity") {
			t.Fatal("auto_routing description must cover the complexity strategy")
		}
	}
	if !consolePermissions("operator")["features:read"] || consolePermissions("operator")["features:manage"] {
		t.Fatal("operators read the catalog and never toggle it")
	}
	for _, role := range []string{"team_viewer", "team_admin", "user"} {
		if consolePermissions(role)["features:read"] {
			t.Fatalf("%s must not read the global flag catalog", role)
		}
	}
}

func TestDefaultOnFlagReversionResponseMatchesActualPostgres(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	defer s.CloseIdleConnections()
	csrf := strings.Split(cookie, ".")[1]
	s.base.Features["feature_management"] = true
	s.base.Storage.DatabaseURLEnv = "LEGACY_FLAG_DB"
	t.Setenv("LEGACY_FLAG_DB", dsn)
	delete(s.base.Features, "docs_site")
	s.SetStore(db, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load())
	if got := adminProviderRequest(s, "PUT", "/api/admin/features/docs_site", cookie, csrf, payload); got.Code != 200 {
		t.Fatalf("disable=%d", got.Code)
	}
	payload = fmt.Sprintf(`{"version":%d}`, s.version.Load())
	got := adminProviderRequest(s, "DELETE", "/api/admin/features/docs_site", cookie, csrf, payload)
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &body) != nil || !body.Enabled || !s.config.Load().FeatureOn("docs_site") {
		t.Fatal("revert response disagrees with actual catalog default")
	}
}
