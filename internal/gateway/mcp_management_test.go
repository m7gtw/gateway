package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

func TestMCPManagementWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Features["mcp_management"] = true
	t.Setenv("TEST_MCP_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_MCP_DATABASE_URL"
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	var contacted atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		contacted.Add(1)
		w.WriteHeader(200)
	}))
	defer upstream.Close()
	id := "mcp_" + corekit.RandomHex(5)
	path := "/api/admin/mcp/servers/" + id
	server := map[string]any{"id": id, "name": "Knowledge base", "transport": "streamable_http", "url": upstream.URL + "/mcp", "scopes": []string{"team:platform"}, "disabled": false}
	body := func(version int64) string {
		b, _ := json.Marshal(map[string]any{"version": version, "server": server})
		return string(b)
	}
	initialVersion := s.version.Load()
	for _, transport := range []string{"", "sse"} {
		server["transport"] = transport
		if got := adminProviderRequest(s, "PUT", path, cookie, csrf, body(initialVersion)); got.Code != 400 {
			t.Fatal("required transport API", transport, got.Code)
		}
	}
	server["transport"] = "streamable_http"
	if got := adminProviderRequest(s, "PUT", path, cookie, "bad", body(initialVersion)); got.Code != 403 {
		t.Fatalf("CSRF = %d", got.Code)
	}
	server["url"] = upstream.URL + "/mcp?token=hidden"
	if got := adminProviderRequest(s, "PUT", path, cookie, csrf, body(initialVersion)); got.Code != 422 {
		t.Fatalf("query URL = %d", got.Code)
	}
	server["url"] = upstream.URL + "/mcp"
	created := adminProviderRequest(s, "PUT", path, cookie, csrf, body(initialVersion))
	if created.Code != 201 {
		t.Fatalf("create = %d %s", created.Code, created.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"console"`) || !strings.Contains(got.Body.String(), id) {
		t.Fatalf("admin inventory = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/mcp/servers", testToken, ""); got.Code != 200 || !strings.Contains(got.Body.String(), id) {
		t.Fatalf("team visibility = %d %s", got.Code, got.Body.String())
	}
	if contacted.Load() != 0 {
		t.Fatal("registry contacted MCP upstream while saving or listing metadata")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Team = "other" })
	if got := call(s, "GET", "/v1/mcp/servers", testToken, ""); got.Code != 200 || strings.Contains(got.Body.String(), id) {
		t.Fatalf("team denial = %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Team = "platform" })
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var auditRequestID string
	if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_control_audit WHERE action='mcp.upsert' AND target_id=$1 AND version=$2`, id, initialVersion+1).Scan(&auditRequestID); err != nil {
		t.Fatal(err)
	}
	if auditRequestID == "" || auditRequestID != created.Header().Get("X-Request-Id") {
		t.Fatal("MCP create audit is not correlated")
	}
	if got := adminProviderRequest(s, "PUT", path, cookie, csrf, body(initialVersion)); got.Code != 409 {
		t.Fatalf("stale version = %d", got.Code)
	}
	server["disabled"] = true
	if got := adminProviderRequest(s, "PUT", path, cookie, csrf, body(s.version.Load())); got.Code != 200 {
		t.Fatalf("disable = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/mcp/servers", testToken, ""); got.Code != 200 || strings.Contains(got.Body.String(), id) {
		t.Fatalf("disabled server visible = %d %s", got.Code, got.Body.String())
	}
	// A guardrail that names the server keeps it: the configuration
	// without it would not load.
	editLiveConfig(s, func(cfg *liveConfig) {
		cfg.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Models: []string{"mcp:" + id}}}
	})
	if got := adminProviderRequest(s, "DELETE", path, cookie, csrf, `{"version":`+strconv.FormatInt(s.version.Load(), 10)+`}`); got.Code != 422 || !strings.Contains(got.Body.String(), "mcp_server_in_use") {
		t.Fatalf("referenced delete = %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Guardrails = nil })
	deleteVersion := s.version.Load()
	deleted := adminProviderRequest(s, "DELETE", path, cookie, csrf, `{"version":`+strconv.FormatInt(deleteVersion, 10)+`}`)
	if deleted.Code != 204 {
		t.Fatalf("delete = %d %s", deleted.Code, deleted.Body.String())
	}
	if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_control_audit WHERE action='mcp.delete' AND target_id=$1 AND version=$2`, id, deleteVersion+1).Scan(&auditRequestID); err != nil {
		t.Fatal(err)
	}
	if auditRequestID == "" || auditRequestID != deleted.Header().Get("X-Request-Id") {
		t.Fatal("MCP delete audit is not correlated")
	}
	if got := call(s, "GET", "/v1/mcp/servers", testToken, ""); got.Code != 200 || strings.Contains(got.Body.String(), id) {
		t.Fatalf("deleted server visible = %d %s", got.Code, got.Body.String())
	}
	base := s.base.MCP[0]
	server = map[string]any{"id": base.ID, "name": base.Name, "transport": base.Transport, "url": base.URL, "scopes": []string{}, "disabled": true}
	if got := adminProviderRequest(s, "PUT", "/api/admin/mcp/servers/"+base.ID, cookie, csrf, body(s.version.Load())); got.Code != 200 {
		t.Fatalf("YAML override = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/mcp/servers", testToken, ""); got.Code != 200 || strings.Contains(got.Body.String(), `"id":"`+base.ID+`"`) {
		t.Fatalf("disabled YAML server visible = %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/mcp/servers/"+base.ID, cookie, csrf, `{"version":`+strconv.FormatInt(s.version.Load(), 10)+`}`); got.Code != 204 {
		t.Fatalf("YAML revert = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/mcp/servers", testToken, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"id":"`+base.ID+`"`) {
		t.Fatalf("YAML server not restored = %d %s", got.Code, got.Body.String())
	}
}
