package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// Only an explicit refusal from the token endpoint ends a per-user MCP
// connection. A down authorization server used to mark every grant it touched
// needs_reauth, forcing each user through the consent screen again.
func TestMCPUserOAuthRefreshFailuresKeepTheGrant(t *testing.T) {
	f := newFakeOAuthMCP(t)
	g := connectedOAuthUser(t, f)
	s, conn, userID, user, userCSRF := g.s, g.conn, g.userID, g.user, g.userCSRF
	expiresIn := func(d time.Duration) { t.Helper(); g.expiresIn(t, d) }
	status := func() string { t.Helper(); return g.status(t) }
	callTool := func() (int, string) { return g.callTool(s) }

	for _, failure := range []int32{500, 503, 429, 502} {
		f.refreshFail.Store(failure)
		// About to expire: the current token still works while the
		// authorization server is down.
		expiresIn(30 * time.Second)
		if code, body := callTool(); code != 200 || !strings.Contains(body, "grant-1") {
			t.Fatal(failure, "usable token refused", code, body)
		}
		// Already expired: a retryable 503, never a reconnect prompt.
		expiresIn(-time.Minute)
		if code, body := callTool(); code != 503 || !strings.Contains(body, "mcp_credentials_unavailable") {
			t.Fatal(failure, "transient refresh failure", code, body)
		}
		if st := status(); st != "active" {
			t.Fatal(failure, "transient refresh failure marked the grant", st)
		}
	}
	// The authorization server recovers: the same grant refreshes.
	f.refreshFail.Store(0)
	if code, body := callTool(); code != 200 || !strings.Contains(body, "grant-2") {
		t.Fatal("recovery", code, body)
	}
	// An explicit invalid_grant ends the connection.
	f.refreshFail.Store(400)
	expiresIn(-time.Minute)
	if code, body := callTool(); code != 401 || !strings.Contains(body, "mcp_auth_required") || !strings.Contains(body, "expired") {
		t.Fatal("invalid_grant", code, body)
	}
	if st := status(); st != "needs_reauth" {
		t.Fatal("invalid_grant kept the grant active", st)
	}
	attempts := f.refreshAttempts.Load()
	if code, _ := callTool(); code != 401 || f.refreshAttempts.Load() != attempts {
		t.Fatal("a grant that needs reauthorization was refreshed again")
	}

	// Concurrent callers on an expired grant while another replica holds the
	// claim wait for it instead of failing; the claim is then released by the
	// lease and one of them refreshes.
	if done := adminProviderRequest(s, "GET", reconnect(t, s, f, user, userCSRF), "", "", ""); done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
		t.Fatal("reconnect", done.Header())
	}
	f.refreshFail.Store(0)
	expiresIn(-time.Minute)
	if _, err := conn.Exec(context.Background(), `UPDATE gateway_mcp_user_tokens SET refresh_claim='other-replica',refresh_claim_until=clock_timestamp()+interval '700 milliseconds' WHERE user_id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	before := f.refreshes.Load()
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, body := callTool(); code != 200 || !strings.Contains(body, "grant-2") {
				t.Error(i, code, body)
			}
		}()
	}
	wg.Wait()
	if got := f.refreshes.Load() - before; got != 1 {
		t.Fatal("refreshes after the claim expired", got)
	}
}

func reconnect(t *testing.T, s *Server, f *fakeOAuthMCP, cookie, csrf string) string {
	t.Helper()
	w := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/docs/oauth/connect", cookie, csrf, "")
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	callback, _ := f.authorize(t, out.AuthorizeURL)
	return callback
}

// Discovery was cached by server ID alone, so a server moved to a new
// endpoint kept the old authorization server for ten minutes.
func TestMCPOAuthDiscoveryCacheFollowsServerConfiguration(t *testing.T) {
	first, second := newFakeOAuthMCP(t), newFakeOAuthMCP(t)
	s := fixture(t)
	s.base.MCPExecution = config.MCPExecutionConfig{AllowedOrigins: []string{first.srv.URL, second.srv.URL}, AllowLoopbackHTTP: true}
	t.Cleanup(func() { mcpDiscoveryCache.forget("moving") })
	trust := &config.MCPExecutionServer{ID: "moving", EndpointURL: first.srv.URL, Auth: config.MCPAuthPerUserOAuth, OAuth: &config.MCPOAuthClient{ClientID: "fixed"}}
	resolve := func() string {
		t.Helper()
		target, err := s.mcpOAuthResolve(context.Background(), trust, false)
		if err != nil {
			t.Fatal(err)
		}
		return target.as.Issuer
	}
	if got := resolve(); got != first.srv.URL {
		t.Fatal(got)
	}
	trust.EndpointURL = second.srv.URL
	if got := resolve(); got != second.srv.URL {
		t.Fatal("stale discovery after the endpoint changed:", got)
	}
	// Narrowing the trusted origins is a different entry: the cached
	// discovery is not reused under the new policy.
	s.base.MCPExecution.AllowedOrigins = []string{first.srv.URL}
	if _, err := s.mcpOAuthResolve(context.Background(), trust, false); err == nil {
		t.Fatal("cached discovery reused after its origin left the allowlist")
	}
}

func TestMCPOAuthDiscoveryCacheIsBounded(t *testing.T) {
	cache := &mcpDiscoveryEntries{entries: map[string]mcpDiscovery{}}
	var wg sync.WaitGroup
	for i := range mcpDiscoveryLimit + 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("s%03d\x00k", i)
			cache.store(key, mcpDiscovery{expires: time.Now().Add(time.Duration(i+1) * time.Second)})
			cache.load(key)
		}()
	}
	wg.Wait()
	if len(cache.entries) != mcpDiscoveryLimit {
		t.Fatal("size", len(cache.entries))
	}
	cache.store("expired\x00k", mcpDiscovery{expires: time.Now().Add(-time.Second)})
	if _, ok := cache.load("expired\x00k"); ok {
		t.Fatal("expired discovery served")
	}
	cache.mu.Lock()
	for k, e := range cache.entries {
		if k != "expired\x00k" {
			e.expires = time.Now().Add(-time.Second)
			cache.entries[k] = e
		}
	}
	cache.mu.Unlock()
	cache.store("live\x00k", mcpDiscovery{expires: time.Now().Add(time.Minute)})
	if len(cache.entries) != 1 {
		t.Fatal("expired entries were not pruned", len(cache.entries))
	}
	cache.store("live\x00other", mcpDiscovery{expires: time.Now().Add(time.Minute)})
	cache.forget("live")
	if len(cache.entries) != 0 {
		t.Fatal("forget kept entries", len(cache.entries))
	}
}

// oauthUserGateway is a gateway on a PostgreSQL database of the test's own,
// with a per-user OAuth MCP server, a console user connected to it, and a
// key that user owns.
type oauthUserGateway struct {
	s                      *Server
	conn                   *pgx.Conn
	userID, user, userCSRF string
	key                    string
}

func connectedOAuthUser(t *testing.T, f *fakeOAuthMCP) *oauthUserGateway {
	t.Helper()
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_MCP_OAUTH_KEY", strings.Repeat("cd", 32))
	c := s.config.Load()
	c.Storage.ProviderEncryptionKeyEnv = "TEST_MCP_OAUTH_KEY"
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_user_oauth", "identity_ownership", "granular_rbac"} {
		c.Features[flag] = true
	}
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"MCP refresh team"}`).Body.Bytes(), &team)
	c.MCP = []config.MCPServer{{ID: "docs", Name: "Docs", URL: f.srv.URL, Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{f.srv.URL}, AllowLoopbackHTTP: true, OAuthRedirectURL: "http://localhost:8080/api/v1/admin/mcp/oauth/callback",
		Servers: []config.MCPExecutionServer{{ID: "docs", EndpointURL: f.srv.URL, Auth: config.MCPAuthPerUserOAuth, Tools: []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}}}}
	if err := c.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	userID, user := namedConsoleUser(t, s, admin, csrf, "viewer")
	userCSRF := strings.Split(user, ".")[2]
	created := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"k-refresh","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"],"owner":{"kind":"user","id":"`+userID+`"}}`)
	var k struct{ Secret string }
	json.Unmarshal(created.Body.Bytes(), &k)
	if created.Code != 201 {
		t.Fatal(created.Code, created.Body)
	}
	w := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/docs/oauth/connect", user, userCSRF, "")
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	callback, _ := f.authorize(t, out.AuthorizeURL)
	if done := adminProviderRequest(s, "GET", callback, "", "", ""); done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
		t.Fatal(done.Code, done.Header())
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return &oauthUserGateway{s: s, conn: conn, userID: userID, user: user, userCSRF: userCSRF, key: k.Secret}
}

// expiresIn moves the stored grant's expiry to d from now.
func (g *oauthUserGateway) expiresIn(t *testing.T, d time.Duration) {
	t.Helper()
	if _, err := g.conn.Exec(context.Background(), `UPDATE gateway_mcp_user_tokens SET expires_at=now()+make_interval(secs=>$2) WHERE user_id=$1`, g.userID, d.Seconds()); err != nil {
		t.Fatal(err)
	}
}

func (g *oauthUserGateway) status(t *testing.T) string {
	t.Helper()
	var st string
	if err := g.conn.QueryRow(context.Background(), `SELECT status FROM gateway_mcp_user_tokens WHERE user_id=$1`, g.userID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// callTool calls the MCP tool through replica, with the user's key.
func (g *oauthUserGateway) callTool(replica *Server) (int, string) {
	got := mcpExecutionCall(replica, "POST", "/v1/mcp/servers/docs/tools/call", g.key, `{"name":"search","arguments":{}}`)
	return got.Code, got.Body.String()
}

// replica is a second gateway on the same database: its own store pool,
// configuration copy, discovery cache and refresh calls.
func (g *oauthUserGateway) replica(t *testing.T) *Server {
	t.Helper()
	c, err := cloneConfig(g.s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	db, err := openTestStore(t.Context(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	replica := New(c, g.s.log)
	replica.SetStore(db, 0)
	if err = replica.RefreshControl(t.Context()); err != nil {
		t.Fatal(err)
	}
	return replica
}

// Two replicas refreshing the same user's grant at the same moment, against
// an authorization server that rotates refresh tokens: one refresh is made,
// every call of both replicas gets the new token, and the rotated refresh
// token is the one stored, so the next refresh, on either replica, works.
// A refresh whose caller leaves while the authorization server answers
// still stores what it was given: the old token is already spent there, and
// dropping the answer would end the user's connection on every replica.
func TestMCPUserOAuthConcurrentRefreshAcrossReplicasKeepsTheSession(t *testing.T) {
	f := newFakeOAuthMCP(t)
	f.rotate = true
	g := connectedOAuthUser(t, f)
	a, b := g.s, g.replica(t)
	if code, body := g.callTool(b); code != 200 || !strings.Contains(body, "grant-1") {
		t.Fatal("replica before refresh", code, body)
	}

	g.expiresIn(t, -time.Minute)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 8 {
		replica := a
		if i%2 == 1 {
			replica = b
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if code, body := g.callTool(replica); code != 200 || !strings.Contains(body, "grant-2") {
				t.Error(i, code, body)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := f.refreshes.Load(); got != 1 {
		t.Fatal("refreshes at the authorization server", got)
	}
	if st := g.status(t); st != "active" {
		t.Fatal("concurrent refresh left the grant", st)
	}
	// The rotated refresh token was stored: the next refresh, on the other
	// replica, presents it and is accepted.
	g.expiresIn(t, -time.Minute)
	if code, body := g.callTool(b); code != 200 || !strings.Contains(body, "grant-3") {
		t.Fatal("refresh with the rotated token", code, body)
	}
	if code, body := g.callTool(a); code != 200 || !strings.Contains(body, "grant-3") {
		t.Fatal("the other replica after the refresh", code, body)
	}

	// The caller on replica a leaves once the authorization server has
	// spent the old token, before its answer arrives.
	issued, hold := make(chan struct{}), make(chan struct{})
	f.mu.Lock()
	f.refreshIssued, f.holdRefresh = issued, hold
	f.mu.Unlock()
	g.expiresIn(t, -time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := httptest.NewRequest("POST", "/v1/mcp/servers/docs/tools/call", strings.NewReader(`{"name":"search","arguments":{}}`)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+g.key)
		r.Header.Set("Content-Type", "application/json")
		a.Handler().ServeHTTP(mcpExecutionRecorder{httptest.NewRecorder()}, r)
	}()
	select {
	case <-issued:
	case <-time.After(30 * time.Second):
		t.Fatal("the refresh never reached the authorization server")
	}
	cancel()
	close(hold)
	<-done
	f.mu.Lock()
	f.refreshIssued, f.holdRefresh = nil, nil
	f.mu.Unlock()
	if code, body := g.callTool(b); code != 200 || !strings.Contains(body, "grant-4") {
		t.Fatal("after a refresh whose caller left", code, body, g.status(t))
	}
	if got := f.refreshes.Load(); got != 3 {
		t.Fatal("refreshes at the authorization server", got)
	}
}
