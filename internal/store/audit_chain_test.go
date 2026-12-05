package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func sealAllAudit(t *testing.T, s *Store, ctx context.Context, batch int) int {
	t.Helper()
	total := 0
	for i := 0; i < 1000; i++ {
		run, err := s.SealAuditChain(ctx, batch, "seal-test")
		if err != nil || run.Skipped != "" {
			t.Fatalf("seal %+v %v", run, err)
		}
		total += run.Sealed
		if run.Sealed < batch {
			return total
		}
	}
	t.Fatal("seal did not drain")
	return total
}

func verifyAudit(t *testing.T, s *Store, ctx context.Context) AuditChainReport {
	t.Helper()
	r, err := s.VerifyAuditChain(ctx, AuditChainVerifyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func execAudit(t *testing.T, s *Store, ctx context.Context, q string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, q, args...); err != nil {
		t.Fatal(q, err)
	}
}

// sealedAuditFixture inserts six identity and four control rows, seals them
// in batches of three and checks a clean verification.
func sealedAuditFixture(t *testing.T) (*Store, context.Context) {
	t.Helper()
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	if r := verifyAudit(t, s, ctx); r.Status != "not_started" {
		t.Fatalf("before genesis %+v", r)
	}
	agedAuditRows(t, s, ctx, "identity", 6, "3 days")
	agedAuditRows(t, s, ctx, "control", 4, "2 days")
	first, err := s.SealAuditChain(ctx, 3, "seal-0")
	if err != nil || !first.Started || first.Sealed != 3 || first.HeadSeq != 3 {
		t.Fatalf("genesis seal %+v %v", first, err)
	}
	// Rows already counted in the database before the test may exist (the
	// migrations audit nothing today); seal whatever remains.
	sealAllAudit(t, s, ctx, 3)
	r := verifyAudit(t, s, ctx)
	if r.Status != "ok" || r.VerifiedRows < 10 || r.VerifiedRows != r.HeadSeq || r.Unsealed != 0 || r.Failure != nil || r.AnchorSeq != 0 {
		t.Fatalf("clean chain %+v", r)
	}
	return s, ctx
}

func chainRowAt(t *testing.T, s *Store, ctx context.Context, seq int64) (table string, id int64) {
	t.Helper()
	err := s.pool.QueryRow(ctx, `SELECT 'gateway_identity_audit',id FROM gateway_identity_audit WHERE chain_seq=$1 UNION ALL SELECT 'gateway_control_audit',id FROM gateway_control_audit WHERE chain_seq=$1`, seq).Scan(&table, &id)
	if err != nil {
		t.Fatal(err)
	}
	return table, id
}

// TestAuditChainDetectsTamperingPostgres edits, deletes, reorders and
// truncates sealed rows and checks each is reported at the right place, and
// that rows written after the last seal are counted as unsealed, never as
// verified.
func TestAuditChainDetectsTamperingPostgres(t *testing.T) {
	cases := []struct {
		name   string
		tamper func(t *testing.T, s *Store, ctx context.Context, head int64)
		kind   string
		seq    func(head int64) int64
	}{
		{"edit actor", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			table, id := chainRowAt(t, s, ctx, 4)
			execAudit(t, s, ctx, `UPDATE `+table+` SET actor='someone-else' WHERE id=$1`, id)
		}, "altered", func(int64) int64 { return 4 }},
		{"edit timestamp", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			table, id := chainRowAt(t, s, ctx, 2)
			execAudit(t, s, ctx, `UPDATE `+table+` SET occurred_at=occurred_at+interval '1 microsecond' WHERE id=$1`, id)
		}, "altered", func(int64) int64 { return 2 }},
		{"delete middle", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			table, id := chainRowAt(t, s, ctx, 5)
			execAudit(t, s, ctx, `DELETE FROM `+table+` WHERE id=$1`, id)
		}, "missing", func(int64) int64 { return 5 }},
		{"delete newest", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			table, id := chainRowAt(t, s, ctx, head)
			execAudit(t, s, ctx, `DELETE FROM `+table+` WHERE id=$1`, id)
		}, "missing", func(head int64) int64 { return head }},
		{"swap order", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			// Two rows exchange positions together with their seals.
			ta, a := chainRowAt(t, s, ctx, 6)
			tb, b := chainRowAt(t, s, ctx, 7)
			execAudit(t, s, ctx, `UPDATE `+ta+` SET chain_seq=1000000 WHERE id=$1`, a)
			execAudit(t, s, ctx, `UPDATE `+tb+` SET chain_seq=6 WHERE id=$1`, b)
			execAudit(t, s, ctx, `UPDATE `+ta+` SET chain_seq=7 WHERE id=$1`, a)
		}, "altered", func(int64) int64 { return 6 }},
		{"renumber after delete", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			// Deleting a row and shifting the later ones down closes the gap
			// but not the hashes.
			table, id := chainRowAt(t, s, ctx, 3)
			execAudit(t, s, ctx, `DELETE FROM `+table+` WHERE id=$1`, id)
			for seq := int64(4); seq <= head; seq++ {
				tb, row := chainRowAt(t, s, ctx, seq)
				execAudit(t, s, ctx, `UPDATE `+tb+` SET chain_seq=chain_seq-1 WHERE id=$1`, row)
			}
		}, "altered", func(int64) int64 { return 3 }},
		{"forged seal", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			table, id := chainRowAt(t, s, ctx, 1)
			execAudit(t, s, ctx, `UPDATE `+table+` SET chain_hash=sha256('forged') WHERE id=$1`, id)
		}, "altered", func(int64) int64 { return 1 }},
		{"head moved back", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			execAudit(t, s, ctx, `UPDATE gateway_audit_chain_head SET seq=seq-1`)
		}, "beyond_head", func(head int64) int64 { return head }},
		{"head removed", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			execAudit(t, s, ctx, `DELETE FROM gateway_audit_chain_head`)
		}, "head_missing", func(int64) int64 { return 0 }},
		{"anchor moved", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			execAudit(t, s, ctx, `UPDATE gateway_audit_chain_head SET anchor_seq=2`)
		}, "anchor_mismatch", func(int64) int64 { return 2 }},
		{"forged anchor with matching checkpoint", func(t *testing.T, s *Store, ctx context.Context, head int64) {
			// Regression: deleting the oldest history and moving the
			// anchor (plus a matching checkpoint row) leaves the head alone;
			// no sealed checkpoint row attests the new anchor.
			execAudit(t, s, ctx, `UPDATE gateway_audit_chain_head SET anchor_seq=3, anchor_hash=(SELECT chain_hash FROM gateway_identity_audit WHERE chain_seq=3 UNION ALL SELECT chain_hash FROM gateway_control_audit WHERE chain_seq=3)`)
			execAudit(t, s, ctx, `INSERT INTO gateway_audit_chain_checkpoints(kind,through_seq,chain_hash,purged,request_id) SELECT 'purge',3,anchor_hash,3,'forged' FROM gateway_audit_chain_head`)
			execAudit(t, s, ctx, `DELETE FROM gateway_identity_audit WHERE chain_seq<=3; DELETE FROM gateway_control_audit WHERE chain_seq<=3`)
		}, "anchor_unattested", func(int64) int64 { return 3 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, ctx := sealedAuditFixture(t)
			before := verifyAudit(t, s, ctx)
			c.tamper(t, s, ctx, before.HeadSeq)
			r := verifyAudit(t, s, ctx)
			if r.Status != "tampered" || r.Failure == nil || r.Failure.Kind != c.kind || r.Failure.Seq != c.seq(before.HeadSeq) {
				t.Fatalf("report %+v failure %+v", r, r.Failure)
			}
		})
	}
	t.Run("unsealed rows are pending, recorded results persist", func(t *testing.T) {
		s, ctx := sealedAuditFixture(t)
		agedAuditRows(t, s, ctx, "control", 2, "1 second")
		r, err := s.VerifyAuditChain(ctx, AuditChainVerifyOptions{Record: true, RequestID: "verify-1"})
		if err != nil || r.Status != "ok" || r.Unsealed != 2 || r.VerifiedRows != r.HeadSeq {
			t.Fatalf("pending %+v %v", r, err)
		}
		st, err := s.AuditChainStatus(ctx)
		if err != nil || !st.Started || st.LastVerifyStatus != "ok" || st.LastVerifyRows != r.VerifiedRows || st.Unsealed != 3 || len(st.Checkpoints) != 1 || st.Checkpoints[0].Kind != "genesis" {
			// Unsealed is 3: the two new rows plus the audit_chain.verify row.
			t.Fatalf("status %+v %v", st, err)
		}
		table, id := chainRowAt(t, s, ctx, 1)
		execAudit(t, s, ctx, `UPDATE `+table+` SET request_id='rewritten' WHERE id=$1`, id)
		if r, err = s.VerifyAuditChain(ctx, AuditChainVerifyOptions{Record: true, RequestID: "verify-2"}); err != nil || r.Status != "tampered" {
			t.Fatalf("tamper %+v %v", r, err)
		}
		st, _ = s.AuditChainStatus(ctx)
		if st.LastVerifyStatus != "tampered" || st.LastFailure == nil || st.LastFailure.Kind != "altered" || st.LastFailure.Seq != 1 {
			t.Fatalf("recorded %+v", st)
		}
		var n int
		if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action IN('audit_chain.verify','audit_chain.tampered') AND target_id='audit_chain'`).Scan(&n); err != nil || n != 2 {
			t.Fatal("verification audit", n, err)
		}
	})
}

// TestAuditChainSurvivesRetentionPurgePostgres purges sealed history through
// the retention batch and checks that every purge leaves a checkpoint the
// remaining chain verifies against, that a tampered prefix is never purged,
// that an old row sealed after a younger one waits for it, and that unsealed
// rows keep the previous purge behavior.
func TestAuditChainSurvivesRetentionPurgePostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	base := config.AuditRetentionConfig{Revision: 1, RetainDays: 700, MinimumDays: 365, MaximumDays: 730}
	tight := config.AuditRetentionPolicy{RetainDays: 400, MinimumDays: 400, MaximumDays: 700, BatchSize: 2, Interval: "1h"}
	if _, err := s.SetAuditRetention(ctx, base, &tight, 0, true, "", "req-policy"); err != nil {
		t.Fatal(err)
	}
	agedAuditRows(t, s, ctx, "identity", 3, "600 days")
	agedAuditRows(t, s, ctx, "control", 2, "500 days")
	agedAuditRows(t, s, ctx, "identity", 1, "10 days")
	sealAllAudit(t, s, ctx, 100)
	start := verifyAudit(t, s, ctx)
	if start.Status != "ok" {
		t.Fatalf("start %+v", start)
	}
	// One old row arrives after the young one was sealed: it is sealed after
	// it, so the purge, which removes only a prefix, keeps it for now.
	agedAuditRows(t, s, ctx, "control", 1, "450 days")
	sealAllAudit(t, s, ctx, 100)
	// An old row that is never sealed follows the previous purge path.
	var unsealedID int64
	if err := s.pool.QueryRow(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,occurred_at) VALUES('team.update','t','a','unsealed-old',now()-interval '800 days') RETURNING id`).Scan(&unsealedID); err != nil {
		t.Fatal(err)
	}
	purged := int64(0)
	for i := 0; i < 10; i++ {
		dueAuditRetention(t, s, ctx)
		run, err := s.RunAuditRetentionBatch(ctx, base, true, fmt.Sprintf("purge-%d", i))
		if err != nil || run.Skipped != "" {
			t.Fatalf("purge %d %+v %v", i, run, err)
		}
		purged += run.DeletedIdentity + run.DeletedControl
		if r := verifyAudit(t, s, ctx); r.Status != "ok" {
			t.Fatalf("after purge %d %+v %+v", i, r, r.Failure)
		}
		if run.DeletedIdentity+run.DeletedControl == 0 {
			break
		}
	}
	// 5 sealed old rows plus the unsealed one; the late old row survives
	// behind the young row it was sealed after.
	if purged != 6 {
		t.Fatal("purged", purged)
	}
	if n := auditCount(t, s, ctx, `request_id='r' AND occurred_at < now()-interval '400 days'`); n != 1 {
		t.Fatal("late old row", n)
	}
	if n := auditCount(t, s, ctx, `request_id='unsealed-old'`); n != 0 {
		t.Fatal("unsealed old row kept", n)
	}
	st, err := s.AuditChainStatus(ctx)
	if err != nil || st.AnchorSeq != 5 || len(st.Checkpoints) < 2 || st.Checkpoints[0].Kind != "purge" || st.Checkpoints[0].ThroughSeq != 5 || st.Checkpoints[0].Hash != st.AnchorHash {
		t.Fatalf("checkpoints %+v %v", st, err)
	}
	if r := verifyAudit(t, s, ctx); r.AnchorSeq != 5 || r.VerifiedRows != r.HeadSeq-5 {
		t.Fatalf("anchored verification %+v", r)
	}

	// A tampered row inside the purgeable prefix stops the purge: the rows
	// that prove the tampering are kept.
	agedAuditRows(t, s, ctx, "identity", 2, "1 second")
	sealAllAudit(t, s, ctx, 100)
	table, id := chainRowAt(t, s, ctx, 6)
	execAudit(t, s, ctx, `UPDATE `+table+` SET occurred_at=now()-interval '900 days', actor='rewritten' WHERE id=$1`, id)
	dueAuditRetention(t, s, ctx)
	run, err := s.RunAuditRetentionBatch(ctx, base, true, "purge-tampered")
	if err != nil || run.Skipped != "chain_broken" || !run.NewlyHeld {
		t.Fatalf("tampered purge %+v %v", run, err)
	}
	if v, _ := s.AuditRetention(ctx, base); v.LastSkip != "chain_broken" {
		t.Fatalf("skip %+v", v)
	}
	if r := verifyAudit(t, s, ctx); r.Status != "tampered" || r.Failure.Seq != 6 {
		t.Fatalf("evidence %+v", r)
	}
	var kept int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE id=$1`, id).Scan(&kept); err != nil || kept != 1 {
		t.Fatal("evidence purged", kept, err)
	}
	if run, err = s.RunAuditRetentionBatch(ctx, base, true, "purge-tampered-2"); err != nil || run.Skipped != "chain_broken" || run.NewlyHeld {
		t.Fatalf("second tampered purge %+v %v", run, err)
	}
}

// TestAuditChainAnchorAndExpectPostgres covers the regressions around the
// anchor: a forged row below a real purge anchor, an anchor moved past the
// sealed checkpoint row, a row edited to look young right after the anchor,
// and the externally kept (seq, hash) check.
func TestAuditChainAnchorAndExpectPostgres(t *testing.T) {
	setup := func(t *testing.T) (*Store, context.Context, config.AuditRetentionConfig) {
		s := validatorStore(t)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		t.Cleanup(cancel)
		base := config.AuditRetentionConfig{Revision: 1, RetainDays: 400, MinimumDays: 365, BatchSize: 3}
		// Migrations may audit themselves on a fresh schema (migration 199
		// always records its remediation total). Those rows are stamped at
		// migration time, so they seal after the aged rows below and only
		// move the head: seqs 1-6 stay the rows written here.
		migrated := int64(auditCount(t, s, ctx, "true"))
		agedAuditRows(t, s, ctx, "identity", 3, "600 days")
		agedAuditRows(t, s, ctx, "identity", 3, "1 day")
		sealAllAudit(t, s, ctx, 100)
		if _, err := s.AuditRetention(ctx, base); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RunAuditRetentionBatch(ctx, base, true, "purge-reconcile"); err != nil {
			t.Fatal(err)
		}
		dueAuditRetention(t, s, ctx)
		run, err := s.RunAuditRetentionBatch(ctx, base, true, "purge-anchor")
		if err != nil || run.Skipped != "" || run.DeletedIdentity != 3 || run.Checkpoint == nil || run.Checkpoint.ThroughSeq != 3 || run.Checkpoint.HeadSeq != 7+migrated {
			t.Fatalf("purge %+v %+v %v", run, run.Checkpoint, err)
		}
		if r := verifyAudit(t, s, ctx); r.Status != "ok" || r.AnchorSeq != 3 || r.HeadSeq != 7+migrated {
			t.Fatalf("after purge %+v %+v", r, r.Failure)
		}
		return s, ctx, base
	}
	t.Run("forged row below the anchor", func(t *testing.T) {
		s, ctx, _ := setup(t)
		execAudit(t, s, ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,chain_seq,chain_hash) VALUES('console_user.disable','u','framed-admin','forged',1,sha256('x'))`)
		if r := verifyAudit(t, s, ctx); r.Status != "tampered" || r.Failure.Kind != "below_anchor" || r.Failure.Seq != 1 {
			t.Fatalf("%+v %+v", r, r.Failure)
		}
	})
	t.Run("anchor moved past the sealed checkpoint", func(t *testing.T) {
		s, ctx, _ := setup(t)
		execAudit(t, s, ctx, `UPDATE gateway_audit_chain_head SET anchor_seq=4, anchor_hash=(SELECT chain_hash FROM gateway_identity_audit WHERE chain_seq=4)`)
		execAudit(t, s, ctx, `INSERT INTO gateway_audit_chain_checkpoints(kind,through_seq,chain_hash,purged,request_id) SELECT 'purge',4,anchor_hash,1,'forged' FROM gateway_audit_chain_head`)
		execAudit(t, s, ctx, `DELETE FROM gateway_identity_audit WHERE chain_seq=4`)
		if r := verifyAudit(t, s, ctx); r.Status != "tampered" || r.Failure.Kind != "anchor_unattested" || r.Failure.Seq != 4 {
			t.Fatalf("%+v %+v", r, r.Failure)
		}
	})
	t.Run("row edited to look young stops the purge loudly", func(t *testing.T) {
		s, ctx, base := setup(t)
		execAudit(t, s, ctx, `UPDATE gateway_identity_audit SET occurred_at=now()+interval '1 day' WHERE chain_seq=4`)
		execAudit(t, s, ctx, `UPDATE gateway_audit_retention SET next_run_at=now()-interval '1 second'`)
		if run, err := s.RunAuditRetentionBatch(ctx, base, true, "purge-young"); err != nil || run.Skipped != "chain_broken" {
			t.Fatalf("%+v %v", run, err)
		}
	})
	t.Run("tail-appended forged checkpoint needs the kept anchor", func(t *testing.T) {
		// Regression (no secret key): delete history that is not due,
		// move the anchor and append a correctly sealed checkpoint row naming
		// it. The chain verifies on its own and against the kept head; only
		// the kept checkpoint pair (the logged anchor) reveals it.
		s, ctx, _ := setup(t)
		kept := verifyAudit(t, s, ctx)
		var anchorHash []byte
		if err := s.pool.QueryRow(ctx, `SELECT chain_hash FROM gateway_identity_audit WHERE chain_seq=5`).Scan(&anchorHash); err != nil {
			t.Fatal(err)
		}
		execAudit(t, s, ctx, `DELETE FROM gateway_identity_audit WHERE chain_seq<=5; DELETE FROM gateway_control_audit WHERE chain_seq<=5`)
		execAudit(t, s, ctx, `UPDATE gateway_audit_chain_head SET anchor_seq=5, anchor_hash=$1`, anchorHash)
		execAudit(t, s, ctx, `INSERT INTO gateway_audit_chain_checkpoints(kind,through_seq,chain_hash,purged,request_id) VALUES('purge',5,$1,2,'forged')`, anchorHash)
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		head, _, err := lockAuditChainHead(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		version := int64(5)
		row := auditChainRow{Source: "control", Action: auditChainCheckpointAction, TargetID: auditChainCheckpointTarget(5, anchorHash), Actor: "forger", RequestID: "forged", Version: &version}
		if err = tx.QueryRow(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,5) RETURNING id,occurred_at`, row.Action, row.TargetID, row.Actor, row.RequestID).Scan(&row.ID, &row.OccurredAt); err != nil {
			t.Fatal(err)
		}
		d := chainDomainFor(head.Seq+1, head.Cutover)
		link := auditChainLink(head.Hash, head.Seq+1, auditRowHash(row, d), d)
		if _, err = tx.Exec(ctx, `UPDATE gateway_control_audit SET chain_seq=$2,chain_hash=$3 WHERE id=$1`, row.ID, head.Seq+1, link); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_audit_chain_head SET seq=$1,chain_hash=$2`, head.Seq+1, link); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if r := verifyAudit(t, s, ctx); r.Status != "ok" {
			t.Fatalf("forgery is expected to verify alone: %+v %+v", r, r.Failure)
		}
		r, err := s.VerifyAuditChain(ctx, AuditChainVerifyOptions{ExpectAnchor: &AuditChainExpect{Seq: kept.AnchorSeq, Hash: kept.AnchorHash}})
		if err != nil || r.Status != "tampered" || r.Failure.Kind != "anchor_unexpected" || r.ExpectedAnchor.Result != "mismatch" {
			t.Fatalf("kept anchor %+v %+v %v", r, r.Failure, err)
		}
		// Caller-supplied mismatches are audited without turning the stored
		// indicator red.
		if _, err = s.VerifyAuditChain(ctx, AuditChainVerifyOptions{Record: true, RequestID: "expect-anchor", ExpectAnchor: &AuditChainExpect{Seq: kept.AnchorSeq, Hash: kept.AnchorHash}}); err != nil {
			t.Fatal(err)
		}
		if st, _ := s.AuditChainStatus(ctx); st.LastVerifyStatus == "tampered" {
			t.Fatalf("external mismatch stored as tampered %+v", st)
		}
	})
	t.Run("externally kept pair", func(t *testing.T) {
		s, ctx, _ := setup(t)
		head := verifyAudit(t, s, ctx)
		check := func(seq int64, hash, status, result, kind string) {
			t.Helper()
			r, err := s.VerifyAuditChain(ctx, AuditChainVerifyOptions{Expect: &AuditChainExpect{Seq: seq, Hash: hash}})
			if err != nil || r.Status != status || r.Expected == nil || r.Expected.Result != result || (kind != "" && (r.Failure == nil || r.Failure.Kind != kind)) {
				t.Fatalf("expect %d: %+v %+v %+v %v", seq, r, r.Expected, r.Failure, err)
			}
		}
		check(head.HeadSeq, head.HeadHash, "ok", "match", "")
		check(head.AnchorSeq, head.AnchorHash, "ok", "match", "")
		check(5, head.HeadHash, "tampered", "mismatch", "expected_mismatch")
		check(1, head.HeadHash, "ok", "purged", "")
		check(head.HeadSeq+1, head.HeadHash, "tampered", "mismatch", "expected_beyond_head")
		// A full rewrite (clear every seal, the head and checkpoints, let the
		// sealer rebuild) verifies on its own but not against the kept pair.
		execAudit(t, s, ctx, `UPDATE gateway_identity_audit SET chain_seq=NULL,chain_hash=NULL; UPDATE gateway_control_audit SET chain_seq=NULL,chain_hash=NULL; DELETE FROM gateway_audit_chain_head; DELETE FROM gateway_audit_chain_checkpoints`)
		sealAllAudit(t, s, ctx, 100)
		if r := verifyAudit(t, s, ctx); r.Status != "ok" {
			t.Fatalf("rewritten chain %+v", r)
		}
		r, err := s.VerifyAuditChain(ctx, AuditChainVerifyOptions{Expect: &AuditChainExpect{Seq: head.HeadSeq, Hash: head.HeadHash}})
		if err != nil || r.Status != "tampered" || r.Expected.Result != "mismatch" {
			t.Fatalf("rewrite against kept head %+v %+v %v", r, r.Expected, err)
		}
	})
}

// TestAuditChainConcurrentWritersPostgres runs parallel writer transactions,
// some rolled back, while two sealers compete: the chain ends contiguous,
// covering exactly the committed rows, and verifies.
func TestAuditChainConcurrentWritersPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var committed atomic.Int64
	var writers, sealers sync.WaitGroup
	done := make(chan struct{})
	errs := make(chan error, 64)
	for w := 0; w < 12; w++ {
		writers.Add(1)
		go func(w int) {
			defer writers.Done()
			for i := 0; i < 30; i++ {
				tx, err := s.pool.Begin(ctx)
				if err != nil {
					errs <- err
					return
				}
				q := `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('team.update',$1,'w','concurrent')`
				if i%2 == 1 {
					q = `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('provider.update',$1,'w','concurrent',1)`
				}
				if _, err = tx.Exec(ctx, q, fmt.Sprintf("w%d-%d", w, i)); err != nil {
					_ = tx.Rollback(ctx)
					errs <- err
					return
				}
				if _, err = tx.Exec(ctx, q, fmt.Sprintf("w%d-%d-b", w, i)); err != nil {
					_ = tx.Rollback(ctx)
					errs <- err
					return
				}
				if i%5 == 4 {
					_ = tx.Rollback(ctx)
					continue
				}
				if err = tx.Commit(ctx); err != nil {
					errs <- err
					return
				}
				committed.Add(2)
			}
		}(w)
	}
	var busy atomic.Int64
	for k := 0; k < 2; k++ {
		sealers.Add(1)
		go func() {
			defer sealers.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				run, err := s.SealAuditChain(ctx, 7, "seal-concurrent")
				if err != nil {
					errs <- err
					return
				}
				if run.Skipped == "busy" {
					busy.Add(1)
				}
			}
		}()
	}
	writers.Wait()
	close(done)
	sealers.Wait()
	close(errs)
	for err := range errs {
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	sealAllAudit(t, s, ctx, 50)
	r := verifyAudit(t, s, ctx)
	var rows, distinct, max int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*),count(DISTINCT chain_seq),coalesce(max(chain_seq),0) FROM (SELECT chain_seq FROM gateway_identity_audit WHERE request_id='concurrent' UNION ALL SELECT chain_seq FROM gateway_control_audit WHERE request_id='concurrent') c`).Scan(&rows, &distinct, &max); err != nil {
		t.Fatal(err)
	}
	if r.Status != "ok" || r.Unsealed != 0 || rows != committed.Load() || distinct != rows || r.VerifiedRows != r.HeadSeq || max > r.HeadSeq {
		t.Fatalf("report %+v rows=%d distinct=%d committed=%d max=%d", r, rows, distinct, committed.Load(), max)
	}
	t.Logf("committed=%d head=%d busy-skips=%d", committed.Load(), r.HeadSeq, busy.Load())
}
