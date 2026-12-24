package gateway

import (
	"context"
	"crypto/sha256"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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
