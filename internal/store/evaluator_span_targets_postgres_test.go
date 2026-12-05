package store

import (
	"testing"
	"time"
)

// Migration 400: a queued span run is named by its trace and its
// span. A run stored in the earlier form (the span ID alone) is renamed; one
// stored without its trace takes it from the span store when exactly one
// trace of its team holds the span, and keeps its earlier form when two do
// or none does; trace and session runs are not touched; running it again
// changes nothing. After it, two traces that share a span ID each hold
// their own run, live and on demand, and queueing a run twice stores it
// once.
func TestEvaluatorSpanTargetsMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	const (
		ev     = "ev_span_targets_targets"
		shared = "00000000000000a1"
		lone   = "00000000000000a2"
		twice  = "00000000000000a3"
		absent = "00000000000000a4"
		traceA = "a1000000000000000000000000000001"
		traceB = "a1000000000000000000000000000002"
		traceC = "a1000000000000000000000000000003"
	)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.EnsureSpanPartitions(ctx, []time.Time{now}, 2); err != nil {
		t.Fatal(err)
	}
	app := func(team, trace, span string) SpanRow {
		r := spanTestRow(team, trace, span, "", SpanKindApp, "", now, time.Millisecond)
		r.Origin = "app"
		return r
	}
	// lone is in one trace of team-a (and in another team's trace, which
	// never names team-a's run); twice is in two traces of team-a.
	if _, err := s.WriteSpans(ctx, []SpanRow{app("team-a", traceA, lone), app("team-b", traceB, lone), app("team-a", traceA, twice), app("team-a", traceB, twice)}, 10000, 2); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO gateway_eval_evaluators(id,team_id,name,judge_model,prompt,output,version) VALUES($1,'team-a',$1,'judge','Judge {{input}} and {{output}} now','{"data_type":"boolean"}',1)`, ev)
	old := func(version int, scope, target string, trace, span any) {
		t.Helper()
		exec(`INSERT INTO gateway_eval_jobs(evaluator_id,evaluator_version,team_id,scope,target,trace_id,span_id,request_id,kind,status) VALUES($1,$2,'team-a',$3,$4,$5,$6,'','live','pending')`, ev, version, scope, target, trace, span)
	}
	old(1, "span", shared, traceA, shared) // as every caller queued it
	old(1, "span", lone, nil, lone)        // no trace recorded: one trace holds the span
	old(1, "span", twice, nil, nil)        // no trace recorded: two traces hold the span
	old(1, "span", absent, nil, absent)    // no trace recorded: the span is not stored
	old(1, "trace", traceC, traceC, nil)
	old(1, "session", "sess/with-a-slash", nil, nil)
	read := func() map[string][2]string {
		t.Helper()
		rows, err := s.pool.Query(ctx, `SELECT scope||':'||coalesce(span_id,target),target,coalesce(trace_id,'') FROM gateway_eval_jobs WHERE evaluator_id=$1 AND kind='live' AND evaluator_version=1`, ev)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string][2]string{}
		for rows.Next() {
			var key, target, trace string
			if err := rows.Scan(&key, &target, &trace); err != nil {
				t.Fatal(err)
			}
			out[key] = [2]string{target, trace}
		}
		return out
	}
	want := map[string][2]string{
		"span:" + shared:            {traceA + "/" + shared, traceA},
		"span:" + lone:              {traceA + "/" + lone, traceA},
		"span:" + twice:             {twice, ""},
		"span:" + absent:            {absent, ""},
		"trace:" + traceC:           {traceC, traceC},
		"session:sess/with-a-slash": {"sess/with-a-slash", ""},
	}
	for round := 1; round <= 2; round++ {
		exec(`DELETE FROM gateway_schema_migrations WHERE version=400`)
		if err := s.migrate(ctx); err != nil {
			t.Fatal(err)
		}
		got := read()
		if len(got) != len(want) {
			t.Fatalf("round %d: %d runs, want %d: %v", round, len(got), len(want), got)
		}
		for key, w := range want {
			if got[key] != w {
				t.Fatalf("round %d: %s = %v, want %v", round, key, got[key], w)
			}
		}
	}
	var spanOfLone string
	if err := s.pool.QueryRow(ctx, `SELECT span_id FROM gateway_eval_jobs WHERE evaluator_id=$1 AND target=$2`, ev, traceA+"/"+lone).Scan(&spanOfLone); err != nil || spanOfLone != lone {
		t.Fatal("a renamed run lost its span", spanOfLone, err)
	}

	// The same span ID in another trace is its own run; the run the
	// migration renamed is not queued again.
	live := func(version int64, trace string) EvaluatorJob {
		return EvaluatorJob{EvaluatorID: ev, EvaluatorVersion: version, TeamID: "team-a", Scope: EvaluatorScopeSpan, Target: SpanTarget(trace, shared), TraceID: trace, SpanID: shared, Kind: EvaluatorJobLive, DueAt: now}
	}
	if n, err := s.QueueEvaluatorJobs(ctx, []EvaluatorJob{live(1, traceA), live(1, traceB)}); err != nil || n != 1 {
		t.Fatal("the second trace's run of a shared span ID", n, err)
	}
	if n, err := s.QueueEvaluatorJobs(ctx, []EvaluatorJob{live(1, traceA), live(1, traceB)}); err != nil || n != 0 {
		t.Fatal("a run queued twice was stored twice", n, err)
	}
	// A pending live run holds its target for every version, per trace.
	if n, err := s.QueueEvaluatorJobs(ctx, []EvaluatorJob{live(2, traceA), live(2, traceB), live(2, traceC)}); err != nil || n != 1 {
		t.Fatal("a newer version's runs beside pending ones", n, err)
	}
	// One on-demand run takes both traces' spans, once each.
	exec(`INSERT INTO gateway_eval_on_demand_runs(id,evaluator_id,evaluator_version,team_id,source,targets,queued,created_by) VALUES('odr_span-targets',$1,1,'team-a','selection',2,2,'test')`, ev)
	chosen := func(trace string) EvaluatorJob {
		j := live(1, trace)
		j.Kind, j.RunID = EvaluatorJobOnDemand, "odr_span-targets"
		return j
	}
	for round, wantQueued := range []int64{2, 0} {
		if n, err := s.QueueEvaluatorJobs(ctx, []EvaluatorJob{chosen(traceA), chosen(traceB)}); err != nil || n != wantQueued {
			t.Fatalf("on-demand round %d queued %d, want %d: %v", round, n, wantQueued, err)
		}
	}
	var targets int
	if err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT target) FROM gateway_eval_jobs WHERE run_id='odr_span-targets' AND span_id=$1`, shared).Scan(&targets); err != nil || targets != 2 {
		t.Fatal("the on-demand run's targets", targets, err)
	}
}

// A stored span is its team's, and a page of spans ends at a span,
// not at a span ID. Two teams that send the same trace ID, span ID and
// start each keep their span, and a batch written again adds nothing; two
// traces of one team whose spans share the ID and the start are both
// listed when a page boundary falls between them. A cursor issued before
// spans carried their trace continues as it did.
func TestSpanIdentityAcrossTeamsAndPagesPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.EnsureSpanPartitions(ctx, []time.Time{now}, 2); err != nil {
		t.Fatal(err)
	}
	const (
		span   = "00000000000000b1"
		traceA = "b1000000000000000000000000000001"
		traceB = "b1000000000000000000000000000002"
	)
	app := func(team, trace, id string, at time.Time) SpanRow {
		r := spanTestRow(team, trace, id, "", SpanKindApp, "", at, time.Millisecond)
		r.TraceSource = "caller"
		return r
	}
	batch := []SpanRow{app("team-a", traceA, span, now), app("team-b", traceA, span, now), app("team-a", traceB, span, now), app("team-a", traceB, "00000000000000b0", now.Add(-time.Second))}
	for round := 1; round <= 2; round++ {
		if _, err := s.WriteSpans(ctx, batch, 10000, 2); err != nil {
			t.Fatal(err)
		}
		for team, want := range map[string]int{"team-a": 3, "team-b": 1} {
			var n int
			if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_spans WHERE team_id=$1 AND trace_id IN($2,$3)`, team, traceA, traceB).Scan(&n); err != nil || n != want {
				t.Fatalf("round %d: %s holds %d spans, want %d: %v", round, team, n, want, err)
			}
		}
	}
	query := TraceQuery{Teams: []string{"team-a"}, From: now.Add(-time.Minute), To: now.Add(time.Minute), TraceIDs: []string{traceA, traceB}, Limit: 1}
	seen := []string{}
	for page := 0; page < 5; page++ {
		rows, err := s.ListSpans(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
		if len(rows) != 1 || rows[0].TeamID != "team-a" {
			t.Fatalf("page %d: %+v", page, rows)
		}
		seen = append(seen, rows[0].TraceID+"/"+rows[0].SpanID)
		after := SpanCursor(rows[0])
		// The cursor survives its opaque form.
		parsed, err := ParseTraceCursor(EncodeTraceCursor(after))
		if err != nil || !parsed.At.Equal(after.At) || parsed.ID != after.ID || parsed.Trace != after.Trace || parsed.Team != after.Team {
			t.Fatal("cursor round trip", parsed, err)
		}
		query.After = parsed
	}
	if want := []string{traceB + "/" + span, traceA + "/" + span, traceB + "/00000000000000b0"}; len(seen) != 3 || seen[0] != want[0] || seen[1] != want[1] || seen[2] != want[2] {
		t.Fatalf("pages of one span each: %v, want %v", seen, want)
	}
	query.After = &TraceCursor{At: now, ID: span}
	if rows, err := s.ListSpans(ctx, query); err != nil || len(rows) != 1 || rows[0].SpanID != "00000000000000b0" {
		t.Fatalf("a cursor without its trace: %+v %v", rows, err)
	}
}
