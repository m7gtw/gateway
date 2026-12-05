package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// fakeOAuthMCP is one origin acting as MCP resource server and as its
// authorization server, checking what the spec requires of the client.
type fakeOAuthMCP struct {
	t                                 *testing.T
	srv                               *httptest.Server
	mu                                sync.Mutex
	challenges                        map[string]string // code -> challenge
	noS256                            bool
	foreignAS                         string
	registrations, refreshes, revokes atomic.Int32
	tokenCalls                        atomic.Int32
	refreshAttempts                   atomic.Int32
	refreshFail                       atomic.Int32 // status the refresh grant answers with; 0 = success
	revoked                           []string
	lastBearer                        atomic.Value
}

func newFakeOAuthMCP(t *testing.T) *fakeOAuthMCP {
	f := &fakeOAuthMCP{t: t, challenges: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOAuthMCP) json(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeOAuthMCP) serve(w http.ResponseWriter, r *http.Request) {
	base := f.srv.URL
	switch r.URL.Path {
	case "/.well-known/oauth-protected-resource":
		as := base
		if f.foreignAS != "" {
			as = f.foreignAS
		}
		f.json(w, map[string]any{"resource": base, "authorization_servers": []string{as}, "scopes_supported": []string{"tools"}})
	case "/.well-known/oauth-authorization-server":
		methods := []string{"S256"}
		if f.noS256 {
			methods = []string{"plain"}
		}
		f.json(w, map[string]any{"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token", "registration_endpoint": base + "/register", "revocation_endpoint": base + "/revoke", "code_challenge_methods_supported": methods})
	case "/register":
		f.registrations.Add(1)
		f.json(w, map[string]string{"client_id": "dyn-client", "client_secret": "dyn-secret-value"})
	case "/token":
		f.tokenCalls.Add(1)
		r.ParseForm()
		if id, secret, ok := r.BasicAuth(); !ok || id != "dyn-client" || secret != "dyn-secret-value" || r.Form.Get("resource") != base {
			w.WriteHeader(401)
			return
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			f.mu.Lock()
			challenge, ok := f.challenges[r.Form.Get("code")]
			delete(f.challenges, r.Form.Get("code"))
			f.mu.Unlock()
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge || !strings.HasSuffix(r.Form.Get("redirect_uri"), "/api/v1/admin/mcp/oauth/callback") {
				w.WriteHeader(400)
				f.json(w, map[string]string{"error": "invalid_grant"})
				return
			}
			f.json(w, map[string]any{"access_token": "user-access-1", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "user-refresh-1"})
		case "refresh_token":
			f.refreshAttempts.Add(1)
			switch code := int(f.refreshFail.Load()); code {
			case 0:
			case 400:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			default:
				w.WriteHeader(code)
				return
			}
			if r.Form.Get("refresh_token") != "user-refresh-1" {
				w.WriteHeader(400)
				return
			}
			f.refreshes.Add(1)
			f.json(w, map[string]any{"access_token": "user-access-2", "token_type": "bearer", "expires_in": 3600})
		}
	case "/revoke":
		r.ParseForm()
		f.mu.Lock()
		f.revoked = append(f.revoked, r.Form.Get("token"))
		f.mu.Unlock()
		f.revokes.Add(1)
	default:
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !strings.HasPrefix(bearer, "user-access-") {
			w.WriteHeader(401)
			return
		}
		f.lastBearer.Store(bearer)
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		if q.Method == "notifications/initialized" {
			w.WriteHeader(202)
			return
		}
		var result any
		switch q.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "search", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			// Echoing the token would be refused as a credential leak.
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "grant-" + strings.TrimPrefix(bearer, "user-access-")}}}
		}
		f.json(w, map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}
}

// authorize plays the provider's consent screen: it records the challenge
// for a new code and returns the callback the browser would follow.
func (f *fakeOAuthMCP) authorize(t *testing.T, authorizeURL string) (string, url.Values) {
	t.Helper()
	u, err := url.Parse(authorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("resource") != f.srv.URL || q.Get("client_id") != "dyn-client" || q.Get("response_type") != "code" || q.Get("scope") != "tools" {
		t.Fatalf("authorization request does not follow the MCP profile: %s", authorizeURL)
	}
	code := "code-" + q.Get("state")[:8]
	f.mu.Lock()
	f.challenges[code] = q.Get("code_challenge")
	f.mu.Unlock()
	return "/api/v1/admin/mcp/oauth/callback?state=" + url.QueryEscape(q.Get("state")) + "&code=" + code, q
}

func TestMCPUserOAuthPostgres(t *testing.T) {
	f := newFakeOAuthMCP(t)
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_MCP_OAUTH_KEY", strings.Repeat("ab", 32))
	c := s.config.Load()
	c.Storage.ProviderEncryptionKeyEnv = "TEST_MCP_OAUTH_KEY"
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_user_oauth", "identity_ownership", "granular_rbac"} {
		c.Features[flag] = true
	}
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"MCP team"}`).Body.Bytes(), &team)
	c.MCP = []config.MCPServer{{ID: "docs", Name: "Docs", URL: f.srv.URL, Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{f.srv.URL}, AllowLoopbackHTTP: true, OAuthRedirectURL: "http://localhost:8080/api/v1/admin/mcp/oauth/callback",
		Servers: []config.MCPExecutionServer{{ID: "docs", EndpointURL: f.srv.URL, Auth: config.MCPAuthPerUserOAuth, Tools: []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}}}}
	if err := c.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	mcpDiscoveryCache.forget("docs")
	t.Cleanup(func() { mcpDiscoveryCache.forget("docs") })

	liaID, lia := namedConsoleUser(t, s, admin, csrf, "viewer")
	liaCSRF := strings.Split(lia, ".")[2]
	bobID, bob := namedConsoleUser(t, s, admin, csrf, "operator")
	bobCSRF := strings.Split(bob, ".")[2]
	key := func(owner string) string {
		w := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"k-`+owner[:8]+`","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"],"owner":{"kind":"user","id":"`+owner+`"}}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body)
		}
		return k.Secret
	}
	liaKey, bobKey := key(liaID), key(bobID)
	callTool := func(secret string) *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "POST", "/v1/mcp/servers/docs/tools/call", secret, `{"name":"search","arguments":{}}`)
	}
	// Not connected: a structured 401 with the connect link, never a team or
	// boot credential.
	if got := callTool(liaKey); got.Code != 401 || !strings.Contains(got.Body.String(), `"code":"mcp_auth_required"`) || !strings.Contains(got.Body.String(), "#mcp-connect=docs") {
		t.Fatal(got.Code, got.Body)
	}
	connect := func(cookie, csrf string) string {
		t.Helper()
		w := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/docs/oauth/connect", cookie, csrf, "")
		var out struct {
			AuthorizeURL string `json:"authorize_url"`
		}
		json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != 200 || out.AuthorizeURL == "" {
			t.Fatal(w.Code, w.Body)
		}
		return out.AuthorizeURL
	}
	callback, _ := f.authorize(t, connect(lia, liaCSRF))
	// The provider redirects the browser cross-site: no console cookie.
	done := adminProviderRequest(s, "GET", callback, "", "", "")
	if done.Code != 303 || done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
		t.Fatal(done.Code, done.Header())
	}
	before := f.tokenCalls.Load()
	if replay := adminProviderRequest(s, "GET", callback, "", "", ""); replay.Header().Get("Location") != "/ui/#mcp-oauth=failed" || f.tokenCalls.Load() != before {
		t.Fatal("replayed state reached the token endpoint")
	}
	if f.registrations.Load() != 1 {
		t.Fatal("dynamic registration count", f.registrations.Load())
	}
	if got := callTool(liaKey); got.Code != 200 || !strings.Contains(got.Body.String(), "grant-1") {
		t.Fatal(got.Code, got.Body)
	}
	// Bob's key never borrows Lia's token.
	if got := callTool(bobKey); got.Code != 401 || !strings.Contains(got.Body.String(), "mcp_auth_required") {
		t.Fatal("token crossed users", got.Code, got.Body)
	}
	// A key without a human owner of the same team cannot act as a user.
	ownerless := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"svc-only","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"]}`)
	var svc struct{ Secret string }
	json.Unmarshal(ownerless.Body.Bytes(), &svc)
	if got := callTool(svc.Secret); got.Code != 401 || !strings.Contains(got.Body.String(), "key owned by a console user") {
		t.Fatal("ownerless key", got.Code, got.Body)
	}
	if list := adminProviderRequest(s, "GET", "/api/v1/admin/mcp/oauth/connections", lia, liaCSRF, ""); !strings.Contains(list.Body.String(), `"status":"active"`) {
		t.Fatal(list.Body)
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var stored string
	conn.QueryRow(context.Background(), `SELECT encode(access_ct,'escape') FROM gateway_mcp_user_tokens WHERE user_id=$1`, liaID).Scan(&stored)
	if strings.Contains(stored, "user-access-1") {
		t.Fatal("token stored in clear")
	}
	// Expired: concurrent calls (the gateway admits four heavy MCP operations
	// at once) refresh once under the row lock.
	conn.Exec(context.Background(), `UPDATE gateway_mcp_user_tokens SET expires_at=now()-interval '1 minute' WHERE user_id=$1`, liaID)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := callTool(liaKey); got.Code != 200 || !strings.Contains(got.Body.String(), "grant-2") {
				t.Error(got.Code, got.Body)
			}
		}()
	}
	wg.Wait()
	if f.refreshes.Load() != 1 {
		t.Fatal("refreshes", f.refreshes.Load())
	}
	// Disconnect revokes at the provider (RFC 7009) and removes the grant.
	off := adminProviderRequest(s, "DELETE", "/api/v1/admin/mcp/servers/docs/oauth", lia, liaCSRF, "")
	if off.Code != 200 || !strings.Contains(off.Body.String(), `"revoked_at_provider":true`) || f.revokes.Load() != 1 || f.revoked[0] != "user-refresh-1" {
		t.Fatal(off.Code, off.Body, f.revoked)
	}
	if got := callTool(liaKey); got.Code != 401 {
		t.Fatal("disconnected token still used", got.Code)
	}
	// The bootstrap token has no user to bind a grant to.
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/docs/oauth/connect", admin, csrf, ""); got.Code != 400 {
		t.Fatal("bootstrap connect", got.Code)
	}
	// An authorization server without S256 is refused.
	mcpDiscoveryCache.forget("docs")
	f.noS256 = true
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/docs/oauth/connect", bob, bobCSRF, ""); got.Code != 502 || !strings.Contains(got.Body.String(), "pkce_unsupported") {
		t.Fatal("AS without S256", got.Code, got.Body)
	}
	// Metadata pointing outside the trusted origins is never fetched.
	mcpDiscoveryCache.forget("docs")
	f.noS256, f.foreignAS = false, "http://127.0.0.2:9"
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/docs/oauth/connect", bob, bobCSRF, ""); got.Code != 502 || !strings.Contains(got.Body.String(), "discovery_failed") {
		t.Fatal("foreign authorization server", got.Code, got.Body)
	}
	// A forged state never stores anything.
	if got := adminProviderRequest(s, "GET", "/api/v1/admin/mcp/oauth/callback?state=forged-state-value&code=x", "", "", ""); got.Header().Get("Location") != "/ui/#mcp-oauth=failed" {
		t.Fatal("forged state", got.Header())
	}
}

func TestMCPUserOAuthConfigValidation(t *testing.T) {
	base := func() *config.Config {
		return &config.Config{Features: map[string]bool{}, MCPExecution: config.MCPExecutionConfig{OAuthRedirectURL: "https://gw.example.com/api/v1/admin/mcp/oauth/callback", Servers: []config.MCPExecutionServer{{ID: "s", Auth: config.MCPAuthPerUserOAuth}}}}
	}
	for name, change := range map[string]func(*config.Config){
		"credential fallback": func(c *config.Config) { c.MCPExecution.Servers[0].CredentialEnv = "X" },
		"unknown auth":        func(c *config.Config) { c.MCPExecution.Servers[0].Auth = "team" },
		"wrong redirect":      func(c *config.Config) { c.MCPExecution.OAuthRedirectURL = "https://gw.example.com/callback" },
		"http redirect": func(c *config.Config) {
			c.MCPExecution.OAuthRedirectURL = "http://gw.example.com/api/v1/admin/mcp/oauth/callback"
		},
		"oauth without mode": func(c *config.Config) {
			c.MCPExecution.Servers[0].Auth = ""
			c.MCPExecution.Servers[0].OAuth = &config.MCPOAuthClient{}
		},
		"flag without key": func(c *config.Config) { c.Features["mcp_user_oauth"] = true },
	} {
		c := base()
		change(c)
		if c.ValidateMCPExecution() == nil {
			t.Fatal(name, "accepted")
		}
	}
}

// forget drops every cached discovery of one server, so tests that share
// the process-wide cache start clean. The product never needs it: the cache
// key covers everything that changes the discovery.
func (c *mcpDiscoveryEntries) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if strings.HasPrefix(k, id+"\x00") {
			delete(c.entries, k)
		}
	}
}
