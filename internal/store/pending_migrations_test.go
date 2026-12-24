package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// This constructs a controlled pre-upgrade fixture from today's schema, not
// evidence that a historical binary ran. The separate validation also opens a
// database with the committed baseline binary before opening it with this one.
func pendingMigrationsBaselineFixture(t *testing.T) (*Store, context.Context) {
	t.Helper()
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_cost_adjustments_override,gateway_stream_clock_override,gateway_event_webhook_endpoints,gateway_event_webhook_events;
ALTER TABLE gateway_usage_events DROP COLUMN timeout_kind;
ALTER TABLE gateway_quota_state DROP COLUMN settings_override;
ALTER TABLE gateway_quota_reservations DROP COLUMN overrun_alert;
DELETE FROM gateway_schema_migrations WHERE version BETWEEN 92 AND 95 OR version IN (315,461);
UPDATE gateway_schema_migrations SET applied_at='2026-01-01T00:00:00Z';
INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,operation,model,provider,status,duration_ms,input_tokens,output_tokens)
VALUES('2026-01-01T00:00:00Z','migration-request','migration-trace','synthetic','migration-key','chat','alias','synthetic',200,1,17,3);
INSERT INTO gateway_quota_state(id,version,base_fingerprint) VALUES(1,7,'existing-fingerprint');
INSERT INTO gateway_quota_reservations(id,request_id,trace_id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,charges)
VALUES('existing-reservation','migration-request','migration-trace','migration-key','migration-team','alias','synthetic','model','unknown',20,31,'[]')`); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

func pendingMigrationHistory(t *testing.T, ctx context.Context, s *Store) map[int]string {
	t.Helper()
	rows, err := s.pool.Query(ctx, `SELECT version,applied_at::text FROM gateway_schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	history := make(map[int]string)
	for rows.Next() {
		var version int
		var applied string
		if err := rows.Scan(&version, &applied); err != nil {
			t.Fatal(err)
		}
		history[version] = applied
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return history
}

func pendingMigrationPreserved(t *testing.T, ctx context.Context, s *Store, before map[int]string) {
	t.Helper()
	after := pendingMigrationHistory(t, ctx, s)
	for id, applied := range before {
		if after[id] != applied {
			t.Fatalf("history %d changed: %q -> %q", id, applied, after[id])
		}
	}
	for id := 92; id <= 95; id++ {
		if _, ok := after[id]; !ok {
			t.Fatalf("missing canonical migration %d", id)
		}
	}
	var usage, quota, reservation bool
	if err := s.pool.QueryRow(ctx, `SELECT
 EXISTS(SELECT 1 FROM gateway_usage_events WHERE request_id='migration-request' AND trace_id='migration-trace' AND input_tokens=17 AND output_tokens=3),
 EXISTS(SELECT 1 FROM gateway_quota_state WHERE id=1 AND version=7 AND base_fingerprint='existing-fingerprint'),
 EXISTS(SELECT 1 FROM gateway_quota_reservations WHERE id='existing-reservation' AND state='unknown' AND reserved_tokens=20 AND reserved_units=31)`).Scan(&usage, &quota, &reservation); err != nil || !usage || !quota || !reservation {
		t.Fatalf("data changed usage=%t quota=%t reservation=%t: %v", usage, quota, reservation, err)
	}
}

func TestPendingMigrationsPostgresFreshUpgradeAndReopen(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	history := pendingMigrationHistory(t, ctx, s)
	// The committed baseline has no migration 89. Preserve that historical
	// gap instead of manufacturing a history row to make MAX equal COUNT.
	if len(history) != len(schemaMigrations()) {
		t.Fatalf("fresh schema has %d migrations, want %d", len(history), len(schemaMigrations()))
	}
	for _, migration := range schemaMigrations() {
		if _, ok := history[migration.version]; !ok {
			t.Fatalf("current migration %d missing", migration.version)
		}
	}
	for id := 1; id <= 95; id++ {
		if id == 89 {
			continue
		}
		if _, ok := history[id]; !ok {
			t.Fatalf("fresh schema missing migration %d", id)
		}
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_event_webhook_endpoints(id,events,enabled,source,url_origin)
VALUES('invalid',ARRAY['key.created'],true,'console','https://example.com')`); err == nil {
		t.Fatal("webhook schema accepted an active endpoint without encrypted credentials")
	}
	s, ctx = pendingMigrationsBaselineFixture(t)
	before := pendingMigrationHistory(t, ctx, s)
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if pendingMigrationHistory(t, ctx, s)[461] == "" {
		t.Fatal("upgrade did not apply event webhooks migration")
	}
	pendingMigrationPreserved(t, ctx, s, before)
	upgraded := pendingMigrationHistory(t, ctx, s)
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(upgraded, pendingMigrationHistory(t, ctx, s)) {
		t.Fatal("second startup changed migration history")
	}
	for _, invalid := range []string{
		`UPDATE gateway_quota_state SET settings_override='[]'`,
		`UPDATE gateway_quota_state SET settings_override=jsonb_build_object('x',repeat('x',4096))`,
		`UPDATE gateway_quota_reservations SET overrun_alert='true'`,
		`UPDATE gateway_quota_reservations SET overrun_alert=jsonb_build_object('x',repeat('x',256))`,
		`INSERT INTO gateway_cost_adjustments_override VALUES(2,'{}')`,
		`INSERT INTO gateway_cost_adjustments_override VALUES(1,'[]')`,
		`UPDATE gateway_usage_events SET timeout_kind='unknown'`,
		`INSERT INTO gateway_stream_clock_override VALUES(2,'{}')`,
		`INSERT INTO gateway_stream_clock_override VALUES(1,'false')`,
	} {
		if _, err := s.pool.Exec(ctx, invalid); err == nil {
			t.Fatalf("schema accepted invalid input: %s", invalid)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_quota_state SET settings_override='{}';
UPDATE gateway_quota_reservations SET overrun_alert='{}';
INSERT INTO gateway_cost_adjustments_override VALUES(1,'{}');
UPDATE gateway_usage_events SET timeout_kind='attempt';
UPDATE gateway_usage_events SET timeout_kind='idle';
INSERT INTO gateway_stream_clock_override VALUES(1,'{}')`); err != nil {
		t.Fatal(err)
	}
}

const legacyTimeoutDDL = `ALTER TABLE gateway_usage_events ADD COLUMN timeout_kind TEXT CHECK(timeout_kind IN('first_byte','idle','max_duration','client_stall','request'));
UPDATE gateway_usage_events SET timeout_kind='idle';
INSERT INTO gateway_schema_migrations(version,applied_at) VALUES(193,'2026-02-01T00:00:00Z')`

const legacyStreamDDL = `CREATE TABLE gateway_stream_clock_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object'));
INSERT INTO gateway_stream_clock_override VALUES(1,'{"idle_timeout":"120s"}');
INSERT INTO gateway_schema_migrations(version,applied_at) VALUES(194,'2026-02-02T00:00:00Z')`

func TestPendingMigrationsPostgresSparseLegacyHistory(t *testing.T) {
	for _, legacy := range []struct {
		name, ddl       string
		timeout, stream bool
	}{
		{"193-only", legacyTimeoutDDL, true, false},
		{"194-only", legacyStreamDDL, false, true},
		{"both", legacyTimeoutDDL + ";" + legacyStreamDDL, true, true},
	} {
		t.Run(legacy.name, func(t *testing.T) {
			s, ctx := pendingMigrationsBaselineFixture(t)
			if _, err := s.pool.Exec(ctx, legacy.ddl); err != nil {
				t.Fatal(err)
			}
			before := pendingMigrationHistory(t, ctx, s)
			if err := s.migrate(ctx); err != nil {
				t.Fatal(err)
			}
			pendingMigrationPreserved(t, ctx, s, before)
			if legacy.timeout {
				var kind string
				if err := s.pool.QueryRow(ctx, `SELECT timeout_kind FROM gateway_usage_events WHERE request_id='migration-request'`).Scan(&kind); err != nil || kind != "idle" {
					t.Fatalf("legacy timeout lost: %q %v", kind, err)
				}
				// Migration 315 replaced the legacy CHECK too: the
				// widened set is accepted and anything else still refused.
				if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_events SET timeout_kind='attempt' WHERE request_id='no-such-request'; INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,operation,model,provider,status,duration_ms,input_tokens,output_tokens,timeout_kind) VALUES('2026-01-01T00:00:00Z','attempt-request','attempt-trace','synthetic','migration-key','chat','alias','synthetic',504,1,0,0,'attempt')`); err != nil {
					t.Fatalf("widened timeout kind refused: %v", err)
				}
				if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_events SET timeout_kind='unknown'`); err == nil {
					t.Fatal("unknown timeout kind accepted after migration 315")
				}
			}
			if legacy.stream {
				var idle string
				if err := s.pool.QueryRow(ctx, `SELECT body->>'idle_timeout' FROM gateway_stream_clock_override WHERE id=1`).Scan(&idle); err != nil || idle != "120s" {
					t.Fatalf("legacy clock override lost: %q %v", idle, err)
				}
			}
			upgraded := pendingMigrationHistory(t, ctx, s)
			if err := s.migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(upgraded, pendingMigrationHistory(t, ctx, s)) {
				t.Fatal("reopen changed legacy history")
			}
		})
	}
}

func TestPendingMigrationsPostgresRejectMalformedLegacyAtomically(t *testing.T) {
	for _, invalid := range []struct {
		name, ddl string
		version   int
	}{
		{"193-missing-column", "", 193},
		{"193-wrong-type", `ALTER TABLE gateway_usage_events ADD COLUMN timeout_kind INT`, 193},
		{"193-missing-check", `ALTER TABLE gateway_usage_events ADD COLUMN timeout_kind TEXT`, 193},
		{"193-wrong-check", `ALTER TABLE gateway_usage_events ADD COLUMN timeout_kind TEXT CHECK(timeout_kind IN('idle','request'))`, 193},
		{"193-unvalidated-check", `ALTER TABLE gateway_usage_events ADD COLUMN timeout_kind TEXT; ALTER TABLE gateway_usage_events ADD CHECK(timeout_kind IN('first_byte','idle','max_duration','client_stall','request')) NOT VALID`, 193},
		{"194-missing-table", "", 194},
		{"194-missing-body-check", `CREATE TABLE gateway_stream_clock_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL)`, 194},
		{"194-duplicate-id-check", `CREATE TABLE gateway_stream_clock_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL,CONSTRAINT duplicate_id CHECK(id=1))`, 194},
		{"194-wrong-type", `CREATE TABLE gateway_stream_clock_override(id INTEGER PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object'))`, 194},
		{"194-no-primary-key", `CREATE TABLE gateway_stream_clock_override(id SMALLINT NOT NULL CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object'))`, 194},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			s, ctx := pendingMigrationsBaselineFixture(t)
			if invalid.ddl != "" {
				if _, err := s.pool.Exec(ctx, invalid.ddl); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES($1)`, invalid.version); err != nil {
				t.Fatal(err)
			}
			before := pendingMigrationHistory(t, ctx, s)
			err := s.migrate(ctx)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("legacy migration %d", invalid.version)) {
				t.Fatalf("malformed legacy was not refused: %v", err)
			}
			if !reflect.DeepEqual(before, pendingMigrationHistory(t, ctx, s)) {
				t.Fatal("failed upgrade partially changed migration history")
			}
			var settings bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid='gateway_quota_state'::regclass AND attname='settings_override' AND NOT attisdropped)`).Scan(&settings); err != nil || settings {
				t.Fatalf("failed upgrade left migration 92 schema: %t %v", settings, err)
			}
		})
	}
}

func TestPendingMigrationsPostgresConcurrentUpgrade(t *testing.T) {
	s, ctx := pendingMigrationsBaselineFixture(t)
	before := pendingMigrationHistory(t, ctx, s)
	start := make(chan struct{})
	errors := make(chan error, 2)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			errors <- s.migrate(ctx)
		}()
	}
	close(start)
	workers.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	pendingMigrationPreserved(t, ctx, s, before)
}
