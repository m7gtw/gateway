package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Migration 450. A fresh database records the gateway's own server kind and
// refuses others, and keeps the runtime policy of a named settings block. An
// upgrade keeps every record the previous release wrote and adds both; a
// second run changes nothing.
func TestManagementMCPMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	begin := func(kind string) error {
		_, err := s.BeginMCPExecution(ctx, MCPExecution{RequestID: "req-" + kind, Surface: "mcp", Operation: "tools/list", ServerID: "m7gtw", ServerKind: kind, KeyID: "key", TeamID: "team", CredentialSource: "none"}, "")
		return err
	}
	if err := begin("gateway"); err != nil {
		t.Fatal("fresh: kind gateway refused:", err)
	}
	if err := begin("other"); err == nil {
		t.Fatal("fresh: an unknown kind was accepted")
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_policy_overrides(name,body) VALUES('unknown_block','{}')`); err == nil {
		t.Fatal("fresh: an unnamed settings block was accepted")
	}
	// The schema as the previous release left it, holding what it wrote.
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_mcp_executions WHERE server_kind='gateway';
ALTER TABLE gateway_mcp_executions DROP CONSTRAINT gateway_mcp_executions_server_kind_check;
ALTER TABLE gateway_mcp_executions ADD CONSTRAINT gateway_mcp_executions_server_kind_check CHECK(server_kind IN('boot','managed','openapi'));
DROP TABLE gateway_policy_overrides;
DELETE FROM gateway_schema_migrations WHERE version=450`); err != nil {
		t.Fatal(err)
	}
	if err := begin("boot"); err != nil {
		t.Fatal(err)
	}
	const records = `SELECT string_agg(id||'|'||server_kind||'|'||state, ',' ORDER BY id) FROM gateway_mcp_executions`
	var before string
	if err := s.pool.QueryRow(ctx, records).Scan(&before); err != nil || before == "" {
		t.Fatal(before, err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateManagementMCP(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var after string
	if err := s.pool.QueryRow(ctx, records).Scan(&after); err != nil || after != before {
		t.Fatalf("records changed: %s -> %s (%v)", before, after, err)
	}
	if err := begin("gateway"); err != nil {
		t.Fatal("upgraded: kind gateway refused:", err)
	}
}

// The policy override is written once however often it is sent, refused at
// a stale version, read back by the snapshot, and reverted once.
func TestManagementMCPPolicyOverridePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	policy := config.ManagementMCPPolicy{Tools: []string{"read"}, Writes: "propose", MaxResultBytes: 8192, CallsPerMinute: 30, ProposalTTLSeconds: 300}
	snapshot, err := s.ControlSnapshot(ctx)
	if err != nil || snapshot.ManagementMCP != nil {
		t.Fatal(snapshot.ManagementMCP, err)
	}
	version := snapshot.Version
	if _, _, err := s.SetManagementMCPPolicy(ctx, &config.ManagementMCPPolicy{Tools: []string{"read"}, Writes: "always", MaxResultBytes: 8192, CallsPerMinute: 30, ProposalTTLSeconds: 300}, version, "req-bad"); err == nil {
		t.Fatal("an invalid policy was stored")
	}
	next, changed, err := s.SetManagementMCPPolicy(ctx, &policy, version, "req-set")
	if err != nil || !changed || next != version+1 {
		t.Fatal(next, changed, err)
	}
	again, changed, err := s.SetManagementMCPPolicy(ctx, &policy, version, "req-set-again")
	if err != nil || changed || again != next {
		t.Fatal("a repeated write:", again, changed, err)
	}
	other := policy
	other.CallsPerMinute = 31
	if _, _, err := s.SetManagementMCPPolicy(ctx, &other, version, "req-stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("a stale version:", err)
	}
	snapshot, err = s.ControlSnapshot(ctx)
	if err != nil || snapshot.ManagementMCP == nil || snapshot.ManagementMCP.CallsPerMinute != 30 || snapshot.ManagementMCP.Writes != "propose" {
		t.Fatal(snapshot.ManagementMCP, err)
	}
	for i := 0; i < 2; i++ {
		if _, _, err := s.SetManagementMCPPolicy(ctx, nil, next, "req-revert"); err != nil {
			t.Fatal(err)
		}
	}
	var sets, reverts int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE action='management_mcp.set'), count(*) FILTER (WHERE action='management_mcp.revert') FROM gateway_control_audit WHERE target_id='management_mcp'`).Scan(&sets, &reverts); err != nil || sets != 1 || reverts != 1 {
		t.Fatal(sets, reverts, err)
	}
}

// A management proposal is stored once while it waits: the same change
// again returns it, audited once; another change, or the same one after it
// was decided, is a new proposal; only the owner under the binding lists or
// decides it.
func TestManagementProposalsAreIdempotentPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	binding := strings.Repeat("ab", 32)
	proposal := func(id, path string) AskProposal {
		return AskProposal{ID: "askp_" + strings.Repeat(id, 32), Actor: "usr_owner", Binding: binding, Action: "key_revoke", Method: "POST", Path: path, Card: json.RawMessage(`{"title":"t"}`), RequestID: "req-" + id, Origin: "management_mcp"}
	}
	first, err := s.CreateAskProposal(ctx, proposal("1", "/api/admin/keys/vk_000000000000000000000001/revoke"), time.Hour, 20)
	if err != nil || first.Reused {
		t.Fatal(first, err)
	}
	retried, err := s.CreateAskProposal(ctx, proposal("2", "/api/admin/keys/vk_000000000000000000000001/revoke"), time.Hour, 20)
	if err != nil || !retried.Reused || retried.ID != first.ID {
		t.Fatalf("a retry stored another proposal: %+v %v", retried, err)
	}
	otherChange, err := s.CreateAskProposal(ctx, proposal("3", "/api/admin/keys/vk_000000000000000000000002/revoke"), time.Hour, 20)
	if err != nil || otherChange.Reused {
		t.Fatal(otherChange, err)
	}
	var audits int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='management_mcp.key_revoke.propose' AND target_id=$1`, first.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatal("propose audit rows:", audits, err)
	}
	listed, err := s.ListAskProposals(ctx, "usr_owner", binding, 20)
	if err != nil || len(listed) != 2 {
		t.Fatal(listed, err)
	}
	if others, _ := s.ListAskProposals(ctx, "usr_other", binding, 20); len(others) != 0 {
		t.Fatal("another actor listed the owner's proposals")
	}
	bindings := []ProposalBinding{{Value: binding, Audit: "management_mcp"}}
	if _, err := s.ClaimAskProposal(ctx, first.ID, "usr_other", "req-x", bindings); !errors.Is(err, ErrAskProposalNotFound) {
		t.Fatal("another actor claimed it:", err)
	}
	if _, err := s.ClaimAskProposal(ctx, first.ID, "usr_owner", "req-x", []ProposalBinding{{Value: strings.Repeat("cd", 32), Audit: "ask_ai"}}); !errors.Is(err, ErrAskProposalNotFound) {
		t.Fatal("another binding claimed it:", err)
	}
	if _, err := s.ClaimAskProposal(ctx, first.ID, "usr_owner", "req-confirm", bindings); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='management_mcp.key_revoke.confirm' AND target_id=$1 AND request_id='req-confirm'`, first.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatal("confirm audit rows:", audits, err)
	}
	// Decided, the same change proposed again is a new proposal.
	after, err := s.CreateAskProposal(ctx, proposal("4", "/api/admin/keys/vk_000000000000000000000001/revoke"), time.Hour, 20)
	if err != nil || after.Reused || after.ID == first.ID {
		t.Fatal(after, err)
	}
	// The assistant's proposals keep their behaviour: no reuse.
	ask := proposal("5", "/api/admin/keys/vk_000000000000000000000003/revoke")
	ask.Origin, ask.Binding = "", strings.Repeat("ef", 32)
	a1, _ := s.CreateAskProposal(ctx, ask, time.Hour, 20)
	ask.ID = "askp_" + strings.Repeat("6", 32)
	a2, err := s.CreateAskProposal(ctx, ask, time.Hour, 20)
	if err != nil || a2.Reused || a1.ID == a2.ID {
		t.Fatal("an assistant proposal was reused", a1, a2, err)
	}
}

// The pending limit counts each origin apart: a user's management MCP keys
// cannot fill the assistant's limit, nor the reverse.
func TestProposalLimitsCountApartPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	mcp, session := strings.Repeat("aa", 32), strings.Repeat("bb", 32)
	n := 0
	propose := func(binding, origin, apart string) error {
		n++
		_, err := s.CreateAskProposal(ctx, AskProposal{ID: "askp_" + strings.Repeat("0", 30) + string(rune('a'+n/10)) + string(rune('0'+n%10)), Actor: "usr_owner", Binding: binding, Action: "team_create", Method: "POST", Path: "/api/admin/teams", Body: json.RawMessage(`{"name":"team ` + string(rune('a'+n)) + `"}`), Card: json.RawMessage(`{}`), RequestID: "r", Origin: origin, Apart: apart}, time.Hour, 2)
		return err
	}
	for i := 0; i < 2; i++ {
		if err := propose(mcp, "management_mcp", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := propose(mcp, "management_mcp", ""); !errors.Is(err, ErrAskProposalLimit) {
		t.Fatal("a third management proposal:", err)
	}
	for i := 0; i < 2; i++ {
		if err := propose(session, "", mcp); err != nil {
			t.Fatal("the assistant's limit was filled by management proposals:", err)
		}
	}
	if err := propose(session, "", mcp); !errors.Is(err, ErrAskProposalLimit) {
		t.Fatal("a third assistant proposal:", err)
	}
}
