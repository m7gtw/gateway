package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestKeyRotationMigrationBackfillsExistingAndSeedsFutureKeys(t *testing.T) {
	databaseURL := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for PostgreSQL integration")
	}
	// Migrates from version 0: the explicit from-scratch budget (internal/testdatabase).
	ctx, cancel := context.WithTimeout(context.Background(), testdatabase.FromScratchBudget)
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "gateway_rotation_migration_" + hex.EncodeToString(random[:])
	if _, err := conn.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if _, err := conn.Exec(cleanup, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Error(err)
		}
	}()
	if _, err := conn.Exec(ctx, `SET search_path TO `+schema); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`CREATE TABLE gateway_schema_migrations (version INT PRIMARY KEY)`, `CREATE TABLE gateway_managed_keys (id TEXT PRIMARY KEY,secret_sha256 BYTEA NOT NULL UNIQUE,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),expires_at TIMESTAMPTZ)`} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	initial := sha256.Sum256([]byte("existing synthetic key"))
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_managed_keys (id,secret_sha256) VALUES ('existing',$1)`, initial[:]); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateKeyRotation(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	future := sha256.Sum256([]byte("future synthetic key"))
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_managed_keys (id,secret_sha256) VALUES ('future',$1)`, future[:]); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_key_credentials c JOIN gateway_managed_keys k ON k.id=c.key_id WHERE c.version=0 AND k.credential_version=0 AND c.secret_sha256=k.secret_sha256`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("backfill/trigger count=%d err=%v", count, err)
	}
	// A second startup must neither duplicate rows nor reset a rotation generation.
	tx, err = conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateKeyRotation(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_key_credentials`).Scan(&count); err != nil || count != 2 {
		t.Fatal("idempotent migration altered credentials")
	}
}
