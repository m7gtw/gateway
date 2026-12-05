package gateway

import (
	"context"
	"encoding/json"
	"fmt"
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
	defer conn.Close(context.Background())
	expiresIn := func(d time.Duration) {
		t.Helper()
		if _, err := conn.Exec(context.Background(), `UPDATE gateway_mcp_user_tokens SET expires_at=now()+make_interval(secs=>$2) WHERE user_id=$1`, userID, d.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	status := func() string {
		t.Helper()
		var st string
		if err := conn.QueryRow(context.Background(), `SELECT status FROM gateway_mcp_user_tokens WHERE user_id=$1`, userID).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	callTool := func() (int, string) {
		got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/docs/tools/call", k.Secret, `{"name":"search","arguments":{}}`)
		return got.Code, got.Body.String()
	}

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
