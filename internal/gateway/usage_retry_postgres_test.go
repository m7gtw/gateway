package gateway

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestUsageWriteRetriedAfterSlowDatabasePostgres: a served request whose
// usage write outlasts its 1.5 s bound (the usage table locked for 2.5 s)
// is recorded once the database answers, exactly once. Before, the
// request answered 200 and its usage row was lost.
func TestUsageWriteRetriedAfterSlowDatabasePostgres(t *testing.T) {
	l := newTenantLab(t, (&recordingUpstream{}).serve(t))
	ctx := context.Background()
	lock, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(ctx)
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(2500 * time.Millisecond)
		_ = tx.Commit(ctx)
		close(released)
	}()
	if got := l.send(testToken, "POST", "/v1/chat/completions", "slow-db-1", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	<-released
	l.waitFor("the retried usage row", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='slow-db-1'`) == 1
	})
	time.Sleep(1500 * time.Millisecond)
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='slow-db-1'`); n != 1 {
		t.Fatalf("%d usage rows, want exactly one", n)
	}
	if err := l.s.FlushUsageRetries(ctx); err != nil {
		t.Fatal(err)
	}
}
