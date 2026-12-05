package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/testservices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCacheSettingsSafeProjectionExists(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	response := adminGet(s, "/api/v1/admin/config", cookie)
	var body struct {
		Infrastructure map[string]json.RawMessage `json:"infrastructure"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body.Infrastructure["cache_settings"]) == 0 {
		t.Fatal("missing safe desired/process cache metadata")
	}
}

func TestCacheSettingsDesiredInstalledPrivacyAndNoFingerprintChange(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["exact_cache"] = true
	loaded := poolLoadedFixture(t, 512)
	c.CacheBackend = loaded.CacheBackend
	s.exactCache.Store(newConfiguredExactResponseCache(c))
	before := s.exactCache.Load().fingerprint
	view := s.cacheSettingsSnapshot(c)
	if view.Configured.Backend == nil || *view.Configured.Backend != "memory" || view.Process.Backend == nil || *view.Process.Backend != "memory" || !view.Process.Enabled || view.Process.State != "constructed" {
		t.Fatal("default manager projection wrong")
	}
	for i, row := range view.Configured.Settings {
		if row.Value == nil || row.Source == nil || *row.Source != "default" {
			t.Fatal("decoded omitted scalar provenance lost")
		}
		if (i == 0 || i == 4) && (view.Process.Settings[i].Value != nil || view.Process.Settings[i].Source != nil || view.Process.Settings[i].Applicable) {
			t.Fatal("memory remote controls treated as active")
		}
	}
	candidate, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	candidate.CacheBackend = config.ManagedCacheBackend{Backend: "redis", Namespace: "private-namespace", Timeout: "500ms"}.Config(&config.ManagedCacheSecrets{RedisURL: "redis://private-user:private-key@private-host:1/0", ContentKey: make([]byte, 32)})
	view = s.cacheSettingsSnapshot(candidate)
	if *view.Configured.Backend != "redis" || *view.Process.Backend != "memory" || view.Process.State != "constructed" {
		t.Fatal("desired target replaced installed manager metadata")
	}
	raw, _ := json.Marshal(view)
	for _, canary := range []string{"private-", "redis://", "namespace", "fingerprint", "last_error"} {
		if strings.Contains(string(raw), canary) {
			t.Fatal("safe metadata leaked connection fields")
		}
	}
	if s.exactCache.Load().fingerprint != before {
		t.Fatal("metadata changed cache fingerprint")
	}
	for _, mutate := range []func(*Server){func(s *Server) { s.exactCache.Store(nil) }, func(s *Server) { s.exactCache.Load().initErr = fmt.Errorf("private-canary") }} {
		factory := New(c, nil)
		mutate(factory)
		got := factory.cacheSettingsSnapshot(c)
		if got.Process.Backend != nil || got.Process.Enabled || got.Process.State == "constructed" {
			t.Fatal("invalid/unavailable factory invented installed manager")
		}
	}
}

func TestCacheSettingsLiveAdaptersAndMemoryPayload(t *testing.T) {
	s, admin, redisURL, _ := cacheAdminFixture(t)
	loaded := poolLoadedFixture(t, 512)
	s.base.CacheBackend = loaded.CacheBackend.Clone()
	editLiveConfig(s, func(cfg *liveConfig) { cfg.CacheBackend = loaded.CacheBackend.Clone() })
	s.base.Features["boot_settings_view"] = true
	s.exactCache.Store(newConfiguredExactResponseCache(s.base))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	csrf := strings.Split(admin, ".")[1]
	read := func() cacheSettingsSummary {
		t.Helper()
		response := adminGet(s, "/api/v1/admin/cache-backend", admin)
		var body struct {
			Settings cacheSettingsSummary `json:"settings"`
		}
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil {
			t.Fatal("actual versioned metadata read failed")
		}
		return body.Settings
	}
	put := func(fields map[string]any) {
		t.Helper()
		response := adminProviderRequest(s, "PUT", "/api/v1/admin/cache-backend", admin, csrf, cacheBody(s.version.Load(), fields))
		if response.Code != 200 {
			t.Fatalf("actual backend control update = %d", response.Code)
		}
	}
	put(map[string]any{"backend": "memory", "max_entries": 7, "max_bytes": 4096, "max_response_bytes": 65536})
	view := read()
	if *view.Process.Backend != "memory" || *view.Process.Settings[1].Value != "7" || *view.Process.Settings[2].Value != "4096" || *view.Process.Settings[3].Value != "65536" {
		t.Fatal("memory common-capacity edits did not reach installed manager")
	}
	for _, row := range view.Configured.Settings {
		if row.Source == nil || *row.Source != "console" || row.RestartRequired {
			t.Fatal("console whole-block defaults must remain runtime/console")
		}
	}
	put(map[string]any{"backend": "redis", "namespace": "metadata_" + corekit.RandomHex(4), "url": redisURL, "allow_insecure": true, "timeout": "500ms", "max_entries": 8, "max_bytes": 65536, "max_response_bytes": 256, "max_concurrency": 3})
	view = read()
	if *view.Process.Backend != "redis" || view.Process.Enabled || *view.Process.Settings[0].Value != "500ms" || *view.Process.Settings[4].Value != "3" {
		t.Fatal("remote construction/disabled profile misrepresented")
	}
	response := adminProviderRequest(s, "PUT", "/api/v1/admin/features/distributed_exact_cache", admin, csrf, fmt.Sprintf(`{"version":%d,"enabled":true}`, s.version.Load()))
	if response.Code != 200 || !read().Process.Enabled {
		t.Fatal("remote profile flag eligibility wrong")
	}
	put(map[string]any{"backend": "memcached", "namespace": "metadata_" + corekit.RandomHex(4), "addresses": []string{testservices.Memcached(t)}, "allow_insecure": true, "max_entries": 9, "max_bytes": 65536, "max_response_bytes": 256, "max_concurrency": 2})
	view = read()
	if *view.Process.Backend != "memcached" || !view.Process.Enabled || *view.Process.Settings[1].Value != "9" {
		t.Fatal("Memcached installed policy wrong")
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				snapshot := s.cacheSettingsSnapshot(s.config.Load())
				if snapshot.Process.Backend == nil || *snapshot.Process.Backend != "memcached" {
					t.Error("immutable constructed snapshot changed concurrently")
				}
			}
		}()
	}
	wg.Wait()
	replica := New(s.base, s.log)
	replica.SetStore(s.store, 0)
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if got := replica.cacheSettingsSnapshot(replica.config.Load()); got.Process.Backend == nil || *got.Process.Backend != "memcached" || *got.Process.Settings[1].Value != "9" {
		t.Fatal("replica lost persisted scalar policy")
	}
	response = adminProviderRequest(s, "PUT", "/api/v1/admin/features/distributed_exact_cache", admin, csrf, fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load()))
	if response.Code != 200 {
		t.Fatal("disable remote profile failed")
	}
	response = adminProviderRequest(s, "DELETE", "/api/v1/admin/cache-backend", admin, csrf, cacheBody(s.version.Load(), map[string]any{}))
	if response.Code != 200 {
		t.Fatal("revert failed")
	}
	view = read()
	if *view.Process.Backend != "memory" || *view.Configured.Backend != "memory" || *view.Configured.Settings[1].Source != "default" || !view.Configured.Settings[1].RestartRequired {
		t.Fatal("runtime revert did not restore declared default provenance")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = false })
	var body map[string]json.RawMessage
	response = adminGet(s, "/api/v1/admin/cache-backend", admin)
	json.Unmarshal(response.Body.Bytes(), &body)
	if _, ok := body["settings"]; ok {
		t.Fatal("visibility flag disabled but editor metadata remained")
	}
	if current := s.exactCache.Load(); current != nil && current.remote != nil {
		current.remote.Close()
	}
	if current := replica.exactCache.Load(); current != nil && current.remote != nil {
		current.remote.Close()
	}
}
