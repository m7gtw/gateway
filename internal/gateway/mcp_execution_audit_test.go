package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"

	"github.com/jackc/pgx/v5"
)

// mcpAuditOpenAfter is when a dispatched record that was never closed reads
// as uncertain, as the trail's own listing reads it.
const mcpAuditOpenAfter = eehooks.MCPAuditOpenAfter

// auditedMCPFixture is the execution fixture with the trail on PostgreSQL.
func auditedMCPFixture(t *testing.T) (*Server, *atomic.Int32, *pgx.Conn) {
	t.Helper()
	db, url := isolatedPostgresStore(t)
	s, calls, _ := mcpExecutionFixture(t)
	s.SetStore(db, 0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_execution_audit"] = true })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return s, calls, conn
}

func mcpAuditRows(t *testing.T, s *Server, f store.MCPExecutionFilter) []store.MCPExecution {
	t.Helper()
	rows, _, err := s.store.ListMCPExecutions(context.Background(), f, mcpAuditOpenAfter)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func mcpCallWith(s *Server, ctx context.Context, body string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/mcp/servers/internal/tools/call", strings.NewReader(body)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
	return w
}

func TestMCPExecutionAuditRecordsMetadataOnlyPostgres(t *testing.T) {
	s, calls, conn := auditedMCPFixture(t)
	list := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, "")
	got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"private-argument-city"}}`)
	if list.Code != 200 || got.Code != 200 || got.Header().Get("X-MCP-Execution-Id") == "" || list.Header().Get("X-MCP-Execution-Id") == "" {
		t.Fatal(list.Code, got.Code, got.Body.String())
	}
	rows := mcpAuditRows(t, s, store.MCPExecutionFilter{})
	if len(rows) != 2 {
		t.Fatal(len(rows))
	}
	callRow, listRow := rows[0], rows[1]
	if callRow.Operation != "tools/call" || callRow.ID != got.Header().Get("X-MCP-Execution-Id") || callRow.State != "succeeded" || !callRow.Sent || callRow.ToolName != "lookup" || callRow.SchemaSHA256 == "" || callRow.CredentialSource != "boot" || callRow.KeyID != "test" || callRow.TeamID != "platform" || callRow.Surface != "rest" || callRow.ArgumentsBytes == 0 || callRow.ResultBytes == nil || *callRow.ResultBytes == 0 || callRow.ToolError == nil || *callRow.ToolError || callRow.RequestID == "" || callRow.EndedAt == nil {
		t.Fatalf("%+v", callRow)
	}
	if listRow.Operation != "tools/list" || listRow.Sent || listRow.State != "succeeded" || listRow.ToolName != "" {
		t.Fatalf("%+v", listRow)
	}
	// Nothing of the arguments, result, credential or upstream session is stored.
	var dump string
	if err := conn.QueryRow(context.Background(), `SELECT string_agg(row_to_json(e)::text,'') FROM gateway_mcp_executions e`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-argument-city", "synthetic-private-tool-result", "synthetic-mcp-upstream-credential", "private-mcp-session", testToken} {
		if strings.Contains(dump, secret) {
			t.Fatal("payload or secret stored", secret)
		}
	}
	// Invalid arguments are refused before the call is marked sent: the
	// session opens (initialize, initialized, tools/list) but no tools/call.
	before := calls.Load()
	bad := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":7}}`)
	refused := mcpAuditRows(t, s, store.MCPExecutionFilter{State: "refused"})
	if bad.Code != 400 || len(refused) != 1 || refused[0].Sent || refused[0].ErrorCode != "invalid_arguments" || calls.Load()-before != 3 {
		t.Fatal(bad.Code, refused, calls.Load()-before)
	}
	// An unauthorized tool leaves no record: only authorized operations are audited.
	mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"forbidden","arguments":{}}`)
	if n := len(mcpAuditRows(t, s, store.MCPExecutionFilter{})); n != 3 {
		t.Fatal("unauthorized call recorded", n)
	}
	// Revocation: once the key is gone nothing more is recorded or sent.
	c := s.config.Load()
	c.Keys = c.Keys[1:]
	before = calls.Load()
	if revoked := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"x"}}`); revoked.Code != 401 || calls.Load() != before {
		t.Fatal("revoked key", revoked.Code)
	}
	if n := len(mcpAuditRows(t, s, store.MCPExecutionFilter{})); n != 3 {
		t.Fatal("revoked call recorded", n)
	}
}

func TestMCPExecutionAuditIdempotencyNeverResendsPostgres(t *testing.T) {
	s, calls, _ := auditedMCPFixture(t)
	body := `{"name":"lookup","arguments":{"city":"Lisbon"}}`
	first := mcpCallWith(s, context.Background(), body, map[string]string{"Idempotency-Key": "order-42"})
	if first.Code != 200 {
		t.Fatal(first.Code, first.Body.String())
	}
	before := calls.Load()
	again := mcpCallWith(s, context.Background(), body, map[string]string{"Idempotency-Key": "order-42"})
	if again.Code != 409 || !strings.Contains(again.Body.String(), "mcp_call_already_attempted") || again.Header().Get("X-MCP-Execution-Id") != first.Header().Get("X-MCP-Execution-Id") || calls.Load() != before {
		t.Fatal("replayed", again.Code, again.Body.String(), calls.Load()-before)
	}
	for _, bad := range []string{"has space", strings.Repeat("k", 129)} {
		if got := mcpCallWith(s, context.Background(), body, map[string]string{"Idempotency-Key": bad}); got.Code != 400 {
			t.Fatal("invalid idempotency key accepted", got.Code)
		}
	}
	// Another key may use the same value: keys are per caller.
	rows := mcpAuditRows(t, s, store.MCPExecutionFilter{})
	if len(rows) != 1 || !rows[0].Idempotent {
		t.Fatal(rows)
	}
}

func TestMCPExecutionAuditCanceledCallIsUncertainPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		case "notifications/initialized", "notifications/cancelled":
			w.WriteHeader(202)
			return
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s1")
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "lookup", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			holdLimit := testwait.NewDeadline(t, r, "release")
			defer holdLimit.Stop()
			select {
			case <-release:
			case <-r.Context().Done():
			case <-holdLimit.C:
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	defer upstream.Close()
	defer close(release)
	s := fixture(t)
	c := s.config.Load()
	c.Features["mcp_execution"], c.Features["mcp_execution_audit"] = true, true
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	c.MCP = []config.MCPServer{{ID: "internal", Name: "Internal", URL: upstream.URL, Transport: "streamable_http"}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{upstream.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{{ID: "internal", EndpointURL: upstream.URL, Tools: []config.MCPToolGrant{{Name: "lookup", AllowedTeamIDs: []string{"platform"}}}}}}
	s.SetStore(db, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	got := mcpCallWith(s, ctx, `{"name":"lookup","arguments":{}}`, nil)
	rows := mcpAuditRows(t, s, store.MCPExecutionFilter{})
	if len(rows) != 1 || rows[0].State != "uncertain" || !rows[0].Sent || rows[0].CredentialSource != "none" {
		t.Fatal(got.Code, rows)
	}
	if filtered := mcpAuditRows(t, s, store.MCPExecutionFilter{State: "uncertain"}); len(filtered) != 1 {
		t.Fatal("uncertain filter", filtered)
	}
}

func TestMCPExecutionAuditRequiredRecordRefusesUnsentPostgres(t *testing.T) {
	s, calls, conn := auditedMCPFixture(t)
	if _, err := conn.Exec(context.Background(), `DROP TABLE gateway_mcp_executions`); err != nil {
		t.Fatal(err)
	}
	got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"x"}}`)
	if got.Code != 503 || !strings.Contains(got.Body.String(), "mcp_audit_unavailable") || calls.Load() != 0 {
		t.Fatal(got.Code, got.Body.String(), calls.Load())
	}
	optional := false
	editLiveConfig(s, func(cfg *liveConfig) { cfg.MCPExecution.Audit.RequireRecord = &optional })
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"x"}}`); got.Code != 200 || got.Header().Get("X-MCP-Execution-Id") != "" {
		t.Fatal("optional trail", got.Code)
	}
	// An idempotent call is never sent without its record, even when the
	// trail is optional.
	before := calls.Load()
	if got := mcpCallWith(s, context.Background(), `{"name":"lookup","arguments":{"city":"x"}}`, map[string]string{"Idempotency-Key": "k-1"}); got.Code != 503 || calls.Load() != before {
		t.Fatal("idempotent call without record", got.Code, calls.Load()-before)
	}
	// With the trail off the header is neither validated nor used.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_execution_audit"] = false })
	if got := mcpCallWith(s, context.Background(), `{"name":"lookup","arguments":{"city":"x"}}`, map[string]string{"Idempotency-Key": "has space"}); got.Code != 200 {
		t.Fatal("flag off changed behavior", got.Code)
	}
}

func TestMCPExecutionAuditPruneAndCursorPostgres(t *testing.T) {
	s, _, conn := auditedMCPFixture(t)
	for range 3 {
		mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, "")
	}
	first, next, err := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Limit: 2}, mcpAuditOpenAfter)
	if err != nil || len(first) != 2 || next == "" {
		t.Fatal(err, len(first), next)
	}
	second, last, err := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Limit: 2, Cursor: next}, mcpAuditOpenAfter)
	if err != nil || len(second) != 1 || last != "" || second[0].ID == first[0].ID || second[0].ID == first[1].ID {
		t.Fatal(err, second, last)
	}
	if _, _, err := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Cursor: "x.y"}, mcpAuditOpenAfter); err != store.ErrInvalidCursor {
		t.Fatal(err)
	}
	if _, err := conn.Exec(context.Background(), `UPDATE gateway_mcp_executions SET started_at=started_at-interval '40 days',ended_at=ended_at-interval '40 days' WHERE id=$1`, second[0].ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.store.PruneMCPExecutions(context.Background(), 30*24*time.Hour, 1000); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// A record can be closed once only.
	if err := s.store.FinishMCPExecutionWith(context.Background(), first[0].ID, store.MCPExecutionOutcome{State: "failed"}, ""); err != store.ErrConflict {
		t.Fatal("closed record changed", err)
	}
}

func TestMCPExecutionAuditAdminRoutePostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	c := s.config.Load()
	c.Features["mcp_registry"], c.Features["mcp_execution"] = true, true
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25"}
	if got := adminGet(s, "/api/v1/admin/mcp/executions", admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	c.Features["mcp_execution_audit"] = true
	if got := adminGet(s, "/api/v1/admin/mcp/executions", admin); got.Code != 200 || !strings.Contains(got.Body.String(), `"retention_days":30`) {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, q := range []string{"state=lost", "limit=0", "limit=201", "from=yesterday", "surface=grpc", "cursor=nope"} {
		if got := adminGet(s, "/api/v1/admin/mcp/executions?"+q, admin); got.Code != 400 {
			t.Fatal(q, got.Code)
		}
	}
	if got := adminGet(s, "/api/v1/admin/mcp/executions", ""); got.Code != 401 {
		t.Fatal("anonymous", got.Code)
	}
	if controlRoutePermissions["GET /api/admin/mcp/executions"] != "mcp_audit:read" || !consolePermissions("viewer")["mcp_audit:read"] || consolePermissions("team_admin")["mcp_audit:read"] || consolePermissions("user")["mcp_audit:read"] {
		t.Fatal("permission matrix")
	}
}
