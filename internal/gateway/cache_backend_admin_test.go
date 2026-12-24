package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/testservices"
)

func cacheAdminFixture(t *testing.T) (*Server, string, string, string) {
	t.Helper()
	// The tests switch between both services.
	redisURL := testservices.Redis(t)
	testservices.Memcached(t)
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	t.Setenv("TEST_CACHE_CONTROL_KEY", strings.Repeat("cd", 32))
	t.Setenv("TEST_CACHE_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_CACHE_DATABASE_URL"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_CACHE_CONTROL_KEY"
	for _, flag := range []string{"exact_cache", "cache_backend_management", "feature_management"} {
		s.base.Features[flag] = true
	}
	s.SetStore(db, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	return s, cookie, redisURL, databaseURL
}

func cacheBody(version int64, fields map[string]any) string {
	fields["version"] = version
	raw, _ := json.Marshal(fields)
	return string(raw)
}

type cacheBackendResponse struct {
	Version   int64            `json:"version"`
	Source    string           `json:"source"`
	Effective cacheBackendView `json:"effective"`
	Process   cacheApplyStatus `json:"process"`
}

func TestCacheBackendManagementLiveSwapAndSafety(t *testing.T) {
	s, admin, redisURL, databaseURL := cacheAdminFixture(t)
	csrf := strings.Split(admin, ".")[1]
	path := "/api/v1/admin/cache-backend"
	var state cacheBackendResponse
	read := func() cacheBackendResponse {
		t.Helper()
		got := adminGet(s, path, admin)
		var v cacheBackendResponse
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil || got.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal(got.Code, got.Body.String())
		}
		return v
	}
	state = read()
	if state.Source != "yaml" || state.Effective.Backend != "memory" {
		t.Fatal("standalone default must be YAML memory", state)
	}
	put := func(fields map[string]any) (int, string) {
		got := adminProviderRequest(s, "PUT", path, admin, csrf, cacheBody(s.version.Load(), fields))
		return got.Code, got.Body.String()
	}
	// Unreachable service: rejected before persistence, previous connection kept.
	if code, body := put(map[string]any{"backend": "redis", "namespace": "probe", "url": "redis://127.0.0.1:1/0", "allow_insecure": true}); code != 422 {
		t.Fatal("unreachable backend accepted", code, body)
	}
	if read().Source != "yaml" {
		t.Fatal("failed check persisted an override")
	}
	// The distributed flag is requested, but needs a remote backend to act.
	featureBody := cacheBody(s.version.Load(), map[string]any{"enabled": true})
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/features/distributed_exact_cache", admin, csrf, featureBody); got.Code != 200 {
		t.Fatal("request distributed cache", got.Code, got.Body.String())
	}
	configured := s.config.Load()
	if !configured.FeatureRequested("distributed_exact_cache") || configured.FeatureOn("distributed_exact_cache") ||
		configured.FeatureRequirements()["distributed_exact_cache"].Detail == "" || s.exactCache.Load().remote != nil {
		t.Fatal("distributed cache activated without a remote backend")
	}
	for _, body := range []string{`{"version":0,"Backend":"redis"}`, `{"version":0,"backend":"redis","allow_insecure":null}`, `{"version":0,"backend":"mongo"}`, `{"version":0,"backend":"memcached","tls_ca_pem":"not a certificate"}`, `{"version":0,"backend":"memory","url":"redis://x:1/0"}`} {
		if got := adminProviderRequest(s, "PUT", path, admin, csrf, body); got.Code != 400 {
			t.Fatal("invalid body accepted", body, got.Code)
		}
	}
	if got := adminProviderRequest(s, "PUT", path, admin, "bad", cacheBody(s.version.Load(), map[string]any{"backend": "memory"})); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", path, admin, csrf, cacheBody(s.version.Load()+7, map[string]any{"backend": "memory"})); got.Code != 409 {
		t.Fatal("stale version", got.Code)
	}

	// Redis live: persisted encrypted, applied to this replica without restart.
	if code, body := put(map[string]any{"backend": "redis", "namespace": "live_" + corekit.RandomHex(4), "url": redisURL, "allow_insecure": true, "timeout": "500ms"}); code != 200 || strings.Contains(body, redisURL) {
		t.Fatal("redis switch", code, body)
	}
	state = read()
	if !s.config.Load().FeatureOn("distributed_exact_cache") || state.Source != "console" || state.Effective.Backend != "redis" || !state.Effective.URLConfigured || state.Process.State != "applied" || s.exactCache.Load().remote == nil || s.exactCache.Load().remote.Kind() != "redis" {
		t.Fatal("redis not applied", state)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var urlCipher, keyCipher []byte
	var body string
	if err = conn.QueryRow(ctx, `SELECT body::text,url_ciphertext,key_ciphertext FROM gateway_cache_backend_override WHERE id=1`).Scan(&body, &urlCipher, &keyCipher); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "127.0.0.1:56379") || strings.Contains(string(urlCipher), redisURL) || len(keyCipher) == 0 {
		t.Fatal("secret stored in clear")
	}
	firstKey := append([]byte(nil), s.config.Load().CacheBackend.Managed.ContentKey...)
	// Editing without retyping the URL keeps the credential and content key.
	if code, body := put(map[string]any{"backend": "redis", "namespace": state.Effective.Namespace, "allow_insecure": true, "timeout": "750ms"}); code != 200 {
		t.Fatal("edit without secret", code, body)
	}
	if got := s.config.Load().CacheBackend; got.Duration() != 750*time.Millisecond || string(got.Managed.ContentKey) != string(firstKey) || got.RedisURL() != redisURL {
		t.Fatal("edit lost stored secret or key")
	}
	// A second replica picks the override up from PostgreSQL on its sync.
	replica := New(s.base, s.log)
	replica.SetStore(s.store, 0)
	if err = replica.RefreshControl(ctx); err != nil || replica.exactCache.Load().remote == nil || replica.cacheApplySnapshot().Source != "console" {
		t.Fatal("replica did not apply", err)
	}

	// Memcached live, then back to memory and finally revert to YAML.
	if code, body := put(map[string]any{"backend": "memcached", "namespace": "mc_" + corekit.RandomHex(4), "addresses": []string{testservices.Memcached(t)}, "allow_insecure": true}); code != 200 {
		t.Fatal("memcached switch", code, body)
	}
	if s.exactCache.Load().remote == nil || s.exactCache.Load().remote.Kind() != "memcached" {
		t.Fatal("memcached not applied")
	}
	if code, _ := put(map[string]any{"backend": "memory"}); code != 200 || s.config.Load().FeatureOn("distributed_exact_cache") || s.exactCache.Load().remote != nil {
		t.Fatal("memory not applied or distributed cache still active", code)
	}
	if got := adminProviderRequest(s, "DELETE", path, admin, csrf, cacheBody(s.version.Load(), map[string]any{})); got.Code != 200 || read().Source != "yaml" {
		t.Fatal("revert", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", path, admin, csrf, cacheBody(s.version.Load(), map[string]any{})); got.Code != 404 {
		t.Fatal("revert without override", got.Code)
	}
	var actions []string
	if err = conn.QueryRow(ctx, `SELECT array_agg(action ORDER BY id) FROM gateway_control_audit WHERE target_id='cache_backend'`).Scan(&actions); err != nil || strings.Join(actions, ",") != "cache_backend.set,cache_backend.set,cache_backend.set,cache_backend.set,cache_backend.revert" {
		t.Fatal("audit", actions, err)
	}
	// Flag off hides the editor; viewer-like roles never reach it.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["cache_backend_management"] = false })
	if got := adminGet(s, path, admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	for role, want := range map[string]bool{"admin": true, "viewer": false, "operator": false, "team_admin": false} {
		if consolePermissions(role)["infrastructure:manage"] != want {
			t.Fatal("permission matrix", role)
		}
	}
}

// An unreachable connection never replaces the running manager, and the
// failed fingerprint is not retried on every control refresh.
func TestCacheBackendApplyKeepsLastValidAndBacksOff(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	before := s.exactCache.Load()
	c := *s.config.Load()
	c.Features = map[string]bool{"exact_cache": true}
	c.CacheBackend = config.ManagedCacheBackend{Backend: "redis", Namespace: "down", AllowInsecure: true, Timeout: "50ms"}.Config(&config.ManagedCacheSecrets{RedisURL: "redis://127.0.0.1:1/0", ContentKey: make([]byte, 32)})
	ctx := context.Background()
	s.applyCacheBackend(ctx, &c)
	status := s.cacheApplySnapshot()
	if s.exactCache.Load() != before || status.State != "pending_retry" || status.LastError == "" || strings.Contains(status.LastError, "127.0.0.1") {
		t.Fatal("failed apply replaced the manager or leaked the endpoint", status)
	}
	failedAt := *status.LastFailedAt
	s.applyCacheBackend(ctx, &c)
	if !s.cacheApplySnapshot().LastFailedAt.Equal(failedAt) {
		t.Fatal("failed fingerprint retried before backoff")
	}
	if got := redactedRedisEndpoint("rediss://user:secret@cache.example:6380/2"); got != "rediss://cache.example:6380" {
		t.Fatal("redaction", got)
	}
}

// The write-only URL field is url, and the retired name redis_url is
// refused naming it; any other body is handed on unchanged; the view names
// endpoint and url_configured, never the engine.
func TestCacheBackendRetiredFieldsAreRefusedWithTheNewName(t *testing.T) {
	for _, body := range []string{`{"version":0,"backend":"redis","redis_url":"redis://x:1/0"}`, `{"redis_url":null}`} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/api/v1/admin/cache-backend", strings.NewReader(body))
		if refuseRetiredCacheBackendFields(w, r) || w.Code != 400 || !strings.Contains(w.Body.String(), "redis_url was renamed to url") {
			t.Fatal(body, w.Code, w.Body.String())
		}
	}
	body := `{"version":0,"backend":"redis","url":"redis://x:1/0"}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("PUT", "/api/v1/admin/cache-backend", strings.NewReader(body))
	if !refuseRetiredCacheBackendFields(w, r) {
		t.Fatal("new field refused", w.Body.String())
	}
	if rest, _ := io.ReadAll(r.Body); string(rest) != body {
		t.Fatalf("body not handed on: %q", rest)
	}
	raw, _ := json.Marshal(viewCacheBackend(config.CacheBackendConfig{Backend: "redis", URLEnv: "CACHE_URL_FOR_TEST"}))
	if strings.Contains(string(raw), "redis_") || !strings.Contains(string(raw), `"url_configured"`) {
		t.Fatalf("view %s", raw)
	}
}

func TestCacheBackendRevertClearsFailedTargetStatus(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	a := s.config.Load()
	installed := s.exactCache.Load()
	before := s.cacheApplySnapshot()
	b, err := cloneConfig(a)
	if err != nil {
		t.Fatal(err)
	}
	b.CacheBackend = config.ManagedCacheBackend{Backend: "redis", Namespace: "invalid", AllowInsecure: true}.Config(&config.ManagedCacheSecrets{RedisURL: "redis://127.0.0.1:1/0"})
	s.applyCacheBackend(context.Background(), b)
	if s.cacheApplySnapshot().State != "pending_retry" || s.exactCache.Load() != installed {
		t.Fatal("failed target did not preserve installed manager")
	}
	s.applyCacheBackend(context.Background(), a)
	got := s.cacheApplySnapshot()
	if got.State != "applied" || s.cacheApply.failedPrint != "" || got.LastError != "" || got.LastFailedAt != nil || s.exactCache.Load() != installed {
		t.Fatal("revert to installed manager retained failed-target state or replaced manager")
	}
	if got.AppliedAt != before.AppliedAt {
		t.Fatal("revert invented a new application timestamp")
	}
}
