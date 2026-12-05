package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestMCPCredentialReuseConsentBindingAndRevocationPostgres(t *testing.T) {
	f := newFakeOAuthMCP(t)
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_MCP_OAUTH_KEY", strings.Repeat("ef", 32))
	t.Setenv("TEST_MCP_CLIENT_SECRET", "dyn-secret-value")
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Reuse team"}`).Body.Bytes(), &team)
	oauth := func(reuse string) *config.MCPOAuthClient {
		return &config.MCPOAuthClient{ClientID: "dyn-client", ClientSecretEnv: "TEST_MCP_CLIENT_SECRET", Scopes: []string{"tools"}, Audience: f.srv.URL, ReuseFrom: reuse}
	}
	// A second resource server trusting the same authorization server.
	rs := newFakeOAuthMCP(t)
	rs.foreignAS = f.srv.URL
	search := rs.srv.URL
	// A resource server that trusts another authorization server.
	otherAS := newFakeOAuthMCP(t)
	rogue := newFakeOAuthMCP(t)
	rogue.foreignAS = otherAS.srv.URL
	editLiveConfig(s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_MCP_OAUTH_KEY"
		for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_user_oauth", "identity_ownership", "granular_rbac"} {
			c.Features[flag] = true
		}
		c.MCP = []config.MCPServer{{ID: "docs", Name: "Docs", URL: f.srv.URL, Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}, {ID: "search", Name: "Search", URL: search, Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}, {ID: "rogue", Name: "Rogue", URL: rogue.srv.URL, Transport: "streamable_http", Scopes: []string{"team:" + team.ID}}}
		c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{f.srv.URL, rs.srv.URL, rogue.srv.URL, otherAS.srv.URL}, AllowLoopbackHTTP: true, OAuthRedirectURL: "http://localhost:8080/api/v1/admin/mcp/oauth/callback",
			Servers: []config.MCPExecutionServer{
				{ID: "docs", EndpointURL: f.srv.URL, Auth: config.MCPAuthPerUserOAuth, OAuth: oauth(""), Tools: []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}},
				{ID: "search", EndpointURL: search, Auth: config.MCPAuthPerUserOAuth, OAuth: oauth("docs"), Tools: []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}},
				{ID: "rogue", EndpointURL: rogue.srv.URL, Auth: config.MCPAuthPerUserOAuth, OAuth: oauth("docs"), Tools: []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}},
			}}
	})
	if err := s.config.Load().ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	userID, user := namedConsoleUser(t, s, admin, csrf, "viewer")
	userCSRF := strings.Split(user, ".")[2]
	created := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"k-reuse","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"],"owner":{"kind":"user","id":"`+userID+`"}}`)
	var k struct{ Secret string }
	json.Unmarshal(created.Body.Bytes(), &k)
	// Connect the source only.
	w := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/docs/oauth/connect", user, userCSRF, "")
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	callback, _ := f.authorize(t, out.AuthorizeURL)
	if done := adminProviderRequest(s, "GET", callback, "", "", ""); done.Header().Get("Location") != "/ui/#mcp-oauth=connected" {
		t.Fatal(done.Code, done.Header())
	}
	callSearch := func() int {
		return mcpExecutionCall(s, "POST", "/v1/mcp/servers/search/tools/call", k.Secret, `{"name":"search","arguments":{}}`).Code
	}
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/docs/tools/call", k.Secret, `{"name":"search","arguments":{}}`).Code; got != 200 {
		t.Fatal("source call", got)
	}
	// Neither the flag nor matching declarations share a grant without consent.
	if got := callSearch(); got != 401 {
		t.Fatal("reuse without the flag", got)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["mcp_credential_reuse"] = true })
	if got := callSearch(); got != 401 {
		t.Fatal("reuse without consent", got)
	}
	var offers struct {
		Data []reuseOffer `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/oauth/reuse", user).Body.Bytes(), &offers)
	if len(offers.Data) != 2 || offers.Data[0].ServerID != "search" || !offers.Data[0].SourceConnected || offers.Data[0].Consent != nil {
		t.Fatalf("%+v", offers.Data)
	}
	consent := func(cookie, csrf string) int {
		return adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/search/oauth/reuse", cookie, csrf, "").Code
	}
	// Another user without a source grant cannot consent.
	_, other := namedConsoleUser(t, s, admin, csrf, "viewer")
	if got := consent(other, strings.Split(other, ".")[2]); got != 409 {
		t.Fatal("consent without a source grant", got)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/docs/oauth/reuse", user, userCSRF, "").Code; got != 404 {
		t.Fatal("consent for a server that declares no reuse", got)
	}
	// Confused deputy: a server whose authorization server did not issue
	// the grant never receives it, whatever its declaration says.
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/servers/rogue/oauth/reuse", user, userCSRF, ""); got.Code != 409 || !strings.Contains(got.Body.String(), "mcp_reuse_issuer_mismatch") {
		t.Fatal("issuer mismatch consented", got.Code, got.Body.String())
	}
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/rogue/tools/call", k.Secret, `{"name":"search","arguments":{}}`).Code; got != 401 || rogue.lastBearer.Load() != nil {
		t.Fatal("rogue server received the grant", got)
	}
	if got := consent(user, userCSRF); got != 200 {
		t.Fatal("consent", got)
	}
	if got := callSearch(); got != 200 || rs.lastBearer.Load() != "user-access-1" {
		t.Fatal("consented reuse", got)
	}
	// A wider declaration than the consent needs a new consent.
	editLiveConfig(s, func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.Scopes = []string{"tools", "admin"} })
	if got := callSearch(); got != 401 {
		t.Fatal("scope expansion reused", got)
	}
	editLiveConfig(s, func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.Scopes = []string{"tools"} })
	// A changed audience no longer matches the consent.
	editLiveConfig(s, func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.Audience = f.srv.URL + "/other" })
	if got := callSearch(); got != 401 {
		t.Fatal("audience change reused", got)
	}
	editLiveConfig(s, func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.Audience = f.srv.URL })
	// Repointing the target needs a new consent.
	editLiveConfig(s, func(c *config.Config) {
		c.MCP[1].URL = rs.srv.URL + "/v2"
		c.MCPExecution.Servers[1].EndpointURL = rs.srv.URL + "/v2"
	})
	if got := callSearch(); got != 401 {
		t.Fatal("repointed target reused", got)
	}
	editLiveConfig(s, func(c *config.Config) {
		c.MCP[1].URL = search
		c.MCPExecution.Servers[1].EndpointURL = search
	})
	if got := callSearch(); got != 200 {
		t.Fatal("restored target", got)
	}
	// Targeted revocation keeps the source.
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/mcp/servers/search/oauth/reuse", user, userCSRF, "").Code; got != 204 {
		t.Fatal("revoke", got)
	}
	if got := callSearch(); got != 401 {
		t.Fatal("revoked binding reused", got)
	}
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/docs/tools/call", k.Secret, `{"name":"search","arguments":{}}`).Code; got != 200 {
		t.Fatal("source lost with the binding", got)
	}
	// Disconnecting the source revokes every binding on it.
	if got := consent(user, userCSRF); got != 200 {
		t.Fatal("re-consent", got)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/mcp/servers/docs/oauth", user, userCSRF, "").Code; got != 200 {
		t.Fatal("disconnect", got)
	}
	if got := callSearch(); got != 401 {
		t.Fatal("binding survived its source", got)
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/oauth/reuse", user).Body.Bytes(), &offers)
	if offers.Data[0].Consent != nil || offers.Data[0].SourceConnected {
		t.Fatalf("%+v", offers.Data)
	}
}

func TestMCPCredentialReuseDeclarationValidation(t *testing.T) {
	base := func() *config.Config {
		return &config.Config{Features: map[string]bool{}, MCPExecution: config.MCPExecutionConfig{Servers: []config.MCPExecutionServer{
			{ID: "a", Auth: config.MCPAuthPerUserOAuth, OAuth: &config.MCPOAuthClient{ClientID: "c", Scopes: []string{"x", "y"}, Audience: "https://api.example.com"}},
			{ID: "b", Auth: config.MCPAuthPerUserOAuth, OAuth: &config.MCPOAuthClient{ClientID: "c", Scopes: []string{"x"}, Audience: "https://api.example.com", ReuseFrom: "a"}},
		}}}
	}
	if err := base().ValidateMCPExecution(); err != nil && strings.Contains(err.Error(), "reuse") {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*config.Config){
		"self":           func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.ReuseFrom = "b" },
		"unknown source": func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.ReuseFrom = "z" },
		"other client":   func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.ClientID = "d" },
		"other audience": func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.Audience = "https://other.example.com" },
		"wider scopes":   func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.Scopes = []string{"x", "z"} },
		"no scopes":      func(c *config.Config) { c.MCPExecution.Servers[1].OAuth.Scopes = nil },
		"chain":          func(c *config.Config) { c.MCPExecution.Servers[0].OAuth.ReuseFrom = "b" },
		"http audience":  func(c *config.Config) { c.MCPExecution.Servers[0].OAuth.Audience = "http://api.example.com" },
		"omit resource":  func(c *config.Config) { c.MCPExecution.Servers[0].OAuth.OmitResource = true },
		"bad audience":   func(c *config.Config) { c.MCPExecution.Servers[0].OAuth.Audience = "%zz" },
		"query audience": func(c *config.Config) { c.MCPExecution.Servers[0].OAuth.Audience = "https://api.example.com/?a=1" },
	} {
		c := base()
		mutate(c)
		if err := c.ValidateMCPExecution(); err == nil {
			t.Fatal(name, "accepted")
		}
	}
}
