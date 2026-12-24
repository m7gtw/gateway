package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
)

// bootEvent is the part of a JSON log line these tests read.
type bootEvent struct {
	Message           string                     `json:"msg"`
	Stage             string                     `json:"stage"`
	Error             string                     `json:"error"`
	SchemaFrom        *int                       `json:"schema_from"`
	SchemaTo          *int                       `json:"schema_to"`
	Applied           *int                       `json:"migrations_applied"`
	MigrationsMS      *int64                     `json:"migrations_ms"`
	LockWaitMS        *int64                     `json:"migration_lock_wait_ms"`
	Mode              string                     `json:"migration_mode"`
	SchemaCurrent     *int                       `json:"schema_current"`
	SchemaRequired    *int                       `json:"schema_required"`
	Pending           *int                       `json:"migrations_pending"`
	UpToDate          *bool                      `json:"up_to_date"`
	FailedStep        *int                       `json:"failed_step"`
	SchemaReached     *int                       `json:"schema_reached"`
	PostgresSettings  config.PostgresBootSummary `json:"database_settings"`
	MigrationsVersion int                        `json:"version"`
}

func bootEvents(output []byte) map[string][]bootEvent {
	events := map[string][]bootEvent{}
	for _, line := range bytes.Split(output, []byte("\n")) {
		var e bootEvent
		if json.Unmarshal(line, &e) == nil && e.Message != "" {
			events[e.Message] = append(events[e.Message], e)
		}
	}
	return events
}

func TestMigrateArgumentsAccepted(t *testing.T) {
	if refuseArguments([]string{"migrate"}, &bytes.Buffer{}) || refuseArguments([]string{"migrate", "--check"}, &bytes.Buffer{}) {
		t.Fatal("migrate or migrate --check refused")
	}
}

// Without a database URL the command fails before connecting, naming the variable.
func TestMigrateRequiresTheDatabaseURL(t *testing.T) {
	t.Setenv("MIGRATE_ABSENT_DATABASE", "")
	path := lifecycleBootFixture(t, "storage: {database_url_env: MIGRATE_ABSENT_DATABASE}")
	for _, args := range [][]string{{"migrate"}, {"migrate", "--check"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, envOf(map[string]string{"GATEWAY_CONFIG": path}), &stdout, &stderr); code != 1 {
			t.Fatalf("%v: exit %d", args, code)
		}
		failed := bootEvents(stdout.Bytes())["migration_failed"]
		if len(failed) != 1 || !strings.Contains(failed[0].Error, "PostgreSQL is required: set MIGRATE_ABSENT_DATABASE") {
			t.Fatalf("%v: %q", args, stdout.String())
		}
	}
}

// An invalid override is a configuration error, caught by validate as well.
func TestAutoMigrateEnvironmentMustBeABoolean(t *testing.T) {
	path := lifecycleBootFixture(t, "")
	for _, value := range []string{"no", "0", "FALSE", " true"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"validate"}, envOf(map[string]string{"GATEWAY_CONFIG": path, config.AutoMigrateEnvironment: value}), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), config.AutoMigrateEnvironment+" must be true or false") {
			t.Fatalf("%q: exit %d %q", value, code, stderr.String())
		}
	}
	for _, value := range []string{"true", "false"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"validate"}, envOf(map[string]string{"GATEWAY_CONFIG": path, config.AutoMigrateEnvironment: value}), &stdout, &stderr); code != 0 {
			t.Fatalf("%q refused: %q", value, stderr.String())
		}
	}
}

// GATEWAY_DATABASE_MIGRATION_TIMEOUT is checked by validate, migrate and the
// server like the YAML field it replaces.
func TestMigrationTimeoutEnvironmentMustBeABoundedDuration(t *testing.T) {
	path := lifecycleBootFixture(t, "")
	for _, value := range []string{"180", "soon", "0s", "25h"} {
		for _, args := range [][]string{{"validate"}, {"migrate"}, nil} {
			var stdout, stderr bytes.Buffer
			env := envOf(map[string]string{"GATEWAY_CONFIG": path, config.MigrationTimeoutEnvironment: value})
			if code := run(args, env, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String()+stderr.String(), config.MigrationTimeoutEnvironment+" must be a duration from 1ms to 24h") {
				t.Fatalf("%v %q: exit %d %q %q", args, value, code, stdout.String(), stderr.String())
			}
		}
	}
	for _, value := range []string{"180s", "3m", "1ms", "24h"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"validate"}, envOf(map[string]string{"GATEWAY_CONFIG": path, config.MigrationTimeoutEnvironment: value}), &stdout, &stderr); code != 0 {
			t.Fatalf("%q refused: %q", value, stderr.String())
		}
	}
}

// The retired names are refused, not aliased: the variable
// GATEWAY_POSTGRES_AUTO_MIGRATE and the YAML block storage.postgres each stop
// validate, migrate and the server with a message naming the new name.
func TestRetiredDatabaseNamesAreRefusedWithTheNewName(t *testing.T) {
	path := lifecycleBootFixture(t, "storage: {database_url_env: OFFLINE_ABSENT_DATABASE}")
	for _, value := range []string{"true", "false"} {
		var stdout, stderr bytes.Buffer
		env := envOf(map[string]string{"GATEWAY_CONFIG": path, config.RetiredAutoMigrateEnvironment: value})
		if code := run([]string{"validate"}, env, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "GATEWAY_POSTGRES_AUTO_MIGRATE was renamed to GATEWAY_DATABASE_AUTO_MIGRATE") {
			t.Fatalf("validate %q: exit %d %q", value, code, stderr.String())
		}
		stdout.Reset()
		code := run([]string{"migrate"}, env, &stdout, &stderr)
		failed := bootEvents(stdout.Bytes())["migration_failed"]
		if code != 1 || len(failed) != 1 || !strings.Contains(failed[0].Error, "GATEWAY_DATABASE_AUTO_MIGRATE") {
			t.Fatalf("migrate %q: exit %d %q", value, code, stdout.String())
		}
	}
	old := lifecycleBootFixture(t, "storage: {database_url_env: OFFLINE_ABSENT_DATABASE, postgres: {max_connections: 4}}")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"validate"}, envOf(map[string]string{"GATEWAY_CONFIG": old}), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "storage.postgres was renamed to storage.database") {
		t.Fatalf("retired YAML: exit %d %q", code, stderr.String())
	}
}

// migrate and --check read the same override as the server and refuse a value
// the server would refuse, before connecting; empty means not set.
func TestMigrateValidatesTheAutoMigrateOverride(t *testing.T) {
	path := lifecycleBootFixture(t, "storage: {database_url_env: MIGRATE_ABSENT_DATABASE}")
	for _, args := range [][]string{{"migrate"}, {"migrate", "--check"}} {
		for _, value := range []string{"True", "no", "1"} {
			var stdout, stderr bytes.Buffer
			code := run(args, envOf(map[string]string{"GATEWAY_CONFIG": path, config.AutoMigrateEnvironment: value}), &stdout, &stderr)
			failed := bootEvents(stdout.Bytes())["migration_failed"]
			if code != 1 || len(failed) != 1 || !strings.Contains(failed[0].Error, config.AutoMigrateEnvironment+" must be true or false") {
				t.Fatalf("%v %q: exit %d %q", args, value, code, stdout.String())
			}
		}
	}
}

// A migrate that stops at a failing step has already logged every committed
// step, and its failure names the step and the version reached.
func TestMigrateLogsCommittedStepsBeforeAFailure(t *testing.T) {
	dsn := testservices.Database(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var random [8]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "migrate_failure_" + hex.EncodeToString(random[:])
	// Migration 93 creates this table: an existing one makes it fail after 92.
	if _, err = conn.Exec(ctx, `CREATE SCHEMA `+schema+`; CREATE TABLE `+schema+`.gateway_cost_adjustments_override(sentinel TEXT)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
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
	// Secrets are read from the process environment, as in production.
	t.Setenv("MIGRATE_FAILING_DATABASE", u.String())
	path := lifecycleBootFixture(t, "storage: {database_url_env: MIGRATE_FAILING_DATABASE, database: {tls: {mode: disable}}}")
	var stdout, stderr bytes.Buffer
	code := run([]string{"migrate"}, envOf(map[string]string{"GATEWAY_CONFIG": path, "MIGRATE_FAILING_DATABASE": u.String()}), &stdout, &stderr)
	events := bootEvents(stdout.Bytes())
	var recorded int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM `+schema+`.gateway_schema_migrations`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	applied := events["migration_applied"]
	if code != 1 || len(applied) == 0 || len(applied) != recorded || applied[len(applied)-1].MigrationsVersion != 92 || len(events["database_ready"]) != 0 {
		t.Fatalf("exit %d, %d steps logged, %d recorded", code, len(applied), recorded)
	}
	failed := events["migration_failed"]
	if len(failed) != 1 || failed[0].FailedStep == nil || *failed[0].FailedStep != 93 || failed[0].SchemaReached == nil || *failed[0].SchemaReached != 92 ||
		!strings.Contains(failed[0].Error, "at step 93") || !strings.Contains(failed[0].Error, "schema is at version 92") {
		t.Fatalf("failure %+v", failed)
	}
}

// migrationBootProcessHelper runs the real server path in a child process
// (TestMain; it sets process-wide GC and logging state). The parent holds the
// listen address, so a boot that gets that far ends at the listener with
// exit 1, which the helper prints before exiting 0 itself.
func migrationBootProcessHelper() {
	code := run(nil, os.Getenv, os.Stdout, os.Stderr)
	fmt.Printf("\n{\"msg\":\"helper_exit\",\"version\":%d}\n", code)
	os.Exit(0)
}

// `gateway migrate` applies everything on an empty database with the
// boot timing log and exits 0; --check reports 3 then 0; a server with
// auto_migrate false refuses the empty schema naming the command, and starts
// on the migrated one without applying anything. The environment override
// reaches the same decision and the console row reports its source.
func TestMigrateCommandAndManualBoot(t *testing.T) {
	dsn := testservices.Database(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var random [8]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "migrate_command_" + hex.EncodeToString(random[:])
	if _, err = conn.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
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
	t.Setenv("TEST_MIGRATE_DATABASE", u.String())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	fixture := func(postgres string) string {
		path := lifecycleBootFixture(t, "storage: {database_url_env: TEST_MIGRATE_DATABASE, database: {"+postgres+"tls: {mode: disable}}}")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Replace(string(raw), `listen: "127.0.0.1:0"`, fmt.Sprintf("listen: %q", listener.Addr().String()), 1)
		path = filepath.Join(t.TempDir(), "gateway.yaml")
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	manual, automatic := fixture("auto_migrate: false, "), fixture("")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	serve := func(path string, extra ...string) map[string][]bootEvent {
		t.Helper()
		child, stop := context.WithTimeout(ctx, time.Minute)
		defer stop()
		cmd := exec.CommandContext(child, executable, "-test.run=^$")
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "GATEWAY_CONFIG=") && !strings.HasPrefix(entry, config.AutoMigrateEnvironment+"=") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		cmd.Env = append(cmd.Env, append([]string{"GATEWAY_MIGRATE_BOOT_HELPER=1", "GATEWAY_CONFIG=" + path}, extra...)...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal("boot helper process failed; raw output suppressed")
		}
		events := bootEvents(output)
		if len(events["helper_exit"]) != 1 || events["helper_exit"][0].MigrationsVersion != 1 {
			t.Fatal("server did not end with exit 1")
		}
		return events
	}
	command := func(args ...string) (int, map[string][]bootEvent) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(args, envOf(map[string]string{"GATEWAY_CONFIG": manual, "TEST_MIGRATE_DATABASE": u.String()}), &stdout, &stderr)
		return code, bootEvents(stdout.Bytes())
	}
	refused := func(events map[string][]bootEvent, current int) {
		t.Helper()
		failed := events["startup_failed"]
		if len(failed) != 1 || failed[0].Stage != "database schema out of date" || len(events["database_ready"]) != 0 || len(events["gateway starting"]) != 0 {
			t.Fatal("schema behind was not refused before the listener")
		}
		for _, want := range []string{"`gateway migrate`", fmt.Sprintf("version %d but", current), "requires version"} {
			if !strings.Contains(failed[0].Error, want) {
				t.Fatalf("refusal %q lacks %q", failed[0].Error, want)
			}
		}
	}

	refused(serve(manual), 0)
	refused(serve(automatic, config.AutoMigrateEnvironment+"=false"), 0)

	code, events := command("migrate", "--check")
	status := events["schema_status"]
	if code != migrateExitPending || len(status) != 1 || status[0].SchemaCurrent == nil || status[0].Pending == nil || status[0].SchemaRequired == nil || status[0].UpToDate == nil ||
		*status[0].SchemaCurrent != 0 || *status[0].Pending == 0 || *status[0].UpToDate {
		t.Fatalf("check before migrating: exit %d %+v", code, status)
	}
	pending, required := *status[0].Pending, *status[0].SchemaRequired

	code, events = command("migrate")
	ready := events["database_ready"]
	if code != 0 || len(ready) != 1 || len(events["migration_applied"]) != pending || len(events["gateway starting"]) != 0 {
		t.Fatalf("migrate: exit %d, %d steps logged", code, len(events["migration_applied"]))
	}
	if r := ready[0]; r.SchemaFrom == nil || r.SchemaTo == nil || r.Applied == nil || *r.SchemaFrom != 0 || *r.SchemaTo != required || *r.Applied != pending || r.Mode != "apply" || r.LockWaitMS == nil || r.MigrationsMS == nil {
		t.Fatalf("migrate database_ready %+v", r)
	}
	if code, events = command("migrate", "--check"); code != 0 || len(events["schema_status"]) != 1 || events["schema_status"][0].UpToDate == nil || !*events["schema_status"][0].UpToDate {
		t.Fatalf("check after migrating: exit %d", code)
	}
	if code, events = command("migrate"); code != 0 || len(events["database_ready"]) != 1 || events["database_ready"][0].Applied == nil || *events["database_ready"][0].Applied != 0 {
		t.Fatalf("second migrate: exit %d", code)
	}

	for name, run := range map[string]func() map[string][]bootEvent{
		"yaml":        func() map[string][]bootEvent { return serve(manual) },
		"environment": func() map[string][]bootEvent { return serve(automatic, config.AutoMigrateEnvironment+"=false") },
	} {
		events := run()
		ready := events["database_ready"]
		if len(ready) != 1 || ready[0].Mode != "verify" || ready[0].Applied == nil || ready[0].SchemaFrom == nil || ready[0].SchemaTo == nil ||
			*ready[0].Applied != 0 || *ready[0].SchemaFrom != required || *ready[0].SchemaTo != required || len(events["gateway starting"]) != 1 {
			t.Fatalf("%s: manual boot did not start on the current schema", name)
		}
		applied := events["config_applied"]
		if len(applied) != 1 || len(applied[0].PostgresSettings.Configured) != 12 {
			t.Fatalf("%s: postgres settings missing", name)
		}
		row := applied[0].PostgresSettings.Configured[10]
		if row.Key != "storage.database.auto_migrate" || row.Default != "true" || row.Value == nil || *row.Value != "false" || row.Source == nil || *row.Source != name {
			t.Fatalf("%s: auto_migrate row %+v", name, row)
		}
	}
	// The default still migrates at boot: nothing is pending, so it applies none.
	events = serve(automatic)
	if ready := events["database_ready"]; len(ready) != 1 || ready[0].Mode != "apply" || ready[0].Applied == nil || *ready[0].Applied != 0 {
		t.Fatal("default boot changed")
	}
}
