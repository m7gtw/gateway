package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// The receipt's final UPDATE is later than the event, rate snapshot and valuation
// writes. A failure here must roll those writes back too, without pretending
// that a separately committed quota settlement belongs to this transaction.
func TestPersistenceContractReceiptLastWriteRollbackPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	const id = "0123456789abcdef0123456789abcdef"
	input, output := int64(3), int64(2)
	event := UsageEvent{At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), RequestID: "contract-request", TraceID: "contract-trace", Principal: "contract", KeyID: "contract-key", Team: "platform", Operation: "chat", Model: "public", Provider: "test", Status: 200, InputTokens: &input, OutputTokens: &output}
	rate := &RateSnapshot{ProviderID: "test", ModelID: "upstream", Connection: "contract-revision", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "1", Source: "manual", SourceURL: "https://example.com/pricing", EffectiveFrom: "2026-01-01T00:00:00Z", Manual: true}
	valuation := EvaluateUsage(event, rate, "")
	if valuation.State != "known" {
		t.Fatalf("positive valuation prerequisite: %+v", valuation)
	}
	if err := s.BeginDurableUsage(ctx, id, event, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
CREATE FUNCTION persistence_contract_final_write() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NOT EXISTS (
   SELECT 1 FROM gateway_usage_events e
   JOIN gateway_usage_valuations v ON v.usage_id=e.id
   JOIN gateway_usage_rate_snapshots r ON r.id=v.rate_snapshot_id
   WHERE e.internal_event_id=NEW.internal_event_id AND v.state='known'
 ) THEN RAISE EXCEPTION 'fixture did not reach the last write'; END IF;
 RAISE EXCEPTION 'injected last receipt write';
END $$;
CREATE TRIGGER persistence_contract_final_write BEFORE UPDATE ON gateway_durable_usage
FOR EACH ROW EXECUTE FUNCTION persistence_contract_final_write()`); err != nil {
		t.Fatal(err)
	}
	if err := s.FinalizeDurableUsage(ctx, id, event, &valuation, false); err == nil || !strings.Contains(err.Error(), "injected last receipt write") {
		t.Fatalf("did not exercise the late receipt failure: %v", err)
	}
	assertObservation := func(want int, state string, finalized bool) {
		t.Helper()
		var events, valuations, rates int
		if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_usage_events),(SELECT count(*) FROM gateway_usage_valuations),(SELECT count(*) FROM gateway_usage_rate_snapshots)`).Scan(&events, &valuations, &rates); err != nil {
			t.Fatal(err)
		}
		if events != want || valuations != want || rates != want {
			t.Fatalf("partial observation commit: events=%d valuations=%d rates=%d want=%d", events, valuations, rates, want)
		}
		var gotState, request, trace string
		var gotFinal bool
		if err := s.pool.QueryRow(ctx, `SELECT state,request_id,trace_id,finalized_at IS NOT NULL AND final_fingerprint IS NOT NULL FROM gateway_durable_usage WHERE internal_event_id=$1`, id).Scan(&gotState, &request, &trace, &gotFinal); err != nil {
			t.Fatal(err)
		}
		if gotState != state || gotFinal != finalized || request != event.RequestID || trace != event.TraceID {
			t.Fatalf("receipt state/identity changed: %s %t %s %s", gotState, gotFinal, request, trace)
		}
	}
	assertObservation(0, "pending", false)
	if _, err := s.pool.Exec(ctx, `DROP TRIGGER persistence_contract_final_write ON gateway_durable_usage; DROP FUNCTION persistence_contract_final_write()`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.FinalizeDurableUsage(ctx, id, event, &valuation, false); err != nil {
			t.Fatal(err)
		}
		assertObservation(1, "completed", true)
	}
	changed := event
	changed.Status = 502
	if err := s.FinalizeDurableUsage(ctx, id, changed, &valuation, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("divergent completion did not conflict: %v", err)
	}
	assertObservation(1, "completed", true)
}
