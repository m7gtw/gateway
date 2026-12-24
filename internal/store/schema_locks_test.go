package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/testdatabase"
	"github.com/m7gtw/gateway/internal/testservices"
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

// emptySchemaDSN returns the owned database URL bound to a new, empty schema
// (search_path in the URL), so OpenConfigured and friends run end to end on
// a database that has never been migrated.
func emptySchemaDSN(t *testing.T) (string, *pgx.Conn, string) {
	t.Helper()
	dsn := testservices.Database(t)
	// Migrates from version 0: the explicit from-scratch budget (internal/testdatabase).
	ctx, cancel := context.WithTimeout(context.Background(), testdatabase.FromScratchBudget)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var random [8]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "migration_control_" + hex.EncodeToString(random[:])
	if _, err = conn.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		if _, err := conn.Exec(cleanup, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Error(err)
		}
		conn.Close(cleanup)
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("owned database URL invalid")
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String(), conn, schema
}
