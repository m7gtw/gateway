package store

import (
	"fmt"
	"testing"
	"time"
)

// Migration 447: a fresh database has the three saving columns, NULL on an
// event without a saving; an upgrade adds them and a usage event with its
// valuation written by the previous release keeps every value and reads as
// an unknown saving; a second run changes nothing; afterwards an event with
// a saving is written with its columns and a repeat of the same event
// records it once.
func TestCacheHitSavingsMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	amount := "0.000005"
	in, out := int64(3), int64(1)
	previous := UsageEvent{At: at, RequestID: "previous-release", TraceID: "0123456789abcdef0123456789abcdef", Principal: "p", KeyID: "k", Team: "t", Operation: "chat", Model: "m", Provider: "a", Status: 200, DurationMS: 12, InputTokens: &in, OutputTokens: &out}
	if err := s.RecordValuedUsage(ctx, "00000000000000000000000000000001", previous, UsageValuation{State: "known", Reason: "text_token_estimate", AmountUSD: &amount, InputAmountUSD: &amount, OutputAmountUSD: &amount}); err != nil {
		t.Fatal(err)
	}
	type row struct {
		Fingerprint, Request, Model, State, Amount string
		Input, Output, Duration                    int64
		At                                         time.Time
	}
	const read = `SELECT e.event_fingerprint,e.request_id,e.model,v.state,v.amount_usd::text,e.input_tokens,e.output_tokens,e.duration_ms,e.occurred_at FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='previous-release'`
	var before, after row
	scan := func(r *row) error {
		return s.pool.QueryRow(ctx, read).Scan(&r.Fingerprint, &r.Request, &r.Model, &r.State, &r.Amount, &r.Input, &r.Output, &r.Duration, &r.At)
	}
	if err := scan(&before); err != nil {
		t.Fatal(err)
	}
	// The schema as the previous release left it.
	if _, err := s.pool.Exec(ctx, `ALTER TABLE gateway_usage_events DROP COLUMN saved_cost_usd, DROP COLUMN saved_latency_ms, DROP COLUMN cache_saving; DELETE FROM gateway_schema_migrations WHERE version=447`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateCacheHitSavings(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var versions, unknown int
		if err = s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_schema_migrations WHERE version=447),(SELECT count(*) FROM gateway_usage_events WHERE saved_cost_usd IS NULL AND saved_latency_ms IS NULL AND cache_saving IS NULL)`).Scan(&versions, &unknown); err != nil || versions != 1 || unknown != 1 {
			t.Fatal("run", run, versions, unknown, err)
		}
		if err = scan(&after); err != nil || after != before {
			t.Fatalf("run %d: the upgraded event changed: %+v, was %+v (%v)", run, after, before, err)
		}
	}
	// A hit with a saving, written twice.
	cost, latency, first := "0.000005", int64(36), int64(13)
	hit := UsageEvent{At: at.Add(time.Minute), RequestID: "a-hit", TraceID: "0123456789abcdef0123456789abcdef", Principal: "p", KeyID: "k", Team: "t", Operation: "chat", Model: "m", Provider: "a", Status: 200, DurationMS: 4, CacheKind: "exact", AvoidedInputTokens: &in, AvoidedOutputTokens: &out,
		CacheSaving: &CacheSaving{CostUSD: &cost, Currency: "USD", PricedAt: &at, PriceSource: "price_book", LatencyMS: &latency, TTFBMS: &first}}
	zero := "0"
	for range 2 {
		if err := s.RecordValuedUsage(ctx, "00000000000000000000000000000002", hit, UsageValuation{State: "known", Reason: "cache_hit", AmountUSD: &zero, InputAmountUSD: &zero, OutputAmountUSD: &zero}); err != nil {
			t.Fatal(err)
		}
	}
	var rows int
	var savedCost, currency, source, spend string
	var savedLatency, savedFirst int64
	var pricedAt time.Time
	if err := s.pool.QueryRow(ctx, `SELECT count(*) OVER (),trim_scale(e.saved_cost_usd)::text,e.saved_latency_ms,e.cache_saving->>'currency',e.cache_saving->>'price_source',(e.cache_saving->>'ttfb_ms')::bigint,(e.cache_saving->>'priced_at')::timestamptz,trim_scale(v.amount_usd)::text FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='a-hit'`).Scan(&rows, &savedCost, &savedLatency, &currency, &source, &savedFirst, &pricedAt, &spend); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || savedCost != "0.000005" || savedLatency != 36 || currency != "USD" || source != "price_book" || savedFirst != 13 || !pricedAt.Equal(at) || spend != "0" {
		t.Fatalf("the hit: %d rows, saved %s and %d ms (%s, %s, first byte %d, priced at %v), spend %s", rows, savedCost, savedLatency, currency, source, savedFirst, pricedAt, spend)
	}
	// The unvalued write path keeps the saving too.
	plain := hit
	plain.RequestID, plain.InternalID = "a-hit-unvalued", "00000000000000000000000000000003"
	for range 2 {
		if err := s.Record(ctx, plain); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*),min(trim_scale(saved_cost_usd)::text),min(saved_latency_ms) FROM gateway_usage_events WHERE request_id='a-hit-unvalued'`).Scan(&rows, &savedCost, &savedLatency); err != nil || rows != 1 || savedCost != "0.000005" || savedLatency != 36 {
		t.Fatalf("the unvalued hit: %d rows, saved %s and %d ms (%v)", rows, savedCost, savedLatency, err)
	}
	// The usage query sums the saving apart from the spend and counts the
	// hits behind it; the previous release's event is no hit.
	result, err := s.UsageQuery(ctx, UsageQuery{From: at.Add(-time.Hour), To: at.Add(time.Hour), Metrics: []string{"cache_hits", "saved_cost_usd", "saved_cost_hits", "saved_input_tokens", "saved_output_tokens", "saved_latency_ms", "saved_latency_hits", "cost_usd", "calls"}, Limit: 10})
	if err != nil || len(result.Rows) != 1 {
		t.Fatal(result, err)
	}
	got := map[string]any{}
	for i, c := range result.Columns {
		got[c] = result.Rows[0][i]
	}
	for name, want := range map[string]any{"cache_hits": int64(2), "saved_cost_usd": "0.00001", "saved_cost_hits": int64(2), "saved_input_tokens": int64(6), "saved_output_tokens": int64(2), "saved_latency_ms": int64(72), "saved_latency_hits": int64(2), "cost_usd": "0.000005", "calls": int64(3)} {
		if got[name] != want {
			t.Fatalf("%s = %v (%T), want %v: %v", name, got[name], got[name], want, got)
		}
	}
	// Without any hit the saved cost is unknown, not zero.
	none, err := s.UsageQuery(ctx, UsageQuery{From: at.Add(-time.Hour), To: at.Add(30 * time.Second), Metrics: []string{"cache_hits", "saved_cost_usd", "saved_cost_hits", "saved_input_tokens", "saved_output_tokens", "saved_latency_ms", "saved_latency_hits"}, Limit: 10})
	if err != nil || len(none.Rows) != 1 || fmt.Sprint(none.Rows[0]) != "[0 <nil> 0 <nil> <nil> <nil> 0]" {
		t.Fatal(none, err)
	}
}
