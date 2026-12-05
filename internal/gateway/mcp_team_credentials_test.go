package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestMCPTeamCredentialsPostgres(t *testing.T) {
	var auth atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		auth.Store(r.Header.Get("Authorization"))
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Method == "notifications/initialized" {
			w.WriteHeader(202)
			return
		}
		var result any = map[string]any{"tools": []any{map[string]any{"name": "lookup", "inputSchema": map[string]any{"type": "object"}}}}
		if q.Method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "s1")
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	defer upstream.Close()
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_MCP_BOOT", "boot-credential-0123456789")
	t.Setenv("TEST_BYOK_KEY", strings.Repeat("ef", 32))
	var team struct{ ID string }
	created := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"BYOK team"}`)
	if json.Unmarshal(created.Body.Bytes(), &team) != nil || team.ID == "" {
		t.Fatal(created.Body.String())
	}
	c := s.config.Load()
	c.Features["mcp_registry"], c.Features["mcp_execution"] = true, true
	c.Storage.ProviderEncryptionKeyEnv = "TEST_BYOK_KEY"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_BYOK_KEY"
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = team.ID
	c.MCP = []config.MCPServer{{ID: "internal", Name: "Internal", URL: upstream.URL, Transport: "streamable_http"}}
	trust := config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{upstream.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{{ID: "internal", EndpointURL: upstream.URL, CredentialEnv: "TEST_MCP_BOOT", Tools: []config.MCPToolGrant{{Name: "lookup", AllowedTeamIDs: []string{team.ID}}}}}}
	c.MCPExecution, s.base.MCPExecution = trust, trust
	s.base.MCP = c.MCP
	list := func() int {
		r := httptest.NewRequest("GET", "/v1/mcp/servers/internal/tools", nil)
		r.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
		return w.Code
	}
	if got := list(); got != 200 || auth.Load() != "Bearer boot-credential-0123456789" {
		t.Fatal("boot credential", got, auth.Load())
	}
	path := "/api/v1/admin/mcp/servers/internal/credentials/" + team.ID
	if got := adminProviderRequest(s, "PUT", path, admin, csrf, `{"credential":"team-own-credential-abcdef"}`); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	c.Features["mcp_team_credentials"] = true
	if got := adminProviderRequest(s, "PUT", path, admin, csrf, `{"credential":"short"}`); got.Code != 422 {
		t.Fatal("short credential", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/mcp/servers/internal/credentials/team_missing", admin, csrf, `{"credential":"team-own-credential-abcdef"}`); got.Code != 404 {
		t.Fatal("unknown team", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", path, admin, csrf, `{"credential":"team-own-credential-abcdef"}`); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	listing := adminGet(s, "/api/v1/admin/mcp/servers/internal/credentials", admin)
	if !strings.Contains(listing.Body.String(), team.ID) || strings.Contains(listing.Body.String(), "team-own-credential") {
		t.Fatal("listing", listing.Body.String())
	}
	if got := list(); got != 200 || auth.Load() != "Bearer team-own-credential-abcdef" {
		t.Fatal("team credential not used", got, auth.Load())
	}
	// Flag off: only the boot credential applies; the stored team one stays
	// and is used again when the flag is turned back on.
	c.Features["mcp_team_credentials"] = false
	if got := list(); got != 200 || auth.Load() != "Bearer boot-credential-0123456789" {
		t.Fatal("team credential used with the flag off", got, auth.Load())
	}
	c.Features["mcp_team_credentials"] = true
	if got := list(); got != 200 || auth.Load() != "Bearer team-own-credential-abcdef" {
		t.Fatal("team credential not used again", got, auth.Load())
	}
	if got := adminProviderRequest(s, "DELETE", path, admin, csrf, ""); got.Code != 204 {
		t.Fatal(got.Code)
	}
	if got := list(); got != 200 || auth.Load() != "Bearer boot-credential-0123456789" {
		t.Fatal("fallback after removal", got, auth.Load())
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/mcp/servers/ghost/credentials/"+team.ID, admin, csrf, `{"credential":"team-own-credential-abcdef"}`); got.Code != 409 {
		t.Fatal("untrusted server", got.Code)
	}
	// A team administrator manages only the teams it administers.
	var other struct{ ID string }
	otherResp := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Other team"}`)
	if json.Unmarshal(otherResp.Body.Bytes(), &other) != nil || other.ID == "" {
		t.Fatal(otherResp.Body.String())
	}
	_, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	teamCSRF := strings.Split(teamAdmin, ".")[2]
	if got := adminProviderRequest(s, "PUT", path, teamAdmin, teamCSRF, `{"credential":"team-admin-credential-xyz"}`); got.Code != 204 {
		t.Fatal("own team", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/mcp/servers/internal/credentials/"+other.ID, teamAdmin, teamCSRF, `{"credential":"team-admin-credential-xyz"}`); got.Code != 403 {
		t.Fatal("other team", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/mcp/servers/internal/credentials/"+other.ID, admin, csrf, `{"credential":"admin-set-credential-xyz"}`); got.Code != 204 {
		t.Fatal("admin other team", got.Code)
	}
	scoped := adminGet(s, "/api/v1/admin/mcp/servers/internal/credentials", teamAdmin)
	if scoped.Code != 200 || !strings.Contains(scoped.Body.String(), team.ID) || strings.Contains(scoped.Body.String(), other.ID) {
		t.Fatal("scoped listing", scoped.Code, scoped.Body.String())
	}
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	if got := adminGet(s, "/api/v1/admin/mcp/servers/internal/credentials", viewer); got.Code != 403 {
		t.Fatal("team viewer", got.Code)
	}
}
