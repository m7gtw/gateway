package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
)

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

func manualMigrations(timeout string) config.Storage {
	off := false
	return config.Storage{Database: config.DatabaseConfig{StartupTimeout: "5s", MigrationTimeout: timeout, TLS: config.DatabaseTLS{Mode: "disable"}, AutoMigrate: &off}}
}

func historyExists(t *testing.T, ctx context.Context, conn *pgx.Conn, schema string) bool {
	t.Helper()
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+".gateway_schema_migrations").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

// With auto_migrate false a serving process never changes the schema.
// It refuses an empty or lagging database with the versions and the command,
// starts on a current one, and `gateway migrate` (MigrateConfigured) applies
// the pending steps whatever auto_migrate says.
func TestManualMigrationsRefuseBehindAndStartCurrent(t *testing.T) {
	dsn, conn, schema := emptySchemaDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	steps := schemaMigrations()
	latest := steps[len(steps)-1].version
	storage := manualMigrations("120s")

	status, err := CheckConfigured(ctx, dsn, storage)
	if err != nil || status.Current != 0 || status.Required != latest || len(status.Pending) != len(steps) || status.UpToDate() {
		t.Fatalf("empty database status %+v, %v", status, err)
	}
	_, err = OpenConfigured(ctx, dsn, storage)
	var behind *SchemaBehindError
	if !errors.As(err, &behind) || behind.Current != 0 || behind.Required != latest || behind.Pending != len(steps) {
		t.Fatalf("empty database was not refused as behind: %v", err)
	}
	for _, want := range []string{"gateway migrate", "version 0", "requires version", "auto_migrate is false"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q lacks %q", err, want)
		}
	}
	if historyExists(t, ctx, conn, schema) {
		t.Fatal("a check or a refused boot created the history table")
	}

	migrated, err := MigrateConfigured(ctx, dsn, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	boot := migrated.Boot()
	migrated.Close()
	if boot.Mode != "apply" || len(boot.Applied) != len(steps) || boot.SchemaFrom != 0 || boot.SchemaTo != latest {
		t.Fatalf("migrate applied %+v", boot)
	}

	status, err = CheckConfigured(ctx, dsn, storage)
	if err != nil || !status.UpToDate() || status.Current != latest {
		t.Fatalf("migrated status %+v, %v", status, err)
	}
	current, err := OpenConfigured(ctx, dsn, storage)
	if err != nil {
		t.Fatal("current schema refused", err)
	}
	boot = current.Boot()
	facts, known := current.PoolSettingsObservation()
	current.Close()
	if boot.Mode != "verify" || len(boot.Applied) != 0 || boot.SchemaFrom != latest || boot.SchemaTo != latest || boot.LockWait != 0 {
		t.Fatalf("verified boot %+v", boot)
	}
	if !known || facts.AutoMigrate {
		t.Fatal("opened store does not report auto_migrate false")
	}

	// One release behind: the newest marker is missing. The refusal names the
	// versions, and the history is left exactly as it was.
	if _, err := conn.Exec(ctx, `DELETE FROM `+schema+`.gateway_schema_migrations WHERE version=$1`, latest); err != nil {
		t.Fatal(err)
	}
	previous := steps[len(steps)-2].version
	_, err = OpenConfigured(ctx, dsn, storage)
	if !errors.As(err, &behind) || behind.Current != previous || behind.Required != latest || behind.Pending != 1 {
		t.Fatalf("lagging schema was not refused: %v", err)
	}
	status, err = CheckConfigured(ctx, dsn, storage)
	if err != nil || status.UpToDate() || len(status.Pending) != 1 || status.Pending[0] != latest {
		t.Fatalf("lagging status %+v, %v", status, err)
	}
	var recorded bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+schema+`.gateway_schema_migrations WHERE version=$1)`, latest).Scan(&recorded); err != nil || recorded {
		t.Fatal("verification changed the history", err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO `+schema+`.gateway_schema_migrations(version) VALUES($1)`, latest); err != nil {
		t.Fatal(err)
	}

	// A newer release's history keeps the existing refusal, in every mode,
	// now with a message that says what happened.
	future := futureMigrationVersion(steps)
	if _, err := conn.Exec(ctx, `INSERT INTO `+schema+`.gateway_schema_migrations(version) VALUES($1)`, future); err != nil {
		t.Fatal(err)
	}
	auto := storage
	auto.Database.AutoMigrate = nil
	var ahead *SchemaAheadError
	for name, open := range map[string]func() error{
		"verify":  func() error { _, err := OpenConfigured(ctx, dsn, storage); return err },
		"auto":    func() error { _, err := OpenConfigured(ctx, dsn, auto); return err },
		"migrate": func() error { _, err := MigrateConfigured(ctx, dsn, storage, nil); return err },
		"check":   func() error { _, err := CheckConfigured(ctx, dsn, storage); return err },
	} {
		err := open()
		if !errors.As(err, &ahead) || ahead.Version != future || ahead.Supported != latest || !strings.Contains(err.Error(), "newer than this binary") {
			t.Fatalf("%s accepted or misreported a newer schema: %v", name, err)
		}
	}
}

// The migration lock wait names its cause instead of a bare deadline, and
// still matches context.DeadlineExceeded for callers that test for it.
func TestMigrationLockTimeoutNamesTheLock(t *testing.T) {
	dsn, _, _ := emptySchemaDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	holder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(ctx)
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockID); err != nil {
		t.Fatal(err)
	}
	defer holder.Exec(ctx, `SELECT pg_advisory_unlock($1)`, migrationLockID)
	_, err = MigrateConfigured(ctx, dsn, manualMigrations("150ms"), nil)
	if !errors.Is(err, ErrMigrationLockTimeout) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "migration_timeout") {
		t.Fatalf("lock wait reported as %v", err)
	}
	if ctx.Err() != nil {
		t.Fatal("the bounded wait consumed the caller deadline")
	}
}

// A replica that boots while another one migrates waits for the migration
// lock within migration_timeout, even when its sessions carry a short
// lock_timeout (from the URL here; the application pool's policy in a
// deployment): before, the wait failed with SQLSTATE 55P03 after that
// lock_timeout and the replica restarted in a loop for the whole migration.
func TestMigrationLockWaitIgnoresTheSessionLockTimeoutPostgres(t *testing.T) {
	clone := testdatabase.Clone(t, testservices.Database(t), migrateTestDatabase)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	holder, err := pgx.Connect(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	if _, err = holder.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockID); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(clone)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("lock_timeout", "100")
	u.RawQuery = q.Encode()
	storage := manualMigrations("30s")
	storage.Database.AutoMigrate = nil
	done := make(chan error, 1)
	go func() {
		s, err := OpenConfigured(ctx, u.String(), storage)
		if err == nil {
			s.Close()
		}
		done <- err
	}()
	// Released only once the booting replica has been waiting for it for
	// several times the session's lock_timeout.
	for waited := false; !waited; {
		select {
		case err := <-done:
			t.Fatalf("the boot did not wait for the migration lock: %v", err)
		case <-ctx.Done():
			t.Fatal("the boot never waited for the migration lock")
		case <-time.After(20 * time.Millisecond):
		}
		if err = holder.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND objid=$1::bigint::oid AND database=(SELECT oid FROM pg_database WHERE datname=current_database()) AND clock_timestamp()-waitstart > interval '500 milliseconds')`, migrationLockID).Scan(&waited); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = holder.Exec(ctx, `SELECT pg_advisory_unlock($1)`, migrationLockID); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal("the boot after the lock was released", err)
	}
}

// A step that fails after others committed names itself and the version
// reached, and the progress callback has already heard every committed step.
func TestMigrateReportsCommittedStepsAndTheFailedOne(t *testing.T) {
	dsn, conn, schema := emptySchemaDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// Migration 93 creates this table: an existing one makes it fail after 92.
	if _, err := conn.Exec(ctx, `CREATE TABLE `+schema+`.gateway_cost_adjustments_override(sentinel TEXT)`); err != nil {
		t.Fatal(err)
	}
	var heard []AppliedMigration
	_, err := MigrateConfigured(ctx, dsn, manualMigrations("120s"), func(step AppliedMigration) { heard = append(heard, step) })
	var step *MigrationStepError
	if !errors.As(err, &step) || step.Version != 93 || step.Reached != 92 {
		t.Fatalf("failure reported as %v", err)
	}
	for _, want := range []string{"at step 93", "schema is at version 92", "SQLSTATE"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("%q lacks %q", err, want)
		}
	}
	if len(heard) == 0 || heard[len(heard)-1].Version != 92 {
		t.Fatalf("progress heard %d steps, last %+v", len(heard), heard)
	}
	var recorded int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM `+schema+`.gateway_schema_migrations`).Scan(&recorded); err != nil || recorded != len(heard) {
		t.Fatalf("progress %d steps, history %d rows, %v", len(heard), recorded, err)
	}
}

// An unreachable database fails the check with the connectivity hint, never a
// schema verdict.
func TestSchemaCheckUnreachableDatabase(t *testing.T) {
	storage := manualMigrations("1s")
	storage.Database.StartupTimeout = "300ms"
	_, err := CheckConfigured(context.Background(), "postgres://synthetic:synthetic@127.0.0.1:1/unused?sslmode=disable&connect_timeout=1", storage)
	var behind *SchemaBehindError
	if err == nil || errors.As(err, &behind) || !strings.Contains(err.Error(), "postgres startup") {
		t.Fatalf("unreachable database reported as %v", err)
	}
}
