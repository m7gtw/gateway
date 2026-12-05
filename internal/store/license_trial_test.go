package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/license"
	"strings"
	"sync"
	"testing"
)

func trialClaims(id string) license.Claims {
	return license.Claims{Version: 1, KeyID: "trial-test", LicenseID: id, Kind: "trial"}
}
func TestTrialActivationReplayConcurrentExpiryAndRollbackPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	c := trialClaims("shared-trial")
	fp := strings.Repeat("a", 64)
	first, err := s.ObserveTrial(WithAuditActor(ctx, "trial-reader"), c, fp, "trial-observe")
	if err != nil {
		t.Fatal(err)
	}
	if first.ExpiresAt-first.ActivatedAt != 1209600 || first.Status != "valid" {
		t.Fatal("trial duration")
	}
	var actor, request string
	if err = s.pool.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE action='license.trial.activate' AND target_id=$1`, c.LicenseID).Scan(&actor, &request); err != nil || actor != "trial-reader" || request != "trial-observe" {
		t.Fatal("uncorrelated activation audit", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			state, e := s.ObserveTrial(context.Background(), c, fp)
			if e == nil && (state.ActivatedAt != first.ActivatedAt || state.ExpiresAt != first.ExpiresAt || state.Status != "valid") {
				e = errors.New("concurrent replay changed activation")
			}
			errs <- e
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	// Removing an override must not remove first activation.
	snapshot, e := s.ControlSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	cipher := []byte("synthetic encrypted trial")
	version, e := s.SetTrialLicense(ctx, &cipher, snapshot.Version, "trial-put", c, fp)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SetLicense(ctx, nil, version, "trial-revert"); e != nil {
		t.Fatal(e)
	}
	replay, e := s.ObserveTrial(ctx, c, fp)
	if e != nil || replay.ActivatedAt != first.ActivatedAt {
		t.Fatal("revert reset activation", e)
	}
	if _, e = s.ObserveTrial(ctx, c, strings.Repeat("b", 64)); !errors.Is(e, license.ErrInvalid) {
		t.Fatal("same ID rebound to new signature")
	}
	// A future persisted high-water forces a terminal rollback decision.
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET last_seen_at=last_seen_at+86400 WHERE license_id=$1`, c.LicenseID); e != nil {
		t.Fatal(e)
	}
	bad, e := s.ObserveTrial(ctx, c, fp)
	if e != nil || bad.Status != "clock_rollback" {
		t.Fatal("rollback not terminal", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET last_seen_at=activated_at WHERE license_id=$1`, c.LicenseID); e != nil {
		t.Fatal(e)
	}
	bad, e = s.ObserveTrial(ctx, c, fp)
	if e != nil || bad.Status != "clock_rollback" {
		t.Fatal("rollback decision revived", e)
	}
	expired := trialClaims("expired-trial")
	if _, e = s.ObserveTrial(ctx, expired, fp); e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET activated_at=activated_at-1209660,expires_at=expires_at-1209660 WHERE license_id=$1`, expired.LicenseID); e != nil {
		t.Fatal(e)
	}
	bad, e = s.ObserveTrial(ctx, expired, fp)
	if e != nil || bad.Status != "expired" {
		t.Fatal("expiry not terminal", e)
	}
}
func TestTrialActivationCASAndAuditFailureAreAtomicPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	snap, e := s.ControlSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	cipher := []byte("synthetic encrypted trial")
	c := trialClaims("atomic-trial")
	fp := strings.Repeat("c", 64)
	if _, e = s.SetTrialLicense(ctx, &cipher, snap.Version+1, "stale", c, fp); !errors.Is(e, ErrConflict) {
		t.Fatal("stale activation accepted")
	}
	var n int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_license_trials`).Scan(&n); e != nil || n != 0 {
		t.Fatal("stale CAS consumed activation", e)
	}
	if _, e = s.pool.Exec(ctx, `ALTER TABLE gateway_control_audit ADD CONSTRAINT trial_audit_failure CHECK(action <> 'license.set')`); e != nil {
		t.Fatal(e)
	}
	if _, e = s.SetTrialLicense(ctx, &cipher, snap.Version, "audit-failure", c, fp); e == nil {
		t.Fatal("late audit failure accepted")
	}
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_license_trials`).Scan(&n); e != nil || n != 0 {
		t.Fatal("late failure retained activation", e)
	}
	after, e := s.ControlSnapshot(ctx)
	if e != nil || after.Version != snap.Version || after.LicenseCiphertext != nil {
		t.Fatal("late failure retained override", e)
	}
}

func TestTrialForcesDurableCommitPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `CREATE TABLE trial_commit_observation(mode TEXT NOT NULL);
CREATE FUNCTION trial_commit_capture() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN
INSERT INTO trial_commit_observation(mode) VALUES(current_setting('synchronous_commit')); RETURN NEW; END$$;
CREATE TRIGGER trial_commit_capture AFTER INSERT OR UPDATE ON gateway_license_trials FOR EACH ROW EXECUTE FUNCTION trial_commit_capture()`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL synchronous_commit='off'`); err != nil {
		t.Fatal(err)
	}
	if _, err = observeTrial(ctx, tx, trialClaims("durable-trial"), strings.Repeat("d", 64), "trial-durable"); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err = tx.QueryRow(ctx, `SHOW synchronous_commit`).Scan(&mode); err != nil || mode != "on" {
		t.Fatal("trial inherited unsafe durability", err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var writes int
	var allDurable bool
	if err = s.pool.QueryRow(ctx, `SELECT count(*),coalesce(bool_and(mode='on'),false) FROM trial_commit_observation`).Scan(&writes, &allDurable); err != nil || writes < 1 || !allDurable {
		t.Fatal("trial write preceded durable commit policy", err)
	}
	var count int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_license_trials WHERE license_id='durable-trial'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("durable activation missing", err)
	}
}
