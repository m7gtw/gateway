package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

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

func auditCount(t *testing.T, s *Store, ctx context.Context, where string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_identity_audit WHERE `+where+`)+(SELECT count(*) FROM gateway_control_audit WHERE `+where+`)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func dueAuditRetention(t *testing.T, s *Store, ctx context.Context) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_audit_retention SET next_run_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
}

// TestAuditRetentionContractPurgeAndLegalHoldPostgres covers the floor and
// ceiling, the confirmation, bounded batches that drain a backlog, the purge
// audit row, and a legal hold that suspends both audit and metadata purges.
func TestAuditRetentionContractPurgeAndLegalHoldPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	base := config.AuditRetentionConfig{Revision: 1, MinimumDays: 365, MaximumDays: 730}
	if err := base.Validate(); err == nil {
		t.Fatal("a ceiling without retain_days was accepted")
	}
	base.RetainDays = 700
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	v, err := s.AuditRetention(ctx, base)
	if err != nil || v.Source != "yaml" || v.Effective.RetainDays != 700 || v.Effective.BatchSize != 500 {
		t.Fatalf("initial view %+v %v", v, err)
	}
	// Below the floor, above the ceiling, removing the ceiling: refused.
	for _, p := range []config.AuditRetentionPolicy{
		{RetainDays: 100, MinimumDays: 365, MaximumDays: 730},
		{RetainDays: 400, MinimumDays: 100, MaximumDays: 730},
		{RetainDays: 400, MinimumDays: 365, MaximumDays: 900},
		{RetainDays: 400, MinimumDays: 365},
	} {
		if _, err := s.SetAuditRetention(ctx, base, &p, 0, true, "", "req-bad"); err == nil {
			t.Fatalf("loosened contract accepted: %+v", p)
		}
	}
	tight := config.AuditRetentionPolicy{RetainDays: 400, MinimumDays: 400, MaximumDays: 700, BatchSize: 2, Interval: "1h"}
	if _, err := s.SetAuditRetention(ctx, base, &tight, 0, false, "", "req-1"); !errors.Is(err, ErrRetentionConfirmation) {
		t.Fatal("deletion without confirmation", err)
	}
	if _, err := s.SetAuditRetention(ctx, base, &tight, 0, true, "", "req-1"); err != nil {
		t.Fatal(err)
	}
	v, err = s.AuditRetention(ctx, base)
	if err != nil || v.Source != "console" || v.Effective.RetainDays != 400 {
		t.Fatalf("override %+v %v", v, err)
	}
	if _, err := s.SetAuditRetention(ctx, base, &tight, 0, true, "", "req-stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale version accepted", err)
	}
	agedAuditRows(t, s, ctx, "identity", 3, "500 days")
	agedAuditRows(t, s, ctx, "control", 1, "500 days")
	agedAuditRows(t, s, ctx, "identity", 2, "10 days")
	// Not due yet: the policy write scheduled the first run one interval out.
	run, err := s.RunAuditRetentionBatch(ctx, base, true, "purge-0")
	if err != nil || run.Skipped != "not_due" {
		t.Fatalf("first run %+v %v", run, err)
	}
	dueAuditRetention(t, s, ctx)
	run, err = s.RunAuditRetentionBatch(ctx, base, true, "purge-1")
	if err != nil || run.Skipped != "" || run.DeletedIdentity != 2 || run.DeletedControl != 1 {
		t.Fatalf("batch 1 %+v %v", run, err)
	}
	// A full batch schedules the next one immediately.
	run, err = s.RunAuditRetentionBatch(ctx, base, true, "purge-2")
	if err != nil || run.DeletedIdentity != 1 || run.DeletedControl != 0 {
		t.Fatalf("batch 2 %+v %v", run, err)
	}
	if n := auditCount(t, s, ctx, `occurred_at < now()-interval '400 days'`); n != 0 {
		t.Fatal("expired rows survived", n)
	}
	if n := auditCount(t, s, ctx, `action='team.update' AND occurred_at > now()-interval '30 days'`); n != 2 {
		t.Fatal("fresh rows lost", n)
	}
	var purgeRows, purged int
	if err := s.pool.QueryRow(ctx, `SELECT count(*),coalesce(sum(version),0) FROM gateway_control_audit WHERE action='audit_retention.purge'`).Scan(&purgeRows, &purged); err != nil || purgeRows != 2 || purged != 4 {
		t.Fatal("purge audit", purgeRows, purged, err)
	}
	v, _ = s.AuditRetention(ctx, base)
	if v.TotalDeleted != 4 || v.PurgedThrough == nil {
		t.Fatalf("state %+v", v)
	}

	// Legal hold: suspends the audit purge and metadata retention.
	hold, err := s.PlaceLegalHold(ctx, "", "Litigation 42", "CASE-42", "req-hold")
	if err != nil || hold.ID == "" || !hold.Active {
		t.Fatal(hold, err)
	}
	agedAuditRows(t, s, ctx, "control", 2, "450 days")
	dueAuditRetention(t, s, ctx)
	run, err = s.RunAuditRetentionBatch(ctx, base, true, "purge-held")
	if err != nil || run.Skipped != "legal_hold" {
		t.Fatalf("held run %+v %v", run, err)
	}
	if n := auditCount(t, s, ctx, `occurred_at < now()-interval '400 days'`); n != 2 {
		t.Fatal("held rows purged", n)
	}
	v, _ = s.AuditRetention(ctx, base)
	if v.LastSkip != "legal_hold" || v.ActiveHolds != 1 {
		t.Fatalf("held state %+v", v)
	}
	meta := config.MetadataRetentionConfig{Revision: 1, RetainDays: 7}
	if _, err := s.RunRetentionBatch(ctx, meta, true, "meta-0"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_metadata_retention SET next_run_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if mr, err := s.RunRetentionBatch(ctx, meta, true, "meta-1"); err != nil || mr.Skipped != "legal_hold" {
		t.Fatalf("metadata retention ignored the hold %+v %v", mr, err)
	}
	if err := s.ReleaseLegalHold(ctx, "", hold.ID, "Case closed", "req-release"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseLegalHold(ctx, "", hold.ID, "again", "req-release-2"); !errors.Is(err, ErrLegalHoldNotFound) {
		t.Fatal("double release", err)
	}
	dueAuditRetention(t, s, ctx)
	run, err = s.RunAuditRetentionBatch(ctx, base, true, "purge-released")
	if err != nil || run.DeletedControl != 2 {
		t.Fatalf("released run %+v %v", run, err)
	}
	holds, err := s.LegalHolds(ctx, 10)
	if err != nil || len(holds) != 1 || holds[0].Active || holds[0].ReleaseReason != "Case closed" {
		t.Fatal(holds, err)
	}
	var placed, released int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE action='legal_hold.place'),count(*) FILTER (WHERE action='legal_hold.release') FROM gateway_control_audit WHERE target_id=$1`, hold.ID).Scan(&placed, &released); err != nil || placed != 1 || released != 1 {
		t.Fatal("hold audit", placed, released, err)
	}

	// A higher YAML revision with a stricter floor drops the looser override.
	stricter := config.AuditRetentionConfig{Revision: 2, RetainDays: 600, MinimumDays: 500, MaximumDays: 700}
	dueAuditRetention(t, s, ctx)
	if _, err := s.RunAuditRetentionBatch(ctx, stricter, true, "purge-base2"); err != nil {
		t.Fatal(err)
	}
	v, err = s.AuditRetention(ctx, stricter)
	if err != nil || v.Source != "yaml" || v.Effective.MinimumDays != 500 {
		t.Fatalf("override kept against a stricter base %+v %v", v, err)
	}
	var dropped int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='audit_retention.override_dropped'`).Scan(&dropped); err != nil || dropped != 1 {
		t.Fatal("drop audit", dropped, err)
	}
	// An older replica's YAML is fenced.
	if _, err := s.AuditRetention(ctx, base); !errors.Is(err, ErrRetentionBase) {
		t.Fatal("stale base accepted", err)
	}
	// The runtime flag override disables the worker before replicas reload.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_feature_overrides(id,enabled) VALUES('audit_retention',false) ON CONFLICT(id) DO UPDATE SET enabled=false`); err != nil {
		t.Fatal(err)
	}
	if run, err := s.RunAuditRetentionBatch(ctx, stricter, true, "purge-off"); err != nil || run.Skipped != "disabled" {
		t.Fatalf("shared disable ignored %+v %v", run, err)
	}
}

// TestLegalHoldWaitsForInFlightPurgePostgres: a purge holding the shared
// hold lock delays a new hold until it commits; a purge that starts while a
// hold is being placed reports busy instead of deleting.
func TestLegalHoldWaitsForInFlightPurgePostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := legalHoldGate(ctx, tx)
	if err != nil || gate != "" {
		t.Fatal(gate, err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.PlaceLegalHold(ctx, "", "Hold during purge", "", "req-race")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatal("hold committed while a purge batch was in flight", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	tx2, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback(ctx)
	if gate, err := legalHoldGate(ctx, tx2); err != nil || gate != "legal_hold" {
		t.Fatal("hold not visible", gate, err)
	}
}
