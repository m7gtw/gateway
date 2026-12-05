package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// TestMCPExecutionChainVerifiedWithAuditChainPostgres: with
// mcp_execution_chain the worker seals closed MCP records and the audit
// chain verification reports them; a deleted or altered record turns the
// MCP part tampered, and nothing in the chain carries arguments, results or
// credentials.
func TestMCPExecutionChainVerifiedWithAuditChainPostgres(t *testing.T) {
	f := newRotationFixture(t)
	f.server.base.Features["audit_tamper_evidence"] = true
	f.server.base.Features["mcp_execution_audit"] = true
	f.server.base.Features["mcp_execution"], f.server.base.Features["mcp_registry"] = true, true
	f.server.base.MCPExecution.ProtocolVersion = "2025-11-25"
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ids := []string{}
	for i := 0; i < 3; i++ {
		e, err := f.db.BeginMCPExecution(ctx, store.MCPExecution{RequestID: "req-chain", Surface: "rest", Operation: "tools/call", ServerID: "internal", ServerKind: "boot", ToolName: "lookup", KeyID: "key-1", TeamID: "platform", CredentialSource: "boot", ArgumentsBytes: 20}, "")
		if err != nil {
			t.Fatal(err)
		}
		size := 9
		if err = f.db.FinishMCPExecutionWith(ctx, e.ID, store.MCPExecutionOutcome{State: "succeeded", HTTPStatus: 200, ResultBytes: &size}, "boot"); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, e.ID)
	}
	verify := func() map[string]any {
		t.Helper()
		got := adminProviderRequest(f.server, "POST", "/api/v1/admin/audit-chain/verify", f.cookie, f.csrf, "")
		var out map[string]any
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatalf("verify %d %s", got.Code, got.Body.String())
		}
		return out
	}
	// Flag off: the records are not sealed and the report has no MCP part.
	f.server.runEnterpriseJobs(ctx)
	if report := verify(); report["mcp_executions"] != nil {
		t.Fatal("MCP part without the flag", report)
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["mcp_execution_chain"] = true })
	f.server.runEnterpriseJobs(ctx)
	f.server.runEnterpriseJobs(ctx)
	mcp := verify()["mcp_executions"].(map[string]any)
	if mcp["status"] != "ok" || mcp["verified_rows"] != float64(3) || mcp["head_seq"] != float64(3) {
		t.Fatalf("%v", mcp)
	}
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE gateway_mcp_executions SET team_id='elsewhere' WHERE id=$1`, ids[1]); err != nil {
		t.Fatal(err)
	}
	mcp = verify()["mcp_executions"].(map[string]any)
	failure, _ := mcp["failure"].(map[string]any)
	if mcp["status"] != "tampered" || failure["kind"] != "altered" || !strings.Contains(failure["detail"].(string), ids[1]) {
		t.Fatalf("altered %v", mcp)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_mcp_executions SET team_id='platform' WHERE id=$1`, ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `DELETE FROM gateway_mcp_executions WHERE id=$1`, ids[2]); err != nil {
		t.Fatal(err)
	}
	mcp = verify()["mcp_executions"].(map[string]any)
	failure, _ = mcp["failure"].(map[string]any)
	if mcp["status"] != "tampered" || failure["kind"] != "missing" || failure["seq"] != float64(3) {
		t.Fatalf("deleted %v", mcp)
	}
}
