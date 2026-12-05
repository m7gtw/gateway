package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// The summary is a request of the caller's own key: recorded in usage
// (and so in budgets, the ledger and the audit trail of requests) under
// <request id>.summary, next to the summarized request itself.
func TestContextOverflowSummaryBilledToCallerPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	lab := newOverflowLab(t, &config.ContextOverflowPolicy{SummarizeModel: "summ", SummaryMaxTokens: 64}, 250)
	lab.s.SetStore(db, 0)
	c := lab.s.config.Load()
	t.Setenv("TEST_OVERFLOW_DATABASE_URL", url)
	c.Storage.DatabaseURLEnv = "TEST_OVERFLOW_DATABASE_URL"
	c.Features["usage_analytics"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	w := lab.chat(t, "/v1/chat/completions", map[string]any{"model": "public", "messages": fruitConversation(6)})
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get(contextOverflowHeader), "summarized") {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows := map[string]string{}
	for ctx.Err() == nil && len(rows) < 2 {
		q, err := conn.Query(ctx, `SELECT request_id,key_id||'/'||model||'/'||coalesce(input_tokens,-1)::text FROM gateway_usage_events WHERE request_id LIKE 'overflow-overflow%'`)
		if err != nil {
			t.Fatal(err)
		}
		for q.Next() {
			var id, v string
			_ = q.Scan(&id, &v)
			rows[id] = v
		}
		q.Close()
		time.Sleep(20 * time.Millisecond)
	}
	if rows["overflow-overflow"] != "test/public/5" || rows["overflow-overflow.summary"] != "test/summ/5" {
		t.Fatalf("usage rows %v", rows)
	}
}
