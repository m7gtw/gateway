package store

import (
	"testing"
	"time"
)

// GatewaySavings grouped by key and day under LIMIT 20000 and cut the
// totals short without saying so. Totals are now complete whatever the
// number of keys, and a cut in the per-key ranking is reported.
func TestGatewaySavingsTotalsCompleteAndTruncationReported(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	const keys = 20050
	insert := func(team string, n int, at string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,operation,model,provider,status,duration_ms,input_tokens,output_tokens,team,cache_kind,avoided_input_tokens,avoided_output_tokens)
SELECT `+at+`,'r'||g,'t','p','key-'||g,'chat','public','a',200,1,0,0,$1,'exact',10,1 FROM generate_series(1,$2::int) g`, team, n); err != nil {
			t.Fatal(err)
		}
	}
	insert("t1", keys, `now()-interval '1 hour'`)
	insert("t1", 3, `now()-interval '50 hours'`)
	insert("t2", 2, `now()-interval '1 hour'`)
	from, to := time.Now().Add(-72*time.Hour), time.Now().Add(time.Minute)
	report, err := s.GatewaySavings(ctx, "t1", from, to)
	if err != nil {
		t.Fatal(err)
	}
	var requests, avoided int64
	for _, r := range report.Days {
		requests += r.Requests
		avoided += r.AvoidedInputTokens
		if r.KeyID != "" {
			t.Fatal("day rows carry no key", r)
		}
	}
	if len(report.Days) != 2 || requests != keys+3 || avoided != 10*(keys+3) {
		t.Fatalf("totals: %d day rows, %d requests, %d avoided", len(report.Days), requests, avoided)
	}
	if !report.Truncated || len(report.Keys) != gatewaySavingsRowLimit {
		t.Fatalf("ranking cut not reported: truncated=%v rows=%d", report.Truncated, len(report.Keys))
	}
	// Within the bound nothing is cut, and per-key rows span the whole range.
	report, err = s.GatewaySavings(ctx, "t2", from, to)
	if err != nil || report.Truncated || len(report.Keys) != 2 || len(report.Days) != 1 || report.Days[0].Requests != 2 {
		t.Fatalf("small report: %+v %v", report, err)
	}
	report, err = s.GatewaySavings(ctx, "nobody", from, to)
	if err != nil || report.Truncated || report.Days == nil || report.Keys == nil || len(report.Days)+len(report.Keys) != 0 {
		t.Fatalf("empty report: %+v %v", report, err)
	}
}
