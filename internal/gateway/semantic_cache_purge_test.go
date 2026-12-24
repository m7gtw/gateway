package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// semanticAdmin opens an admin session on s and returns its cookie and CSRF.
func semanticAdmin(t *testing.T, s *Server) (string, string) {
	t.Helper()
	token := "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("x", 40))
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	})
	s.base.Admin = s.config.Load().Admin
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["ui"] = true })
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+token+`"}`)
	if login.Code != 200 {
		t.Fatalf("login: %d %s", login.Code, login.Body)
	}
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login returned no session cookie")
	}
	cookie := cookies[0].String()
	parts := strings.Split(cookie, ".")
	if len(parts) < 2 {
		t.Fatal("session cookie has no CSRF token")
	}
	return cookie, parts[1]
}

// withWildcard adds a cached "openai/*" wildcard alias the keys may use.
func withWildcard(s *Server) {
	editLiveConfig(s, func(c *config.Config) {
		c.Features["wildcard_aliases"] = true
		addTestTextPrices(c, "a", "gpt-4o", "4", "exact", "mini", "foo")
		p := semanticPolicy()
		c.Models = append(c.Models, config.Model{ID: "openai/*", Targets: []config.Target{{Provider: "a", Model: "*"}}, SemanticCache: &p})
		for i := range c.Keys {
			c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "openai/*")
		}
	})
}

func askModel(t *testing.T, s *Server, model, question string, noStore bool) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"model": model, "messages": []any{user(question)}})
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+testToken)
	if noStore {
		r.Header.Set("Cache-Control", "no-store")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("ask %s: %d %s", model, w.Code, w.Body)
	}
	if err := s.WaitSemanticCacheWrites(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

// Answers of a wildcard alias are stored under the concrete name. Purging
// that name or the declared "openai/*" (what the console sends) must
// invalidate them on Redis, and a name nothing serves is refused, never a
// success that invalidated nothing.
func TestSharedSemanticCachePurgeOfAWildcardAlias(t *testing.T) {
	f, b, _ := sharedReplicas(t, semanticPolicy())
	withWildcard(f.s)
	withWildcard(b)
	admin, csrf := semanticAdmin(t, f.s)
	for _, purged := range []string{"openai/gpt-4o", "openai/*"} {
		askModel(t, f.s, "openai/gpt-4o", "write a python function", false)
		if w := askModel(t, b, "openai/gpt-4o", "write a python function", true); w.Header().Get("X-Gateway-Cache") != "hit" {
			t.Fatalf("not shared before purging %s: %v", purged, w.Header())
		}
		got := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model="+purged, admin, csrf, "")
		if got.Code != 200 || !strings.Contains(got.Body.String(), `"purged":-1`) {
			t.Fatalf("purge %s: %d %s", purged, got.Code, got.Body)
		}
		for _, q := range []string{"write a python function", "fix this function"} {
			if w := askModel(t, b, "openai/gpt-4o", q, true); w.Header().Get("X-Gateway-Cache") != "miss" {
				t.Fatalf("purge of %s left %q served: %v", purged, q, w.Header())
			}
		}
	}
	if got := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model=nobody/serves-this", admin, csrf, ""); got.Code != 404 {
		t.Fatalf("unknown model purge: %d %s", got.Code, got.Body)
	}
}

// The same purges on the store-backed path (here the store-less test cache,
// keyed like the PostgreSQL rows by served name), with the flag off.
func TestSemanticCachePurgeOfAWildcardAliasWithoutRedis(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	withWildcard(f.s)
	admin, csrf := semanticAdmin(t, f.s)
	for _, purged := range []string{"openai/gpt-4o", "openai/*"} {
		askModel(t, f.s, "openai/gpt-4o", "write a python function", false)
		got := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model="+purged, admin, csrf, "")
		if got.Code != 200 || !strings.Contains(got.Body.String(), `"purged":1`) {
			t.Fatalf("purge %s: %d %s", purged, got.Code, got.Body)
		}
		if w := askModel(t, f.s, "openai/gpt-4o", "write a python function", true); w.Header().Get("X-Gateway-Cache") != "miss" {
			t.Fatalf("purge of %s left the answer: %v", purged, w.Header())
		}
	}
	// The policy row counts the concrete names its wildcard served.
	askModel(t, f.s, "openai/gpt-4o", "write a python function", false)
	status := adminProviderRequest(f.s, "GET", "/api/admin/semantic-cache", admin, "", "")
	var view semanticCacheStatus
	_ = json.Unmarshal(status.Body.Bytes(), &view)
	for _, p := range view.Policies {
		if p.Alias == "openai/*" && p.Entries != 1 {
			t.Fatalf("wildcard policy counts %d", p.Entries)
		}
	}
	if got := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model=nobody/serves-this", admin, csrf, ""); got.Code != 404 {
		t.Fatalf("unknown model purge: %d %s", got.Code, got.Body)
	}
}

// A more specific wildcard and an exact model under the purged prefix are
// rotated too, on the active and on the inactive Redis backend, matching
// the PostgreSQL prefix delete.
func TestSharedSemanticCachePurgeOfAPrefixReachesNestedEntries(t *testing.T) {
	f, b, _ := sharedReplicas(t, semanticPolicy())
	for _, s := range []*Server{f.s, b} {
		withWildcard(s)
		c := s.config.Load()
		p := semanticPolicy()
		c.Models = append(c.Models, config.Model{ID: "openai/gpt/*", Targets: []config.Target{{Provider: "a", Model: "*"}}, SemanticCache: &p}, config.Model{ID: "openai/exact", Targets: []config.Target{{Provider: "a", Model: "exact"}}, SemanticCache: &p}, config.Model{ID: "openai-x/*", Targets: []config.Target{{Provider: "a", Model: "*"}}, SemanticCache: &p})
		for i := range c.Keys {
			c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "openai/gpt/*", "openai/exact", "openai-x/*")
		}
	}
	admin, csrf := semanticAdmin(t, f.s)
	names := []string{"openai/gpt/4", "openai/exact", "openai/mini"}
	for _, flagOn := range []bool{true, false} {
		for _, name := range names {
			askModel(t, f.s, name, "write a python function", false)
			if w := askModel(t, b, name, "write a python function", true); w.Header().Get("X-Gateway-Cache") != "hit" {
				t.Fatalf("%s not shared: %v", name, w.Header())
			}
		}
		// With the flag off the purge runs on the store path and reaches
		// Redis as the inactive backend.
		editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["distributed_semantic_cache"] = flagOn })
		if got := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model=openai/*", admin, csrf, ""); got.Code != 200 || strings.Contains(got.Body.String(), "inactive_purge") {
			t.Fatalf("purge (flag %v): %d %s", flagOn, got.Code, got.Body)
		}
		editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["distributed_semantic_cache"] = true })
		for _, name := range names {
			if w := askModel(t, b, name, "write a python function", true); w.Header().Get("X-Gateway-Cache") != "miss" {
				t.Fatalf("flag %v: purge of openai/* left %s served: %v", flagOn, name, w.Header())
			}
		}
	}
	// A prefix that is only textually longer is another model, never purged.
	askModel(t, f.s, "openai-x/foo", "write a python function", false)
	if got := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model=openai/*", admin, csrf, ""); got.Code != 200 {
		t.Fatalf("purge: %d %s", got.Code, got.Body)
	}
	if w := askModel(t, b, "openai-x/foo", "write a python function", true); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("purge of openai/* reached openai-x/*: %v", w.Header())
	}
	// A concrete name rotates the generation of its own wildcard only.
	askModel(t, f.s, "openai/gpt/4", "write a python function", false)
	if got := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model=openai/mini", admin, csrf, ""); got.Code != 200 {
		t.Fatalf("purge: %d %s", got.Code, got.Body)
	}
	if w := askModel(t, b, "openai/gpt/4", "write a python function", true); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("purge of openai/mini reached openai/gpt/*: %v", w.Header())
	}
}

// The PostgreSQL path through the admin route: a wildcard alias purges by
// concrete name and by declared ID, and its status row counts its names.
func TestSemanticCachePurgeOfAWildcardAliasPostgres(t *testing.T) {
	f := &semanticFixture{}
	url := f.semanticUpstream(t) + "/v1"
	s, _, admin := ownershipFixture(t, url)
	parts := strings.Split(admin, ".")
	if len(parts) < 2 {
		t.Fatal("session cookie has no CSRF token")
	}
	csrf := parts[1]
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL" })
	enableSemanticCache(t, s, semanticPolicy())
	withWildcard(s)
	count := func() int64 {
		got := adminProviderRequest(s, "GET", "/api/admin/semantic-cache", admin, "", "")
		var view semanticCacheStatus
		_ = json.Unmarshal(got.Body.Bytes(), &view)
		for _, p := range view.Policies {
			if p.Alias == "openai/*" {
				return p.Entries
			}
		}
		return -2
	}
	for _, purged := range []string{"openai/gpt-4o", "openai/*"} {
		askModel(t, s, "openai/gpt-4o", "write a python function", false)
		if n := count(); n != 1 {
			t.Fatalf("wildcard policy counts %d", n)
		}
		got := adminProviderRequest(s, "DELETE", "/api/admin/semantic-cache?model="+purged, admin, csrf, "")
		if got.Code != 200 || !strings.Contains(got.Body.String(), `"purged":1`) || count() != 0 {
			t.Fatalf("purge %s: %d %s", purged, got.Code, got.Body)
		}
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/semantic-cache?model=nobody/serves-this", admin, csrf, ""); got.Code != 404 {
		t.Fatalf("unknown model: %d %s", got.Code, got.Body)
	}
}

// With the flag on and no backend, a lookup never falls back to the
// per-process cache (or PostgreSQL) either.
func TestSharedSemanticLookupNeverReadsAnotherBackend(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	var bucket, question [32]byte
	bucket[0], question[0] = 7, 8
	f.s.semanticMem.store(&semanticMemoryEntry{model: "public", bucket: bucket, textHash: question, body: []byte(`{"choices":[{"message":{"content":"x"}}]}`), provider: "a", expires: time.Now().Add(time.Hour)})
	sess := &semanticSession{alias: "public", policy: f.s.config.Load().Models[0].SemanticCache, bucket: bucket, textHash: question}
	if !f.s.semanticLookup(context.Background(), sess, nil) {
		t.Fatal("setup: the stored answer does not match")
	}
	// The same bucket and question, but the request selected the shared
	// backend, which is missing.
	sess = &semanticSession{alias: "public", policy: sess.policy, bucket: bucket, textHash: question, sharedOn: true}
	if f.s.semanticLookup(context.Background(), sess, nil) {
		t.Fatal("a shared-cache request read the per-process cache")
	}
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["distributed_semantic_cache"] = true })
	if w := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("flag on without a backend served the per-process answer: %v", w.Header())
	}
}
