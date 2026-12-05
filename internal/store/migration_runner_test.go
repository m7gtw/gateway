package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
)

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

func TestMigrationRunnerCommitsCompletedPrefixAndResumes(t *testing.T) {
	s, ctx := pendingMigrationsBaselineFixture(t)
	before := pendingMigrationHistory(t, ctx, s)
	// A real conflicting object fails migration93 after92 has completed. No
	// production failure hook or invented SQL execution engine is involved.
	if _, err := s.pool.Exec(ctx, `CREATE TABLE gateway_cost_adjustments_override(sentinel TEXT); INSERT INTO gateway_cost_adjustments_override VALUES('preserve-conflict')`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err == nil {
		t.Fatal("conflicting migration unexpectedly succeeded")
	}
	history := pendingMigrationHistory(t, ctx, s)
	if _, ok := history[92]; !ok {
		t.Fatal("completed migration92 was rolled back with later failure")
	}
	for _, id := range []int{93, 94, 95} {
		if _, ok := history[id]; ok {
			t.Fatal("failed or later migration was recorded")
		}
	}
	var sentinel string
	if err := s.pool.QueryRow(ctx, `SELECT sentinel FROM gateway_cost_adjustments_override`).Scan(&sentinel); err != nil || sentinel != "preserve-conflict" {
		t.Fatal("failed migration changed preexisting object")
	}
	for id, stamp := range before {
		if history[id] != stamp {
			t.Fatal("prior migration timestamp changed")
		}
	}
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_cost_adjustments_override`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	pendingMigrationPreserved(t, ctx, s, before)
	// A subsequent start must not rerun or rewrite any completed step.
	complete := pendingMigrationHistory(t, ctx, s)
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(complete) != fmt.Sprint(pendingMigrationHistory(t, ctx, s)) {
		t.Fatal("reopen changed committed history")
	}
}

func TestMigrationRunner85UsesPinnedAcceptedCatalog(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	// Simulate a future catalog addition; this historical migration must keep
	// the accepted-base meaning rather than silently changing with that code.
	// This test is intentionally serial with the package's existing fixtures.
	original := config.FeatureCatalog
	future := original[0]
	future.ID, future.Group, future.Description = "future_migration_fixture", "Fixture", "Future catalog fixture"
	config.FeatureCatalog = append(append(original[:0:0], original...), future)
	defer func() { config.FeatureCatalog = original }()
	if !config.RuntimeMutableFeature("future_migration_fixture") {
		t.Fatal("future catalog fixture")
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_schema_migrations WHERE version=85; INSERT INTO gateway_feature_overrides(id,enabled) VALUES('stream_timeouts',true),('ui',true),('future_migration_fixture',true)`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.pool.Query(ctx, `SELECT id FROM gateway_feature_overrides ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "stream_timeouts" {
		t.Fatal("historical allowed-ID semantics drifted")
	}
}

func migrationEmptyStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	dsn := testservices.Database(t)
	// Migrates from version 0: the explicit from-scratch budget (internal/testdatabase).
	ctx, cancel := context.WithTimeout(context.Background(), testdatabase.FromScratchBudget)
	t.Cleanup(cancel)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var entropy [8]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		t.Fatal(err)
	}
	schema := "migration_runner_" + hex.EncodeToString(entropy[:])
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		if _, err := admin.Exec(cleanup, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Error(err)
		}
		admin.Close(cleanup)
	})
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.ConnConfig.RuntimeParams["application_name"] = schema
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "7s"
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{pool: pool}
	t.Cleanup(store.Close)
	return store, ctx
}

func migrationWaitForLock(t *testing.T, ctx context.Context, conn *pgxpool.Conn, key int64) {
	t.Helper()
	for {
		var waiting bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks l JOIN pg_stat_activity a ON a.pid=l.pid WHERE l.locktype='advisory' AND l.classid=0 AND l.objid=$1::oid AND NOT l.granted AND a.application_name=current_setting('application_name'))`, key).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("expected advisory waiter not observed")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestMigrationRunnerCoordinatesAcrossCommitsAndReleasesCancellation(t *testing.T) {
	const barrier int64 = 714662109
	for _, cancelHeld := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelHeld), func(t *testing.T) {
			s, ctx := migrationEmptyStore(t)
			if _, err := s.pool.Exec(ctx, `CREATE TABLE gateway_schema_migrations(version INTEGER PRIMARY KEY,applied_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE FUNCTION gateway_fixture_migration_barrier() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.version=2 THEN PERFORM pg_advisory_xact_lock(714662109); END IF; RETURN NEW; END $$;
CREATE TRIGGER gateway_fixture_migration_barrier BEFORE INSERT ON gateway_schema_migrations FOR EACH ROW EXECUTE FUNCTION gateway_fixture_migration_barrier()`); err != nil {
				t.Fatal(err)
			}
			blocker, err := s.pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Release()
			if _, err := blocker.Exec(ctx, `SELECT pg_advisory_lock($1)`, barrier); err != nil {
				t.Fatal(err)
			}
			defer blocker.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, barrier)
			run, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.migrate(run) }()
			migrationWaitForLock(t, ctx, blocker, barrier)
			var prefix, sessionHeld bool
			if err := blocker.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=1) AND NOT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=2),
EXISTS(SELECT 1 FROM pg_locks held JOIN pg_locks waiting ON waiting.pid=held.pid WHERE held.locktype='advisory' AND held.objid=$1::oid AND held.granted AND waiting.objid=$2::oid AND NOT waiting.granted)`, migrationLockID, barrier).Scan(&prefix, &sessionHeld); err != nil || !prefix || !sessionHeld {
				t.Fatalf("committed prefix/session coordination %t/%t %v", prefix, sessionHeld, err)
			}
			var secondDone chan error
			if cancelHeld {
				cancel()
			} else {
				cfg := s.pool.Config()
				secondPool, err := pgxpool.NewWithConfig(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer secondPool.Close()
				second := &Store{pool: secondPool}
				secondDone = make(chan error, 1)
				go func() { secondDone <- second.migrate(ctx) }()
				migrationWaitForLock(t, ctx, blocker, migrationLockID)
				select {
				case err := <-secondDone:
					t.Fatalf("second replica entered before first released session lock: %v", err)
				default:
				}
				if _, err := blocker.Exec(ctx, `SELECT pg_advisory_unlock($1)`, barrier); err != nil {
					t.Fatal(err)
				}
			}
			err = <-done
			if cancelHeld {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("held cancellation: %v", err)
				}
				if _, err := blocker.Exec(ctx, `SELECT pg_advisory_unlock($1)`, barrier); err != nil {
					t.Fatal(err)
				}
				if err := s.migrate(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if err := <-secondDone; err != nil {
					t.Fatal(err)
				}
			}
			// Other packages correctly migrate against this same database-wide
			// key. Observe only this fixture's sessions, allowing PostgreSQL to
			// process the closed socket instead of assuming immediate removal.
			for {
				var held bool
				if err := blocker.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks l JOIN pg_stat_activity a ON a.pid=l.pid WHERE l.locktype='advisory' AND l.classid=0 AND l.objid=$1::oid AND a.application_name=current_setting('application_name'))`, migrationLockID).Scan(&held); err != nil {
					t.Fatal(err)
				}
				if !held {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("owned migration session lock leaked")
				case <-time.After(5 * time.Millisecond):
				}
			}
			// An unrelated owner can hold the key without becoming a leak of
			// this fixture. Blocking acquisition also proves eventual release.
			foreign, err := pgx.Connect(ctx, os.Getenv("GATEWAY_TEST_DATABASE_URL"))
			if err != nil {
				t.Fatal(err)
			}
			defer foreign.Close(context.Background())
			if _, err := foreign.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockID); err != nil {
				t.Fatal(err)
			}
			var ownHeld, globallyAvailable bool
			if err := blocker.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks l JOIN pg_stat_activity a ON a.pid=l.pid WHERE l.locktype='advisory' AND l.classid=0 AND l.objid=$1::oid AND a.application_name=current_setting('application_name')), pg_try_advisory_lock($1::bigint)`, migrationLockID).Scan(&ownHeld, &globallyAvailable); err != nil || ownHeld || globallyAvailable {
				t.Fatalf("release ownership control: own=%t available=%t err=%v", ownHeld, globallyAvailable, err)
			}
			if _, err := foreign.Exec(ctx, `SELECT pg_advisory_unlock($1)`, migrationLockID); err != nil {
				t.Fatal(err)
			}
			history := pendingMigrationHistory(t, ctx, s)
			if len(history) != len(schemaMigrations()) {
				t.Fatalf("canonical history count%d", len(history))
			}
			if _, ok := history[89]; ok {
				t.Fatal("historical gap manufactured")
			}
			var timeout string
			if err := s.pool.QueryRow(ctx, `SHOW statement_timeout`).Scan(&timeout); err != nil || timeout != "7s" {
				t.Fatalf("pool statement policy changed: %s %v", timeout, err)
			}
		})
	}
}

func TestMigrationRunnerWaitsForOldTransactionLockAndCancels(t *testing.T) {
	s, ctx := migrationEmptyStore(t)
	blocker, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Release()
	tx, err := blocker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLockID); err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- s.migrate(run) }()
	migrationWaitForLock(t, ctx, blocker, migrationLockID)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("old-lock wait cancellation: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	blocker.Release()
	// Cancellation of the waiter neither steals an old replica's lock nor
	// leaves a session that blocks the next startup.
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationRunnerFreshReplicasProduceSameCatalog(t *testing.T) {
	s, ctx := migrationEmptyStore(t)
	cfg := s.pool.Config()
	otherPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer otherPool.Close()
	other := &Store{pool: otherPool}
	var wg sync.WaitGroup
	errors := make(chan error, 2)
	for _, store := range []*Store{s, other} {
		wg.Add(1)
		go func(s *Store) { defer wg.Done(); errors <- s.migrate(ctx) }(store)
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	before := pendingMigrationHistory(t, ctx, s)
	if len(before) != len(schemaMigrations()) {
		t.Fatal("fresh concurrent migration count")
	}
	if err := other.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(before) != fmt.Sprint(pendingMigrationHistory(t, ctx, s)) {
		t.Fatal("replica reopen changed timestamps")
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

func TestMigrationRunnerFreshAndControlledUpgradeCatalogEquivalent(t *testing.T) {
	fresh, ctx := inventoryTestStore(t)
	expected := migrationCatalog(t, ctx, fresh)
	upgrade, otherctx := pendingMigrationsBaselineFixture(t)
	before := pendingMigrationHistory(t, otherctx, upgrade)
	if err := upgrade.migrate(otherctx); err != nil {
		t.Fatal(err)
	}
	pendingMigrationPreserved(t, otherctx, upgrade, before)
	if actual := migrationCatalog(t, otherctx, upgrade); actual != expected {
		t.Fatal("fresh/controlled-upgrade semantic catalog differs")
	}
}

// TestEveryMigrationStepIsANoOpTheSecondTime applies every step again,
// through the runner's own transaction (applyMigrationWith: statement and
// lock timeouts, history check), to a database that already has it and holds
// data: the runner must see the step recorded and not run its body, whether
// or not the body would guard itself. Then the whole runner, run again,
// applies nothing and leaves the catalog and the history as they were.
func TestEveryMigrationStepIsANoOpTheSecondTime(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if err := s.Record(ctx, UsageEvent{At: time.Now().UTC(), RequestID: "second-run", Principal: "p", Team: "platform", Operation: "chat", Model: "m", Provider: "a", Status: 200}); err != nil {
		t.Fatal(err)
	}
	catalog := migrationCatalog(t, ctx, s)
	history := pendingMigrationHistory(t, ctx, s)
	acquired, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer acquired.Release()
	wait := s.migrationLocks.normalized().Wait
	for _, step := range schemaMigrations() {
		ran := false
		again := schemaMigration{version: step.version, apply: func(ctx context.Context, tx pgx.Tx) error {
			ran = true
			return step.apply(ctx, tx)
		}}
		if err := applyMigrationWith(ctx, acquired.Conn(), again, wait); !errors.Is(err, errMigrationRecorded) || ran {
			t.Errorf("migration %d applied a second time: body ran %v, error %v", step.version, ran, err)
		}
	}
	s.boot = Boot{}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if len(s.boot.Applied) != 0 {
		t.Fatalf("the runner run a second time applied %d steps", len(s.boot.Applied))
	}
	if migrationCatalog(t, ctx, s) != catalog || fmt.Sprint(pendingMigrationHistory(t, ctx, s)) != fmt.Sprint(history) {
		t.Fatal("a second run changed the catalog or the history")
	}
}

// TestValuationChecksAddedWithoutScanAndValidatedApart: migration 405 adds
// its two checks NOT VALID, which reads no row of gateway_usage_valuations
// under the ALTER TABLE lock, and 415 validates them under SHARE UPDATE
// EXCLUSIVE, which lets writes go on. A database that applied 405 when it
// added them valid is left as it is: 405 is not applied again, 415
// validates checks that are already valid, and its catalog equals a fresh
// one. The oracles are PostgreSQL's: the transaction's scan counter and
// the locks it holds.
func TestValuationChecksAddedWithoutScanAndValidatedApart(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	fresh := migrationCatalog(t, ctx, s)
	var invalid int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE conrelid='gateway_usage_valuations'::regclass AND conname IN ('gateway_usage_valuations_state_check','gateway_usage_valuations_list_price_usd_check') AND NOT convalidated`).Scan(&invalid); err != nil || invalid != 0 {
		t.Fatalf("after 415, %d of the two checks are not validated (%v)", invalid, err)
	}
	// What each form costs, measured in a transaction that is rolled back.
	scans := func(sql string) (seqScans int64, locks []string) {
		t.Helper()
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `ALTER TABLE gateway_usage_valuations DROP CONSTRAINT gateway_usage_valuations_state_check`); err != nil {
			t.Fatal(err)
		}
		var before int64
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT seq_scan FROM pg_stat_xact_user_tables WHERE relid='gateway_usage_valuations'::regclass),0)`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
		var after int64
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT seq_scan FROM pg_stat_xact_user_tables WHERE relid='gateway_usage_valuations'::regclass),0)`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, `SELECT mode FROM pg_locks WHERE relation='gateway_usage_valuations'::regclass AND pid=pg_backend_pid() ORDER BY mode`)
		if err != nil {
			t.Fatal(err)
		}
		modes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return after - before, modes
	}
	const check = `ALTER TABLE gateway_usage_valuations ADD CONSTRAINT gateway_usage_valuations_state_check CHECK(state IN ('known','partial','unknown','covered'))`
	if n, _ := scans(check); n != 1 {
		t.Fatalf("a check added valid scanned the table %d times; the oracle does not see the scan", n)
	}
	if n, _ := scans(check + ` NOT VALID`); n != 0 {
		t.Fatalf("a check added NOT VALID scanned the table %d times", n)
	}
	// VALIDATE alone, without the DROP above, holds no lock that stops writes.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE gateway_usage_valuations VALIDATE CONSTRAINT gateway_usage_valuations_state_check`); err != nil {
		t.Fatal(err)
	}
	var blocking int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE relation='gateway_usage_valuations'::regclass AND pid=pg_backend_pid() AND mode IN ('ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock')`).Scan(&blocking); err != nil || blocking != 0 {
		t.Fatalf("VALIDATE CONSTRAINT holds %d write-blocking locks (%v)", blocking, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// A database that applied 405 as it was before: both checks valid,
	// 415 not recorded yet.
	if _, err := s.pool.Exec(ctx, `ALTER TABLE gateway_usage_valuations DROP CONSTRAINT gateway_usage_valuations_state_check, DROP CONSTRAINT gateway_usage_valuations_list_price_usd_check;
`+check+`;
ALTER TABLE gateway_usage_valuations ADD CONSTRAINT gateway_usage_valuations_list_price_usd_check CHECK(list_price_usd IS NULL OR (state='covered' AND list_price_usd>=0));
DELETE FROM gateway_schema_migrations WHERE version=415`); err != nil {
		t.Fatal(err)
	}
	s.boot = Boot{}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(s.boot.Applied); len(s.boot.Applied) != 1 || s.boot.Applied[0].Version != 415 {
		t.Fatalf("the upgrade applied %s, want only 415", got)
	}
	if migrationCatalog(t, ctx, s) != fresh {
		t.Fatal("a database that applied the earlier 405 differs from a fresh one after 415")
	}
}
