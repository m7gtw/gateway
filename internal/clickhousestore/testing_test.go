package clickhousestore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"github.com/m7gtw/gateway/internal/testservices"
)

// TestMain migrates the package's template database before the first test
// and drops it after the last one (internal/testdatabase).
func TestMain(m *testing.M) {
	if databaseURL := os.Getenv("GATEWAY_TEST_DATABASE_URL"); databaseURL != "" {
		testdatabase.Prepare(databaseURL, migrateTestDatabase)
	}
	code := m.Run()
	testdatabase.DropTemplates()
	os.Exit(code)
}

// migrateTestDatabase migrates the template as a replica does at start,
// within testdatabase.FromScratchBudget, and closes its pool.
func migrateTestDatabase(ctx context.Context, databaseURL string) error {
	db, err := store.OpenConfigured(ctx, databaseURL, config.Storage{Database: config.DatabaseConfig{MigrationTimeout: testdatabase.FromScratchBudget.String()}})
	if err != nil {
		return err
	}
	db.Close()
	return nil
}

// fixture is one isolated PostgreSQL database and one ClickHouse database.
type fixture struct {
	pg   *store.Store
	sql  *pgx.Conn
	dsn  string
	ch   *Store
	conf config.AnalyticsStoreConfig
	ctx  context.Context
}

// newFixture needs a real PostgreSQL (GATEWAY_TEST_DATABASE_URL) and a real
// ClickHouse (GATEWAY_TEST_CLICKHOUSE_ADDRESS, with the user and password in
// GATEWAY_TEST_CLICKHOUSE_USER and GATEWAY_TEST_CLICKHOUSE_PASSWORD).
func newFixture(t *testing.T) *fixture {
	t.Helper()
	dsn := testservices.Database(t)
	// Inside the owned fixture a missing server fails the test.
	address := testservices.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	var random [6]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	name := "analytics_" + hex.EncodeToString(random[:])
	// A clone of the process's migrated template (internal/testdatabase),
	// as the gateway's tests do: each test migrating a fresh schema from
	// version 0 outran its budget once the gate ran this package beside the
	// gateway's parts (a migration once failed at step 297).
	scoped := testdatabase.Clone(t, dsn, migrateTestDatabase)
	pg, err := store.OpenConfigured(ctx, scoped, config.Storage{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	sql, err := pgx.Connect(ctx, scoped)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sql.Close(context.Background()) })
	conf := config.AnalyticsStoreConfig{Engine: config.AnalyticsStoreEngineClickHouse, Addresses: []string{address}, Database: "default", UsernameEnv: "GATEWAY_TEST_CLICKHOUSE_USER", PasswordEnv: "GATEWAY_TEST_CLICKHOUSE_PASSWORD", TLS: config.AnalyticsStoreTLS{Mode: "disable"}}
	boot, err := Open(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err = boot.conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	boot.Close()
	conf.Database = name
	ch, err := Open(conf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := ch.conn.Exec(c, "DROP DATABASE "+name+" SYNC"); err != nil {
			t.Error(err)
		}
		ch.Close()
	})
	if err = ch.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	return &fixture{pg: pg, sql: sql, dsn: scoped, ch: ch, conf: conf, ctx: ctx}
}

func (f *fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.sql.Exec(f.ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

// pass runs passes until one is neither a setup step nor stopped at its bound.
//
// A pass that reports Waiting is a setup step too: the first copy does not
// start while a transaction older than the enable is open anywhere on the
// PostgreSQL server, and the snapshot horizon it tests is server-wide, so a
// transaction of another package's tests (or of anything else on the server)
// holds it back for as long as it runs. Returning there left the caller with
// an empty read store whenever the server was not idle. The wait ends when
// those transactions do; a test that holds one open itself asks for single
// passes with CopyAnalyticsPass instead.
func (f *fixture) pass(t *testing.T, sink store.AnalyticsSink, o store.AnalyticsCopyOptions) store.AnalyticsCopyPass {
	t.Helper()
	return drainPasses(t, func() (store.AnalyticsCopyPass, error) { return f.pg.CopyAnalyticsPass(f.ctx, sink, o) })
}

// spanPass is pass for the span copy, with the same wait for a Waiting pass.
func (f *fixture) spanPass(t *testing.T, sink store.SpanCopySink, o store.AnalyticsCopyOptions) store.AnalyticsCopyPass {
	t.Helper()
	return drainPasses(t, func() (store.AnalyticsCopyPass, error) { return f.pg.CopySpansPass(f.ctx, sink, o) })
}

func drainPasses(t *testing.T, next func() (store.AnalyticsCopyPass, error)) store.AnalyticsCopyPass {
	t.Helper()
	var total store.AnalyticsCopyPass
	deadline := time.Now().Add(settleWait)
	for steps := 0; steps < 50; {
		p, err := next()
		if err != nil {
			t.Fatal(err)
		}
		if p.Waiting {
			if time.Now().After(deadline) {
				t.Fatal("the first copy still waits for a transaction older than its enable")
			}
			time.Sleep(settlePoll)
			continue
		}
		steps++
		total.Copied += p.Copied
		total.Changed += p.Changed
		total.Enabled = total.Enabled || p.Enabled
		total.Truncated = total.Truncated || p.Truncated
		total.Cursor = p.Cursor
		if !p.More {
			return total
		}
	}
	t.Fatal("copy did not drain")
	return total
}

// settleWait bounds a wait for the server's snapshot horizon to pass a
// transaction ID; settlePoll is the pause between two looks.
const (
	settleWait = 30 * time.Second
	settlePoll = 5 * time.Millisecond
)

// gapsClosed runs passes until no gap range is open. A range closes once
// the server-wide snapshot horizon passed the pass that recorded it and it
// is older than GapSettle, so the number of passes that takes depends on
// what else runs on the server, not on a fixed sleep.
func (f *fixture) gapsClosed(t *testing.T, sink store.AnalyticsSink, o store.AnalyticsCopyOptions) {
	t.Helper()
	for deadline := time.Now().Add(settleWait); ; time.Sleep(settlePoll) {
		f.pass(t, sink, o)
		s, err := f.pg.AnalyticsCopyStatus(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if s.OpenGaps == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("settled gap still open: %+v", s)
		}
	}
}

func (f *fixture) chIDs(t *testing.T) []int64 {
	t.Helper()
	rows, err := f.ch.conn.Query(f.ctx, `SELECT id FROM `+f.ch.qualified()+` ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func (f *fixture) pgIDs(t *testing.T) []int64 {
	t.Helper()
	rows, err := f.sql.Query(f.ctx, `SELECT id FROM gateway_usage_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// conn opens another session on the fixture schema.
func (f *fixture) conn(t *testing.T) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(f.ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}
