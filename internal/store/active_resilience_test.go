package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func activeDestination(id string) ResilienceDestination {
	return ResilienceDestination{ID: strings.Repeat(id, 64), Namespace: strings.Repeat("f", 64), ProviderID: "origin", ModelID: "model", Retention: 24 * time.Hour}
}
func activeVersion(t *testing.T, s *Store) int64 {
	t.Helper()
	var v int64
	if e := s.pool.QueryRow(t.Context(), `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&v); e != nil {
		t.Fatal(e)
	}
	return v
}
func TestSharedCircuitAtomicLeasesNeutralAndGenerationPostgres(t *testing.T) {
	s := validatorStore(t)
	other := &Store{pool: s.pool}
	ctx := t.Context()
	version := activeVersion(t, s)
	d := activeDestination("a")
	a, ok, e := s.AdmitSharedCircuit(ctx, version, d, time.Minute)
	if e != nil || !ok {
		t.Fatal("closed admission", ok, e)
	}
	if e = s.CompleteSharedCircuit(ctx, version, d, a, true, false, 1, time.Hour); e != nil {
		t.Fatal(e)
	}
	if _, ok, e = other.AdmitSharedCircuit(ctx, version, d, time.Minute); e != nil || ok {
		t.Fatal("other replica ignored open circuit", ok, e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_shared_circuit SET open_until=clock_timestamp()-interval '1 second' WHERE id=$1`, d.ID); e != nil {
		t.Fatal(e)
	}
	var admitted atomic.Int32
	var wg sync.WaitGroup
	probe := make(chan SharedCircuitAdmission, 16)
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			owner := s
			if i%2 != 0 {
				owner = other
			}
			a, ok, e := owner.AdmitSharedCircuit(ctx, version, d, time.Minute)
			if e != nil {
				t.Error(e)
			}
			if ok {
				admitted.Add(1)
				probe <- a
			}
		}(i)
	}
	wg.Wait()
	if admitted.Load() != 1 {
		t.Fatal("half-open admission was not atomic", admitted.Load())
	}
	first := <-probe
	if e = s.CompleteSharedCircuit(ctx, version, d, first, false, true, 1, time.Hour); e != nil {
		t.Fatal(e)
	}
	second, ok, e := other.AdmitSharedCircuit(ctx, version, d, time.Minute)
	if e != nil || !ok || second.Token == first.Token {
		t.Fatal("neutral probe did not release ownership", e)
	}
	if e = s.CompleteSharedCircuit(ctx, version, d, first, false, false, 1, time.Hour); e != nil {
		t.Fatal(e)
	}
	_, items, e := s.SharedCircuitStatus(ctx, version, []string{d.Namespace})
	if e != nil || len(items) != 1 || !items[0].ProbeInFlight || items[0].State != "half_open" {
		t.Fatal("old completion closed current lease", items, e)
	}
	if e = other.CompleteSharedCircuit(ctx, version, d, second, false, false, 1, time.Hour); e != nil {
		t.Fatal(e)
	}
	_, items, e = s.SharedCircuitStatus(ctx, version, []string{d.Namespace})
	if e != nil || items[0].State != "closed" || items[0].FailureCount != 0 {
		t.Fatal("successful probe did not close", e)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, e = s.AdmitSharedCircuit(cancelled, version, d, time.Minute); !errors.Is(e, context.Canceled) {
		t.Fatal("cancelled admission", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_control_state SET version=version+1 WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	if e = s.CompleteSharedCircuit(ctx, version, d, second, true, false, 1, time.Hour); !errors.Is(e, ErrConflict) {
		t.Fatal("old generation mutated current state", e)
	}
	if _, ok, e = s.AdmitSharedCircuit(ctx, version+1, d, time.Minute); e != nil || !ok {
		t.Fatal("new generation did not reconcile", e)
	}
	var n int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_shared_circuit`).Scan(&n); e != nil || n != 1 {
		t.Fatal("unbounded obsolete generation", n, e)
	}
}
func TestTargetHealthFreshnessTokensAndIdleRetentionPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx := t.Context()
	version := activeVersion(t, s)
	d := activeDestination("b")
	policy := config.ResiliencyConfig{}.HealthSettings()
	token, ok, e := s.ClaimTargetHealth(ctx, version, d, policy)
	if e != nil || !ok {
		t.Fatal("initial lease", e)
	}
	if _, ok, e = s.ClaimTargetHealth(ctx, version, d, policy); e != nil || ok {
		t.Fatal("duplicate probe lease", e)
	}
	if e = s.CompleteTargetHealth(ctx, version, d, token, 200, true, policy); e != nil {
		t.Fatal(e)
	}
	_, rows, e := s.TargetHealth(ctx, version, []string{d.ID}, policy.StaleAfter)
	if e != nil || len(rows) != 1 || rows[0].State != "healthy" || rows[0].LastStatus == nil || *rows[0].LastStatus != 200 {
		t.Fatal("health success", rows, e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_target_health SET next_probe_at=clock_timestamp()-interval '1 second',checked_at=clock_timestamp()-interval '2 hours' WHERE id=$1`, d.ID); e != nil {
		t.Fatal(e)
	}
	_, rows, e = s.TargetHealth(ctx, version, []string{d.ID}, policy.StaleAfter)
	if e != nil || rows[0].State != "stale" {
		t.Fatal("stale state lost", e)
	}
	newer, ok, e := s.ClaimTargetHealth(ctx, version, d, policy)
	if e != nil || !ok {
		t.Fatal(e)
	}
	if e = s.CompleteTargetHealth(ctx, version, d, token, 200, true, policy); e != nil {
		t.Fatal(e)
	}
	_, rows, e = s.TargetHealth(ctx, version, []string{d.ID}, policy.StaleAfter)
	if e != nil || !rows[0].ProbeInFlight {
		t.Fatal("old probe changed current lease", e)
	}
	policy.FailureThreshold = 1
	if e = s.CompleteTargetHealth(ctx, version, d, newer, 503, false, policy); e != nil {
		t.Fatal(e)
	}
	_, rows, e = s.TargetHealth(ctx, version, []string{d.ID}, policy.StaleAfter)
	if e != nil || rows[0].State != "unhealthy" {
		t.Fatal("unhealthy not recorded", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_target_health SET updated_at=clock_timestamp()-interval '2 days',lease_until=clock_timestamp()+interval '1 hour' WHERE id=$1`, d.ID); e != nil {
		t.Fatal(e)
	}
	if e = s.PruneResilienceState(ctx, version, 24*time.Hour); e != nil {
		t.Fatal(e)
	}
	var n int
	s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_target_health`).Scan(&n)
	if n != 1 {
		t.Fatal("live lease pruned")
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_target_health SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, d.ID); e != nil {
		t.Fatal(e)
	}
	if e = s.PruneResilienceState(ctx, version, 24*time.Hour); e != nil {
		t.Fatal(e)
	}
	s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_target_health`).Scan(&n)
	if n != 0 {
		t.Fatal("idle namespace retained")
	}
	if e = s.CompleteTargetHealth(ctx, version, d, newer, 200, true, policy); e != nil {
		t.Fatal(e)
	}
	s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_target_health`).Scan(&n)
	if n != 0 {
		t.Fatal("completion resurrected pruned row")
	}
}
func TestActiveResilienceRollbackAndPrivateNamespaceStatusPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx := t.Context()
	v := activeVersion(t, s)
	d := activeDestination("c")
	a, ok, e := s.AdmitSharedCircuit(ctx, v, d, time.Minute)
	if e != nil || !ok {
		t.Fatal(e)
	}
	if e = s.CompleteSharedCircuit(ctx, v, d, a, true, false, 1, time.Minute); e != nil {
		t.Fatal(e)
	}
	_, rows, e := s.SharedCircuitStatus(ctx, v, []string{strings.Repeat("e", 64)})
	if e != nil || len(rows) != 0 {
		t.Fatal("obsolete account namespace exposed", e)
	}
	_, rows, e = s.SharedCircuitStatus(ctx, v, []string{d.Namespace})
	if e != nil || len(rows) != 1 || rows[0].DestinationID == d.ID || rows[0].DestinationID == d.Namespace {
		t.Fatal("private fingerprint exposed", e)
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	_, e = tx.Exec(ctx, `DROP TABLE gateway_shared_circuit;DROP TABLE gateway_target_health;DROP TABLE gateway_resilience_generation;DELETE FROM gateway_schema_migrations WHERE version=124`)
	if e != nil {
		t.Fatal(e)
	}
	if e = migrateActiveResilience(ctx, tx); e != nil {
		t.Fatal(e)
	}
	if e = tx.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	_, rows, e = s.SharedCircuitStatus(ctx, v, []string{d.Namespace})
	if e != nil || len(rows) != 1 || rows[0].State != "open" {
		t.Fatal("migration rollback changed operational state", e)
	}
}

// An answer the provider cut after it started is one more failure of
// the shared circuit, kept pending so the next answer that merely starts
// does not clear it; an answer relayed whole clears it. Cut answers in a
// row open the circuit, on any replica, and an outcome that arrives after
// the circuit moved is dropped.
func TestSharedCircuitLateStreamCutPostgres(t *testing.T) {
	s := validatorStore(t)
	other := &Store{pool: s.pool}
	ctx := t.Context()
	version := activeVersion(t, s)
	d := activeDestination("c")
	state := func() (n int, open bool) {
		t.Helper()
		if e := s.pool.QueryRow(ctx, `SELECT failures, open_until IS NOT NULL AND open_until > clock_timestamp() FROM gateway_shared_circuit WHERE id=$1`, d.ID).Scan(&n, &open); e != nil {
			t.Fatal(e)
		}
		return n, open
	}
	answer := func(owner *Store) SharedCircuitAdmission {
		t.Helper()
		a, ok, e := owner.AdmitSharedCircuit(ctx, version, d, time.Minute)
		if e != nil || !ok {
			t.Fatal("admission", ok, e)
		}
		a.Late = true // the caller reports the answer's end
		if e = owner.CompleteSharedCircuit(ctx, version, d, a, false, false, 3, time.Hour); e != nil {
			t.Fatal(e)
		}
		return a
	}
	late := func(owner *Store, a SharedCircuitAdmission, cut bool) {
		t.Helper()
		if e := owner.LateSharedCircuit(ctx, version, d, a, cut, 3, time.Hour); e != nil {
			t.Fatal(e)
		}
	}
	late(s, answer(s), true)
	if n, open := state(); n != 1 || open {
		t.Fatalf("one cut: failures %d open %t", n, open)
	}
	// The next answer starts on another replica: the cut stays counted.
	a := answer(other)
	if n, _ := state(); n != 1 {
		t.Fatalf("an answer that only started cleared the cut: %d", n)
	}
	late(other, a, false)
	if n, _ := state(); n != 0 {
		t.Fatalf("a whole answer did not clear the cut: %d", n)
	}
	// Three cut answers in a row, across replicas, open the circuit.
	stale := answer(s)
	for i, owner := range []*Store{s, other, s} {
		late(owner, answer(owner), true)
		if n, open := state(); n != i+1 || open != (i == 2) {
			t.Fatalf("cut %d: failures %d open %t", i+1, n, open)
		}
	}
	if _, ok, e := other.AdmitSharedCircuit(ctx, version, d, time.Minute); e != nil || ok {
		t.Fatal("three cut answers left the shared circuit closed", ok, e)
	}
	// An outcome of an answer from before the circuit opened is dropped.
	late(s, stale, false)
	if n, open := state(); n != 3 || !open {
		t.Fatalf("a stale whole answer closed the circuit: failures %d open %t", n, open)
	}
	// Half-open: the probe's answer closes the circuit and clears the
	// count; the probe's own cut reopens it at once.
	if _, e := s.pool.Exec(ctx, `UPDATE gateway_shared_circuit SET open_until=clock_timestamp()-interval '1 second' WHERE id=$1`, d.ID); e != nil {
		t.Fatal(e)
	}
	probe := answer(s)
	if n, open := state(); n != 0 || open {
		t.Fatalf("probe answer: failures %d open %t", n, open)
	}
	late(s, probe, true)
	if n, open := state(); n != 1 || !open {
		t.Fatalf("probe's own cut: failures %d open %t", n, open)
	}
	// A success whose caller reports no end clears a pending cut, and the
	// admission says whether a whole answer has anything to clear.
	if _, e := s.pool.Exec(ctx, `UPDATE gateway_shared_circuit SET open_until=NULL,failures=1,cut_pending=true WHERE id=$1`, d.ID); e != nil {
		t.Fatal(e)
	}
	plain, ok, e := s.AdmitSharedCircuit(ctx, version, d, time.Minute)
	if e != nil || !ok || !plain.Pending {
		t.Fatal("admission with a pending cut", ok, plain.Pending, e)
	}
	if e = s.CompleteSharedCircuit(ctx, version, d, plain, false, false, 3, time.Hour); e != nil {
		t.Fatal(e)
	}
	if n, _ := state(); n != 0 {
		t.Fatalf("a plain success kept the pending cut: %d", n)
	}
	if clean, ok, e := s.AdmitSharedCircuit(ctx, version, d, time.Minute); e != nil || !ok || clean.Pending {
		t.Fatal("admission of a clean row says pending", ok, clean.Pending, e)
	}
}
