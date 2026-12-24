package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"github.com/m7gtw/gateway/internal/testservices"
)

// TestMain drops the package's template database after the run.
func TestMain(m *testing.M) {
	// The template is migrated before any test starts its own clock.
	if dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL"); dsn != "" {
		testdatabase.Prepare(dsn, migrateTestDatabase)
	}
	code := m.Run()
	testdatabase.DropTemplates()
	os.Exit(code)
}

// inventoryTestStore opens a store on a database of the test's own,
// cloned from the package's migrated template (internal/testdatabase).
func inventoryTestStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	dsn := testservices.Database(t)
	clone := testdatabase.Clone(t, dsn, migrateTestDatabase)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cfg, err := pgxpool.ParseConfig(clone)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{pool: pool}
	t.Cleanup(s.Close)
	// Already at the current version: verifies and returns.
	if err = s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

// migrateTestDatabase migrates the package's template from version 0
// within testdatabase.FromScratchBudget, and closes its pool.
func migrateTestDatabase(ctx context.Context, databaseURL string) error {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	return (&Store{pool: pool}).migrate(ctx)
}

// validatorStore opens a migrated clone through OpenConfigured, the way the
// gateway opens its pool.
func validatorStore(t *testing.T) *Store {
	t.Helper()
	databaseURL := testservices.Database(t)
	// A database of the test's own, cloned from the migrated template.
	clone := testdatabase.Clone(t, databaseURL, migrateTestDatabase)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := OpenConfigured(ctx, clone, config.Storage{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}
