package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// closedMCPExecutions writes n closed records (and one open call) aged by
// age, the way the gateway writes them.
func closedMCPExecutions(t *testing.T, s *Store, ctx context.Context, n int, age string) []string {
	t.Helper()
	ids := []string{}
	for i := 0; i < n; i++ {
		e, err := s.BeginMCPExecution(ctx, MCPExecution{RequestID: "req-chain", Surface: "rest", Operation: "tools/call", ServerID: "internal", ServerKind: "boot", ToolName: "lookup", KeyID: "key-1", TeamID: "team-1", CredentialSource: "boot", ArgumentsBytes: 12}, "")
		if err != nil {
			t.Fatal(err)
		}
		if err = s.DispatchMCPExecution(ctx, e.ID, strings.Repeat("a", 64)); err != nil {
			t.Fatal(err)
		}
		size := 40
		if err = s.FinishMCPExecutionWith(ctx, e.ID, MCPExecutionOutcome{State: "succeeded", HTTPStatus: 200, ResultBytes: &size, UpstreamProtocolVersion: "2026-07-28"}, "boot"); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, e.ID)
	}
	execAudit(t, s, ctx, `UPDATE gateway_mcp_executions SET started_at=started_at-$1::interval,ended_at=ended_at-$1::interval WHERE id=ANY($2)`, age, ids)
	return ids
}

func sealAllMCP(t *testing.T, s *Store, ctx context.Context) int {
	t.Helper()
	total := 0
	for {
		run, err := s.SealMCPExecutionChain(ctx, 2, "seal-mcp")
		if err != nil || run.Skipped != "" {
			t.Fatalf("seal %+v %v", run, err)
		}
		total += run.Sealed
		if run.Sealed < 2 {
			return total
		}
	}
}

func verifyMCP(t *testing.T, s *Store, ctx context.Context) MCPChainReport {
	t.Helper()
	r, err := s.VerifyMCPExecutionChain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMCPExecutionChainDetectsDeletionAndAlterationPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if r := verifyMCP(t, s, ctx); r.Status != "not_started" {
		t.Fatal(r)
	}
	ids := closedMCPExecutions(t, s, ctx, 5, "1 hour")
	open, err := s.BeginMCPExecution(ctx, MCPExecution{RequestID: "req-open", Surface: "mcp", Operation: "tools/list", ServerID: "internal", ServerKind: "boot", KeyID: "key-1", TeamID: "team-1", CredentialSource: "none"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := sealAllMCP(t, s, ctx); got != 5 {
		t.Fatal("sealed", got)
	}
	r := verifyMCP(t, s, ctx)
	if r.Status != "ok" || r.VerifiedRows != 5 || r.HeadSeq != 5 || r.Open != 1 || r.Unsealed != 0 {
		t.Fatalf("%+v", r)
	}
	// The open call is sealed once it closes.
	if err = s.FinishMCPExecutionWith(ctx, open.ID, MCPExecutionOutcome{State: "failed", HTTPStatus: 502, ErrorCode: "mcp_upstream_failed"}, ""); err != nil {
		t.Fatal(err)
	}
	if sealAllMCP(t, s, ctx) != 1 || verifyMCP(t, s, ctx).VerifiedRows != 6 {
		t.Fatal("closed call not sealed")
	}
	// A sealed record cannot be finished again.
	if err = s.FinishMCPExecutionWith(ctx, ids[0], MCPExecutionOutcome{State: "failed"}, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("a closed record changed", err)
	}

	// Altering any field of a sealed record is detected.
	execAudit(t, s, ctx, `UPDATE gateway_mcp_executions SET result_bytes=41 WHERE id=$1`, ids[2])
	if r := verifyMCP(t, s, ctx); r.Status != "tampered" || r.Failure.Kind != "altered" || r.Failure.Seq != 3 {
		t.Fatalf("%+v", r.Failure)
	}
	execAudit(t, s, ctx, `UPDATE gateway_mcp_executions SET result_bytes=40 WHERE id=$1`, ids[2])
	if r := verifyMCP(t, s, ctx); r.Status != "ok" {
		t.Fatal("restored record", r.Failure)
	}
	execAudit(t, s, ctx, `UPDATE gateway_mcp_executions SET upstream_protocol_version='2025-11-25' WHERE id=$1`, ids[1])
	if r := verifyMCP(t, s, ctx); r.Status != "tampered" || r.Failure.Kind != "altered" {
		t.Fatalf("protocol field %+v", r.Failure)
	}
	execAudit(t, s, ctx, `UPDATE gateway_mcp_executions SET upstream_protocol_version='2026-07-28' WHERE id=$1`, ids[1])

	// Deleting a sealed record, in the middle or at the end, is detected.
	execAudit(t, s, ctx, `DELETE FROM gateway_mcp_executions WHERE id=$1`, ids[3])
	if r := verifyMCP(t, s, ctx); r.Status != "tampered" || r.Failure.Kind != "missing" || r.Failure.Seq != 4 {
		t.Fatalf("%+v", r.Failure)
	}
	// The plain retention prune never removes sealed records.
	if _, err := s.PruneMCPExecutions(ctx, time.Minute, 100); err != nil {
		t.Fatal(err)
	}
	var sealed int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_mcp_executions WHERE chain_seq IS NOT NULL`).Scan(&sealed); err != nil || sealed != 5 {
		t.Fatal("plain prune deleted sealed records", sealed, err)
	}
	// The chain prune refuses to purge a prefix that does not verify.
	if _, err := s.PruneMCPExecutionChain(ctx, time.Minute, 100, "prune-1"); !errors.Is(err, ErrAuditChainBroken) {
		t.Fatal("tampered prefix purged", err)
	}
}

func TestMCPExecutionChainRetentionKeepsItVerifiablePostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	closedMCPExecutions(t, s, ctx, 4, "10 days")
	young := closedMCPExecutions(t, s, ctx, 2, "1 hour")
	sealAllMCP(t, s, ctx)
	purged, err := s.PruneMCPExecutionChain(ctx, 7*24*time.Hour, 100, "prune-ok")
	if err != nil || purged != 4 {
		t.Fatal(purged, err)
	}
	r := verifyMCP(t, s, ctx)
	if r.Status != "ok" || r.AnchorSeq != 4 || r.VerifiedRows != 2 || r.HeadSeq != 6 {
		t.Fatalf("%+v", r)
	}
	// The anchor is attested in the identity audit, which the audit chain seals.
	var attested string
	if err := s.pool.QueryRow(ctx, `SELECT target_id FROM gateway_identity_audit WHERE action='mcp_execution_chain.checkpoint'`).Scan(&attested); err != nil || !strings.HasPrefix(attested, "4:") {
		t.Fatal(attested, err)
	}
	// Moving the anchor without its attestation is detected.
	execAudit(t, s, ctx, `UPDATE gateway_mcp_execution_chain_head SET anchor_seq=5,anchor_hash=(SELECT chain_hash FROM gateway_mcp_executions WHERE id=$1) WHERE id=1`, young[0])
	execAudit(t, s, ctx, `INSERT INTO gateway_mcp_execution_chain_checkpoints(kind,through_seq,chain_hash,request_id) SELECT 'purge',5,chain_hash,'forged' FROM gateway_mcp_executions WHERE id=$1`, young[0])
	execAudit(t, s, ctx, `DELETE FROM gateway_mcp_executions WHERE id=$1`, young[0])
	if r := verifyMCP(t, s, ctx); r.Status != "tampered" || r.Failure.Kind != "anchor_unattested" {
		t.Fatalf("%+v", r.Failure)
	}
}

// Regressions: the chain prune never purges from a forged anchor, and an
// attestation removed by the main audit retention is not tampering.
func TestMCPExecutionChainPruneRefusesForgedAnchorPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ids := closedMCPExecutions(t, s, ctx, 4, "10 days")
	sealAllMCP(t, s, ctx)
	// Alter record 2, then move the anchor past it and delete what is below.
	execAudit(t, s, ctx, `UPDATE gateway_mcp_executions SET result_bytes=99 WHERE id=$1`, ids[1])
	execAudit(t, s, ctx, `UPDATE gateway_mcp_execution_chain_head SET anchor_seq=2,anchor_hash=(SELECT chain_hash FROM gateway_mcp_executions WHERE id=$1) WHERE id=1`, ids[1])
	execAudit(t, s, ctx, `DELETE FROM gateway_mcp_executions WHERE id=ANY($1)`, ids[:2])
	if _, err := s.PruneMCPExecutionChain(ctx, 7*24*time.Hour, 100, "prune-forged"); !errors.Is(err, ErrAuditChainBroken) {
		t.Fatal("pruned from a forged anchor", err)
	}
	if r := verifyMCP(t, s, ctx); r.Status != "tampered" {
		t.Fatal("forged anchor laundered", r)
	}
}

func TestMCPExecutionChainAttestationPurgedByAuditRetentionPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	closedMCPExecutions(t, s, ctx, 3, "10 days")
	closedMCPExecutions(t, s, ctx, 1, "1 hour")
	sealAllMCP(t, s, ctx)
	if _, err := s.PruneMCPExecutionChain(ctx, 7*24*time.Hour, 100, "prune"); err != nil {
		t.Fatal(err)
	}
	// The audit retention later removed the attestation row with history.
	execAudit(t, s, ctx, `DELETE FROM gateway_identity_audit WHERE action='mcp_execution_chain.checkpoint'`)
	if r := verifyMCP(t, s, ctx); r.Status != "tampered" || r.Failure.Kind != "anchor_unattested" {
		t.Fatal("missing attestation without any audit purge must be reported", r)
	}
	execAudit(t, s, ctx, `INSERT INTO gateway_audit_chain_head(id,seq,chain_hash,anchor_seq,anchor_hash) VALUES(1,5,$1,5,$1)`, make([]byte, 32))
	if r := verifyMCP(t, s, ctx); r.Status != "ok" {
		t.Fatal("audit retention reported as tampering", r.Failure)
	}
	// A present attestation must still match.
	execAudit(t, s, ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('mcp_execution_chain.checkpoint','9:00','forger','x')`)
	if r := verifyMCP(t, s, ctx); r.Status != "tampered" {
		t.Fatal("mismatching attestation accepted", r)
	}
}
