package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A real TCP boundary to the owned PostgreSQL fixture, not a fake KeyReader.
// Blocking closes all established sockets and rejects new ones; reopening lets
// the same gateway/pool recover without replacing its authentication authority.
type managedKeyDBProxy struct {
	ln          net.Listener
	target      string
	mu          sync.Mutex
	blocked     bool
	connections map[net.Conn]bool
	wg          sync.WaitGroup
}

func newManagedKeyDBProxy(t *testing.T, target string) *managedKeyDBProxy {
	t.Helper()
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	p := &managedKeyDBProxy{ln: ln, target: target, connections: map[net.Conn]bool{}}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			down, e := ln.Accept()
			if e != nil {
				return
			}
			p.mu.Lock()
			if p.blocked {
				p.mu.Unlock()
				down.Close()
				continue
			}
			p.connections[down] = true
			p.wg.Add(1)
			p.mu.Unlock()
			go p.forward(down)
		}
	}()
	t.Cleanup(func() { ln.Close(); p.block(true); p.wg.Wait() })
	return p
}
func (p *managedKeyDBProxy) forward(down net.Conn) {
	defer p.wg.Done()
	up, e := net.DialTimeout("tcp", p.target, time.Second)
	if e != nil {
		down.Close()
		p.mu.Lock()
		delete(p.connections, down)
		p.mu.Unlock()
		return
	}
	p.mu.Lock()
	if p.blocked {
		p.mu.Unlock()
		up.Close()
		down.Close()
		p.mu.Lock()
		delete(p.connections, down)
		p.mu.Unlock()
		return
	}
	p.connections[up] = true
	p.mu.Unlock()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(up, down); up.Close(); down.Close(); close(done) }()
	_, _ = io.Copy(down, up)
	up.Close()
	down.Close()
	<-done
	p.mu.Lock()
	delete(p.connections, down)
	delete(p.connections, up)
	p.mu.Unlock()
}
func (p *managedKeyDBProxy) block(value bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blocked = value
	if value {
		for c := range p.connections {
			c.Close()
		}
	}
}
func TestManagedKeyCacheRealDatabaseNetworkLossAndRecoveryPostgres(t *testing.T) {
	direct, dsn := isolatedPostgresStore(t)
	u, e := url.Parse(dsn)
	if e != nil {
		t.Fatal(e)
	}
	proxy := newManagedKeyDBProxy(t, u.Host)
	u.Host = proxy.ln.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	zero := int32(0)
	db, e := store.OpenConfigured(ctx, u.String(), config.Storage{Database: config.DatabaseConfig{MaxConns: 1, MinConns: &zero}})
	if e != nil {
		t.Fatal("proxy store open", e)
	}
	defer db.Close()
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Error("gateway credential not replaced")
		}
		if r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
			t.Error("correlation missing")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"synthetic","choices":[{"message":{"role":"assistant","content":"synthetic"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	team, e := direct.CreateTeam(ctx, "Managed cache synthetic", "create-cache-team")
	if e != nil {
		t.Fatal(e)
	}
	expiry := time.Now().Add(time.Hour)
	secrets := []string{"gw_key_cache_cached_synthetic_key_123456789", "gw_key_cache_cold_synthetic_key_123456789"}
	for i, secret := range secrets {
		hash := sha256.Sum256([]byte(secret))
		if e = direct.CreateManagedKey(ctx, store.ManagedKey{ID: []string{"sa_cached", "sa_cold"}[i], Alias: "Synthetic", Kind: "service_account", Principal: "synthetic", Team: team.ID, AllowedModels: []string{"public"}, Scopes: []string{"route:chat", "route:models"}, ExpiresAt: &expiry}, hash[:], "create-cache-key", 0); e != nil {
			t.Fatal(e)
		}
	}
	s := fixture(t, upstream.URL)
	p := config.ManagedKeyCachePolicy{TTL: "0s", StaleOnDatabaseError: "30s", MaxEntries: 4, MaxBytesMiB: 1}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Security.ManagedKeyCache = &p
		c.Features["managed_key_cache"] = true
	}
	s.SetStore(db, 0)
	chat := func(secret string) *httptest.ResponseRecorder {
		return call(s, "POST", "/v1/chat/completions", secret, `{"model":"public","messages":[{"role":"user","content":"synthetic"}]}`)
	}
	if got := chat(secrets[0]); got.Code != 200 {
		t.Fatal("warm live", got.Code, got.Body.String())
	}
	if s.managedKeys.snapshot().Entries != 1 {
		t.Fatal("trusted proof not cached")
	}
	proxy.block(true)
	before := calls.Load()
	if got := chat(secrets[0]); got.Code != 200 {
		t.Fatal("bounded stale during real network failure", got.Code, got.Body.String())
	}
	if calls.Load() != before+1 || s.managedKeys.snapshot().StaleHits != 1 {
		t.Fatal("outage response did not use provider and stale auth")
	}
	before = calls.Load()
	if got := chat(secrets[1]); got.Code != 503 {
		t.Fatal("cold key accepted during outage", got.Code)
	}
	if calls.Load() != before {
		t.Fatal("cold key reached provider")
	}
	if got := call(s, "POST", "/v1/embeddings", secrets[0], `{"model":"public","input":"synthetic"}`); got.Code != 403 {
		t.Fatal("stale route scopes changed", got.Code)
	}
	for _, flag := range []string{"attribution_requirements", "identity_ownership", "mcp_user_oauth", "team_policy_enforcement"} {
		proxy.block(false)
		if got := chat(secrets[0]); got.Code != 200 {
			t.Fatal("safety profile warm", flag, got.Code, got.Body.String())
		}
		before := calls.Load()
		staleBefore := s.managedKeys.snapshot().StaleHits
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
		s.applyManagedKeyCache(s.config.Load(), 0)
		proxy.block(true)
		if got := chat(secrets[0]); got.Code != 503 {
			t.Fatal("live safety bypass", flag, got.Code)
		}
		if calls.Load() != before {
			t.Fatal("live policy failure reached provider", flag)
		}
		if flag == "team_policy_enforcement" && s.managedKeys.snapshot().StaleHits != staleBefore+1 {
			t.Fatal("team failure was not downstream of stale auth")
		}
		delete(s.config.Load().Features, flag)
		s.applyManagedKeyCache(s.config.Load(), 0)
	}
	proxy.block(false)
	if got := chat(secrets[0]); got.Code != 200 {
		t.Fatal("same pool recovery", got.Code, got.Body.String())
	}
	if e = direct.RevokeManagedKey(ctx, "sa_cached", "remote-revoke"); e != nil {
		t.Fatal(e)
	}
	if got := chat(secrets[0]); got.Code != 401 {
		t.Fatal("authoritative revocation ignored", got.Code)
	}
	if got := chat(secrets[1]); got.Code != 200 {
		t.Fatal("second warm", got.Code, got.Body.String())
	}
	proxy.block(true)
	if got := chat(secrets[0]); got.Code != 401 {
		t.Fatal("negative result resurrected", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["managed_key_cache"] = false })
	s.applyManagedKeyCache(s.config.Load(), 0)
	if got := chat(secrets[1]); got.Code != 503 {
		t.Fatal("disabled inverse", got.Code)
	}
	proxy.block(false)
}
func TestManagedKeyCachePolicyControlAndLocalRevocationPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	s.base.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL" })
	get := func() map[string]json.RawMessage {
		t.Helper()
		got := adminGet(s, "/api/v1/admin/security/managed-key-cache", admin)
		if got.Code != 200 {
			t.Fatal("settings", got.Code, got.Body.String())
		}
		var v map[string]json.RawMessage
		if json.Unmarshal(got.Body.Bytes(), &v) != nil {
			t.Fatal("settings DTO")
		}
		return v
	}
	v := get()
	var version int64
	var base string
	json.Unmarshal(v["version"], &version)
	json.Unmarshal(v["base_fingerprint"], &base)
	payload := func(ver int64, fp string) string {
		b, _ := json.Marshal(map[string]any{"version": ver, "expected_base_fingerprint": fp, "managed_key_cache": config.ManagedKeyCachePolicy{TTL: "1s", StaleOnDatabaseError: "2s", MaxEntries: 2, MaxBytesMiB: 1}})
		return string(b)
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/security/managed-key-cache", admin, csrf, payload(version, "stale")); got.Code != 409 {
		t.Fatal("base guard", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/security/managed-key-cache", admin, csrf, payload(version, base)); got.Code != 204 {
		t.Fatal("staged PUT", got.Code, got.Body.String())
	}
	v = get()
	if string(v["source"]) != `"console"` || string(v["enabled"]) != "false" || string(v["active"]) != "false" {
		t.Fatal("staged provenance")
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/security/managed-key-cache", admin, csrf, payload(version, base)); got.Code != 409 {
		t.Fatal("CAS")
	}
	json.Unmarshal(v["version"], &version)
	guard, _ := json.Marshal(map[string]any{"version": version, "expected_base_fingerprint": base})
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/security/managed-key-cache", admin, csrf, string(guard)); got.Code != 204 {
		t.Fatal("revert", got.Code)
	}
	v = get()
	if string(v["source"]) != `"default"` || string(v["override"]) != "null" {
		t.Fatal("revert provenance")
	}
	// A successful local API revocation fences cached keys immediately, even
	// before a long positive TTL would expire.
	team, e := db.CreateTeam(context.Background(), "Local cache owner", "local-team")
	if e != nil {
		t.Fatal(e)
	}
	secret := "gw_key_cache_local_synthetic_key_123456789"
	hash := sha256.Sum256([]byte(secret))
	expiry := time.Now().Add(time.Hour)
	if e = db.CreateManagedKey(context.Background(), store.ManagedKey{ID: "sa_local", Alias: "Local cache", Kind: "service_account", Principal: "synthetic", Team: team.ID, AllowedModels: []string{"public"}, Scopes: []string{"route:models"}, ExpiresAt: &expiry}, hash[:], "local-key", s.version.Load()); e != nil {
		t.Fatal(e)
	}
	p := config.ManagedKeyCachePolicy{TTL: "60s", StaleOnDatabaseError: "1s"}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Security.ManagedKeyCache = &p })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["managed_key_cache"] = true })
	s.applyManagedKeyCache(s.config.Load(), s.version.Load())
	if got := call(s, "GET", "/v1/models", secret, ""); got.Code != 200 {
		t.Fatal("warm local", got.Code)
	}
	if s.managedKeys.snapshot().Entries != 1 {
		t.Fatal("warm local entry")
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/keys/sa_local/revoke", admin, csrf, ""); got.Code != 204 {
		t.Fatal("local revoke", got.Code)
	}
	if got := call(s, "GET", "/v1/models", secret, ""); got.Code != 401 {
		t.Fatal("local revoked cache grant", got.Code)
	}
}

func TestManagedKeyCachePolicyStrictAccessReplicaAndDriftPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	s.base.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL" })
	path := "/api/v1/admin/security/managed-key-cache"
	if got := adminGet(s, path, ""); got.Code != 401 {
		t.Fatal("anonymous", got.Code)
	}
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["granular_rbac"] = true })
	_, operator := namedConsoleUser(t, s, admin, csrf, "operator")
	if got := adminGet(s, path, operator); got.Code != 200 {
		t.Fatal("global operator read", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", path, operator, strings.Split(operator, ".")[2], `{}`); got.Code != 403 {
		t.Fatal("operator write", got.Code)
	}
	if got := adminGet(s, path, viewer); got.Code != 200 {
		t.Fatal("global viewer", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", path, viewer, strings.Split(viewer, ".")[2], `{}`); got.Code != 403 {
		t.Fatal("viewer write", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", path, admin, "", `{}`); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	for _, raw := range []string{
		`{"version":0,"version":0}`, `{"Version":0}`, `{"version":null}`, `{"version":0,"managed_key_cache":null}`, `{"version":0,"expected_base_fingerprint":"x","managed_key_cache":{"ttl":"1s"}}`,
		`{"version":0,"expected_base_fingerprint":"x","managed_key_cache":{"ttl":"1s","TTL":"2s","stale_on_database_error":"1s","max_entries":1,"max_bytes_mib":1}}`,
	} {
		if got := adminProviderRequest(s, "PUT", path, admin, csrf, raw); got.Code != 400 {
			t.Fatal("strict request", got.Code, got.Body.String())
		}
	}
	current := adminGet(s, path, admin)
	var dto struct {
		Version int64  `json:"version"`
		Base    string `json:"base_fingerprint"`
	}
	if json.Unmarshal(current.Body.Bytes(), &dto) != nil {
		t.Fatal("DTO")
	}
	policy := config.ManagedKeyCachePolicy{TTL: "60s", StaleOnDatabaseError: "1s", MaxEntries: 4, MaxBytesMiB: 1}
	body := func(version int64) string {
		b, _ := json.Marshal(map[string]any{"version": version, "expected_base_fingerprint": dto.Base, "managed_key_cache": policy})
		return string(b)
	}
	if got := adminProviderRequest(s, "PUT", path, admin, csrf, body(dto.Version)); got.Code != 204 {
		t.Fatal("PUT", got.Code, got.Body.String())
	}
	// A second gateway consumes the same persisted policy, not the first process's memory.
	replica := fixture(t, "http://localhost:12345/v1")
	replica.base.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	replica.SetStore(db, 0)
	if e := replica.RefreshControl(context.Background()); e != nil {
		t.Fatal("replica refresh", e)
	}
	if replica.config.Load().ManagedKeyCacheSource != "console" || replica.config.Load().Security.ManagedKeyCachePolicy() != policy.Effective() {
		t.Fatal("replica policy")
	}
	// Explicit identical PUT increments the control version and flushes both
	// processes when they observe it. No token material is returned in this API.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["managed_key_cache"] = true })
	s.applyManagedKeyCache(s.config.Load(), s.version.Load())
	_, _, _, identity := managedKeyCacheProfile(s.config.Load(), s.base)
	_, _ = s.managedKeys.lookup(context.Background(), managedDigest("synthetic"), identity, func() (*config.Key, error) { return managedCacheKey(time.Now()), nil })
	if s.managedKeys.snapshot().Entries != 1 {
		t.Fatal("seed")
	}
	if got := adminProviderRequest(s, "PUT", path, admin, csrf, body(s.version.Load())); got.Code != 204 {
		t.Fatal("identical PUT", got.Code, got.Body.String())
	}
	if s.managedKeys.snapshot().Entries != 0 {
		t.Fatal("identical PUT preserved local cache")
	}
	if e := replica.RefreshControl(context.Background()); e != nil {
		t.Fatal(e)
	}
	if replica.version.Load() != s.version.Load() {
		t.Fatal("replica version")
	}
	changed := config.ManagedKeyCachePolicy{TTL: "1s"}
	replica.base.Security.ManagedKeyCache = &changed
	_, active, reasons, _ := managedKeyCacheProfile(replica.config.Load(), replica.base)
	if active || !strings.Contains(strings.Join(reasons, ","), "base_mismatch") {
		t.Fatal("base drift active")
	}
}
