package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Schema changes never queue the serving traffic behind an unbounded
// lock wait, and an interrupted index build is replaced while writes go on.

// lockStep is a schema step that needs an ACCESS EXCLUSIVE lock on locks_locks.
func lockStep(version int) schemaMigration {
	return schemaMigration{version: version, apply: func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `ALTER TABLE locks_locks ADD COLUMN IF NOT EXISTS added INT`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES($1)`, version)
		return err
	}}
}

// TestMigrationStepWaitsForLocksInBoundedAttempts: a step whose table is
// locked by another session waits at most migration_lock_timeout per
// attempt, lets writers through between attempts, succeeds once the lock is
// released, and fails with ErrMigrationLockBusy after its last attempt.
func TestMigrationStepWaitsForLocksInBoundedAttempts(t *testing.T) {
	dsn, _, _ := emptySchemaDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	connect := func() *pgx.Conn {
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close(context.Background()) })
		return c
	}
	runner, holder, writer := connect(), connect(), connect()
	if _, err := runner.Exec(ctx, `CREATE TABLE gateway_schema_migrations(version INT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now()); CREATE TABLE locks_locks(id INT)`); err != nil {
		t.Fatal(err)
	}
	policy := MigrationLockPolicy{Wait: 150 * time.Millisecond, Attempts: 3}

	// An open transaction that read the table keeps every attempt waiting.
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `SELECT count(*) FROM locks_locks`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		err     error
		elapsed time.Duration
	}
	done := make(chan result, 1)
	started := time.Now()
	go func() {
		err := applyMigrationBounded(ctx, runner, lockStep(1), policy)
		done <- result{err, time.Since(started)}
	}()
	// A writer arriving meanwhile is served: it waits at most one attempt's
	// lock_timeout behind the pending lock, never the holder's whole life.
	time.Sleep(50 * time.Millisecond)
	for range 3 {
		wtx, err := writer.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = wtx.Exec(ctx, `SET LOCAL lock_timeout='1s'; INSERT INTO locks_locks(id) VALUES(1)`); err != nil {
			t.Fatal("a write queued behind the schema step", err)
		}
		if err = wtx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got := <-done
	if !errors.Is(got.err, ErrMigrationLockBusy) || !lockNotAvailable(got.err) || !strings.Contains(got.err.Error(), "migration_lock_attempts") {
		t.Fatalf("a busy lock reported as %v", got.err)
	}
	// Three waits of 150ms and two pauses: bounded, not the holder's life.
	if got.elapsed < 3*policy.Wait || got.elapsed > 10*time.Second {
		t.Fatalf("three attempts took %s", got.elapsed)
	}
	var recorded bool
	if err = writer.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=1)`).Scan(&recorded); err != nil || recorded {
		t.Fatal("a refused step left its history row", recorded, err)
	}

	// The lock is released during the attempts: a later attempt applies it.
	go func() {
		err := applyMigrationBounded(ctx, runner, lockStep(1), MigrationLockPolicy{Wait: 150 * time.Millisecond, Attempts: 20})
		done <- result{err, time.Since(started)}
	}()
	time.Sleep(400 * time.Millisecond)
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got = <-done; got.err != nil {
		t.Fatal("the step after the lock was released", got.err)
	}
	if err = writer.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=1) AND EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='locks_locks' AND column_name='added')`).Scan(&recorded); err != nil || !recorded {
		t.Fatal("step applied", recorded, err)
	}

	// Any other failure is returned at once, without another attempt.
	failing := schemaMigration{version: 2, apply: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT * FROM locks_missing`)
		return err
	}}
	if err = applyMigrationBounded(ctx, runner, failing, policy); err == nil || lockNotAvailable(err) || errors.Is(err, ErrMigrationLockBusy) {
		t.Fatal("an ordinary failure", err)
	}
}

// TestInterruptedIndexBuildReplacedWithoutBlockingWrites: an index a failed
// CREATE INDEX CONCURRENTLY left invalid is dropped CONCURRENTLY and built
// again; while the rebuild waits for a transaction already writing the
// table, a new writer still takes its lock.
func TestInterruptedIndexBuildReplacedWithoutBlockingWrites(t *testing.T) {
	s, _ := inventoryTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := s.Record(ctx, UsageEvent{At: time.Now().UTC(), RequestID: "locks-index", Principal: "p", Team: "platform", Operation: "chat", Model: "m", Provider: "a", Status: 200}); err != nil {
		t.Fatal(err)
	}
	name := promptIndexes[0].name
	// A build that fails on a row (division by zero) leaves its index invalid.
	if _, err := s.pool.Exec(ctx, `CREATE INDEX CONCURRENTLY `+name+` ON gateway_usage_events((1/(length(request_id)-length(request_id))))`); err == nil {
		t.Fatal("the failing build succeeded")
	}
	valid := func() *bool {
		var v *bool
		if err := s.pool.QueryRow(ctx, `SELECT (SELECT i.indisvalid FROM pg_index i WHERE i.indexrelid=to_regclass($1))`, name).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := valid(); v == nil || *v {
		t.Fatal("the interrupted build did not leave an invalid index", v)
	}
	holder, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		ready bool
		err   error
	}
	done := make(chan result, 1)
	go func() {
		ready, err := s.EnsurePromptIndexes(ctx)
		done <- result{ready, err}
	}()
	// The rebuild is waiting for the open writer.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND query LIKE '% INDEX CONCURRENTLY%' AND wait_event_type IS NOT NULL AND pid<>pg_backend_pid())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the rebuild never started waiting")
		}
		time.Sleep(20 * time.Millisecond)
	}
	writer, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Exec(ctx, `SET LOCAL lock_timeout='1s'; LOCK TABLE gateway_usage_events IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal("a new write was blocked by the rebuild", err)
	}
	if err = writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || !got.ready {
		t.Fatal("rebuild", got.ready, got.err)
	}
	if v := valid(); v == nil || !*v {
		t.Fatal("the replaced index is not valid", v)
	}
	var def string
	if err = s.pool.QueryRow(ctx, `SELECT pg_get_indexdef(to_regclass($1))`, name).Scan(&def); err != nil || !strings.Contains(def, "prompt_id") {
		t.Fatal("the replacement has the declared definition", def, err)
	}
}
