package store

import (
	"errors"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Migration 448. A fresh database records the two resource operations and
// refuses any other, and a session keeps what its client declared. An
// upgrade keeps every record and session the previous release wrote, reads
// those sessions as not having declared the extension, and accepts the new
// operations; a second run changes nothing.
func TestMCPAppsMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	begin := func(operation string) (MCPExecution, error) {
		return s.BeginMCPExecution(ctx, MCPExecution{RequestID: "req-" + operation, Surface: "mcp", Operation: operation, ServerID: "srv", ServerKind: "boot", KeyID: "key", TeamID: "team", CredentialSource: "none"}, "")
	}
	listed, err := begin("tools/list")
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"resources/list", "resources/read"} {
		if _, err := begin(operation); err != nil {
			t.Fatalf("fresh: %s refused: %v", operation, err)
		}
	}
	for _, operation := range []string{"resources/subscribe", "prompts/get", ""} {
		if _, err := begin(operation); err == nil {
			t.Fatalf("fresh: operation %q was accepted", operation)
		}
	}
	// A resource operation names no tool, as a listing does.
	if _, err := s.BeginMCPExecution(ctx, MCPExecution{RequestID: "req-tool", Surface: "mcp", Operation: "resources/read", ServerID: "srv", ServerKind: "boot", ToolName: "show", KeyID: "key", TeamID: "team", CredentialSource: "none"}, ""); err == nil {
		t.Fatal("fresh: a resource read with a tool name was accepted")
	}
	declared, token, err := s.CreateMCPIngressSession(ctx, MCPIngressSession{KeyID: "key", TeamID: "team", ServerID: "srv", ProtocolVersion: "2025-11-25", Apps: true}, time.Hour, 8)
	if err != nil || !declared.Apps {
		t.Fatal("fresh: a session that declared the extension", declared.Apps, err)
	}
	if used, err := s.UseMCPIngressSession(ctx, token, "key", "srv", time.Hour); err != nil || !used.Apps {
		t.Fatal("fresh: the declaration is read back", used.Apps, err)
	}
	old, oldToken, err := s.CreateMCPIngressSession(ctx, MCPIngressSession{KeyID: "key", TeamID: "team", ServerID: "srv", ProtocolVersion: "2025-11-25", ClientName: "previous"}, time.Hour, 8)
	if err != nil || old.Apps {
		t.Fatal(old.Apps, err)
	}
	// The schema as the previous release left it, holding what it wrote.
	if _, err = s.pool.Exec(ctx, `DELETE FROM gateway_mcp_executions WHERE operation LIKE 'resources/%';
ALTER TABLE gateway_mcp_executions DROP CONSTRAINT gateway_mcp_executions_operation_check;
ALTER TABLE gateway_mcp_executions ADD CONSTRAINT gateway_mcp_executions_operation_check CHECK(operation IN('tools/list','tools/call'));
ALTER TABLE gateway_mcp_ingress_sessions DROP COLUMN apps;
DELETE FROM gateway_schema_migrations WHERE version=448`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Exec(ctx, `INSERT INTO gateway_mcp_executions(id,request_id,surface,operation,server_id,server_kind,key_id,team_id,credential_source,state) VALUES('mcx_000000000000000000000000','r','mcp','resources/read','srv','boot','key','team','none','started')`); err == nil {
		t.Fatal("the previous schema accepted a resource operation: the downgrade is not what the previous release had")
	}
	const sessions = `SELECT string_agg(id||'|'||key_id||'|'||client_name||'|'||created_at::text, ',' ORDER BY id) FROM gateway_mcp_ingress_sessions`
	const records = `SELECT string_agg(id||'|'||operation||'|'||state||'|'||started_at::text, ',' ORDER BY id) FROM gateway_mcp_executions`
	var sessionsBefore, recordsBefore string
	if err = s.pool.QueryRow(ctx, sessions).Scan(&sessionsBefore); err != nil {
		t.Fatal(err)
	}
	if err = s.pool.QueryRow(ctx, records).Scan(&recordsBefore); err != nil || recordsBefore == "" {
		t.Fatal(recordsBefore, err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateMCPApps(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var versions int
		if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_schema_migrations WHERE version=448`).Scan(&versions); err != nil || versions != 1 {
			t.Fatal("run", run, versions, err)
		}
		var sessionsAfter, recordsAfter string
		if err = s.pool.QueryRow(ctx, sessions).Scan(&sessionsAfter); err != nil || sessionsAfter != sessionsBefore {
			t.Fatalf("run %d: sessions changed: %s, were %s (%v)", run, sessionsAfter, sessionsBefore, err)
		}
		if err = s.pool.QueryRow(ctx, records).Scan(&recordsAfter); err != nil || recordsAfter != recordsBefore {
			t.Fatalf("run %d: records changed: %s, were %s (%v)", run, recordsAfter, recordsBefore, err)
		}
		// Every session the previous release opened had declared nothing.
		var declaring int
		if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_mcp_ingress_sessions WHERE apps`).Scan(&declaring); err != nil || declaring != 0 {
			t.Fatal("run", run, declaring, err)
		}
		if used, err := s.UseMCPIngressSession(ctx, oldToken, "key", "srv", time.Hour); err != nil || used.Apps || used.ClientName != "previous" {
			t.Fatalf("run %d: the upgraded session: %+v %v", run, used, err)
		}
	}
	if _, err := begin("resources/read"); err != nil {
		t.Fatal("upgraded: resources/read refused:", err)
	}
	if _, err := begin("prompts/get"); err == nil {
		t.Fatal("upgraded: an unknown operation was accepted")
	}
	// An open resource record whose process never closed it reads as
	// failed, as a listing does, never as a refused call.
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_mcp_executions SET started_at=started_at-interval '1 hour' WHERE operation='resources/read'`); err != nil {
		t.Fatal(err)
	}
	stale, _, err := s.ListMCPExecutions(ctx, MCPExecutionFilter{Operation: "resources/read", State: "failed"}, time.Minute)
	if err != nil || len(stale) != 1 || stale[0].State != "failed" {
		t.Fatalf("a stale resource record: %+v %v", stale, err)
	}
	if got, _, err := s.ListMCPExecutions(ctx, MCPExecutionFilter{RequestID: listed.RequestID}, time.Minute); err != nil || len(got) != 1 || got[0].Operation != "tools/list" {
		t.Fatalf("the listing record: %+v %v", got, err)
	}
}

// Migration 449 and the runtime policy of mcp_execution.apps. The table
// takes one policy object; a write is recorded once however often it is
// repeated, a write of another policy needs the version it read, and the
// configuration snapshot reads what was stored. A second run of the step
// changes nothing.
func TestMCPAppsOverridePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	for _, bad := range []string{`INSERT INTO gateway_mcp_apps_override(id,body) VALUES(2,'{}')`, `INSERT INTO gateway_mcp_apps_override(id,body) VALUES(1,'[]')`} {
		if _, err := s.pool.Exec(ctx, bad); err == nil {
			t.Fatalf("fresh: %s was accepted", bad)
		}
	}
	state := func() (version int64, audits int) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
			t.Fatal(err)
		}
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='mcp_apps'`).Scan(&audits); err != nil {
			t.Fatal(err)
		}
		return version, audits
	}
	start, _ := state()
	policy := &config.MCPAppsPolicy{MaxResourceBytes: 4096, AllowedDomains: []string{"https://api.example.com"}, Permissions: "strip", ComposedAppOnlyTools: "refuse"}
	for write := 1; write <= 2; write++ {
		// The second write repeats the first with the version it read
		// before: a retry after a lost answer.
		if _, changed, err := s.SetMCPAppsPolicy(ctx, policy, start, "req-set"); err != nil || changed != (write == 1) {
			t.Fatalf("write %d: changed %v, %v", write, changed, err)
		}
		if version, audits := state(); version != start+1 || audits != 1 {
			t.Fatalf("write %d: version %d (from %d), %d audit rows", write, version, start, audits)
		}
	}
	snap, err := s.ControlSnapshot(ctx)
	if err != nil || snap.MCPApps == nil || snap.MCPApps.MaxResourceBytes != 4096 || snap.MCPApps.AllowedDomains[0] != "https://api.example.com" {
		t.Fatalf("the snapshot reads %+v, %v", snap.MCPApps, err)
	}
	other := *policy
	other.Permissions = "pass"
	if _, _, err := s.SetMCPAppsPolicy(ctx, &other, start, "req-stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("another policy at a stale version: %v", err)
	}
	if _, _, err := s.SetMCPAppsPolicy(ctx, &config.MCPAppsPolicy{MaxResourceBytes: 1}, start+1, "req-bad"); err == nil {
		t.Fatal("an invalid policy was stored")
	}
	for write := 1; write <= 2; write++ {
		if _, changed, err := s.SetMCPAppsPolicy(ctx, nil, start+1, "req-revert"); err != nil || changed != (write == 1) {
			t.Fatalf("revert %d: changed %v, %v", write, changed, err)
		}
		if version, audits := state(); version != start+2 || audits != 2 {
			t.Fatalf("revert %d: version %d, %d audit rows", write, version, audits)
		}
	}
	if snap, err = s.ControlSnapshot(ctx); err != nil || snap.MCPApps != nil {
		t.Fatalf("after the revert the snapshot reads %+v, %v", snap.MCPApps, err)
	}
	var actions string
	if err = s.pool.QueryRow(ctx, `SELECT string_agg(action, ',' ORDER BY version) FROM gateway_control_audit WHERE target_id='mcp_apps'`).Scan(&actions); err != nil || actions != "mcp_apps.set,mcp_apps.revert" {
		t.Fatal(actions, err)
	}
	// The step on a database that has it, and again on one without it.
	if _, _, err = s.SetMCPAppsPolicy(ctx, policy, start+2, "req-again"); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateMCPAppsOverride(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var versions, rows int
		if err = s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_schema_migrations WHERE version=449),(SELECT count(*) FROM gateway_mcp_apps_override)`).Scan(&versions, &rows); err != nil || versions != 1 || rows != 1 {
			t.Fatal("run", run, versions, rows, err)
		}
	}
	if _, err = s.pool.Exec(ctx, `DROP TABLE gateway_mcp_apps_override; DELETE FROM gateway_schema_migrations WHERE version=449`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = migrateMCPAppsOverride(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if snap, err = s.ControlSnapshot(ctx); err != nil || snap.MCPApps != nil {
		t.Fatalf("upgraded: %+v %v", snap.MCPApps, err)
	}
}
