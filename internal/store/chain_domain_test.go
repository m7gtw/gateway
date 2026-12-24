package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
)

func TestChainDomainFor(t *testing.T) {
	three := int64(3)
	for _, c := range []struct {
		seq     int64
		cutover *int64
		want    string
	}{
		{1, nil, legacyChainDomain},
		{9, nil, legacyChainDomain},
		{2, &three, legacyChainDomain},
		{3, &three, chainDomain},
		{4, &three, chainDomain},
	} {
		if got := chainDomainFor(c.seq, c.cutover); got != c.want {
			t.Errorf("seq %d cutover %v: %q, want %q", c.seq, c.cutover, got, c.want)
		}
	}
	if legacyChainDomain != "aigw." || chainDomain != "m7gtw." {
		t.Fatal("the domain strings are part of every stored hash and must not change")
	}
}

// relinkAuditChain rewrites the seal of every audit entry from seq `from` on,
// hashing entries below `legacyBelow` with the earlier domain and the others
// with the current one, then moves the head and sets its cutover: what an
// earlier release wrote (legacyBelow past the head, cutover NULL), or what a
// forger with database access can write.
func relinkAuditChain(t *testing.T, s *Store, ctx context.Context, from, legacyBelow int64, cutover *int64) {
	t.Helper()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `ALTER TABLE gateway_audit_chain_head DISABLE TRIGGER gateway_audit_chain_domain_guard`); err != nil {
		t.Fatal(err)
	}
	var prev []byte
	if err = tx.QueryRow(ctx, `SELECT anchor_hash FROM gateway_audit_chain_head WHERE id=1 AND anchor_seq=$1-1
		UNION ALL SELECT chain_hash FROM gateway_identity_audit WHERE chain_seq=$1-1
		UNION ALL SELECT chain_hash FROM gateway_control_audit WHERE chain_seq=$1-1 LIMIT 1`, from).Scan(&prev); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, auditChainQuery("chain_seq >= $1", "ORDER BY chain_seq", "ORDER BY chain_seq,source"), from)
	if err != nil {
		t.Fatal(err)
	}
	var all []auditChainRow
	for rows.Next() {
		r, e := scanAuditChainRow(rows)
		if e != nil {
			t.Fatal(e)
		}
		all = append(all, r)
	}
	rows.Close()
	seq := from - 1
	for _, r := range all {
		seq = *r.Seq
		d := chainDomain
		if seq < legacyBelow {
			d = legacyChainDomain
		}
		prev = auditChainLink(prev, seq, auditRowHash(r, d), d)
		table := map[string]string{"identity": "gateway_identity_audit", "control": "gateway_control_audit"}[r.Source]
		if _, err = tx.Exec(ctx, `UPDATE `+table+` SET chain_hash=$2 WHERE id=$1`, r.ID, prev); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_audit_chain_head SET chain_hash=$1,domain_cutover_seq=$2 WHERE id=1`, prev, cutover); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `ALTER TABLE gateway_audit_chain_head ENABLE TRIGGER gateway_audit_chain_domain_guard`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func auditCutover(t *testing.T, s *Store, ctx context.Context) *int64 {
	t.Helper()
	var c *int64
	if err := s.pool.QueryRow(ctx, `SELECT domain_cutover_seq FROM gateway_audit_chain_head WHERE id=1`).Scan(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

// An audit chain an earlier release sealed keeps verifying, the next seal
// records the cutover and seals under the current domain, the mixed chain
// verifies, and an entry at or after the cutover rehashed with the earlier
// domain is reported as altered.
func TestAuditChainDomainCutoverPostgres(t *testing.T) {
	t.Run("a newer domain is refused", newerChainDomainIsRefused)
	s, ctx := sealedAuditFixture(t)
	if c := auditCutover(t, s, ctx); c == nil || *c != 1 {
		t.Fatalf("a chain started by this release seals under the current domain from 1: %v", c)
	}
	// The sealed entries as an earlier release wrote them.
	base := verifyAudit(t, s, ctx).VerifiedRows
	relinkAuditChain(t, s, ctx, 1, 1<<62, nil)
	if r := verifyAudit(t, s, ctx); r.Status != "ok" || r.VerifiedRows != base {
		t.Fatalf("earlier chain: %+v %+v", r, r.Failure)
	}
	// A seal tick with nothing to seal leaves the earlier chain as it is.
	if n := sealAllAudit(t, s, ctx, 5); n != 0 || auditCutover(t, s, ctx) != nil {
		t.Fatalf("an empty tick sealed %d or recorded the cutover %v", n, auditCutover(t, s, ctx))
	}
	agedAuditRows(t, s, ctx, "control", 2, "1 day")
	if n := sealAllAudit(t, s, ctx, 5); n != 2 {
		t.Fatalf("sealed %d", n)
	}
	cut := base + 1
	if c := auditCutover(t, s, ctx); c == nil || *c != cut {
		t.Fatalf("cutover %v, want %d", c, cut)
	}
	if r := verifyAudit(t, s, ctx); r.Status != "ok" || r.VerifiedRows < base+2 {
		t.Fatalf("mixed chain: %+v %+v", r, r.Failure)
	}
	// A forger rebuilds the chain from the cutover with the earlier domain and
	// keeps the recorded cutover: the verifier refuses the first such entry.
	relinkAuditChain(t, s, ctx, cut, 1<<62, &cut)
	r := verifyAudit(t, s, ctx)
	if r.Status != "tampered" || r.Failure == nil || r.Failure.Kind != "altered" || r.Failure.Seq != cut {
		t.Fatalf("forged earlier-domain entry after the cutover: %+v %+v", r, r.Failure)
	}
	// Moving the cutover back is caught too: the entries below it hash the
	// earlier domain, not the current one.
	relinkAuditChain(t, s, ctx, cut, cut, &cut)
	if r := verifyAudit(t, s, ctx); r.Status != "ok" {
		t.Fatalf("restored chain: %+v %+v", r, r.Failure)
	}
	// The cutover never changes once recorded: an ordinary statement that
	// moves or clears it is refused. Past the guard (database access), a
	// cutover moved back is still caught by the verifier.
	one := int64(1)
	for _, q := range []string{`UPDATE gateway_audit_chain_head SET domain_cutover_seq=1 WHERE id=1`,
		`UPDATE gateway_audit_chain_head SET domain_cutover_seq=NULL WHERE id=1`} {
		if _, err := s.pool.Exec(ctx, q); !isCheckViolation(err) {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if c := auditCutover(t, s, ctx); c == nil || *c != cut {
		t.Fatalf("cutover changed: %v", c)
	}
	execAudit(t, s, ctx, `ALTER TABLE gateway_audit_chain_head DISABLE TRIGGER gateway_audit_chain_domain_guard;
		UPDATE gateway_audit_chain_head SET domain_cutover_seq=1 WHERE id=1;
		ALTER TABLE gateway_audit_chain_head ENABLE TRIGGER gateway_audit_chain_domain_guard`)
	if r := verifyAudit(t, s, ctx); r.Status != "tampered" || r.Failure == nil || r.Failure.Seq != one {
		t.Fatalf("cutover moved back: %+v %+v", r, r.Failure)
	}
}

func isCheckViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514"
}

// The cutover of an earlier chain starts at the position after its sealed
// entries: it is recorded neither inside them nor ahead of the next seal, and
// the domain version is never lowered.
func TestChainDomainGuardPostgres(t *testing.T) {
	s, ctx := sealedAuditFixture(t)
	relinkAuditChain(t, s, ctx, 1, 1<<62, nil)
	var seq int64
	if err := s.pool.QueryRow(ctx, `SELECT seq FROM gateway_audit_chain_head WHERE id=1`).Scan(&seq); err != nil || seq < 2 {
		t.Fatal(seq, err)
	}
	for _, c := range []int64{1, seq, seq + 2, seq + 1000} {
		if _, err := s.pool.Exec(ctx, `UPDATE gateway_audit_chain_head SET domain_cutover_seq=$1 WHERE id=1`, c); !isCheckViolation(err) {
			t.Fatalf("cutover %d, not the next position %d: %v", c, seq+1, err)
		}
	}
	execAudit(t, s, ctx, `UPDATE gateway_audit_chain_head SET domain_cutover_seq=$1 WHERE id=1`, seq+1)
	execAudit(t, s, ctx, `UPDATE gateway_audit_chain_head SET domain_version=2 WHERE id=1`)
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_audit_chain_head SET domain_version=1 WHERE id=1`); !isCheckViolation(err) {
		t.Fatalf("domain version lowered: %v", err)
	}
}

// A replica of an earlier release reads the chain heads under their earlier
// names: after migration 410 its seal, verification and purge fail with an
// error instead of sealing under the earlier domain or reporting entries of
// the current one as altered.
func TestEarlierReleaseChainQueriesFailPostgres(t *testing.T) {
	s, ctx := sealedAuditFixture(t)
	for _, q := range []string{
		`SELECT seq,chain_hash,anchor_seq,anchor_hash FROM gateway_audit_chain WHERE id=1 FOR UPDATE`,
		`UPDATE gateway_audit_chain SET last_verified_at=now(),last_verify_status='tampered' WHERE id=1`,
		`SELECT seq,chain_hash,anchor_seq,anchor_hash FROM gateway_mcp_execution_chain WHERE id=1`,
	} {
		_, err := s.pool.Exec(ctx, q)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42P01" {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if r := verifyAudit(t, s, ctx); r.Status != "ok" {
		t.Fatalf("%+v %+v", r, r.Failure)
	}
}

// newerChainDomainIsRefused: a chain a newer domain scheme sealed is
// neither extended nor judged: seal,
// verification and purge refuse it, and no verification result is recorded.
func newerChainDomainIsRefused(t *testing.T) {
	s, ctx := sealedAuditFixture(t)
	if _, err := s.VerifyAuditChain(ctx, AuditChainVerifyOptions{Record: true, RequestID: "verify-before"}); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := s.pool.QueryRow(ctx, `SELECT last_verify_status FROM gateway_audit_chain_head WHERE id=1`).Scan(&before); err != nil || before != "ok" {
		t.Fatal(before, err)
	}
	execAudit(t, s, ctx, `UPDATE gateway_audit_chain_head SET domain_version=2 WHERE id=1`)
	agedAuditRows(t, s, ctx, "control", 1, "1 day")
	if _, err := s.SealAuditChain(ctx, 10, "seal-newer"); !errors.Is(err, ErrChainDomainNewer) {
		t.Fatalf("seal: %v", err)
	}
	if _, err := s.VerifyAuditChain(ctx, AuditChainVerifyOptions{Record: true, RequestID: "verify-newer"}); !errors.Is(err, ErrChainDomainNewer) {
		t.Fatalf("verify: %v", err)
	}
	var after string
	var verifications int
	if err := s.pool.QueryRow(ctx, `SELECT last_verify_status,(SELECT count(*) FROM gateway_control_audit WHERE request_id='verify-newer') FROM gateway_audit_chain_head WHERE id=1`).Scan(&after, &verifications); err != nil || after != "ok" || verifications != 0 {
		t.Fatalf("a refused verification was recorded: %q %d %v", after, verifications, err)
	}
	cfg := config.AuditRetentionConfig{Revision: 1, RetainDays: 700, MinimumDays: 365, MaximumDays: 730}
	tight := config.AuditRetentionPolicy{RetainDays: 400, MinimumDays: 400, MaximumDays: 700, BatchSize: 10, Interval: "1h"}
	if _, err := s.SetAuditRetention(ctx, cfg, &tight, 0, true, "", "req-policy-newer"); err != nil {
		t.Fatal(err)
	}
	execAudit(t, s, ctx, `UPDATE gateway_identity_audit SET occurred_at=now()-interval '600 days' WHERE chain_seq IS NOT NULL`)
	dueAuditRetention(t, s, ctx)
	if _, err := s.RunAuditRetentionBatch(ctx, cfg, true, "purge-newer"); !errors.Is(err, ErrChainDomainNewer) {
		t.Fatalf("purge: %v", err)
	}

	m := validatorStore(t)
	closedMCPExecutions(t, m, ctx, 2, "10 days")
	sealAllMCP(t, m, ctx)
	execAudit(t, m, ctx, `UPDATE gateway_mcp_execution_chain_head SET domain_version=2 WHERE id=1`)
	closedMCPExecutions(t, m, ctx, 1, "1 day")
	if _, err := m.SealMCPExecutionChain(ctx, 10, "seal-newer"); !errors.Is(err, ErrChainDomainNewer) {
		t.Fatalf("MCP seal: %v", err)
	}
	if _, err := m.VerifyMCPExecutionChain(ctx); !errors.Is(err, ErrChainDomainNewer) {
		t.Fatalf("MCP verify: %v", err)
	}
	if _, err := m.PruneMCPExecutionChain(ctx, 7*24*time.Hour, 100, "prune-newer"); !errors.Is(err, ErrChainDomainNewer) {
		t.Fatalf("MCP prune: %v", err)
	}
}

// The MCP execution chain follows the same cutover.
func TestMCPExecutionChainDomainCutoverPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	closedMCPExecutions(t, s, ctx, 3, "2 days")
	if n := sealAllMCP(t, s, ctx); n != 3 {
		t.Fatalf("sealed %d", n)
	}
	relink := func(legacyBelow int64, cutover *int64) {
		t.Helper()
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `ALTER TABLE gateway_mcp_execution_chain_head DISABLE TRIGGER gateway_mcp_execution_chain_domain_guard`); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, `SELECT `+mcpChainColumns+` FROM gateway_mcp_executions WHERE chain_seq IS NOT NULL ORDER BY chain_seq`)
		if err != nil {
			t.Fatal(err)
		}
		var all []mcpChainRow
		for rows.Next() {
			r, e := scanMCPChainRow(rows)
			if e != nil {
				t.Fatal(e)
			}
			all = append(all, r)
		}
		rows.Close()
		prev := auditChainGenesis
		for _, r := range all {
			d := chainDomain
			if *r.Seq < legacyBelow {
				d = legacyChainDomain
			}
			prev = mcpChainLink(prev, *r.Seq, mcpRowHash(r, d), d)
			if _, err = tx.Exec(ctx, `UPDATE gateway_mcp_executions SET chain_hash=$2 WHERE id=$1`, r.ID, prev); err != nil {
				t.Fatal(err)
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_mcp_execution_chain_head SET chain_hash=$1,domain_cutover_seq=$2 WHERE id=1`, prev, cutover); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `ALTER TABLE gateway_mcp_execution_chain_head ENABLE TRIGGER gateway_mcp_execution_chain_domain_guard`); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	relink(1<<62, nil)
	if r := verifyMCP(t, s, ctx); r.Status != "ok" || r.VerifiedRows != 3 {
		t.Fatalf("earlier chain: %+v %+v", r, r.Failure)
	}
	if n := sealAllMCP(t, s, ctx); n != 0 {
		t.Fatalf("an empty tick sealed %d", n)
	}
	var none *int64
	if err := s.pool.QueryRow(ctx, `SELECT domain_cutover_seq FROM gateway_mcp_execution_chain_head WHERE id=1`).Scan(&none); err != nil || none != nil {
		t.Fatalf("an empty tick recorded the cutover %v %v", none, err)
	}
	closedMCPExecutions(t, s, ctx, 2, "1 day")
	if n := sealAllMCP(t, s, ctx); n != 2 {
		t.Fatalf("sealed %d", n)
	}
	var cut *int64
	if err := s.pool.QueryRow(ctx, `SELECT domain_cutover_seq FROM gateway_mcp_execution_chain_head WHERE id=1`).Scan(&cut); err != nil || cut == nil || *cut != 4 {
		t.Fatalf("cutover %v %v", cut, err)
	}
	if r := verifyMCP(t, s, ctx); r.Status != "ok" || r.VerifiedRows != 5 {
		t.Fatalf("mixed chain: %+v %+v", r, r.Failure)
	}
	relink(1<<62, cut)
	if r := verifyMCP(t, s, ctx); r.Status != "tampered" || r.Failure == nil || r.Failure.Seq != 4 {
		t.Fatalf("forged earlier-domain entry after the cutover: %+v %+v", r, r.Failure)
	}
}

func dueAuditRetention(t *testing.T, s *Store, ctx context.Context) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_audit_retention SET next_run_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
}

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
