package gateway

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

func TestEvaluatorSpanIdentityPostgres(t *testing.T)           { runEvaluatorSpanIdentity(t, false) }
func TestEvaluatorSpanIdentityPostgresClickHouse(t *testing.T) { runEvaluatorSpanIdentity(t, true) }

// On both span engines, with two organizations. A span ID is unique
// only within its trace, and an application that sends its own spans may
// repeat one: two traces that share a span ID each get their own run and
// their own result, live and on demand; a run stored twice is stored once;
// a result written while runs were named by the span ID alone is replaced
// by a later run of its own trace, never taken by another trace; and a
// second organization that uses the very same trace and span IDs has its
// own run and result, which the first never reads.
func runEvaluatorSpanIdentity(t *testing.T, analyticsStore bool) {
	l := &evaluatorLab{tracingLab: newTracingLab(t, analyticsStore, true)}
	ctx := t.Context()
	admin := "/api/v1/admin"
	for _, id := range []string{l.acmeEv.ID, l.globEv.ID} {
		if _, err := l.db.SetEvaluatorStatus(ctx, id, true, nil, store.EvaluatorPaused, "test", "test", ""); err != nil {
			t.Fatal(err)
		}
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["code_evaluators"], c.Features[traceExplorerFlag] = true, true
		c.Evaluation = config.EvaluationConfig{SpanDelay: "0s"}
	})
	// The same span ID everywhere, as an application with a fixed or a
	// badly seeded generator sends it.
	const span = "5ca1ab1e00000001"
	trace := func(n int) string { return strings.Repeat("0", 31) + string(rune('0'+n)) }
	started := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	offered := 0
	offer := func(team, organization, traceID string) {
		t.Helper()
		offered++
		row := store.SpanRow{TeamID: team, OrganizationID: organization, TraceID: traceID, SpanID: span, TraceSource: "caller", Origin: "app", Kind: store.SpanKindApp, Name: "step",
			StartedAt: started.Add(time.Duration(offered) * time.Millisecond), DurationUS: 1000, Status: "ok", CostState: "none", CostResolved: true}
		if !l.s.spans.offerRow(row) {
			t.Fatal("the span writer refused a row")
		}
		l.waitFor("the span of trace "+traceID, func() bool {
			_, err := evalsHost(l.s).ReadStoredSpan(ctx, traceID, span, []string{team})
			return err == nil
		})
	}
	evaluator := func(cookie, csrf, team string) string {
		t.Helper()
		ev := l.call(cookie, csrf, "POST", admin+"/evals/evaluators", `{"team_id":"`+team+`","name":"stepped","scope":"span","filter":"span.kind:app","code":"function evaluate(data) { return true }","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}}`, 201)
		id := ev["id"].(string)
		l.call(cookie, csrf, "POST", admin+"/evals/evaluators/"+id+"/publish", `{}`, 200)
		if l.evaluator(id).Status != store.EvaluatorActive {
			l.call(cookie, csrf, "POST", admin+"/evals/evaluators/"+id+"/status", `{"status":"active"}`, 200)
		}
		return id
	}
	// Results of an evaluator as target -> result ID, read as team's reader.
	results := func(id, team string) map[string]string {
		t.Helper()
		rows, err := eehooks.Evals.ListResults(evalsHost(l.s), ctx, store.EvaluationFilter{Teams: []string{team}, EvaluatorID: id, Limit: 500})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range rows {
			if r.SpanID != span || r.Status != "ok" || r.Assessment != "pass" || r.TeamID != team {
				t.Fatalf("result of %s: %+v", id, r)
			}
			if _, twice := out[r.TraceID]; twice {
				t.Fatalf("two results of %s for trace %s", id, r.TraceID)
			}
			out[r.TraceID] = r.ID
		}
		return out
	}
	targets := func(id string) []string {
		out := []string{}
		for _, j := range l.jobs(id) {
			if j.SpanID != span || j.Target != store.SpanTarget(j.TraceID, span) && j.Target != span {
				t.Fatalf("job of %s: %+v", id, j)
			}
			out = append(out, j.Kind+" "+j.Target)
		}
		sort.Strings(out)
		return out
	}

	// --- spans stored before the evaluators are live ---
	offer(l.acmeTeam, l.acme, trace(1))
	offer(l.acmeTeam, l.acme, trace(2))
	acme := evaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam)
	glob := evaluator(l.globexUser, l.globexUserCSRF, l.globTeam)
	l.s.refreshLiveEvaluators(ctx)

	// A result written while runs were named by the span ID alone, and a
	// run queued in that form afterwards, as a replica of the earlier
	// release queues it during a rollout: the run replaces that result,
	// under the ID it had.
	earlier := evaluatorResultID(acme, store.EvaluatorScopeSpan, span)
	zero := 0.0
	before := store.EvalScore{ID: earlier, TeamID: l.acmeTeam, Name: "stepped", DataType: "boolean", Value: &zero, Source: "code", TargetType: "span", TargetID: store.SpanTarget(trace(1), span), CreatedBy: "evaluator:" + acme}
	before.TraceID, before.SpanID = trace(1), span
	if _, err := l.db.UpsertScore(ctx, before); err != nil {
		t.Fatal(err)
	}
	if n, err := l.db.QueueEvaluatorJobs(ctx, []store.EvaluatorJob{{EvaluatorID: acme, EvaluatorVersion: 1, TeamID: l.acmeTeam, OrganizationID: l.acme, Scope: store.EvaluatorScopeSpan, Target: span, TraceID: trace(1), SpanID: span, Kind: store.EvaluatorJobLive, DueAt: time.Now().Add(-time.Minute)}}); err != nil || n != 1 {
		t.Fatal("the earlier form's run", n, err)
	}
	l.runDue(acme)
	if got := results(acme, l.acmeTeam); len(got) != 1 || got[trace(1)] != earlier {
		t.Fatalf("the earlier result after its span's run: %v, want %s for trace 1", got, earlier)
	}

	// --- live: two traces of one team, and the same IDs in another organization ---
	offer(l.acmeTeam, l.acme, trace(3))
	offer(l.acmeTeam, l.acme, trace(4))
	offer(l.globTeam, l.globex, trace(3))
	l.waitJobs(acme, 3)
	l.waitJobs(glob, 1)
	wantAcme := []string{"live " + span, "live " + store.SpanTarget(trace(3), span), "live " + store.SpanTarget(trace(4), span)}
	sort.Strings(wantAcme)
	if got := targets(acme); strings.Join(got, ",") != strings.Join(wantAcme, ",") {
		t.Fatalf("live runs of the first organization: %v, want %v", got, wantAcme)
	}
	if got := targets(glob); len(got) != 1 || got[0] != "live "+store.SpanTarget(trace(3), span) {
		t.Fatalf("live runs of the second organization: %v", got)
	}
	// The same run stored again (a retry, a second replica) is stored once.
	again := store.EvaluatorJob{EvaluatorID: acme, EvaluatorVersion: 1, TeamID: l.acmeTeam, OrganizationID: l.acme, Scope: store.EvaluatorScopeSpan, Target: store.SpanTarget(trace(3), span), TraceID: trace(3), SpanID: span, Kind: store.EvaluatorJobLive, DueAt: time.Now()}
	if n, err := l.db.QueueEvaluatorJobs(ctx, []store.EvaluatorJob{again}); err != nil || n != 0 {
		t.Fatal("a run queued twice was stored twice", n, err)
	}
	l.runDue(acme)
	l.runDue(glob)
	id := func(evaluator string, n int) string {
		return evaluatorResultID(evaluator, store.EvaluatorScopeSpan, store.SpanTarget(trace(n), span))
	}
	gotAcme := results(acme, l.acmeTeam)
	if len(gotAcme) != 3 || gotAcme[trace(1)] != earlier || gotAcme[trace(3)] != id(acme, 3) || gotAcme[trace(4)] != id(acme, 4) {
		t.Fatalf("live results of the first organization: %v", gotAcme)
	}
	if got := results(glob, l.globTeam); len(got) != 1 || got[trace(3)] != id(glob, 3) {
		t.Fatalf("live results of the second organization: %v", got)
	}
	for _, j := range l.jobs(acme) {
		if j.Status != "done" || j.Outcome != "ok" || j.ResultID != gotAcme[j.TraceID] {
			t.Fatalf("a run of the first organization did not end with its own trace's result: %+v", j)
		}
	}

	// --- on demand: both traces of the shared span in one run ---
	run := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+acme+"/run", `{"targets":[{"trace_id":"`+trace(1)+`","span_id":"`+span+`"},{"trace_id":"`+trace(2)+`","span_id":"`+span+`"},{"trace_id":"`+trace(1)+`","span_id":"`+span+`"}]}`, 202)
	if run["matched"].(float64) != 2 || run["queued"].(float64) != 2 {
		t.Fatal("an on-demand run over two traces of one span ID", run)
	}
	l.runDue(acme)
	gotAcme = results(acme, l.acmeTeam)
	// Trace 1 keeps the result it had (replaced, not doubled); trace 2,
	// never judged, gets its own and not trace 1's.
	if len(gotAcme) != 4 || gotAcme[trace(1)] != earlier || gotAcme[trace(2)] != id(acme, 2) || gotAcme[trace(3)] != id(acme, 3) || gotAcme[trace(4)] != id(acme, 4) {
		t.Fatalf("results after the on-demand run: %v", gotAcme)
	}

	// --- nothing crosses organizations ---
	if got := results(acme, l.globTeam); len(got) != 0 {
		t.Fatal("the second organization reads the first's results", got)
	}
	if got := results(glob, l.acmeTeam); len(got) != 0 {
		t.Fatal("the first organization reads the second's results", got)
	}
	l.get(l.globexUser, "/evals/evaluators/"+acme+"/jobs", 404)
	// The second organization's own run on the very same trace and span.
	run = l.call(l.globexUser, l.globexUserCSRF, "POST", admin+"/evals/evaluators/"+glob+"/run", `{"targets":[{"trace_id":"`+trace(3)+`","span_id":"`+span+`"},{"trace_id":"`+trace(4)+`","span_id":"`+span+`"}]}`, 202)
	if run["matched"].(float64) != 1 || run["queued"].(float64) != 1 {
		t.Fatal("the second organization's run reached a trace of the first", run)
	}
	l.runDue(glob)
	if got := results(glob, l.globTeam); len(got) != 1 || got[trace(3)] != id(glob, 3) {
		t.Fatalf("the second organization's results after its run: %v", got)
	}
	if got := results(acme, l.acmeTeam); len(got) != 4 || got[trace(3)] != id(acme, 3) {
		t.Fatalf("the first organization's results after the second's run: %v", got)
	}
}
