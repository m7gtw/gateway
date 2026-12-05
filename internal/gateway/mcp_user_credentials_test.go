package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// credentialEchoMCP answers tools/call with a label of the bearer it got,
// never the bearer itself (the client refuses an echoed credential).
func credentialEchoMCP(t *testing.T, labels map[string]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		used := labels[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if used == "" {
			used = "none"
		}
		var result any
		switch q.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s-1")
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "search", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "used-" + used}}}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMCPUserStaticCredentialsPostgres(t *testing.T) {
	const (
		liaFirst  = "lia-own-credential-0001"
		liaSecond = "lia-own-credential-0002"
		teamCred  = "team-shared-credential-01"
		bootCred  = "boot-shared-credential-01"
	)
	srv := credentialEchoMCP(t, map[string]string{liaFirst: "lia1", liaSecond: "lia2", teamCred: "team", bootCred: "boot"})
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_MCP_OAUTH_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_BOOT_MCP", bootCred)
	c := s.config.Load()
	c.Storage.ProviderEncryptionKeyEnv = "TEST_MCP_OAUTH_KEY"
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_user_oauth", "identity_ownership", "granular_rbac", "mcp_team_credentials", "mcp_execution_audit"} {
		c.Features[flag] = true
	}
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"MCP team"}`).Body.Bytes(), &team)
	grant := []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{team.ID}}}
	c.MCP = []config.MCPServer{
		{ID: "tickets", Name: "Tickets", URL: srv.URL + "/tickets", Transport: "streamable_http", Scopes: []string{"team:" + team.ID}},
		{ID: "wiki", Name: "Wiki", URL: srv.URL + "/wiki", Transport: "streamable_http", Scopes: []string{"team:" + team.ID}},
	}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{srv.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{
		{ID: "tickets", EndpointURL: srv.URL + "/tickets", Auth: config.MCPAuthPerUserStatic, Tools: grant},
		{ID: "wiki", EndpointURL: srv.URL + "/wiki", CredentialEnv: "TEST_BOOT_MCP", AllowUserCredential: true, Tools: grant},
	}}
	if err := c.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	s.base.MCP, s.base.MCPExecution = c.MCP, c.MCPExecution
	liaID, lia := namedConsoleUser(t, s, admin, csrf, "viewer")
	liaCSRF := strings.Split(lia, ".")[2]
	bobID, bob := namedConsoleUser(t, s, admin, csrf, "operator")
	bobCSRF := strings.Split(bob, ".")[2]
	key := func(owner string) string {
		alias := "svc-only"
		if owner != "" {
			alias = "k-" + owner[len(owner)-8:]
		}
		body := `{"alias":"` + alias + `","kind":"service_account","principal":"svc","team":"` + team.ID + `","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"]`
		if owner != "" {
			body += `,"owner":{"kind":"user","id":"` + owner + `"}`
		}
		w := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, body+`}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body)
		}
		return k.Secret
	}
	liaKey, bobKey := key(liaID), key(bobID)
	call := func(server, secret string) *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "POST", "/v1/mcp/servers/"+server+"/tools/call", secret, `{"name":"search","arguments":{}}`)
	}
	put := func(cookie, csrf, server, value string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "PUT", "/api/v1/admin/mcp/servers/"+server+"/user-credential", cookie, csrf, `{"credential":"`+value+`"}`)
	}

	// Flag off: no routes, and a per_user_static server refuses without fallback.
	if got := put(lia, liaCSRF, "tickets", liaFirst); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	if got := call("tickets", liaKey); got.Code != 503 || !strings.Contains(got.Body.String(), "mcp_user_credentials_disabled") {
		t.Fatal(got.Code, got.Body)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_user_static_credentials"] = true })
	s.base.Features["mcp_user_static_credentials"] = true
	if got := call("tickets", liaKey); got.Code != 401 || !strings.Contains(got.Body.String(), "#mcp-connect=tickets") {
		t.Fatal("required credential missing", got.Code, got.Body)
	}
	// Lia stores, CSRF required, value bounded; the answer never echoes it.
	if got := put(lia, "wrong", "tickets", liaFirst); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	if got := put(lia, liaCSRF, "tickets", "short"); got.Code != 422 {
		t.Fatal("bounds", got.Code)
	}
	if got := put(lia, liaCSRF, "ghost", liaFirst); got.Code != 404 {
		t.Fatal("unknown server", got.Code)
	}
	if got := put(lia, liaCSRF, "tickets", liaFirst); got.Code != 204 || got.Body.Len() != 0 {
		t.Fatal(got.Code, got.Body)
	}
	list := adminProviderRequest(s, "GET", "/api/v1/admin/mcp/user-credentials", lia, liaCSRF, "")
	if list.Code != 200 || !strings.Contains(list.Body.String(), `{"server_id":"tickets","mode":"required","stored":true`) || !strings.Contains(list.Body.String(), `"server_id":"wiki","mode":"preferred","stored":false`) || strings.Contains(list.Body.String(), liaFirst) {
		t.Fatal(list.Code, list.Body)
	}
	// Bob, an operator, sees only his own state; no route reads another user's.
	bobList := adminProviderRequest(s, "GET", "/api/v1/admin/mcp/user-credentials", bob, bobCSRF, "")
	if bobList.Code != 200 || strings.Contains(bobList.Body.String(), `"stored":true`) {
		t.Fatal(bobList.Code, bobList.Body)
	}
	if got := call("tickets", liaKey); got.Code != 200 || !strings.Contains(got.Body.String(), "used-lia1") {
		t.Fatal(got.Code, got.Body)
	}
	// Never across users, never for a key without a human owner.
	if got := call("tickets", bobKey); got.Code != 401 {
		t.Fatal("credential crossed users", got.Code, got.Body)
	}
	if got := call("tickets", key("")); got.Code != 401 || !strings.Contains(got.Body.String(), "key owned by a console user") {
		t.Fatal("ownerless key", got.Code, got.Body)
	}
	// Precedence on a preferred server: user, then team, then boot.
	if got := call("wiki", bobKey); got.Code != 200 || !strings.Contains(got.Body.String(), "used-boot") {
		t.Fatal("boot fallback", got.Code, got.Body)
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/mcp/servers/wiki/credentials/"+team.ID, admin, csrf, `{"credential":"`+teamCred+`"}`); got.Code != 204 {
		t.Fatal(got.Code, got.Body)
	}
	if got := call("wiki", bobKey); !strings.Contains(got.Body.String(), "used-team") {
		t.Fatal("team before boot", got.Body)
	}
	if got := put(lia, liaCSRF, "wiki", liaFirst); got.Code != 204 {
		t.Fatal(got.Code)
	}
	if got := call("wiki", liaKey); !strings.Contains(got.Body.String(), "used-lia1") {
		t.Fatal("user before team", got.Body)
	}
	// Rotation replaces the value at once; deletion ends it.
	if got := put(lia, liaCSRF, "tickets", liaSecond); got.Code != 204 {
		t.Fatal(got.Code)
	}
	if got := call("tickets", liaKey); !strings.Contains(got.Body.String(), "used-lia2") {
		t.Fatal("rotation", got.Body)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/mcp/servers/tickets/user-credential", lia, liaCSRF, ""); got.Code != 204 {
		t.Fatal(got.Code)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/mcp/servers/tickets/user-credential", lia, liaCSRF, ""); got.Code != 404 {
		t.Fatal("second delete", got.Code)
	}
	if got := call("tickets", liaKey); got.Code != 401 {
		t.Fatal("deleted credential still used", got.Code)
	}
	// The trail names the class; storage holds ciphertext only; changes are audited.
	rows, _, _ := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{ServerID: "wiki", State: "succeeded"}, mcpAuditOpenAfter)
	classes := map[string]int{}
	for _, row := range rows {
		classes[row.CredentialSource]++
	}
	if classes["user_static"] != 1 || classes["team"] != 1 || classes["boot"] != 1 {
		t.Fatal(classes)
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var ct []byte
	if err := conn.QueryRow(context.Background(), `SELECT ciphertext FROM gateway_mcp_user_credentials WHERE user_id=$1 AND server_id='wiki'`, liaID).Scan(&ct); err != nil || bytes.Contains(ct, []byte(liaFirst)) {
		t.Fatal("plaintext at rest", err)
	}
	var audited int
	conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_identity_audit WHERE action LIKE 'mcp_user_credential.%' AND target_id LIKE 'tickets/%'`).Scan(&audited)
	if audited != 3 {
		t.Fatal("audit rows", audited)
	}
	// A disabled user's credential is never used.
	conn.Exec(context.Background(), `UPDATE gateway_console_users SET disabled_at=now() WHERE id=$1`, liaID)
	if got := call("wiki", liaKey); strings.Contains(got.Body.String(), "used-lia1") {
		t.Fatal("disabled user's credential used", got.Body)
	}
}
