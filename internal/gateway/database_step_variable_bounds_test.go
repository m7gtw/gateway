package gateway

import (
	"context"
	"testing"
	"time"
)

// Two database steps kept a fixed bound in a variable the
// first timeout check did not follow (the value was reassigned before
// use). Each now takes storage.database.background_timeout; as in
// database_step_families_test.go, a lock held longer than the old fixed
// bound and within the fixtures' generous 30 s bound proves it, and the
// timings assert only lower bounds.

// The content capture record is written after the request: it had a fixed
// 3 s (5 s with attachments), so a table held longer lost the audit record
// (the request side before the provider call and the full record after it
// both gave up). Held 6.5 s, past both, it is written.
func TestContentCaptureWriteFollowsTheBackgroundBoundPostgres(t *testing.T) {
	lab := newContentLab(t)
	if lab.s.backgroundBound() < 10*time.Second {
		t.Fatal("the fixture's background bound", lab.s.backgroundBound())
	}
	if w := lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{"capture":"both"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	locks := &stepLab{t: t, sql: queueConn(t)}
	released := locks.hold(6500*time.Millisecond, "gateway_content_captures")
	start := time.Now()
	w := lab.chat(t, lab.keyA, "cc-held", contentPrompt)
	took := time.Since(start)
	<-released
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if n := lab.count(t, "request_id='cc-held' AND team_id=$1 AND captured='both'", lab.teamA.ID); n != 1 || took < 6*time.Second {
		t.Fatal("a capture held 6.5 s under the fixture's 30 s background bound was not written", n, took)
	}
}

// A queue job's outcome is recorded by a background step: it had a fixed
// 5 s, so a job delivered while the queue table was held longer stayed
// leased and was delivered again after its visibility timeout. Held 5.6 s,
// it is recorded done.
func TestQueueJobCompletionFollowsTheBackgroundBoundPostgres(t *testing.T) {
	old := logRetryBase
	logRetryBase = time.Millisecond
	t.Cleanup(func() { logRetryBase = old })
	l := newStepLab(t)
	s := l.s
	dest := newQueueDestination(t)
	enableQueues(s, dest.srv.URL)
	dest.status.Store(503)
	spillRecord(t, s, `{"request_id":"req-held"}`)
	dest.status.Store(200)
	q, p, ok := s.durableQueue(logDeliveryQueue)
	if !ok {
		t.Fatal("no log delivery queue")
	}
	// No lease renewal while the table is held: only the completion waits.
	p.HeartbeatSeconds, p.VisibilityTimeoutSeconds = 60, 120
	claimed, err := s.store.ClaimQueueJobs(context.Background(), logDeliveryQueue, "held/1", time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatal(claimed, err)
	}
	released := l.hold(5600*time.Millisecond, "gateway_queue_jobs")
	start := time.Now()
	s.runQueueJob(q, p, claimed[0])
	wait, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !s.bg.wait(wait) {
		t.Fatal("the job did not finish")
	}
	took := time.Since(start)
	<-released
	if dest.ok.Load() != 1 {
		t.Fatal("deliveries", dest.ok.Load())
	}
	var status string
	if err := l.sql.QueryRow(context.Background(), `SELECT status FROM gateway_queue_jobs WHERE id=$1`, claimed[0].ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "done" || took < 5*time.Second {
		t.Fatal("a completion held 5.6 s under the fixture's 30 s background bound was not recorded", status, took)
	}
}
