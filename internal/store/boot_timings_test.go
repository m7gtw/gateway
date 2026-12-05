package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The startup log reports what opening the database took: the applied steps
// in order, the schema before and after, and nothing applied on a reopen.
func TestOpenConfiguredReportsBootTimings(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for isolated PostgreSQL integration")
	}
	steps := schemaMigrations()
	latest := steps[len(steps)-1].version
	opts := config.Storage{Database: config.DatabaseConfig{StartupTimeout: "5s", MigrationTimeout: "120s", TLS: config.DatabaseTLS{Mode: "disable"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	first, err := OpenConfigured(ctx, dsn, opts)
	if err != nil {
		t.Fatal(err)
	}
	boot := first.Boot()
	first.Close()
	if boot.Connect <= 0 || boot.SchemaTo != latest || boot.SchemaFrom > boot.SchemaTo {
		t.Fatalf("%+v", boot)
	}
	previous := boot.SchemaFrom
	var total time.Duration
	for _, step := range boot.Applied {
		if step.Version <= previous || step.Duration < 0 {
			t.Fatalf("applied out of order: %+v", boot.Applied)
		}
		previous = step.Version
		total += step.Duration
	}
	if len(boot.Applied) > 0 && boot.Migrations < total {
		t.Fatalf("total %v below the steps %v", boot.Migrations, total)
	}
	again, err := OpenConfigured(ctx, dsn, opts)
	if err != nil {
		t.Fatal(err)
	}
	reopened := again.Boot()
	again.Close()
	if len(reopened.Applied) != 0 || reopened.SchemaFrom != latest || reopened.SchemaTo != latest {
		t.Fatalf("reopen applied or misreported: %+v", reopened)
	}
	if (*Store)(nil).Boot().SchemaTo != 0 {
		t.Fatal("nil store reported a boot")
	}
}
