package gatewaytest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testdatabase"
)

// IsolatedPostgresStore opens a store on a database of the test's own,
// cloned from the test process's migrated template (internal/testdatabase): no test
// migrates from version 0, so the budget below is for opening only.
func IsolatedPostgresStore(t testing.TB) (*store.Store, string) {
	t.Helper()
	databaseURL := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for PostgreSQL integration")
	}
	testDatabaseURL := testdatabase.Clone(t, databaseURL, MigrateTestDatabase)
	ctx, cancel := context.WithTimeout(context.Background(), openBudget)
	defer cancel()
	db, err := OpenTestStore(ctx, testDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, testDatabaseURL
}

// MigrateTestDatabase migrates the template the way a replica does at
// start, within testdatabase.FromScratchBudget (the store's own migration_timeout
// would otherwise cap it at a minute), and closes its pool.
func MigrateTestDatabase(ctx context.Context, databaseURL string) error {
	db, err := store.OpenConfigured(ctx, databaseURL, config.Storage{Database: config.DatabaseConfig{MigrationTimeout: testdatabase.FromScratchBudget.String()}})
	if err != nil {
		return err
	}
	db.Close()
	return nil
}

// openBudget bounds opening a test store, its startup_timeout included. It
// is a hang detector: the shipped 10 s startup bound is a production
// budget, and with parallel suites on one server a clone's first
// connection and ping outlasted it.
const openBudget = time.Minute

// OpenTestStore opens another pool on a test database with the default
// storage settings, as a second replica would, except the bounds a loaded
// test machine outlasts: opening (openBudget), and opening or
// waiting for a connection during a request (connect_timeout and
// acquire_timeout, shipped 5 s and 2 s), which would otherwise cut a
// request's database step below the fixtures' AdmissionTimeout.
func OpenTestStore(ctx context.Context, databaseURL string) (*store.Store, error) {
	return store.OpenConfigured(ctx, databaseURL, config.Storage{Database: config.DatabaseConfig{StartupTimeout: openBudget.String(), ConnectTimeout: AdmissionTimeout, AcquireTimeout: AdmissionTimeout}})
}

// Main runs a package's tests: the template database is migrated before
// any test starts its own clock and dropped after the last one
// (internal/testdatabase). A package whose tests use IsolatedPostgresStore
// calls it from TestMain.
func Main(m *testing.M) {
	if databaseURL := os.Getenv("GATEWAY_TEST_DATABASE_URL"); databaseURL != "" {
		testdatabase.Prepare(databaseURL, MigrateTestDatabase)
	}
	code := m.Run()
	testdatabase.DropTemplates()
	os.Exit(code)
}
