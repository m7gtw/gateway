package gatewaytest

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The database step bounds (storage.database.admin_timeout,
// background_timeout, admission_timeout) replaced fixed per-step bounds. A
// step's regression holds what it reads longer than its old fixed bound
// and proves it still completes within the fixture's generous configured
// one (AdmissionTimeout): it failed before, it passes after.

// HoldTables locks tables of the ownership fixture's database (ACCESS
// EXCLUSIVE, so reads wait too) for d and returns once they are locked;
// the returned channel closes when they are released. A test waits on it
// before it ends, so the lock never outlives the test's database.
func HoldTables(t *testing.T, d time.Duration, tables ...string) <-chan struct{} {
	t.Helper()
	return HoldWith(t, d, `LOCK TABLE `+strings.Join(tables, ", ")+` IN ACCESS EXCLUSIVE MODE`)
}

// HoldWith runs statement in a transaction of its own on the ownership
// fixture's database (a lock, a row locked FOR UPDATE) and keeps that
// transaction open for d, as HoldTables does.
func HoldWith(t *testing.T, d time.Duration, statement string, args ...any) <-chan struct{} {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(context.Background())
	if err != nil {
		conn.Close(context.Background())
		t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), statement, args...); err != nil {
		conn.Close(context.Background())
		t.Fatal(err)
	}
	released := make(chan struct{})
	time.AfterFunc(d, func() {
		_ = tx.Rollback(context.Background())
		conn.Close(context.Background())
		close(released)
	})
	return released
}
