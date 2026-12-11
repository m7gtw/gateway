package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"

	"github.com/coreos/go-oidc/v3/oidc"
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
	// cimd advertises client_id_metadata_document_supported; client is
	// the client_id the server expects (dyn-client when empty), a public
	// client without a secret unless it is dyn-client.
	cimd             bool
	client           string
	lastRegistration atomic.Value
	// distinct issues a new client per registration and holds each
	// registration until two are in flight, so two connections register
	// at the same moment; registered keeps every client it issued.
	distinct   bool
	registered map[string]string
	bothIn     chan struct{}
	// registerAs makes registration issue this public client ID.
	registerAs string
	// rotate makes every refresh issue a new refresh token and refuse the
	// one it replaced with invalid_grant, as rotating authorization servers
	// do; currentRefresh is the one it accepts ("" is the first one).
	rotate         bool
	currentRefresh string
	// refreshIssued, when set, is closed once a rotating refresh has spent
	// the old token, and the answer is then held until holdRefresh closes
	// or the client goes away.
	refreshIssued, holdRefresh chan struct{}
}

func (f *fakeOAuthMCP) clientID() string {
	if f.client == "" {
		return "dyn-client"
	}
	return f.client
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
		f.json(w, map[string]any{"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token", "registration_endpoint": base + "/register", "revocation_endpoint": base + "/revoke", "code_challenge_methods_supported": methods, "client_id_metadata_document_supported": f.cimd})
	case "/register":
		n := f.registrations.Add(1)
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.lastRegistration.Store(body)
		if f.registerAs != "" {
			f.json(w, map[string]string{"client_id": f.registerAs})
			return
		}
		if f.distinct {
			id, secret := "dyn-client-"+strconv.Itoa(int(n)), "dyn-secret-"+strconv.Itoa(int(n))
			f.mu.Lock()
			f.registered[id] = secret
			if len(f.registered) == 2 {
				close(f.bothIn)
			}
			f.mu.Unlock()
			holdLimit := testwait.NewDeadline(f.t, r, "f.bothIn")
			defer holdLimit.Stop()
			select {
			case <-f.bothIn:
			case <-r.Context().Done():
				return
			case <-holdLimit.C:
			}
			f.json(w, map[string]string{"client_id": id, "client_secret": secret})
			return
		}
		f.json(w, map[string]string{"client_id": "dyn-client", "client_secret": "dyn-secret-value"})
	case "/token":
		f.tokenCalls.Add(1)
		r.ParseForm()
		id, secret, basic := r.BasicAuth()
		confidential := basic && id == "dyn-client" && secret == "dyn-secret-value" && f.clientID() == "dyn-client"
		if f.distinct {
			f.mu.Lock()
			confidential = basic && secret != "" && f.registered[id] == secret
			f.mu.Unlock()
		}
		// A metadata-document client is public: client_id in the form,
		// no client authentication.
		public := !basic && f.clientID() != "dyn-client" && r.Form.Get("client_id") == f.clientID()
		if !confidential && !public || r.Form.Get("resource") != base {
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
			if f.rotate {
				f.rotateRefresh(w, r)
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

// rotateRefresh answers a refresh grant of a rotating authorization server:
// the presented token is spent whatever happens to the answer, and the
// N-th refresh issues user-access-(N+1) and user-refresh-(N+1).
func (f *fakeOAuthMCP) rotateRefresh(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	current := f.currentRefresh
	if current == "" {
		current = "user-refresh-1"
	}
	if r.Form.Get("refresh_token") != current {
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	n := strconv.Itoa(int(f.refreshes.Add(1)) + 1)
	f.currentRefresh = "user-refresh-" + n
	issued, hold := f.refreshIssued, f.holdRefresh
	f.mu.Unlock()
	if issued != nil {
		close(issued)
		if !testwait.Hold(f.t, r, hold, "f.holdRefresh") {
			return
		}
	}
	f.json(w, map[string]any{"access_token": "user-access-" + n, "token_type": "bearer", "expires_in": 3600, "refresh_token": "user-refresh-" + n})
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
	if q.Get("code_challenge_method") != "S256" || q.Get("resource") != f.srv.URL || (!f.distinct && q.Get("client_id") != f.clientID()) || q.Get("response_type") != "code" || q.Get("scope") != "tools" {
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

// TestMCPUserOAuthClientMetadataDocumentPostgres: an authorization server
// that advertises client_id_metadata_document_supported gets the gateway's
// metadata document URL as client_id (a public client with PKCE, nothing
// registered); the document is the one the gateway serves, byte-stable and
// secret-free; metadata_document false (global or per server) and a stored
// registration keep dynamic registration, which carries the same identity.
func TestMCPUserOAuthClientMetadataDocumentPostgres(t *testing.T) {
	const redirect = "https://gw.example.test/api/v1/admin/mcp/oauth/callback"
	const documentURL = "https://gw.example.test/mcp/oauth/client-metadata.json"
	f := newFakeOAuthMCP(t)
	f.cimd, f.client = true, documentURL
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_MCP_OAUTH_KEY", strings.Repeat("cd", 32))
	c := s.config.Load()
	c.Storage.ProviderEncryptionKeyEnv = "TEST_MCP_OAUTH_KEY"
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_user_oauth", "identity_ownership", "granular_rbac", "console_branding"} {
		c.Features[flag] = true
	}
	c.Branding = config.Branding{ProductName: "Acme AI", SupportURL: "https://help.acme.test/mcp"}
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"CIMD team"}`).Body.Bytes(), &team)
	c.MCP = []config.MCPServer{{ID: "notes", Name: "Notes", URL: f.srv.URL, Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{f.srv.URL}, AllowLoopbackHTTP: true, OAuthRedirectURL: redirect,
		ClientIdentity: config.MCPClientIdentity{LogoURI: "https://cdn.acme.test/logo.png"},
		Servers:        []config.MCPExecutionServer{{ID: "notes", EndpointURL: f.srv.URL, Auth: config.MCPAuthPerUserOAuth, Tools: []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}}}}
	if err := c.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	s.base.MCPExecution = c.MCPExecution
	mcpDiscoveryCache.forget("notes")
	t.Cleanup(func() { mcpDiscoveryCache.forget("notes") })
	userID, user := namedConsoleUser(t, s, admin, csrf, "operator")
	userCSRF := strings.Split(user, ".")[2]
	w := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"k-cimd","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"],"owner":{"kind":"user","id":"`+userID+`"}}`)
	var k struct{ Secret string }
	json.Unmarshal(w.Body.Bytes(), &k)
	callTool := func() *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "POST", "/v1/mcp/servers/notes/tools/call", k.Secret, `{"name":"search","arguments":{}}`)
	}
	connect := func() string {
		t.Helper()
		w := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/notes/oauth/connect", user, userCSRF, "")
		var out struct {
			AuthorizeURL string `json:"authorize_url"`
		}
		json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != 200 || out.AuthorizeURL == "" {
			t.Fatal(w.Code, w.Body)
		}
		return out.AuthorizeURL
	}
	fetch := func(etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", config.MCPClientMetadataPath, nil)
		// The request's Host never shapes the document.
		r.Host = "attacker.example"
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		return rec
	}

	// The document, as an authorization server fetches it: no session, the
	// exact client_id, the callback, a public client, the branding's name,
	// the gateway's origin as client_uri and the YAML logo, nothing secret.
	doc := fetch("")
	want := `{"client_id":"` + documentURL + `","client_name":"Acme AI","client_uri":"https://gw.example.test","logo_uri":"https://cdn.acme.test/logo.png","redirect_uris":["` + redirect + `"],"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"token_endpoint_auth_method":"none","application_type":"web"}`
	if doc.Code != 200 || doc.Body.String() != want || doc.Header().Get("Content-Type") != "application/json" || doc.Header().Get("ETag") == "" {
		t.Fatalf("document %d %s %v", doc.Code, doc.Body, doc.Header())
	}
	if again := fetch(""); again.Body.String() != doc.Body.String() || again.Header().Get("ETag") != doc.Header().Get("ETag") {
		t.Fatal("document is not byte-stable")
	}
	if cached := fetch(doc.Header().Get("ETag")); cached.Code != 304 || cached.Body.Len() != 0 {
		t.Fatal("conditional fetch", cached.Code)
	}
	for _, secret := range []string{"secret", "TEST_MCP_OAUTH_KEY", "client_secret_basic", "attacker"} {
		if strings.Contains(doc.Body.String(), secret) {
			t.Fatalf("document carries %q: %s", secret, doc.Body)
		}
	}

	// Connect: the document URL is the client_id, nothing is registered,
	// and the code is redeemed as a public client (the fake refuses Basic).
	callback, q := f.authorize(t, connect())
	if q.Get("client_id") != documentURL || q.Get("redirect_uri") != redirect {
		t.Fatal(q)
	}
	if done := adminProviderRequest(s, "GET", callback, "", "", ""); done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
		t.Fatal(done.Code, done.Header())
	}
	if f.registrations.Load() != 0 {
		t.Fatal("registered although the metadata document was accepted")
	}
	if got := callTool(); got.Code != 200 || !strings.Contains(got.Body.String(), "grant-1") {
		t.Fatal(got.Code, got.Body)
	}
	// Refresh and revoke use the same public client.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	expire := func() {
		if _, err := conn.Exec(context.Background(), `UPDATE gateway_mcp_user_tokens SET expires_at=now()-interval '1 minute' WHERE user_id=$1`, userID); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	if got := callTool(); got.Code != 200 || !strings.Contains(got.Body.String(), "grant-2") || f.refreshes.Load() != 1 {
		t.Fatal("refresh as a public client", got.Code, got.Body, f.refreshes.Load())
	}
	// The document client is recorded for the server and issuer, without a
	// secret, so every grant of the pair keeps one client.
	var storedID string
	var storedSecret []byte
	if err := conn.QueryRow(context.Background(), `SELECT client_id,secret_ct FROM gateway_mcp_oauth_clients WHERE server_id='notes'`).Scan(&storedID, &storedSecret); err != nil || storedID != documentURL || storedSecret != nil {
		t.Fatal("recorded client", err, storedID, storedSecret)
	}
	// The server now names another authorization server, which accepts the
	// document too: the grant's refresh token is never sent there, the
	// connection asks for a new authorization, and disconnecting revokes
	// nowhere.
	other := newFakeOAuthMCP(t)
	other.cimd, other.client = true, documentURL
	s.base.MCPExecution.AllowedOrigins = append(s.base.MCPExecution.AllowedOrigins, other.srv.URL)
	f.foreignAS = other.srv.URL
	mcpDiscoveryCache.forget("notes")
	expire()
	if got := callTool(); got.Code != 401 || !strings.Contains(got.Body.String(), "connect your account again") || other.tokenCalls.Load() != 0 {
		t.Fatal("grant sent to another authorization server", got.Code, got.Body, other.tokenCalls.Load())
	}
	if off := adminProviderRequest(s, "DELETE", "/api/v1/admin/mcp/servers/notes/oauth", user, userCSRF, ""); off.Code != 200 || !strings.Contains(off.Body.String(), `"revoked_at_provider":false`) || other.revokes.Load() != 0 || f.revokes.Load() != 0 {
		t.Fatal("revoked at another authorization server", off.Code, off.Body)
	}
	f.foreignAS = ""
	mcpDiscoveryCache.forget("notes")
	callback, _ = f.authorize(t, connect())
	if done := adminProviderRequest(s, "GET", callback, "", "", ""); done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
		t.Fatal(done.Code, done.Header())
	}
	// Turned off after the grant: the client the grant belongs to is gone,
	// so the connection asks for a new authorization instead of failing
	// with 503 at every call.
	off := false
	s.base.MCPExecution.ClientIdentity.MetadataDocument = &off
	expire()
	if got := callTool(); got.Code != 401 || !strings.Contains(got.Body.String(), "connect your account again") {
		t.Fatal("grant of a withdrawn client", got.Code, got.Body)
	}
	if doc := fetch(""); doc.Code != 404 {
		t.Fatal("document served while metadata_document is off", doc.Code)
	}

	// Off: the server's advertisement is ignored and the gateway registers
	// with the same identity.
	f.client = ""
	callback, _ = f.authorize(t, connect())
	if done := adminProviderRequest(s, "GET", callback, "", "", ""); done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
		t.Fatal(done.Code, done.Header())
	}
	reg, _ := f.lastRegistration.Load().(map[string]any)
	if f.registrations.Load() != 1 || reg["client_name"] != "Acme AI" || reg["client_uri"] != "https://gw.example.test" || reg["logo_uri"] != "https://cdn.acme.test/logo.png" || reg["application_type"] != "web" {
		t.Fatal("registration identity", f.registrations.Load(), reg)
	}
	// Back on: the stored registration still wins, so grants issued to it
	// keep refreshing.
	s.base.MCPExecution.ClientIdentity.MetadataDocument = nil
	expire()
	if got := callTool(); got.Code != 200 || f.registrations.Load() != 1 {
		t.Fatal("stored registration lost to the metadata document", got.Code, got.Body)
	}
	// The flag off hides the document.
	// (Admin writes above republished the configuration: change the live one.)
	live := s.config.Load()
	live.Features["mcp_user_oauth"] = false
	if doc := fetch(""); doc.Code != 404 {
		t.Fatal("document served with mcp_user_oauth off", doc.Code)
	}
	live.Features["mcp_user_oauth"] = true

	// A per-server override registers even on a fresh server.
	if _, err := conn.Exec(context.Background(), `DELETE FROM gateway_mcp_oauth_clients WHERE server_id='notes'`); err != nil {
		t.Fatal(err)
	}
	s.base.MCPExecution.Servers[0].OAuth = &config.MCPOAuthClient{MetadataDocument: &off}
	connect()
	if f.registrations.Load() != 2 {
		t.Fatal("per-server metadata_document false did not register", f.registrations.Load())
	}
	// The other way: off globally, on for this server. The document is
	// served and used.
	on := true
	s.base.MCPExecution.ClientIdentity.MetadataDocument = &off
	s.base.MCPExecution.Servers[0].OAuth = &config.MCPOAuthClient{MetadataDocument: &on}
	if _, err := conn.Exec(context.Background(), `DELETE FROM gateway_mcp_oauth_clients WHERE server_id='notes'`); err != nil {
		t.Fatal(err)
	}
	f.client = documentURL
	if doc := fetch(""); doc.Code != 200 {
		t.Fatal("document not served for a server that opts in", doc.Code)
	}
	if _, q := f.authorize(t, connect()); q.Get("client_id") != documentURL || f.registrations.Load() != 2 {
		t.Fatal("per-server metadata_document true", q, f.registrations.Load())
	}
	// A recorded document client of another origin (the console moved) is
	// replaced by the current document, never sent.
	if _, err := conn.Exec(context.Background(), `UPDATE gateway_mcp_oauth_clients SET client_id='https://old.example.test/mcp/oauth/client-metadata.json' WHERE server_id='notes'`); err != nil {
		t.Fatal(err)
	}
	if _, q := f.authorize(t, connect()); q.Get("client_id") != documentURL {
		t.Fatal("stale document client used", q)
	}
	if err := conn.QueryRow(context.Background(), `SELECT client_id FROM gateway_mcp_oauth_clients WHERE server_id='notes'`).Scan(&storedID); err != nil || storedID != documentURL {
		t.Fatal("stale document client not replaced", err, storedID)
	}
}

// TestMCPClientIdentityEffectiveAndValidation: the YAML wins field by
// field; the branding names a branded client; client_uri defaults to the
// gateway's own origin and logo_uri to none, never a URL on another host;
// the document needs an https origin.
func TestMCPClientIdentityEffectiveAndValidation(t *testing.T) {
	x := config.MCPExecutionConfig{OAuthRedirectURL: "https://gw.example.com/api/v1/admin/mcp/oauth/callback"}
	brand := config.Branding{ProductName: "Acme AI", SupportURL: "https://help.acme.test"}
	v := x.EffectiveClientIdentity(brand, false)
	if v.Name != "m7gtw" || v.NameSource != "default" || v.URI != "https://gw.example.com" || v.URISource != "gateway_origin" || v.LogoURI != "" || v.LogoURISource != "none" || !v.MetadataDocument || v.MetadataDocumentURL != "https://gw.example.com/mcp/oauth/client-metadata.json" {
		t.Fatalf("default %+v", v)
	}
	if v := x.EffectiveClientIdentity(brand, true); v.Name != "Acme AI" || v.NameSource != "branding" || v.URI != "https://gw.example.com" || v.LogoURI != "" {
		t.Fatalf("branded %+v", v)
	}
	x.ClientIdentity = config.MCPClientIdentity{Name: "Platform Gateway", URI: "https://platform.example.com/about", LogoURI: "https://platform.example.com/logo.png"}
	if v := x.EffectiveClientIdentity(brand, true); v.Name != "Platform Gateway" || v.NameSource != "yaml" || v.URI != "https://platform.example.com/about" || v.URISource != "yaml" || v.LogoURI != "https://platform.example.com/logo.png" || v.LogoURISource != "yaml" {
		t.Fatalf("yaml %+v", v)
	}
	off, on := false, true
	x.ClientIdentity = config.MCPClientIdentity{MetadataDocument: &off}
	if v := x.EffectiveClientIdentity(brand, false); v.MetadataDocument || v.MetadataDocumentURL == "" {
		t.Fatalf("metadata_document false %+v", v)
	}
	// One server opting in keeps the document in use.
	x.Servers = []config.MCPExecutionServer{{ID: "s", Auth: config.MCPAuthPerUserOAuth, OAuth: &config.MCPOAuthClient{MetadataDocument: &on}}}
	if v := x.EffectiveClientIdentity(brand, false); !v.MetadataDocument {
		t.Fatalf("per-server opt-in %+v", v)
	}
	x.Servers = nil
	x.ClientIdentity = config.MCPClientIdentity{}
	x.OAuthRedirectURL = "http://localhost:8080/api/v1/admin/mcp/oauth/callback"
	if v := x.EffectiveClientIdentity(brand, false); v.MetadataDocument || v.MetadataDocumentURL != "" || v.URI != "http://localhost:8080" {
		t.Fatalf("document without https %+v", v)
	}
	x.OAuthRedirectURL = ""
	if v := x.EffectiveClientIdentity(brand, false); v.URI != "" || v.URISource != "none" || v.MetadataDocument {
		t.Fatalf("no redirect %+v", v)
	}
	base := func(id config.MCPClientIdentity) *config.Config {
		return &config.Config{Features: map[string]bool{}, MCPExecution: config.MCPExecutionConfig{ClientIdentity: id}}
	}
	for name, id := range map[string]config.MCPClientIdentity{
		"long name":     {Name: strings.Repeat("n", 65)},
		"spaced name":   {Name: " Acme"},
		"control name":  {Name: "Acme\x07"},
		"format char":   {Name: "Acme\u202eemca"},
		"http uri":      {URI: "http://acme.test"},
		"credentials":   {URI: "https://user:pw@acme.test"},
		"fragment logo": {LogoURI: "https://acme.test/logo.png#x"},
		"long logo":     {LogoURI: "https://acme.test/" + strings.Repeat("l", 512)},
		"relative logo": {LogoURI: "/logo.png"},
	} {
		if base(id).ValidateMCPExecution() == nil {
			t.Error(name, "accepted")
		}
	}
	if err := base(config.MCPClientIdentity{Name: strings.Repeat("名", 64), URI: "https://acme.test/about", LogoURI: "https://acme.test/logo.png"}).ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
}

// keycloakBrowser plays the user's browser at a real Keycloak: it signs in
// on the login form (and accepts a consent screen when one is shown) and
// returns the callback the authorization server redirects to, unfollowed.
func keycloakBrowser(t *testing.T, authorizeURL, username, password string) *url.URL {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	action := regexp.MustCompile(`<form[^>]*action="([^"]+)"`)
	resp, err := client.Get(authorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 4; step++ {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther {
			loc, err := url.Parse(resp.Header.Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(loc.Path, "/api/v1/admin/mcp/oauth/callback") {
				return loc
			}
			if resp, err = client.Get(resp.Request.URL.ResolveReference(loc).String()); err != nil {
				t.Fatal(err)
			}
			continue
		}
		m := action.FindSubmatch(body)
		if resp.StatusCode != 200 || m == nil {
			t.Fatalf("authorization step %d: %d %s", step, resp.StatusCode, body)
		}
		form := url.Values{"username": {username}, "password": {password}}
		if strings.Contains(string(body), `name="accept"`) {
			form = url.Values{"accept": {"Yes"}}
		}
		target, err := resp.Request.URL.Parse(html.UnescapeString(string(m[1])))
		if err != nil {
			t.Fatal(err)
		}
		if resp, err = client.PostForm(target.String(), form); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("no redirect to the gateway callback")
	return nil
}

// TestMCPUserOAuthKeycloak connects per-user OAuth MCP servers through a
// real Keycloak (26.8 or later, --features=cimd) configured by
// testdata/keycloak_mcp_oauth_realm.py: with the client metadata document
// (Keycloak fetches it from the gateway over https and issues a token to
// that client) and with dynamic registration carrying the configured
// identity. Skipped unless GATEWAY_MCP_OAUTH_KEYCLOAK names Keycloak's base
// URL and GATEWAY_MCP_OAUTH_KEYCLOAK_TLS a directory with cert.pem and
// key.pem for GATEWAY_MCP_OAUTH_KEYCLOAK_HOST (default host.docker.internal,
// the name under which Keycloak reaches this machine), signed by a CA
// Keycloak trusts.
func TestMCPUserOAuthKeycloak(t *testing.T) {
	base, tlsDir := os.Getenv("GATEWAY_MCP_OAUTH_KEYCLOAK"), os.Getenv("GATEWAY_MCP_OAUTH_KEYCLOAK_TLS")
	if base == "" || tlsDir == "" {
		t.Skip("set GATEWAY_MCP_OAUTH_KEYCLOAK and GATEWAY_MCP_OAUTH_KEYCLOAK_TLS for a Keycloak configured by testdata/keycloak_mcp_oauth_realm.py")
	}
	host := os.Getenv("GATEWAY_MCP_OAUTH_KEYCLOAK_HOST")
	if host == "" {
		host = "host.docker.internal"
	}
	issuer := base + "/realms/mcp-oauth"
	cert, err := tls.LoadX509KeyPair(filepath.Join(tlsDir, "cert.pem"), filepath.Join(tlsDir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	gatewayOrigin := "https://" + host + ":" + port
	redirect := gatewayOrigin + "/api/v1/admin/mcp/oauth/callback"
	documentURL := gatewayOrigin + config.MCPClientMetadataPath

	// The MCP server: RFC 9728 metadata naming Keycloak, and tools that
	// answer only to a token Keycloak signed for the expected client.
	verifier := oidc.NewVerifier(issuer, oidc.NewRemoteKeySet(context.Background(), issuer+"/protocol/openid-connect/certs"), &oidc.Config{SkipClientIDCheck: true})
	var rs *httptest.Server
	rs = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path, ok := strings.CutPrefix(r.URL.Path, "/.well-known/oauth-protected-resource"); ok {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"resource": rs.URL + path, "authorization_servers": []string{issuer}})
			return
		}
		tok, err := verifier.Verify(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil {
			w.WriteHeader(401)
			return
		}
		var claims struct {
			AZP string `json:"azp"`
		}
		tok.Claims(&claims)
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		var result any
		switch q.Method {
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "search", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "issued to " + claims.AZP}}}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(rs.Close)

	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_MCP_OAUTH_KEY", strings.Repeat("ef", 32))
	c := s.config.Load()
	c.Storage.ProviderEncryptionKeyEnv = "TEST_MCP_OAUTH_KEY"
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_user_oauth", "identity_ownership", "granular_rbac"} {
		c.Features[flag] = true
	}
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Keycloak team"}`).Body.Bytes(), &team)
	off := false
	grant := []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}
	c.MCP = []config.MCPServer{{ID: "kc-cimd", Name: "CIMD", URL: rs.URL + "/cimd", Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}, {ID: "kc-dcr", Name: "DCR", URL: rs.URL + "/dcr", Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{rs.URL, base}, AllowLoopbackHTTP: true, OAuthRedirectURL: redirect,
		ClientIdentity: config.MCPClientIdentity{Name: "Acme MCP Gateway", URI: gatewayOrigin + "/about", LogoURI: gatewayOrigin + "/logo.png"},
		Servers: []config.MCPExecutionServer{
			{ID: "kc-cimd", EndpointURL: rs.URL + "/cimd", Auth: config.MCPAuthPerUserOAuth, OAuth: &config.MCPOAuthClient{Scopes: []string{"openid"}}, Tools: grant},
			{ID: "kc-dcr", EndpointURL: rs.URL + "/dcr", Auth: config.MCPAuthPerUserOAuth, OAuth: &config.MCPOAuthClient{Scopes: []string{"openid"}, MetadataDocument: &off}, Tools: grant},
		}}
	if err := c.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"kc-cimd", "kc-dcr"} {
		mcpDiscoveryCache.forget(id)
		t.Cleanup(func() { mcpDiscoveryCache.forget(id) })
	}
	gw := &http.Server{Handler: s.Handler(), TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}}
	go gw.ServeTLS(listener, "", "")
	t.Cleanup(func() { gw.Close() })

	userID, user := namedConsoleUser(t, s, admin, csrf, "operator")
	userCSRF := strings.Split(user, ".")[2]
	w := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"k-kc","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"],"owner":{"kind":"user","id":"`+userID+`"}}`)
	var k struct{ Secret string }
	json.Unmarshal(w.Body.Bytes(), &k)
	callTool := func(server string) *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "POST", "/v1/mcp/servers/"+server+"/tools/call", k.Secret, `{"name":"search","arguments":{}}`)
	}
	connect := func(server string) *url.URL {
		t.Helper()
		w := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/"+server+"/oauth/connect", user, userCSRF, "")
		var out struct {
			AuthorizeURL string `json:"authorize_url"`
		}
		json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != 200 || out.AuthorizeURL == "" {
			t.Fatal(server, w.Code, w.Body)
		}
		authorize, _ := url.Parse(out.AuthorizeURL)
		callback := keycloakBrowser(t, out.AuthorizeURL, "alice", "mcp-oauth-alice")
		if callback.Query().Get("iss") != issuer {
			t.Fatal("Keycloak sent no RFC 9207 iss", callback)
		}
		if done := adminProviderRequest(s, "GET", callback.RequestURI(), "", "", ""); done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
			t.Fatal(server, "callback", done.Code, done.Header())
		}
		return authorize
	}
	keycloakAdmin := func(method, path string, out any) {
		t.Helper()
		form := url.Values{"grant_type": {"password"}, "client_id": {"admin-cli"}, "username": {"admin"}, "password": {"mcp-oauth-admin"}}
		resp, err := http.PostForm(base+"/realms/master/protocol/openid-connect/token", form)
		if err != nil {
			t.Fatal(err)
		}
		var tok struct {
			AccessToken string `json:"access_token"`
		}
		json.NewDecoder(resp.Body).Decode(&tok)
		resp.Body.Close()
		req, _ := http.NewRequest(method, base+"/admin/realms/mcp-oauth"+path, nil)
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		r, err := http.DefaultClient.Do(req)
		if err != nil || r.StatusCode != 200 {
			t.Fatal(path, err, r.StatusCode)
		}
		defer r.Body.Close()
		json.NewDecoder(r.Body).Decode(out)
	}

	// 1. Client ID Metadata Document: Keycloak advertises it, the gateway
	// sends its document URL as client_id, Keycloak fetches the document
	// from the gateway over https, and the token is issued to that client.
	authorize := connect("kc-cimd")
	if authorize.Query().Get("client_id") != documentURL {
		t.Fatal("client_id", authorize.Query().Get("client_id"))
	}
	if got := callTool("kc-cimd"); got.Code != 200 || !strings.Contains(got.Body.String(), "issued to "+documentURL) {
		t.Fatal("CIMD tool call", got.Code, got.Body)
	}
	var cimdClients []struct {
		ClientID     string            `json:"clientId"`
		Name         string            `json:"name"`
		PublicClient bool              `json:"publicClient"`
		BaseURL      string            `json:"baseUrl"`
		Attributes   map[string]string `json:"attributes"`
	}
	keycloakAdmin("GET", "/clients?clientId="+url.QueryEscape(documentURL), &cimdClients)
	// Keycloak's client for the document carries the identity it read.
	if len(cimdClients) != 1 || cimdClients[0].Name != "Acme MCP Gateway" || !cimdClients[0].PublicClient || cimdClients[0].BaseURL != gatewayOrigin+"/about" || cimdClients[0].Attributes["logoUri"] != gatewayOrigin+"/logo.png" {
		t.Fatalf("Keycloak's view of the document: %+v", cimdClients)
	}
	// Refresh against Keycloak as the same public client.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `UPDATE gateway_mcp_user_tokens SET expires_at=now()-interval '1 minute' WHERE user_id=$1 AND server_id='kc-cimd'`, userID); err != nil {
		t.Fatal(err)
	}
	if got := callTool("kc-cimd"); got.Code != 200 || !strings.Contains(got.Body.String(), "issued to "+documentURL) {
		t.Fatal("CIMD refresh", got.Code, got.Body)
	}
	var recorded string
	var recordedSecret []byte
	if err := conn.QueryRow(context.Background(), `SELECT client_id,secret_ct FROM gateway_mcp_oauth_clients WHERE server_id='kc-cimd'`).Scan(&recorded, &recordedSecret); err != nil || recorded != documentURL || recordedSecret != nil {
		t.Fatal("the document server's recorded client", err, recorded)
	}

	// 2. Dynamic registration (metadata_document false for this server):
	// Keycloak registers the gateway under the configured identity.
	connect("kc-dcr")
	var dynamicID string
	conn.QueryRow(context.Background(), `SELECT client_id FROM gateway_mcp_oauth_clients WHERE server_id='kc-dcr'`).Scan(&dynamicID)
	if dynamicID == "" || dynamicID == documentURL {
		t.Fatal("no dynamic registration", dynamicID)
	}
	var dcrClients []struct {
		ClientID   string            `json:"clientId"`
		Name       string            `json:"name"`
		BaseURL    string            `json:"baseUrl"`
		Attributes map[string]string `json:"attributes"`
	}
	keycloakAdmin("GET", "/clients?clientId="+url.QueryEscape(dynamicID), &dcrClients)
	if len(dcrClients) != 1 || dcrClients[0].Name != "Acme MCP Gateway" || dcrClients[0].BaseURL != gatewayOrigin+"/about" || dcrClients[0].Attributes["logoUri"] != gatewayOrigin+"/logo.png" {
		t.Fatalf("registered identity: %+v", dcrClients)
	}
	if got := callTool("kc-dcr"); got.Code != 200 || !strings.Contains(got.Body.String(), "issued to "+dynamicID) {
		t.Fatal("DCR tool call", got.Code, got.Body)
	}

	// The default identity registers too: Keycloak's Trusted Hosts policy
	// checks client URIs, and the default client_uri is the gateway's own
	// origin (a product URL elsewhere was refused there).
	s.base.MCPExecution.ClientIdentity = config.MCPClientIdentity{}
	if _, err := conn.Exec(context.Background(), `DELETE FROM gateway_mcp_oauth_clients WHERE server_id='kc-dcr'`); err != nil {
		t.Fatal(err)
	}
	connect("kc-dcr")
	conn.QueryRow(context.Background(), `SELECT client_id FROM gateway_mcp_oauth_clients WHERE server_id='kc-dcr'`).Scan(&dynamicID)
	dcrClients = nil
	keycloakAdmin("GET", "/clients?clientId="+url.QueryEscape(dynamicID), &dcrClients)
	if len(dcrClients) != 1 || dcrClients[0].Name != "m7gtw" || dcrClients[0].BaseURL != gatewayOrigin || dcrClients[0].Attributes["logoUri"] != "" {
		t.Fatalf("default registered identity: %+v", dcrClients)
	}

	// 3. Disconnect revokes at Keycloak with the public client.
	if off := adminProviderRequest(s, "DELETE", "/api/v1/admin/mcp/servers/kc-cimd/oauth", user, userCSRF, ""); off.Code != 200 || !strings.Contains(off.Body.String(), `"revoked_at_provider":true`) {
		t.Fatal("revoke", off.Code, off.Body)
	}
	if got := callTool("kc-cimd"); got.Code != 401 {
		t.Fatal("disconnected", got.Code)
	}
}

// TestMCPUserOAuthConcurrentRegistrationPostgres: two users connect the
// same server at the same moment and both register dynamically. Both must
// continue with the one client recorded first; before, each used its own
// registration while the last write replaced the record, so the other
// user's code exchange and every later refresh used a client that did not
// obtain the grant.
func TestMCPUserOAuthConcurrentRegistrationPostgres(t *testing.T) {
	f := newFakeOAuthMCP(t)
	f.distinct, f.registered, f.bothIn = true, map[string]string{}, make(chan struct{})
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_MCP_OAUTH_KEY", strings.Repeat("ce", 32))
	c := s.config.Load()
	c.Storage.ProviderEncryptionKeyEnv = "TEST_MCP_OAUTH_KEY"
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_user_oauth", "identity_ownership", "granular_rbac"} {
		c.Features[flag] = true
	}
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Race team"}`).Body.Bytes(), &team)
	c.MCP = []config.MCPServer{{ID: "race", Name: "Race", URL: f.srv.URL, Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{f.srv.URL}, AllowLoopbackHTTP: true, OAuthRedirectURL: "http://localhost:8080/api/v1/admin/mcp/oauth/callback",
		Servers: []config.MCPExecutionServer{{ID: "race", EndpointURL: f.srv.URL, Auth: config.MCPAuthPerUserOAuth, Tools: []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}}}}
	if err := c.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	mcpDiscoveryCache.forget("race")
	t.Cleanup(func() { mcpDiscoveryCache.forget("race") })
	type person struct{ id, cookie, csrf, key, authorize string }
	people := make([]*person, 2)
	for i := range people {
		id, cookie := namedConsoleUser(t, s, admin, csrf, "operator")
		w := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"k-race-`+strconv.Itoa(i)+`","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"],"owner":{"kind":"user","id":"`+id+`"}}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		people[i] = &person{id: id, cookie: cookie, csrf: strings.Split(cookie, ".")[2], key: k.Secret}
	}
	var wg sync.WaitGroup
	for _, p := range people {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/race/oauth/connect", p.cookie, p.csrf, "")
			var out struct {
				AuthorizeURL string `json:"authorize_url"`
			}
			json.Unmarshal(w.Body.Bytes(), &out)
			if w.Code != 200 || out.AuthorizeURL == "" {
				t.Error(w.Code, w.Body)
			}
			p.authorize = out.AuthorizeURL
		}()
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	if f.registrations.Load() != 2 {
		t.Fatal("the connections did not register at the same moment", f.registrations.Load())
	}
	first, _ := url.Parse(people[0].authorize)
	second, _ := url.Parse(people[1].authorize)
	if first.Query().Get("client_id") != second.Query().Get("client_id") {
		t.Fatalf("two clients for one server: %s and %s", first.Query().Get("client_id"), second.Query().Get("client_id"))
	}
	for _, p := range people {
		callback, _ := f.authorize(t, p.authorize)
		if done := adminProviderRequest(s, "GET", callback, "", "", ""); done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
			t.Fatal("callback", done.Header())
		}
		if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/race/tools/call", p.key, `{"name":"search","arguments":{}}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body)
		}
	}
}

// TestMCPUserOAuthRegisteredClientShapedLikeADocumentPostgres: an
// authorization server may issue a public client whose ID is an https URL
// ending in the gateway's document path. The gateway records how it got
// the client, so that registration is used for the code exchange and
// every refresh, never taken for a stale document client of its own.
func TestMCPUserOAuthRegisteredClientShapedLikeADocumentPostgres(t *testing.T) {
	const lookalike = "https://elsewhere.example.test" + config.MCPClientMetadataPath
	f := newFakeOAuthMCP(t)
	f.registerAs, f.client = lookalike, lookalike
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_MCP_OAUTH_KEY", strings.Repeat("cf", 32))
	c := s.config.Load()
	c.Storage.ProviderEncryptionKeyEnv = "TEST_MCP_OAUTH_KEY"
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_user_oauth", "identity_ownership", "granular_rbac"} {
		c.Features[flag] = true
	}
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Lookalike team"}`).Body.Bytes(), &team)
	c.MCP = []config.MCPServer{{ID: "lookalike", Name: "Lookalike", URL: f.srv.URL, Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{f.srv.URL}, AllowLoopbackHTTP: true, OAuthRedirectURL: "https://gw.example.test/api/v1/admin/mcp/oauth/callback",
		Servers: []config.MCPExecutionServer{{ID: "lookalike", EndpointURL: f.srv.URL, Auth: config.MCPAuthPerUserOAuth, Tools: []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}}}}
	if err := c.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	mcpDiscoveryCache.forget("lookalike")
	t.Cleanup(func() { mcpDiscoveryCache.forget("lookalike") })
	userID, user := namedConsoleUser(t, s, admin, csrf, "operator")
	w := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"k-lookalike","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"],"owner":{"kind":"user","id":"`+userID+`"}}`)
	var k struct{ Secret string }
	json.Unmarshal(w.Body.Bytes(), &k)
	w = adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/lookalike/oauth/connect", user, strings.Split(user, ".")[2], "")
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || f.registrations.Load() != 1 {
		t.Fatal(w.Code, w.Body, f.registrations.Load())
	}
	callback, q := f.authorize(t, out.AuthorizeURL)
	if q.Get("client_id") != lookalike {
		t.Fatal(q)
	}
	if done := adminProviderRequest(s, "GET", callback, "", "", ""); done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
		t.Fatal("the registered client was taken for a stale document client", done.Header())
	}
	call := func() *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "POST", "/v1/mcp/servers/lookalike/tools/call", k.Secret, `{"name":"search","arguments":{}}`)
	}
	if got := call(); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var obtained string
	if err := conn.QueryRow(context.Background(), `SELECT obtained FROM gateway_mcp_oauth_clients WHERE server_id='lookalike'`).Scan(&obtained); err != nil || obtained != "registered" {
		t.Fatal("recorded kind", obtained, err)
	}
	if _, err := conn.Exec(context.Background(), `UPDATE gateway_mcp_user_tokens SET expires_at=now()-interval '1 minute' WHERE user_id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	if got := call(); got.Code != 200 || f.refreshes.Load() != 1 {
		t.Fatal("refresh with the registered client", got.Code, got.Body, f.refreshes.Load())
	}
}
