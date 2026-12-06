package gateway

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestJudgeCostWaitsForRetriedUsagePostgres: a judge call whose usage
// write outlasts its 1.5 s bound (the usage table held for 2.5 s) is
// written by the retry, and the judge's cost waits for it: the
// evaluator test pane answers a known cost, and a live result is stored
// with it. Before, both read the ledger before the retry wrote the row and
// called a cost the ledger then held "unknown" (the test pane "partial"
// when another judge call had landed).
func TestJudgeCostWaitsForRetriedUsagePostgres(t *testing.T) {
	l := &evaluatorLab{tracingLab: newTracingLab(t, false, true)}
	// The usage write gets max(1.5 s, admission_timeout): the fixture's 30 s
	// would let it wait for the lock instead of going to the retry.
	l.s.databaseBounds.admission.Store(int64(250 * time.Millisecond))
	ctx := t.Context()
	l.sendIn(testToken, "slow-judge-1", l.traceID(), "", "")
	l.waitJobs(l.acmeEv.ID, 1)

	// holdUsage keeps the usage table from taking a write for 2.5 s; reads
	// go on.
	holdUsage := func() <-chan struct{} {
		t.Helper()
		conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
		if err != nil {
			t.Fatal(err)
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		released := make(chan struct{})
		go func() {
			time.Sleep(2500 * time.Millisecond)
			_ = tx.Commit(context.Background())
			_ = conn.Close(context.Background())
			close(released)
		}()
		return released
	}

	// retried says the judge's first usage write failed and went to the
	// retry: the case under test, not a write that merely waited.
	failures := func() uint64 { return l.s.metrics.Operational().UsageWriteFailures }
	retried := func(before uint64, where string) {
		t.Helper()
		if failures() == before {
			t.Fatalf("%s: the judge's usage write did not go to the retry", where)
		}
	}

	// The test pane.
	before := failures()
	released := holdUsage()
	auto := l.call(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/evaluators/"+l.acmeEv.ID+"/test", `{"mode":"auto","n":1}`, 200)
	<-released
	retried(before, "the test pane")
	rows, _ := auto["rows"].([]any)
	cost, _ := auto["cost"].(map[string]any)
	if len(rows) != 1 || cost["state"] != "known" || rows[0].(map[string]any)["cost_usd"] == nil {
		t.Fatalf("the test pane's cost under a slow usage write: %v", auto)
	}
	judge, _ := rows[0].(map[string]any)["judge_request_id"].(string)
	if n := l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id=$1 AND v.state='known' AND v.amount_usd=$2::numeric`, judge, cost["known_usd"]); n != 1 {
		t.Fatalf("the ledger holds %d known rows of %s at %v", n, judge, cost["known_usd"])
	}

	// A live result, written by the worker.
	before = failures()
	released = holdUsage()
	l.runDue(l.acmeEv.ID)
	<-released
	retried(before, "a live result")
	results := l.resultsOf(l.acmeEv.ID)
	if len(results) != 1 || results[0].JudgeCostState != "known" || results[0].JudgeCostUSD == nil {
		t.Fatalf("a live result under a slow usage write: %+v", results)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id=$1 AND v.state='known' AND v.amount_usd=$2::numeric`, results[0].JudgeRequestID, *results[0].JudgeCostUSD); n != 1 {
		t.Fatalf("the ledger holds %d known rows of %s at %s", n, results[0].JudgeRequestID, *results[0].JudgeCostUSD)
	}
	if err := l.s.FlushUsageRetries(ctx); err != nil {
		t.Fatal(err)
	}
}
