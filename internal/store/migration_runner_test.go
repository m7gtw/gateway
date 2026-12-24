package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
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

func migrationCatalog(t *testing.T, ctx context.Context, s *Store) string {
	t.Helper()
	rows, err := s.pool.Query(ctx, `SELECT kind,name,replace(detail,current_schema(),'<schema>') FROM (
 SELECT 'column' AS kind,c.relname||'.'||a.attname AS name,format_type(a.atttypid,a.atttypmod)||'|'||a.attnotnull::text||'|'||coalesce(pg_get_expr(d.adbin,d.adrelid),'') AS detail
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_attribute a ON a.attrelid=c.oid LEFT JOIN pg_attrdef d ON d.adrelid=c.oid AND d.adnum=a.attnum WHERE n.nspname=current_schema() AND c.relkind IN('r','p') AND a.attnum>0 AND NOT a.attisdropped
 UNION ALL SELECT 'constraint',c.relname||'.'||k.conname,pg_get_constraintdef(k.oid) FROM pg_constraint k JOIN pg_class c ON c.oid=k.conrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema()
 UNION ALL SELECT 'index',c.relname,pg_get_indexdef(c.oid) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relkind='i'
 UNION ALL SELECT 'function',p.proname,pg_get_functiondef(p.oid) FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname=current_schema()
 UNION ALL SELECT 'trigger',c.relname||'.'||g.tgname,pg_get_triggerdef(g.oid) FROM pg_trigger g JOIN pg_class c ON c.oid=g.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND NOT g.tgisinternal
 ) catalog ORDER BY kind,name,detail`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result strings.Builder
	for rows.Next() {
		var kind, name, detail string
		if err := rows.Scan(&kind, &name, &detail); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&result, "%s|%s|%s\n", kind, name, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result.String()
}

// TestMigrationsFreshUpgradeAndSecondRunPostgres: a fresh database and one
// upgraded from the previous release (the baseline fixture: the latest steps
// undone, rows written under the older schema) end with the same catalog,
// every step in the history and the older rows and history untouched; a
// second run of the runner on either applies nothing and changes neither
// the catalog nor the history.
func TestMigrationsFreshUpgradeAndSecondRunPostgres(t *testing.T) {
	fresh, ctx := inventoryTestStore(t)
	expected := migrationCatalog(t, ctx, fresh)
	if history := pendingMigrationHistory(t, ctx, fresh); len(history) != len(schemaMigrations()) {
		t.Fatalf("fresh schema has %d migrations, want %d", len(history), len(schemaMigrations()))
	}
	upgrade, upgradeCtx := pendingMigrationsBaselineFixture(t)
	before := pendingMigrationHistory(t, upgradeCtx, upgrade)
	if err := upgrade.migrate(upgradeCtx); err != nil {
		t.Fatal("upgrade from the previous release:", err)
	}
	pendingMigrationPreserved(t, upgradeCtx, upgrade, before)
	if actual := migrationCatalog(t, upgradeCtx, upgrade); actual != expected {
		t.Fatal("the upgraded catalog differs from a fresh one")
	}
	for name, db := range map[string]struct {
		s   *Store
		ctx context.Context
	}{"fresh": {fresh, ctx}, "upgraded": {upgrade, upgradeCtx}} {
		if err := db.s.Record(db.ctx, UsageEvent{At: time.Now().UTC(), RequestID: "second-run-" + name, Principal: "p", Team: "platform", Operation: "chat", Model: "m", Provider: "a", Status: 200}); err != nil {
			t.Fatal(err)
		}
		history := pendingMigrationHistory(t, db.ctx, db.s)
		db.s.boot = Boot{}
		if err := db.s.migrate(db.ctx); err != nil {
			t.Fatal(name, "second run:", err)
		}
		if len(db.s.boot.Applied) != 0 {
			t.Fatalf("%s: the second run applied %d steps", name, len(db.s.boot.Applied))
		}
		if migrationCatalog(t, db.ctx, db.s) != expected || !reflect.DeepEqual(history, pendingMigrationHistory(t, db.ctx, db.s)) {
			t.Fatal(name, ": the second run changed the catalog or the history")
		}
	}
}

// adoptedLegacyMarkers are history versions the runner accepts as adoption
// markers of an older branch (see historyVersionError), never as steps.
var adoptedLegacyMarkers = map[int]bool{193: true, 194: true}

// futureMigrationVersion is the smallest version a newer release could
// record: above the latest step and not an adopted legacy marker. Once the
// sequence reached 192, "latest+1" became the legacy marker 193, which the
// runner rightly accepts, and the refusal tests silently tested nothing
// newer.
func futureMigrationVersion(steps []schemaMigration) int {
	v := latestMigration(steps) + 1
	for adoptedLegacyMarkers[v] {
		v++
	}
	return v
}

func TestMigrationRunnerRejectsUnsupportedHistory(t *testing.T) {
	// 89 is the deliberate gap; the two after the latest step are versions a
	// newer release could record (196 was one until it became a step).
	for _, version := range []int{89, futureMigrationVersion(schemaMigrations()), futureMigrationVersion(schemaMigrations()) + 3, 0, -1} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			s, ctx := inventoryTestStore(t)
			if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES($1)`, version); err != nil {
				t.Fatal(err)
			}
			before := pendingMigrationHistory(t, ctx, s)
			if err := s.migrate(ctx); err == nil {
				t.Fatal("unsupported migration history accepted")
			}
			after := pendingMigrationHistory(t, ctx, s)
			if fmt.Sprint(before) != fmt.Sprint(after) {
				t.Fatal("unsupported history was changed")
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
