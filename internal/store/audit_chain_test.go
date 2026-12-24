package store

import (
	"context"
	"testing"
	"time"
)

// agedAuditRows inserts n identity or control audit rows aged by age.
func agedAuditRows(t *testing.T, s *Store, ctx context.Context, table string, n int, age string) {
	t.Helper()
	for i := 0; i < n; i++ {
		q := `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,occurred_at) VALUES('team.update','t','a','r',now()-$1::interval)`
		if table == "control" {
			q = `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version,occurred_at) VALUES('provider.update','p','a','r',1,now()-$1::interval)`
		}
		if _, err := s.pool.Exec(ctx, q, age); err != nil {
			t.Fatal(err)
		}
	}
}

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
