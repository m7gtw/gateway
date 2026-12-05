package gateway

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// Rollup-backed analytics must match raw events exactly for every additive
// value; only the percentile is dropped, and it is marked instead of zeroed.
func TestAnalyticsRollupReadsMatchRawEvents(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx := context.Background()
	// A day only counts as covered once built 10 minutes after it ends
	// (rollupSettle). Run in the first minutes after UTC midnight, "yesterday"
	// was not settled yet and coverage lost a day; starting an hour earlier
	// keeps the fixture clear of that window.
	today := time.Now().UTC().Add(-time.Hour).Truncate(24 * time.Hour)
	n := 0
	record := func(at time.Time, team, principal, model string, status int, tokens bool) {
		t.Helper()
		n++
		e := store.UsageEvent{At: at, RequestID: fmt.Sprintf("roll-%d", n), TraceID: "t", Principal: principal, KeyID: "key-" + team, Team: team, Operation: "chat", Model: model, Provider: "p", Status: status, DurationMS: int64(10 * n)}
		if tokens {
			in, out := int64(n), int64(2*n)
			e.InputTokens, e.OutputTokens = &in, &out
		}
		if err := db.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	for d := 12; d >= 1; d-- {
		day := today.Add(-time.Duration(d) * 24 * time.Hour)
		record(day.Add(1*time.Hour), "alpha", "app-a", "m1", 200, true)
		record(day.Add(13*time.Hour), "beta", "app-b", "m2", 502, d%2 == 0)
		record(day.Add(23*time.Hour+30*time.Minute), "alpha", "app-c", "m2", 429, false)
	}
	record(today.Add(time.Minute), "alpha", "app-a", "m1", 200, true)
	if err := db.BuildRollups(ctx, today.Add(-12*24*time.Hour), today.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Mid-day bounds: the first and last partial days must come from raw events.
	from, to := today.Add(-11*24*time.Hour+7*time.Hour), today.Add(2*time.Hour)
	compare := func(name string, f store.Filter, wantDays int) {
		t.Helper()
		raw, err := db.Analytics(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		f.RollupReads = true
		got, err := db.Analytics(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		if got.RollupCoverage == nil || got.RollupCoverage.Days != wantDays {
			t.Fatalf("%s: coverage %+v, want %d days", name, got.RollupCoverage, wantDays)
		}
		same := func(label string, a, b store.Summary) {
			t.Helper()
			if a.Requests != b.Requests || a.Success != b.Success || a.Errors != b.Errors || a.InputTokens != b.InputTokens || a.OutputTokens != b.OutputTokens || a.TokenReports != b.TokenReports || a.Calls != b.Calls || a.TokenReports > a.Calls || math.Abs(a.AverageLatencyMS-b.AverageLatencyMS) > 1e-6 {
				t.Fatalf("%s %s: raw %+v rollup %+v", name, label, a, b)
			}
		}
		same("summary", raw.Summary, got.Summary)
		if !got.Summary.P95Unavailable || got.Summary.P95LatencyMS != 0 || raw.Summary.P95Unavailable {
			t.Fatalf("%s: P95 must be marked unavailable only on rollup reads", name)
		}
		if len(raw.Timeline) != len(got.Timeline) {
			t.Fatalf("%s: timeline %d vs %d", name, len(raw.Timeline), len(got.Timeline))
		}
		for i := range raw.Timeline {
			if !raw.Timeline[i].Time.Equal(got.Timeline[i].Time) {
				t.Fatalf("%s: bucket %v vs %v", name, raw.Timeline[i].Time, got.Timeline[i].Time)
			}
			same("bucket", store.Summary{Requests: raw.Timeline[i].Requests, Success: raw.Timeline[i].Success, Errors: raw.Timeline[i].Errors, InputTokens: raw.Timeline[i].InputTokens, OutputTokens: raw.Timeline[i].OutputTokens, TokenReports: raw.Timeline[i].TokenReports, Calls: raw.Timeline[i].Calls, AverageLatencyMS: raw.Timeline[i].AverageLatencyMS}, store.Summary{Requests: got.Timeline[i].Requests, Success: got.Timeline[i].Success, Errors: got.Timeline[i].Errors, InputTokens: got.Timeline[i].InputTokens, OutputTokens: got.Timeline[i].OutputTokens, TokenReports: got.Timeline[i].TokenReports, Calls: got.Timeline[i].Calls, AverageLatencyMS: got.Timeline[i].AverageLatencyMS})
		}
		for label, pair := range map[string][2][]store.Breakdown{"model": {raw.ByModel, got.ByModel}, "team": {raw.ByTeam, got.ByTeam}, "principal": {raw.ByPrincipal, got.ByPrincipal}, "key": {raw.ByKey, got.ByKey}} {
			if len(pair[0]) != len(pair[1]) {
				t.Fatalf("%s %s: %d vs %d groups", name, label, len(pair[0]), len(pair[1]))
			}
			for i := range pair[0] {
				a, b := pair[0][i], pair[1][i]
				if a.Name != b.Name || !b.P95Unavailable {
					t.Fatalf("%s %s: %+v vs %+v", name, label, a, b)
				}
				same(label, store.Summary{Requests: a.Requests, Success: a.Success, Errors: a.Errors, InputTokens: a.InputTokens, OutputTokens: a.OutputTokens, TokenReports: a.TokenReports, Calls: a.Calls, AverageLatencyMS: a.AverageLatencyMS}, store.Summary{Requests: b.Requests, Success: b.Success, Errors: b.Errors, InputTokens: b.InputTokens, OutputTokens: b.OutputTokens, TokenReports: b.TokenReports, Calls: b.Calls, AverageLatencyMS: b.AverageLatencyMS})
			}
		}
		if len(got.Recent) != len(raw.Recent) {
			t.Fatalf("%s: recent events must stay raw", name)
		}
	}
	// Complete days are -10..-1 (the first day starts mid-day): ten days.
	compare("all", store.Filter{From: from, To: to}, 10)
	compare("team", store.Filter{From: from, To: to, Team: "alpha"}, 10)
	compare("principal", store.Filter{From: from, To: to, Principal: "app-b", Model: "m2"}, 10)
	// A day that was never built splits coverage: the longest run is used and
	// the rest, gap included, still comes from raw events.
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err = conn.Exec(ctx, `DELETE FROM gateway_usage_rollup_days WHERE day=($1::timestamptz AT TIME ZONE 'UTC')::date`, today.Add(-4*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	compare("gap", store.Filter{From: from, To: to}, 6)
	// Filters rollups do not carry keep the whole report raw.
	for name, f := range map[string]store.Filter{"tags": {From: from, To: to, Tags: map[string]string{"env": "prod"}, RollupReads: true}, "end user": {From: from, To: to, EndUser: "u1", RollupReads: true}, "short range": {From: today.Add(-3 * 24 * time.Hour), To: to, RollupReads: true}} {
		r, err := db.Analytics(ctx, f)
		if err != nil || r.RollupCoverage != nil || r.Summary.P95Unavailable {
			t.Fatalf("%s must read raw events: %+v %v", name, r.RollupCoverage, err)
		}
	}
	// Today's rollup is never settled, so it is never used.
	if err := db.BuildRollups(ctx, today, today); err != nil {
		t.Fatal(err)
	}
	r, err := db.Analytics(ctx, store.Filter{From: today.Add(-9 * 24 * time.Hour), To: today.Add(24 * time.Hour), RollupReads: true})
	if err != nil || r.RollupCoverage == nil || r.RollupCoverage.To.After(today) {
		t.Fatalf("unsettled day used: %+v %v", r.RollupCoverage, err)
	}
}

func TestAnalyticsRollupReadsFlagPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	// A day only counts as covered once built 10 minutes after it ends
	// (rollupSettle). Run in the first minutes after UTC midnight, "yesterday"
	// was not settled yet and coverage lost a day; starting an hour earlier
	// keeps the fixture clear of that window.
	today := time.Now().UTC().Add(-time.Hour).Truncate(24 * time.Hour)
	for d := 10; d >= 1; d-- {
		in := int64(d)
		if err := db.Record(ctx, store.UsageEvent{At: today.Add(-time.Duration(d)*24*time.Hour + time.Hour), RequestID: fmt.Sprintf("flag-%d", d), TraceID: "t", Principal: "app", KeyID: "k", Team: "platform", Operation: "chat", Model: "m", Provider: "p", Status: 200, DurationMS: 5, InputTokens: &in}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.BuildRollups(ctx, today.Add(-10*24*time.Hour), today.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	q := "from=" + today.Add(-10*24*time.Hour).Format(time.RFC3339) + "&to=" + today.Format(time.RFC3339)
	c := s.config.Load()
	c.Features["analytics_rollups"] = true
	if got := adminGet(s, "/api/admin/analytics?"+q, admin); got.Code != 200 || strings.Contains(got.Body.String(), "rollup_coverage") {
		t.Fatalf("reads must stay raw while analytics_rollup_reads is off: %d %s", got.Code, got.Body)
	}
	c.Features["analytics_rollup_reads"] = true
	got := adminGet(s, "/api/admin/analytics?"+q, admin)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"rollup_coverage":{`) || !strings.Contains(got.Body.String(), `"days":10`) || !strings.Contains(got.Body.String(), `"p95_unavailable":true`) || !strings.Contains(got.Body.String(), `"input_tokens":55`) {
		t.Fatal(got.Code, got.Body.String())
	}
	c.Features["analytics_export"] = true
	csv := adminGet(s, "/api/v1/admin/analytics/export?"+q, admin)
	if csv.Code != 200 || !strings.Contains(csv.Body.String(), ",summary,all,10,0,55,0,10,5,,") {
		t.Fatalf("CSV must leave P95 empty for rollup reads: %s", csv.Body.String())
	}
}
