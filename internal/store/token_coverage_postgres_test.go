package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The console showed "Token coverage 100.3%". token_reports counts
// every row that reported a token counter, helper calls and fallback
// attempts included (the token sums cover them too), while requests counts
// each client request once and leaves those rows out. token_reports over
// requests therefore passes 100% as soon as a helper call or a fallback
// attempt reports tokens: one client request with one helper call and one
// attempt read 300% on the code before the fix.
//
// calls counts the rows token_reports is read from, so token_reports over
// calls is the coverage and can never pass 100%: in the summary, in every
// bucket and ranking, in a user's summary, from the request log and from
// rollups, and after the upgrade of a database whose rollups were built
// before calls existed.
func TestTokenCoverageNeverAboveAllCallsPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-72 * time.Hour)
	at := day.Add(10 * time.Hour)
	i := func(v int64) *int64 { return &v }
	rows := []UsageEvent{
		// Two client requests: one reported tokens, one did not.
		{RequestID: "coverage-app", Status: 200, InputTokens: i(10), OutputTokens: i(5)},
		{RequestID: "coverage-silent", Status: 200},
		// A helper call and a fallback attempt of the first, both with
		// tokens, and a failed attempt without.
		{RequestID: "coverage-helper", Status: 200, InputTokens: i(7), OutputTokens: i(1), Origin: "helper", HelperKind: "ask_ai", ParentRequestID: "coverage-app"},
		{RequestID: "coverage-attempt", Status: 200, InputTokens: i(3), OutputTokens: i(2), ParentRequestID: "coverage-app"},
		{RequestID: "coverage-failed-attempt", Status: 502, ParentRequestID: "coverage-app"},
	}
	for n, e := range rows {
		e.At, e.TraceID, e.Principal, e.KeyID, e.Team, e.Operation, e.Model, e.Provider, e.DurationMS = at.Add(time.Duration(n)*time.Second), "0123456789abcdef0123456789abcdef", "coverage-user", "coverage-key", "coverage-team", "chat", "coverage-model", "coverage-provider", 5
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(e.RequestID, err)
		}
	}
	// Eight days make the report daily, the granularity rollups answer.
	window := Filter{From: day.Add(-4 * 24 * time.Hour), To: day.Add(4 * 24 * time.Hour), Team: "coverage-team"}
	check := func(label string, requests, reports, calls int64) {
		t.Helper()
		// The defect, kept visible: the two counts are over different rows.
		if requests != 2 || reports != 3 || calls != 5 {
			t.Errorf("%s: %d requests, %d token reports, %d calls; want 2, 3 and 5", label, requests, reports, calls)
		}
		if reports > calls {
			t.Errorf("%s: token coverage above 100%%: %d token reports over %d calls", label, reports, calls)
		}
	}
	read := func(label string, f Filter) {
		t.Helper()
		report, err := s.Analytics(ctx, f)
		if err != nil {
			t.Fatal(label, err)
		}
		if (report.RollupCoverage != nil) != f.RollupReads {
			t.Fatalf("%s: rollup coverage %+v with rollup reads %v", label, report.RollupCoverage, f.RollupReads)
		}
		check(label+" summary", report.Summary.Requests, report.Summary.TokenReports, report.Summary.Calls)
		if v, err := s.Summary(ctx, f); err != nil {
			t.Fatal(label, err)
		} else {
			check(label+" Summary()", v.Requests, v.TokenReports, v.Calls)
		}
		if len(report.Timeline) != 1 {
			t.Fatalf("%s: timeline %+v", label, report.Timeline)
		}
		check(label+" timeline", report.Timeline[0].Requests, report.Timeline[0].TokenReports, report.Timeline[0].Calls)
		for name, group := range map[string][]Breakdown{"by_model": report.ByModel, "by_provider": report.ByProvider, "by_principal": report.ByPrincipal, "by_team": report.ByTeam, "by_key": report.ByKey, "by_operation": report.ByOperation} {
			if len(group) != 1 {
				t.Fatalf("%s %s: %+v", label, name, group)
			}
			check(label+" "+name, group[0].Requests, group[0].TokenReports, group[0].Calls)
		}
	}
	read("request log", window)

	// by_origin and by_helper_kind count calls as their requests: there the
	// two counts already agree, and calls says the same.
	origins := Report{}
	if err := s.AttachOriginBreakdown(ctx, window, &origins); err != nil {
		t.Fatal(err)
	}
	if len(origins.ByOrigin) != 2 || len(origins.ByHelperKind) != 1 || origins.ByOrigin[0].Name != "app" || origins.ByOrigin[0].Calls != 4 || origins.ByOrigin[1].Name != "helper" || origins.ByOrigin[1].Calls != 1 || origins.ByHelperKind[0].Calls != 1 {
		t.Fatalf("origins %+v, helper kinds %+v", origins.ByOrigin, origins.ByHelperKind)
	}
	for _, item := range append(origins.ByOrigin, origins.ByHelperKind...) {
		if item.Calls != item.Requests || item.TokenReports > item.Calls {
			t.Errorf("origin %q: %d requests, %d calls, %d token reports", item.Name, item.Requests, item.Calls, item.TokenReports)
		}
	}

	// The aggregates a user's and a key's detail summary select
	// (identity_details.go), over one principal.
	var userCalls, userReports int64
	if err := s.pool.QueryRow(ctx, `SELECT `+usageAggregates+` FROM gateway_usage_events WHERE principal='coverage-user'`).Scan(new(int64), new(int64), new(int64), new(int64), new(int64), &userReports, new(float64), new(float64), &userCalls); err != nil {
		t.Fatal(err)
	}
	if userReports != 3 || userCalls != 5 {
		t.Errorf("usageAggregates: %d token reports over %d calls", userReports, userCalls)
	}

	// The same day from its rollup.
	if err := s.BuildRollups(ctx, day, day); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_rollup_days SET built_at=clock_timestamp() WHERE day=$1::date`, day); err != nil {
		t.Fatal(err)
	}
	rollup := window
	rollup.RollupReads = true
	read("rollup", rollup)

	// A day rebuilt in slices adds calls slice by slice.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_rollup_rebuild(day) VALUES($1::date)`, day); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, cut := range [][2]time.Time{{day, at.Add(2 * time.Second)}, {at.Add(2 * time.Second), day.Add(24 * time.Hour)}} {
			if ok, err := stageRollupSlice(ctx, tx, day, cut[0], cut[1], 0); err != nil || !ok {
				t.Fatalf("slice %v: %v %v", cut, ok, err)
			}
		}
		return swapStagedRollups(ctx, tx, day)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_rollup_days SET built_at=clock_timestamp() WHERE day=$1::date`, day); err != nil {
		t.Fatal(err)
	}
	read("sliced rollup", rollup)

	// The upgrade (migration 395): a day built by the release before knows
	// no calls. It is not trusted (the request log answers) and is queued;
	// its rebuild brings the rollup back with calls. A day that was being
	// staged starts again.
	if _, err := s.pool.Exec(ctx, `ALTER TABLE gateway_usage_rollups DROP COLUMN calls;
ALTER TABLE gateway_usage_rollup_stage DROP COLUMN calls;
DELETE FROM gateway_schema_migrations WHERE version=395`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_rollup_rebuild(day,staged_through,staged_from,requested_again) VALUES($1::date-1,($1::date-1)::timestamp AT TIME ZONE 'UTC'+interval '1 hour',clock_timestamp(),true)`, day); err != nil {
		t.Fatal(err)
	}
	// What that day had staged before the upgrade, without calls.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_rollup_stage(day,team,organization_id,key_id,principal,model,provider,operation,requests,success,errors,input_tokens,output_tokens,token_reports,duration_ms_sum) VALUES($1::date-1,'coverage-team','','k','p','m','a','chat',9,9,0,9,9,9,9)`, day); err != nil {
		t.Fatal(err)
	}
	migrate := func() {
		t.Helper()
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return migrateRollupCalls(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
	}
	migrate()
	migrate() // Applied once: the second run changes nothing.
	var queued, staged, stagedRows, markers int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_usage_rollup_rebuild),(SELECT count(*) FROM gateway_usage_rollup_rebuild WHERE staged_through IS NOT NULL OR staged_from IS NOT NULL OR requested_again),(SELECT count(*) FROM gateway_usage_rollup_stage),(SELECT count(*) FROM gateway_usage_rollup_days)`).Scan(&queued, &staged, &stagedRows, &markers); err != nil {
		t.Fatal(err)
	}
	if queued != 2 || staged != 0 || stagedRows != 0 || markers != 0 {
		t.Fatalf("after the upgrade: %d days queued (want 2), %d still staged (want 0), %d staged rows (want 0), %d day markers (want 0)", queued, staged, stagedRows, markers)
	}
	// A replica of the release before cannot write a day without calls
	// under a marker that says it is complete.
	for _, table := range []string{"gateway_usage_rollups", "gateway_usage_rollup_stage"} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO `+table+`(day,team,organization_id,key_id,principal,model,provider,operation,requests,success,errors,input_tokens,output_tokens,token_reports,duration_ms_sum) VALUES($1::date-1,'x','','k','p','m','a','chat',1,1,0,0,0,0,0)`, day); err == nil {
			t.Fatalf("a %s row without calls was accepted", table)
		}
	}
	upgraded, err := s.Analytics(ctx, rollup)
	if err != nil || upgraded.RollupCoverage != nil {
		t.Fatalf("a day without calls answered from its rollup: %+v %v", upgraded.RollupCoverage, err)
	}
	check("upgraded, request log", upgraded.Summary.Requests, upgraded.Summary.TokenReports, upgraded.Summary.Calls)
	if rebuilt, _, remaining, err := s.rebuildPendingRollups(ctx, rollupRebuildLimits{days: 10, dayBound: rollupDayBound}); err != nil || rebuilt != 2 || remaining != 0 {
		t.Fatalf("rebuild after the upgrade: %d rebuilt, %d remaining, %v", rebuilt, remaining, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_rollup_days SET built_at=clock_timestamp() WHERE day=$1::date`, day); err != nil {
		t.Fatal(err)
	}
	read("rebuilt rollup", rollup)
}
