package gateway

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// With exact_chat_cache a hit is recorded in PostgreSQL as a usage event
// with the cache kind, no tokens and a known zero valuation (reason
// cache_hit); the miss that stored it keeps its provider valuation path.
func TestExactChatCacheHitValuedZeroPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	f := &semanticFixture{}
	s := fixture(t, f.semanticUpstream(t)+"/v1")
	f.s = s
	s.SetStore(db, 0)
	enableSemanticCache(t, s, config.SemanticCachePolicy{Enabled: true, TTL: "1h"})
	c := s.config.Load()
	t.Setenv("TEST_OVERFLOW_DATABASE_URL", url)
	c.Storage.DatabaseURLEnv = "TEST_OVERFLOW_DATABASE_URL"
	c.Features["usage_analytics"], c.Features["usage_valuation"], c.Features["exact_chat_cache"] = true, true, true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	send := func(id string) string {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody(user("synthetic cached question"))))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body)
		}
		return w.Header().Get("X-Gateway-Cache")
	}
	if got := send("overflow-miss"); got != "miss" {
		t.Fatal(got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	// The answer is written off the request path.
	for rows := 0; rows == 0 && ctx.Err() == nil; time.Sleep(20 * time.Millisecond) {
		_ = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_semantic_cache`).Scan(&rows)
	}
	if got := send("overflow-hit"); got != "hit" {
		t.Fatal(got)
	}
	var kind, state, reason, amount string
	var input *int64
	var rate *string
	for ctx.Err() == nil {
		err = conn.QueryRow(ctx, `SELECT coalesce(e.cache_kind,''),e.input_tokens,v.state,v.reason,coalesce(v.amount_usd::text,''),v.rate_snapshot_id FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='overflow-hit'`).Scan(&kind, &input, &state, &reason, &amount, &rate)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if kind != "exact" || input != nil || state != "known" || reason != "cache_hit" || amount != "0" || rate != nil {
		t.Fatalf("hit valuation kind=%q input=%v state=%q reason=%q amount=%q rate=%v", kind, input, state, reason, amount, rate)
	}
	if f.chats.Load() != 1 {
		t.Fatalf("provider calls %d", f.chats.Load())
	}
}
