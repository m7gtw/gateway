package gateway

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// TestTopicsAttemptCountedBeforeItsCallsPostgres: an attempt whose end
// cannot be written (the units table held past the 5 s bound of the write)
// is never run again under its number. Before, the unit stayed pending at
// the same attempt, the next pass paid for its summary again, and two
// paid calls shared one request ID in the request log.
func TestTopicsAttemptCountedBeforeItsCallsPostgres(t *testing.T) {
	l := newTopicsLab(t, false)
	ctx := t.Context()
	editLiveConfig(l.s, func(c *config.Config) { c.Features[topicsFlag] = true })
	l.ask(testToken, "Please export my orders from last quarter to CSV")
	l.waitFor("the trace", func() bool {
		stats, err := evalsHost(l.s).ExplorerStats(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{l.acmeTeam}, From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)})
		return err == nil && stats.Rows == 1
	})
	// Past readiness_idle, so the next pass selects the trace.
	time.Sleep(1200 * time.Millisecond)
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/topics/maps", `{"team_id":"`+l.acmeTeam+`","name":"Support","facets":["intent"]}`); got.Code != 201 {
		t.Fatal("create", got.Code, got.Body.String())
	}

	// The unit's first embedding is refused, and while it is refused the
	// units table is held for 6 s: the attempt's end cannot be written.
	var once sync.Once
	released := make(chan struct{})
	refuse := func() bool {
		once.Do(func() {
			conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
			if err != nil {
				t.Error(err)
				close(released)
				return
			}
			tx, err := conn.Begin(context.Background())
			if err == nil {
				_, err = tx.Exec(context.Background(), `LOCK TABLE gateway_topic_units IN EXCLUSIVE MODE`)
			}
			if err != nil {
				t.Error(err)
				_ = conn.Close(context.Background())
				close(released)
				return
			}
			go func() {
				time.Sleep(6 * time.Second)
				_ = tx.Commit(context.Background())
				_ = conn.Close(context.Background())
				close(released)
			}()
		})
		return true
	}
	l.up.refuseEmbedding.Store(&refuse)
	l.runNow()
	l.up.refuseEmbedding.Store(nil)
	<-released

	// Later passes, with any hold of the unit over, until it is summarised.
	l.workWithin("the unit summarised", time.Minute, func() bool {
		l.exec(`UPDATE gateway_topic_units SET next_attempt_at=clock_timestamp() WHERE state='pending'`)
		return l.count(`SELECT count(*) FROM gateway_topic_units WHERE state='done'`) == 1
	})
	var ids []string
	rows, err := l.sql.Query(ctx, `SELECT request_id FROM gateway_usage_events WHERE starts_with(request_id,'topics.summary.') AND status=200 ORDER BY occurred_at`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 2 || ids[0] == ids[1] || !strings.HasSuffix(ids[0], ".0.0.0") || !strings.HasSuffix(ids[1], ".1.0.0") {
		t.Fatalf("summary requests: %v, want attempts 0 and 1 under their own request IDs", ids)
	}
	if n := l.count(`SELECT attempts FROM gateway_topic_units`); n != 2 {
		t.Fatalf("the unit counts %d attempts, want 2", n)
	}
}
