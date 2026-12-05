package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// v85: an override saved for a flag that was renamed or removed would stop
// the snapshot loader; the migration drops it once and keeps known ones.
func TestRetiredFeatureOverridesAreDroppedOnce(t *testing.T) {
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
	schema := "gateway_retired_flags_" + hex.EncodeToString(random[:])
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
	for _, sql := range []string{
		`SET search_path TO ` + schema,
		`CREATE TABLE gateway_schema_migrations (version INT PRIMARY KEY)`,
		`CREATE TABLE gateway_feature_overrides (id TEXT PRIMARY KEY, enabled BOOLEAN NOT NULL)`,
		`INSERT INTO gateway_feature_overrides VALUES ('price_source_cost_map', true), ('flag_that_no_longer_exists', true)`,
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	migrate := func() {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := migrateRetiredFeatureOverrides(ctx, tx); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	migrate()
	var ids []string
	rows, err := conn.Query(ctx, `SELECT id FROM gateway_feature_overrides ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 1 || ids[0] != "price_source_cost_map" {
		t.Fatalf("overrides after migration: %v", ids)
	}
	// It runs once: an unknown override written later is the loader's to refuse.
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_feature_overrides VALUES ('another_retired_flag', false)`); err != nil {
		t.Fatal(err)
	}
	migrate()
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_feature_overrides`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("second run touched overrides: %d %v", count, err)
	}
}

// v195: overrides saved under a flag renamed by function move to the
// new id with their value; one already under the new id wins; unrelated
// overrides are untouched; and the snapshot loader would accept the result.
func TestRenamedFeatureOverridesMoveToTheNewIDOnce(t *testing.T) {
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
	schema := "gateway_renamed_flags_" + hex.EncodeToString(random[:])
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
	for _, sql := range []string{
		`SET search_path TO ` + schema,
		`CREATE TABLE gateway_schema_migrations (version INT PRIMARY KEY)`,
		`CREATE TABLE gateway_feature_overrides (id TEXT PRIMARY KEY, enabled BOOLEAN NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
		`INSERT INTO gateway_feature_overrides VALUES ('clickhouse_analytics', true, '2026-01-02T03:04:05Z'), ('clickhouse_request_logs', false, now()), ('prometheus_metrics', false, now()), ('metrics_endpoint', true, now()), ('usage_analytics', true, now())`,
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	migrate := func() {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := migrateRenamedFeatureOverrides(ctx, tx); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	read := func() map[string]bool {
		rows, err := conn.Query(ctx, `SELECT id, enabled FROM gateway_feature_overrides`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]bool{}
		for rows.Next() {
			var id string
			var enabled bool
			if err := rows.Scan(&id, &enabled); err != nil {
				t.Fatal(err)
			}
			out[id] = enabled
		}
		return out
	}
	migrate()
	want := map[string]bool{"analytics_store_usage": true, "analytics_store_request_logs": false, "metrics_endpoint": true, "usage_analytics": true}
	if got := read(); !reflect.DeepEqual(got, want) {
		t.Fatalf("overrides after migration: %v", got)
	}
	for id := range want {
		if !config.RuntimeMutableFeature(id) {
			t.Fatalf("%s would stop the snapshot loader", id)
		}
	}
	var updated time.Time
	if err := conn.QueryRow(ctx, `SELECT updated_at FROM gateway_feature_overrides WHERE id='analytics_store_usage'`).Scan(&updated); err != nil || !updated.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("updated_at not kept: %v %v", updated, err)
	}
	// It runs once: a row written later under an old id is not renamed.
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_feature_overrides(id, enabled) VALUES ('prometheus_metrics', true)`); err != nil {
		t.Fatal(err)
	}
	migrate()
	if got := read(); len(got) != 5 || !got["prometheus_metrics"] {
		t.Fatalf("second run touched overrides: %v", got)
	}
}

// v196: approved feature grants name the new ids; a grant already
// present under the new id is not duplicated; the migration runs once.
func TestRenamedFeatureGrantsMoveToTheNewIDOnce(t *testing.T) {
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
	schema := "gateway_renamed_grants_" + hex.EncodeToString(random[:])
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
	for _, sql := range []string{
		`SET search_path TO ` + schema,
		`CREATE TABLE gateway_schema_migrations (version INT PRIMARY KEY)`,
		`CREATE TABLE gateway_entitlement_base_approval (singleton BOOLEAN PRIMARY KEY DEFAULT true, feature_grants TEXT[] NOT NULL DEFAULT '{}')`,
		`INSERT INTO gateway_entitlement_base_approval(feature_grants) VALUES (ARRAY['clickhouse_analytics','metrics_endpoint','prometheus_metrics','usage_analytics'])`,
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	migrate := func() {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := migrateRenamedFeatureGrants(ctx, tx); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	read := func() []string {
		var grants []string
		if err := conn.QueryRow(ctx, `SELECT feature_grants FROM gateway_entitlement_base_approval`).Scan(&grants); err != nil {
			t.Fatal(err)
		}
		return grants
	}
	migrate()
	if got := read(); !reflect.DeepEqual(got, []string{"analytics_store_usage", "metrics_endpoint", "usage_analytics"}) {
		t.Fatalf("grants after migration: %v", got)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_entitlement_base_approval SET feature_grants=array_append(feature_grants,'prometheus_metrics')`); err != nil {
		t.Fatal(err)
	}
	migrate()
	if got := read(); len(got) != 4 || got[3] != "prometheus_metrics" {
		t.Fatalf("second run touched grants: %v", got)
	}
}
