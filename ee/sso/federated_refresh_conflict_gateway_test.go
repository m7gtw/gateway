package sso

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// Every control refresh reconciles the federated
// sign-in state under the control row lock, at the version it read. A write
// committed on another replica in between used to make that refresh fail with
// "configuration version changed", so a replica losing a compare-and-set race
// answered 503 instead of 409. The refresh keeps the snapshot it read, and the
// next one reconciles the committed version.
func TestRefreshToleratesConcurrentCommitDuringFederatedReconcilePostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, _ := adminFixture(t)
	t.Setenv("FEDERATED_REFRESH_DB", url)
	gatewaytest.Base(s).Storage.DatabaseURLEnv = "FEDERATED_REFRESH_DB"
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	initial := gatewaytest.Version(s)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	hold, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	if _, err = hold.Exec(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.RefreshControl(ctx) }()
	observer, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	// Commit the other writer only once the refresh waits for its lock, so
	// the refresh read the version before the commit and reconciles after it.
	for {
		var blocked bool
		if err = observer.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, int32(conn.PgConn().PID())).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err = <-done:
			t.Fatal("refresh did not wait for the control row lock", err)
		default:
		}
		if ctx.Err() != nil {
			t.Fatal("refresh never reached the control row lock", ctx.Err())
		}
		runtime.Gosched()
	}
	if _, err = hold.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, initial+1); err != nil {
		t.Fatal(err)
	}
	if err = hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal("a concurrent commit failed the refresh", err)
	}
	if gatewaytest.Version(s) != initial {
		t.Fatal("the refresh published a version it never read", gatewaytest.Version(s))
	}
	// The next refresh reads and reconciles the committed version: the
	// federated authority is current there.
	if err = s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if gatewaytest.Version(s) != initial+1 {
		t.Fatal("committed version not published", gatewaytest.Version(s))
	}
	if _, _, err = moduleOf(s).federatedMFAControl(ctx, "oidc"); err != nil {
		t.Fatal("federated authority not reconciled at the committed version", err)
	}
}
