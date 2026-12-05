package gateway

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// labSQL is a lab's own connection or pool.
type labSQL interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Test helpers for live evaluation on the one evaluator model: the labs
// that made a live rule before evaluators now make the evaluator itself
// live, and the conversion of the rules of before is tested from rule rows
// written as they were stored.

// evaluatorsLive turns on evaluators and what it requires, with no wait
// before a span is judged.
func evaluatorsLive(c *config.Config) {
	for _, f := range []string{"evals", "eval_capture", "span_store", evaltypes.EvaluationResultsFlag, evaltypes.EvaluationTracingFlag, corekit.TraceQueryFlag, evaltypes.EvaluatorsFlag} {
		c.Features[f] = true
	}
	if c.Evaluation.SpanDelay == "" {
		c.Evaluation.SpanDelay = "0s"
	}
}

// goLive publishes an evaluator on span traffic of its team (the filter,
// the sampling) and activates it; the span writer matches it from then on.
func goLive(t testing.TB, s *Server, db *store.Store, id, filter string, rate float64) store.EvalEvaluator {
	t.Helper()
	ctx := context.Background()
	ev, err := db.GetEvaluator(ctx, id, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	ev.Scope, ev.Filter, ev.SampleRate = store.EvaluatorScopeSpan, filter, rate
	if ev, err = db.SaveEvaluator(ctx, ev, store.EvaluatorSave{}, "test", ""); err != nil {
		t.Fatal(err)
	}
	if ev, err = db.PublishEvaluator(ctx, ev.ID, true, nil, ev.Version, "test", ""); err != nil {
		t.Fatal(err)
	}
	if ev, err = db.SetEvaluatorStatus(ctx, ev.ID, true, nil, store.EvaluatorActive, "", "test", ""); err != nil {
		t.Fatal(err)
	}
	s.refreshLiveEvaluators(ctx)
	return ev
}

// evalsLoop is one of the evaluation module's background loops, as the
// gateway starts them (eehooks.Evals.StartWorkers): a test runs the ones it
// needs, for as long as it needs them.
func evalsLoop(t testing.TB, s *Server, name string) func(context.Context) {
	t.Helper()
	var found func(context.Context)
	eehooks.Evals.StartWorkers(serverHost{s}, context.Background(), func(n string, loop func(context.Context)) {
		if n == name {
			found = loop
		}
	})
	if found == nil {
		t.Fatalf("the evaluation module starts no %s", name)
	}
	return found
}

// applyDeclaredEvaluators applies the evaluators the configuration
// declares, as the gateway does when it starts the module's workers,
// without starting any of them.
func applyDeclaredEvaluators(s *Server) {
	eehooks.Evals.StartWorkers(serverHost{s}, context.Background(), func(string, func(context.Context)) {})
}

// startEvaluatorQueue runs the loop that stores the runs the span writer
// matched, for the test's lifetime.
func startEvaluatorQueue(t testing.TB, s *Server) {
	t.Helper()
	loop := evalsLoop(t, s, "evaluatorQueueLoop")
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); loop(ctx) }()
	t.Cleanup(func() { stop(); <-done })
}

// runDueEvaluatorJobs runs the evaluator jobs that are due now on the
// module's own job loop, as the gateway starts it, and returns how many
// were due. It stops the loop once each of them left the queue or came back
// to it for a later attempt, so a job that becomes due afterwards waits for
// the next call.
func runDueEvaluatorJobs(t testing.TB, s *Server, q labSQL) int {
	t.Helper()
	var due []int64
	if err := q.QueryRow(context.Background(), `SELECT coalesce(array_agg(id),'{}') FROM gateway_eval_jobs WHERE status='pending' AND next_at<=now() AND evaluator_id IS NOT NULL`).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if len(due) == 0 {
		return 0
	}
	loop := evalsLoop(t, s, "evaluatorJobLoop")
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); loop(ctx) }()
	defer func() { stop(); <-done }()
	deadline := time.Now().Add(90 * time.Second)
	for {
		var left int
		if err := q.QueryRow(context.Background(), `SELECT count(*) FROM gateway_eval_jobs WHERE id=ANY($1) AND (status='running' OR (status='pending' AND next_at<=now()))`, due).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			return len(due)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d due evaluator jobs did not run", left, len(due))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// legacyRuleRow writes a live rule as the gateway stored it before
// evaluators, for the conversion (foldRules) to take.
func legacyRuleRow(t testing.TB, q labSQL, id, team, name, evaluatorID string, rate float64, filter string) {
	t.Helper()
	if filter == "" {
		filter = "{}"
	}
	if !json.Valid([]byte(filter)) {
		t.Fatal("filter", filter)
	}
	if _, err := q.Exec(context.Background(), `INSERT INTO gateway_eval_rules(id,team_id,name,evaluator_id,sample_rate,models,filter,status,created_by,created_at) VALUES($1,$2,$3,$4,$5,'{}',$6::jsonb,'active','test',clock_timestamp())`,
		id, team, name, evaluatorID, rate, filter); err != nil {
		t.Fatal(err)
	}
}

// runRequestJobs runs now, on the worker's own path, the pending runs of a
// team's request (as old enough runs, past the grace of a late capture),
// and leaves every other pending run alone. It returns how many ran.
func runRequestJobs(t testing.TB, s *Server, db *store.Store, pool labSQL, team, requestID string) int {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE gateway_eval_jobs SET next_at=now()+interval '1 hour' WHERE status='pending' AND evaluator_id IS NOT NULL AND NOT (team_id=$1 AND request_id=$2)`, team, requestID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE gateway_eval_jobs SET next_at=now(),created_at=created_at-interval '5 minutes' WHERE status='pending' AND team_id=$1 AND request_id=$2`, team, requestID); err != nil {
		t.Fatal(err)
	}
	return runDueEvaluatorJobs(t, s, pool)
}

// requestJobs counts a team's runs of a request.
func requestJobs(t testing.TB, q labSQL, team, requestID string) int {
	t.Helper()
	var n int
	if err := q.QueryRow(context.Background(), `SELECT count(*) FROM gateway_eval_jobs WHERE evaluator_id IS NOT NULL AND team_id=$1 AND request_id=$2`, team, requestID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
