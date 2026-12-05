package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestModelRegistrySettingsPostgresCASParityRefreshAndRevert(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	one, cookie := adminFixture(t)
	c := one.base
	t.Setenv("TEST_REGISTRY_DATABASE", dsn)
	c.Storage.DatabaseURLEnv = "TEST_REGISTRY_DATABASE"
	c.Features["external_model_catalog"] = true
	c.Features["model_registry"] = true
	c.Features["model_registry_management"] = true
	c.ModelRegistry = config.ModelRegistryConfig{FetchTimeout: "40s", CacheTTL: "20m"}
	one.SetStore(db, 0)
	two := New(c, nil)
	two.SetStore(db, 0)
	ctx := context.Background()
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
	}
	csrf := strings.Split(cookie, ".")[1]
	write := func(method, body, token string) *httptest.ResponseRecorder {
		return adminProviderRequest(one, method, "/api/v1/admin/model-registry/settings", cookie, token, body)
	}
	version := one.version.Load()
	body := fmt.Sprintf(`{"version":%d,"model_registry":{"fetch_timeout":"1m","cache_ttl":"2m","sources":{"cost_map":true,"modelsdev":true}}}`, version)
	for _, bad := range []string{`{"version":0,"model_registry":null}`, strings.Replace(body, `"fetch_timeout"`, `"Fetch_timeout"`, 1), strings.Replace(body, `"cache_ttl":"2m","sources":{"cost_map":true,"modelsdev":true}`, `"cache_ttl":""`, 1), body + `{}`, strings.Replace(body, `"version"`, `"Version"`, 1)} {
		if got := write("PUT", bad, csrf); got.Code != 400 {
			t.Fatal("invalid mutation", got.Code, got.Body.String())
		}
	}
	if write("PUT", body, "wrong").Code != 403 || one.version.Load() != version {
		t.Fatal("CSRF mutated")
	}
	if got := write("PUT", body, csrf); got.Code != 204 {
		t.Fatal("save", got.Code, got.Body.String())
	}
	if write("PUT", body, csrf).Code != 409 {
		t.Fatal("stale CAS")
	}
	if err := two.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if two.config.Load().ModelRegistry.Timeout() != time.Minute || two.config.Load().ModelRegistry.PolicySources()["cache_ttl"] != "console" {
		t.Fatal("replica hot refresh")
	}
	get := adminProviderRequest(one, "GET", "/api/v1/admin/model-registry/settings", cookie, "", "")
	var view struct {
		Version   int64                       `json:"version"`
		Override  *config.ModelRegistryPolicy `json:"override"`
		Effective config.ModelRegistryPolicy  `json:"effective"`
		Sources   map[string]string           `json:"sources"`
		Restart   bool                        `json:"restart_required"`
	}
	if get.Code != 200 || json.Unmarshal(get.Body.Bytes(), &view) != nil || view.Override == nil || view.Effective.CacheTTL != "2m" || view.Sources["fetch_timeout"] != "console" || view.Restart {
		t.Fatal("effective view", get.Code, get.Body.String())
	}
	blank := config.ModelRegistryPolicy{}
	if _, e := db.SetModelRegistryPolicy(ctx, &blank, view.Version, "blank-policy"); e == nil {
		t.Fatal("blank policy persisted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	p := config.ModelRegistryPolicy{FetchTimeout: "1s", CacheTTL: "1m", Sources: config.ModelRegistrySources{CostMap: true}}
	if _, e := db.SetModelRegistryPolicy(cancelled, &p, view.Version, "cancelled"); e == nil {
		t.Fatal("cancelled write")
	}
	// The source-only JSON clone must preserve the private runtime policy independently.
	copy, e := cloneConfig(one.config.Load())
	if e != nil || copy.ModelRegistry.Override() == nil || copy.ModelRegistry.Timeout() != time.Minute {
		t.Fatal("lost clone")
	}
	if got := write("DELETE", fmt.Sprintf(`{"version":%d}`, view.Version), csrf); got.Code != 204 {
		t.Fatal("revert", got.Code, got.Body.String())
	}
	if err := two.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if two.config.Load().ModelRegistry.Timeout() != 40*time.Second || two.config.Load().ModelRegistry.PolicySources()["fetch_timeout"] != "yaml" {
		t.Fatal("YAML baseline not restored")
	}
	if got := write("DELETE", fmt.Sprintf(`{"version":%d}`, one.version.Load()), csrf); got.Code != 404 {
		t.Fatal("absent override", got.Code)
	}
	snapshot, e := db.ControlSnapshot(ctx)
	if e != nil || snapshot.ModelRegistry != nil {
		t.Fatal("persisted revert")
	}
	if _, e = db.SetModelRegistryPolicy(store.WithAuditActor(ctx, "registry-test"), &p, snapshot.Version, "new-policy"); e != nil {
		t.Fatal(e)
	}
	if err := one.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	one.base.Features["model_registry_management"] = false
	one.version.Store(-1)
	if err := one.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if one.config.Load().ModelRegistry.Timeout() != 40*time.Second {
		t.Fatal("dormant override applied while management off")
	}
}
