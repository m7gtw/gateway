package store

import (
	"strings"
	"testing"
	"time"
)

// TestSpanBatchWrittenTwicePostgres: the same span batch written a
// second time (a writer retry after a timeout whose commit had passed)
// leaves the spans, the trace summary and the end-user hours as the first
// write left them.
func TestSpanBatchWrittenTwicePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	at := time.Now().UTC().Truncate(time.Second)
	if err := s.EnsureSpanPartitions(ctx, []time.Time{at}, 2); err != nil {
		t.Fatal(err)
	}
	trace := strings.Repeat("c", 32)
	r := spanTestRow("team-a", trace, strings.Repeat("1", 16), "", SpanKindRequest, "req-1", at, 300*time.Millisecond)
	cost := "0.0001"
	in, out := int64(11), int64(7)
	r.OrganizationID, r.EndUser, r.CostResolved, r.CostState, r.CostUSD, r.InputTokens, r.OutputTokens = "org-x", "alice", true, "known", &cost, &in, &out
	snapshot := func() string {
		t.Helper()
		var v string
		if err := s.pool.QueryRow(ctx, `SELECT jsonb_build_object(
 'spans',(SELECT count(*) FROM gateway_spans WHERE trace_id=$1),
 'summary',(SELECT to_jsonb(x)-'updated_at' FROM gateway_trace_summaries x WHERE trace_id=$1),
 'hours',(SELECT jsonb_agg(to_jsonb(h)-'last_at'-'first_at') FROM gateway_end_user_hours h WHERE end_user='alice'))::text`, trace).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if _, err := s.WriteSpans(ctx, []SpanRow{r}, 10000, 2); err != nil {
		t.Fatal(err)
	}
	first := snapshot()
	_, _ = s.WriteSpans(ctx, []SpanRow{r}, 10000, 2) // refused or a no-op; never a second count
	if again := snapshot(); again != first {
		t.Fatalf("a repeated batch changed the data:\nfirst %s\nagain %s", first, again)
	}
	if !strings.Contains(first, `"spans": 1`) {
		t.Fatalf("one span expected: %s", first)
	}
}
