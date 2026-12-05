package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
)

// The pool sent no statement_timeout or
// idle_in_transaction_session_timeout, so a query or transaction without a
// context deadline could hold a connection and its locks indefinitely.
func TestPostgresPoolSessionTimeoutDefaultsAndOverrides(t *testing.T) {
	disable := config.DatabaseTLS{Mode: "disable"}
	c, err := postgresPoolConfig("postgres://test@db.example.test/db", config.Storage{Database: config.DatabaseConfig{TLS: disable}})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ConnConfig.RuntimeParams; got["statement_timeout"] != "60000" || got["idle_in_transaction_session_timeout"] != "60000" {
		t.Fatal("default session timeouts", got)
	}
	c, err = postgresPoolConfig("postgres://test@db.example.test/db", config.Storage{Database: config.DatabaseConfig{StatementTimeout: "250ms", IdleInTransactionTimeout: "0", TLS: disable}})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ConnConfig.RuntimeParams; got["statement_timeout"] != "250" || got["idle_in_transaction_session_timeout"] != "0" {
		t.Fatal("configured session timeouts", got)
	}
	// A value the DSN sets explicitly is the operator's and is kept.
	c, err = postgresPoolConfig("postgres://test@db.example.test/db?statement_timeout=5000", config.Storage{Database: config.DatabaseConfig{TLS: disable}})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ConnConfig.RuntimeParams["statement_timeout"]; got != "5000" {
		t.Fatal("DSN statement_timeout overridden", got)
	}
	for _, bad := range []string{"-1s", "25h", "500us", "soon"} {
		if (config.Storage{Database: config.DatabaseConfig{StatementTimeout: bad}}).Validate() == nil {
			t.Fatal("accepted statement_timeout", bad)
		}
		if (config.Storage{Database: config.DatabaseConfig{IdleInTransactionTimeout: bad}}).Validate() == nil {
			t.Fatal("accepted idle_in_transaction_timeout", bad)
		}
	}
}

func TestPostgresPoolSessionTimeoutsReal(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for isolated PostgreSQL integration")
	}
	settings, err := postgresPoolConfig(dsn, config.Storage{Database: config.DatabaseConfig{StatementTimeout: "150ms", IdleInTransactionTimeout: "300ms", TLS: config.DatabaseTLS{Mode: "disable"}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// A statement past the ceiling is cancelled by the server, without any
	// context deadline on the caller's side.
	var pgErr *pgconn.PgError
	if _, err = pool.Exec(context.Background(), `SELECT pg_sleep(1)`); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatal("statement_timeout not applied", err)
	}
	// A caller that owns a longer deadline lifts it for its transaction only.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = relaxStatementTimeout(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `SELECT pg_sleep(0.3)`); err != nil {
		t.Fatal("relaxed transaction still bounded", err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var setting string
	if err = pool.QueryRow(ctx, `SHOW statement_timeout`).Scan(&setting); err != nil || setting != "150ms" {
		t.Fatal("SET LOCAL leaked into the pooled session", setting, err)
	}
	// A transaction left idle loses its session, and with it its locks.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if _, err = tx.Exec(ctx, `SELECT 1`); err == nil {
		t.Fatal("idle transaction survived idle_in_transaction_session_timeout")
	}
	_ = tx.Rollback(ctx)
	if err = pool.QueryRow(ctx, `SELECT 1`).Scan(new(int)); err != nil {
		t.Fatal("pool did not recover after the idle session ended", err)
	}
}
