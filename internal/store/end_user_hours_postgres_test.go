package store

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"time"
)

// The end user rollup stays equal to the trace summaries it
// sums, through batches that add to a trace, move its start to an earlier
// hour, name its end user late, change its organization, a summary rebuild
// and an erasure; and a read with partial hours at both ends equals the
// trace summaries of the range.
func TestEndUserHoursExactPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	base := time.Now().UTC().Add(-6 * time.Hour).Truncate(time.Hour)
	days := []time.Time{base.Add(-24 * time.Hour), base, base.Add(24 * time.Hour)}
	if err := s.EnsureSpanPartitions(ctx, days, 2); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(186011))
	span := 0
	request := func(team, org, trace, user string, at time.Time, cost string, failed bool) SpanRow {
		span++
		r := spanTestRow(team, trace, fmt.Sprintf("%016x", span), "", SpanKindRequest, fmt.Sprintf("r%d", span), at, 300*time.Millisecond)
		r.OrganizationID, r.EndUser, r.CostResolved = org, user, true
		in, out := int64(10+rng.Intn(90)), int64(5+rng.Intn(20))
		r.InputTokens, r.OutputTokens = &in, &out
		if cost != "" {
			r.CostState, r.CostUSD = "known", &cost
		} else {
			r.CostState = "unknown"
		}
		if failed {
			r.Status = "error"
		}
		return r
	}
	write := func(rows ...SpanRow) {
		t.Helper()
		if _, err := s.WriteSpans(ctx, rows, 10000, 2); err != nil {
			t.Fatal(err)
		}
	}
	trace := func(i int) string { return fmt.Sprintf("%032x", 0xabc000+i) }
	// Batch 1: 40 traces over five hours, two teams, three end users, one
	// with no end user.
	var rows []SpanRow
	for i := 0; i < 40; i++ {
		team, org := "team-a", "org-x"
		if i%3 == 0 {
			team, org = "team-b", "org-y"
		}
		user := []string{"u1", "u2", "u3", ""}[i%4]
		cost := fmt.Sprintf("0.00%d1", i%7)
		if i%5 == 0 {
			cost = ""
		}
		rows = append(rows, request(team, org, trace(i), user, base.Add(time.Duration(i)*7*time.Minute+13*time.Second), cost, i%6 == 0))
	}
	write(rows...)
	// Batch 2: more requests on old traces, one starting an hour earlier,
	// one naming its end user only now, one recorded under another
	// organization (the team moved), one in error.
	write(
		request("team-a", "org-x", trace(1), "u2", base.Add(3*time.Hour), "0.0005", false),
		request("team-a", "org-x", trace(2), "u3", base.Add(-50*time.Minute), "0.0007", false),
		request("team-a", "org-x", trace(3), "u1", base.Add(4*time.Hour), "", true),
		request("team-a", "org-z", trace(5), "u2", base.Add(5*time.Hour), "0.0011", false),
	)
	same := func(stage string) {
		t.Helper()
		// Every figure, both ways.
		cols := `end_user,team_id,organization_id,hour,traces,requests,errors,n_known,n_partial,n_unknown,n_none,priced,cost_usd,tokened,tokens`
		var a, b int
		q := `SELECT count(*) FROM (SELECT ` + cols + ` FROM gateway_end_user_hours EXCEPT SELECT end_user,team_id,coalesce(organization_id,''),(date_trunc('hour',first_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),
 count(*),coalesce(sum(requests),0),count(*) FILTER (WHERE errors>0),count(*) FILTER (WHERE cost_state='known'),count(*) FILTER (WHERE cost_state='partial'),count(*) FILTER (WHERE cost_state='unknown'),count(*) FILTER (WHERE cost_state='none'),
 count(cost_usd),coalesce(sum(cost_usd),0),count(*) FILTER (WHERE input_tokens IS NOT NULL OR output_tokens IS NOT NULL),coalesce(sum(coalesce(input_tokens,0)+coalesce(output_tokens,0)),0)
 FROM gateway_trace_summaries WHERE end_user IS NOT NULL AND end_user<>'' GROUP BY 1,2,3,4) x`
		if err := s.pool.QueryRow(ctx, q).Scan(&a); err != nil {
			t.Fatal(stage, err)
		}
		q2 := `SELECT count(*) FROM (SELECT end_user,team_id,coalesce(organization_id,''),(date_trunc('hour',first_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') FROM gateway_trace_summaries WHERE end_user IS NOT NULL AND end_user<>'' GROUP BY 1,2,3,4
 EXCEPT SELECT end_user,team_id,organization_id,hour FROM gateway_end_user_hours) x`
		if err := s.pool.QueryRow(ctx, q2).Scan(&b); err != nil {
			t.Fatal(stage, err)
		}
		if a != 0 || b != 0 {
			t.Fatalf("%s: the rollup differs from the trace summaries: %d rows not in the summaries, %d groups missing", stage, a, b)
		}
		// A read whose two ends fall inside an hour equals the trace
		// summaries of the range.
		from, to := base.Add(17*time.Minute), base.Add(4*time.Hour+41*time.Minute)
		got, err := s.ListEndUsers(ctx, TraceQuery{Scope: TraceScopeUsers, From: from, To: to, Limit: 50})
		if err != nil {
			t.Fatal(stage, err)
		}
		type fig struct {
			traces, requests, errors int64
			cost                     string
		}
		want := map[[2]string]fig{}
		r, err := s.pool.Query(ctx, `SELECT team_id,end_user,count(*),sum(requests),count(*) FILTER (WHERE errors>0),coalesce(sum(cost_usd),0)::text FROM gateway_trace_summaries WHERE first_at>=$1 AND first_at<$2 AND end_user IS NOT NULL AND end_user<>'' GROUP BY 1,2`, from, to)
		if err != nil {
			t.Fatal(err)
		}
		for r.Next() {
			var k [2]string
			var f fig
			if err := r.Scan(&k[0], &k[1], &f.traces, &f.requests, &f.errors, &f.cost); err != nil {
				t.Fatal(err)
			}
			want[k] = f
		}
		r.Close()
		if len(got) != len(want) {
			t.Fatalf("%s: %d end users read, %d in the summaries", stage, len(got), len(want))
		}
		for _, g := range got {
			w := want[[2]string{g.TeamID, g.EndUser}]
			cost := "0"
			if g.CostUSD != nil {
				cost = *g.CostUSD
			}
			if g.Traces != w.traces || g.Requests != w.requests || g.Errors != w.errors || !sameDecimal(cost, w.cost) {
				t.Fatalf("%s: %s/%s read %+v, summaries %+v", stage, g.TeamID, g.EndUser, g, w)
			}
		}
	}
	same("after the batches")
	// The writer moves first seen exactly (trace 2 left its hour for an
	// earlier one: the hour it left keeps its own first seen).
	var off int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_end_user_hours h JOIN (SELECT end_user,team_id,coalesce(organization_id,'') o,(date_trunc('hour',first_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') hr,min(first_at) f FROM gateway_trace_summaries WHERE end_user<>'' GROUP BY 1,2,3,4) x
 ON x.end_user=h.end_user AND x.team_id=h.team_id AND x.o=h.organization_id AND x.hr=h.hour WHERE h.first_at<>x.f`).Scan(&off); err != nil || off != 0 {
		t.Fatal("first seen of the rollup rows", off, err)
	}
	// A replica of the previous release changes the trace summaries
	// itself (it does not know the rollup): the trigger follows it.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_trace_summaries SET requests=requests+2,cost_usd=coalesce(cost_usd,0)+0.0003 WHERE trace_id=$1`, trace(7)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_trace_summaries(team_id,organization_id,trace_id,first_at,last_at,requests,cost_state,cost_usd,end_user,origin) VALUES('team-a','org-x',$1,$2,$2,1,'known',0.0009,'u1','app')`, trace(90), base.Add(2*time.Hour+5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	same("after a writer of the previous release")
	// A replica of the previous release (no trace lock) creates a trace
	// between this writer's read before and its upsert: the batch adds
	// only its own part.
	tx1, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx1.Exec(ctx, `SELECT set_config('gateway.end_user_rollup','writer',true)`); err != nil {
		t.Fatal(err)
	}
	k := [][2]string{{"team-a", trace(91)}}
	prior, err := readTraceFacts(ctx, tx1, k, true)
	if err != nil || len(prior) != 0 {
		t.Fatal(prior, err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_trace_summaries(team_id,organization_id,trace_id,first_at,last_at,requests,cost_state,cost_usd,input_tokens,end_user,origin) VALUES('team-a','org-x',$1,$2,$2,1,'known',0.001,7,'u3','app')`, trace(91), base.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	in := int64(4)
	d := &traceDelta{team: "team-a", trace: trace(91), organization: "org-x", first: base.Add(3*time.Hour + time.Minute), last: base.Add(3*time.Hour + 2*time.Minute), spans: 1, requests: 1, costState: "known", costs: []string{"0.002"}, input: &in, endUser: "u3", origin: "app"}
	acc, err := upsertTraceSummaries(ctx, tx1, []*traceDelta{d}, 10000)
	if err != nil || acc[k[0]] {
		t.Fatal("the trace should exist already", acc, err)
	}
	now, err := readTraceFacts(ctx, tx1, k, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyEndUserHours(ctx, tx1, prior, now, []*traceDelta{d}, acc); err != nil {
		t.Fatal(err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	same("after a concurrent creator")
	// Two writers of this release create the same traces at once, with
	// different end users and first instants on either side of an hour.
	for i := 0; i < 12; i++ {
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		// The rows are built first: request shares a counter and a random
		// source, so only the writes run at once.
		var rows []SpanRow
		for w, user := range []string{"u1", "u2"} {
			at := base.Add(4*time.Hour - time.Second + time.Duration(w)*2*time.Second)
			rows = append(rows, request("team-a", "org-x", trace(200+i), user, at, "0.0001", false))
		}
		for _, row := range rows {
			wg.Add(1)
			go func(row SpanRow) {
				defer wg.Done()
				_, err := s.WriteSpans(ctx, []SpanRow{row}, 10000, 2)
				errs <- err
			}(row)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	same("after two writers created the same traces at once")
	if _, err := s.RebuildSpanSummaries(ctx, base.Add(-2*time.Hour), base.Add(8*time.Hour)); err != nil {
		t.Fatal(err)
	}
	same("after a summary rebuild")
	if _, err := s.DropSpanPartitionsBefore(ctx, base.Add(2*time.Hour+30*time.Minute), 100); err != nil {
		t.Fatal(err)
	}
	same("after retention")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := finishSpanErasure(ctx, tx, endUserSubjectOf("end_user"), "team-a", "u2", false); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	same("after erasing u2")
	var left int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_end_user_hours WHERE team_id='team-a' AND end_user='u2'`).Scan(&left); err != nil || left != 0 {
		t.Fatal("the erased end user is still in the rollup", left, err)
	}
}

func sameDecimal(a, b string) bool { return isZeroDecimal(decimalDelta([]string{a}, []string{b})) }

func isZeroDecimal(v string) bool {
	for _, c := range v {
		if c != '0' && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

// Two traces of one session with different end users in one
// batch: the earliest trace names the session's end user, as on the
// analytics store, whatever the order of the batch.
func TestSessionEndUserOfOneBatchPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.EnsureSpanPartitions(ctx, []time.Time{now}, 2); err != nil {
		t.Fatal(err)
	}
	row := func(trace, span, user string, at time.Time) SpanRow {
		r := spanTestRow("team-a", trace, span, "", SpanKindRequest, "req-"+span, at, 50*time.Millisecond)
		r.OrganizationID, r.SessionID, r.EndUser = "org-x", "sess-batch", user
		return r
	}
	if _, err := s.WriteSpans(ctx, []SpanRow{row("c3333333333333333333333333333333", "c333333333333331", "late", now), row("d4444444444444444444444444444444", "d444444444444441", "early", now.Add(-time.Second))}, 10000, 2); err != nil {
		t.Fatal(err)
	}
	got, err := s.SessionsOfEndUsers(ctx, nil, []string{"early", "late"})
	if err != nil || len(got) != 1 || got[0].EndUser != "early" {
		t.Fatal("the session's end user", got, err)
	}
}
