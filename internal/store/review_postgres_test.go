package store

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A reviewer's seat on an item is decided on committed rows, so
// reviewers racing for an item never hold more seats than it asks for; an
// expired lock frees its seat; a skip is remembered.
func TestReviewSeatsUnderConcurrencyPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_queues(id,team_id,name,score_names,annotators_per_item,lock_timeout_seconds) VALUES('q1','team-a','pairs','{helpful}',2,120)`); err != nil {
		t.Fatal(err)
	}
	q, err := s.GetQueue(ctx, "q1", true, nil)
	if err != nil || q.AnnotatorsPerItem != 2 || q.Scope != "any" || !q.CommentsEnabled || q.LockTimeoutSeconds != 120 {
		t.Fatalf("queue %+v %v", q, err)
	}
	// A trace the request log does not hold is scoped by the span read
	// itself, so it needs no other row here.
	a, b := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if n, err := s.AddQueueItems(ctx, "q1", []QueueItem{{TargetType: "trace", TargetID: a}}, q.AnnotatorsPerItem, "admin"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	reviewers := []string{"r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"}
	var wg sync.WaitGroup
	got := make([]error, len(reviewers))
	for i, r := range reviewers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, got[i] = s.NextQueueItem(ctx, ReviewClaim{Queue: q, Reviewer: r, Multi: true})
		}()
	}
	wg.Wait()
	seats, held := 0, []string{}
	for i, err := range got {
		switch {
		case err == nil:
			seats++
			held = append(held, reviewers[i])
		case !errors.Is(err, ErrIdentityNotFound):
			t.Fatal(reviewers[i], err)
		}
	}
	if seats != 2 {
		t.Fatalf("%d reviewers hold an item that asks for 2", seats)
	}
	// A third reviewer is refused by name, and the holders keep their item.
	other := "late"
	if _, _, err := s.ClaimQueueItem(ctx, ReviewClaim{Queue: q, Reviewer: other, Multi: true}, "trace", a); !errors.Is(err, ErrReviewSeats) {
		t.Fatal("a third seat", err)
	}
	if it, _, err := s.NextQueueItem(ctx, ReviewClaim{Queue: q, Reviewer: held[0], Multi: true}); err != nil || it.TargetID != a {
		t.Fatal("a holder lost the item", it, err)
	}
	// One lock expires: its seat is free for the next reviewer.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_eval_queue_reviews SET locked_until=now()-interval '1 second' WHERE reviewer=$1`, held[1]); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ClaimQueueItem(ctx, ReviewClaim{Queue: q, Reviewer: other, Multi: true}, "trace", a); err != nil {
		t.Fatal("the freed seat", err)
	}
	// The item is done at its second finished review.
	if it, err := s.CompleteReview(ctx, ReviewClaim{Queue: q, Reviewer: held[0], Multi: true}, "trace", a, []ReviewAnswer{{Name: "helpful", DataType: "boolean"}}, nil); err != nil || it.Status != "pending" {
		t.Fatal("first of two reviews", it.Status, err)
	}
	if it, err := s.CompleteReview(ctx, ReviewClaim{Queue: q, Reviewer: other, Multi: true}, "trace", a, nil, func(done QueueItem) map[string]QueueFinal {
		return map[string]QueueFinal{"helpful": {State: "tie", Disagreement: true, Annotators: len(done.Reviews)}}
	}); err != nil || it.Status != "completed" || len(it.Reviews) != 2 || it.CompletedBy != other || !it.Unresolved || it.Finals["helpful"].Annotators != 2 {
		t.Fatalf("second review %+v %v", it, err)
	}
	if _, _, err := s.ClaimQueueItem(ctx, ReviewClaim{Queue: q, Reviewer: "r9", Multi: true}, "trace", a); !errors.Is(err, ErrEvalState) {
		t.Fatal("a completed item was claimed", err)
	}
	// A skipped item is not offered again, and frees the seat.
	if _, err := s.AddQueueItems(ctx, "q1", []QueueItem{{TargetType: "trace", TargetID: b}}, 1, "admin"); err != nil {
		t.Fatal(err)
	}
	claim := ReviewClaim{Queue: q, Reviewer: "r1", Multi: true}
	if it, _, err := s.NextQueueItem(ctx, claim); err != nil || it.TargetID != b {
		t.Fatal(it, err)
	}
	if err := s.SkipQueueItem(ctx, claim, "trace", b); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.NextQueueItem(ctx, claim); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal("a skipped item came back", err)
	}
	if _, _, err := s.ClaimQueueItem(ctx, claim, "trace", b); !errors.Is(err, ErrEvalState) {
		t.Fatal("a skip is the reviewer's last word on the item", err)
	}
	if err := s.SkipQueueItem(ctx, claim, "trace", a); !errors.Is(err, ErrEvalState) {
		t.Fatal("a completed item was skipped", err)
	}
	// The finals of the completed item are stored with its completion, and
	// one field is settled without touching the others.
	if it, err := s.SetQueueItemFinal(ctx, "q1", "trace", a, "grade", QueueFinal{State: "mean", Disagreement: true, Annotators: 2}, true, "", ""); err != nil || !it.Unresolved || len(it.Finals) != 2 {
		t.Fatalf("a second field %+v %v", it, err)
	}
	if it, err := s.SetQueueItemFinal(ctx, "q1", "trace", a, "helpful", QueueFinal{State: "resolved", Disagreement: true, Annotators: 2, DecidedBy: "lead"}, false, "lead", "req"); err != nil || it.Unresolved || !it.Disagreement || it.Finals["grade"].State != "mean" {
		t.Fatalf("a settled field %+v %v", it, err)
	}
	// A value the gateway worked out never replaces one a person settled,
	// and the mean still without a result is what the worker picks up, a
	// bounded number of times.
	if _, err := s.SetQueueItemFinal(ctx, "q1", "trace", a, "helpful", QueueFinal{State: "majority", Annotators: 2}, true, "", ""); !errors.Is(err, ErrEvalState) {
		t.Fatal("a computed final replaced a settled one", err)
	}
	for i := 0; i < UnwrittenFinalAttempts; i++ {
		if got, err := s.UnwrittenFinals(ctx, 10); err != nil || len(got) != 1 || got[0].TargetID != a {
			t.Fatalf("attempt %d: %+v %v", i, got, err)
		}
	}
	if got, err := s.UnwrittenFinals(ctx, 10); err != nil || len(got) != 0 {
		t.Fatal("a final that cannot be written is tried forever", got, err)
	}
	if p, err := s.QueueProgressFor(ctx, claim); err != nil || p.Skipped != 1 || p.Remaining != 0 {
		t.Fatalf("progress %+v %v", p, err)
	}
	if it, _, err := s.NextQueueItem(ctx, ReviewClaim{Queue: q, Reviewer: "r2", Multi: true}); err != nil || it.TargetID != b {
		t.Fatal("the skipped item goes to someone else", it, err)
	}
	// An item assigned by name is only its assignees', unless the
	// reviewer may take any item.
	if _, err := s.AssignQueueItems(ctx, "q1", []QueueItem{{TargetType: "trace", TargetID: b}}, []string{"r5"}, "admin", "req"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ClaimQueueItem(ctx, ReviewClaim{Queue: q, Reviewer: "r6", Multi: true}, "trace", b); !errors.Is(err, ErrReviewNotAssigned) {
		t.Fatal("an item of other people was claimed", err)
	}
	if err := s.RemoveQueueItem(ctx, "q1", "trace", a); !errors.Is(err, ErrEvalState) {
		t.Fatal("a reviewed item was removed", err)
	}
	// With review v2 off, an item that asked for two and holds one
	// finished review is offered again and completes at its next review.
	c := "cccccccccccccccccccccccccccccccc"
	if _, err := s.AddQueueItems(ctx, "q1", []QueueItem{{TargetType: "trace", TargetID: c}}, 2, "admin"); err != nil {
		t.Fatal(err)
	}
	if it, err := s.CompleteReview(ctx, ReviewClaim{Queue: q, Reviewer: "r1", Multi: true}, "trace", c, nil, nil); err != nil || it.Status != "pending" {
		t.Fatal("first of two", it.Status, err)
	}
	off := ReviewClaim{Queue: q, Reviewer: "r2"}
	if it, _, err := s.ClaimQueueItem(ctx, off, "trace", c); err != nil || it.TargetID != c {
		t.Fatal("flag off: a partly reviewed item is stuck", err)
	}
	if it, err := s.CompleteReview(ctx, off, "trace", c, nil, nil); err != nil || it.Status != "completed" {
		t.Fatal("flag off: the next review completes the item", it.Status, err)
	}
}

// An automation's caps are decided on its row with every add, so
// concurrent sweeps never pass max_items or daily_cap; a failing sweep is
// counted and pauses the automation.
func TestAutomationCapsUnderConcurrencyPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_queues(id,team_id,name,score_names) VALUES('q1','team-a','failures','{helpful}')`); err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateAutomation(ctx, Automation{ID: "auto_" + "ab12cd34ef56ab12cd34ef56", TeamID: "team-a", Name: "cap", Scope: "traces", Destination: "queue", DestinationID: "q1", SampleRate: 1, MaxItems: 5, DailyCap: 3, Status: "active", Owner: "u1"}, 20, "req")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	added, capped := 0, 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, _, err := s.AutomationQueueItem(ctx, a, "trace", string(rune('a'+i))+"0000000000000000000000000000000", 1, "")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, ErrAutomationCapped):
				capped++
			case err != nil:
				t.Error(err)
			case ok:
				added++
			}
		}()
	}
	wg.Wait()
	if added != 3 || capped != 13 {
		t.Fatalf("daily cap of 3: %d added, %d refused", added, capped)
	}
	got, err := s.GetAutomation(ctx, a.ID, true, nil)
	if err != nil || got.Added != 3 || got.AddedToday != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	// Yesterday's adds leave today's share whole; max_items still holds.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_automation_matches SET added_at=added_at-interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	added = 0
	for i := 0; i < 6; i++ {
		ok, _, err := s.AutomationQueueItem(ctx, a, "trace", "f"+string(rune('a'+i))+"000000000000000000000000000000", 1, "")
		if ok {
			added++
		} else if !errors.Is(err, ErrAutomationCapped) {
			t.Fatal(err)
		}
	}
	if added != 2 {
		t.Fatalf("max_items of 5: %d more added after 3", added)
	}
	// An item the queue already holds is remembered, not counted.
	b, err := s.CreateAutomation(ctx, Automation{ID: "auto_" + "0012cd34ef56ab12cd34ef56", TeamID: "team-a", Name: "dup", Scope: "traces", Destination: "queue", DestinationID: "q1", SampleRate: 1, MaxItems: 5, Status: "active", Owner: "u1"}, 20, "req")
	if err != nil {
		t.Fatal(err)
	}
	if ok, fresh, err := s.AutomationQueueItem(ctx, b, "trace", "fa000000000000000000000000000000", 1, ""); err != nil || ok || !fresh {
		t.Fatal("a duplicate of the queue", ok, fresh, err)
	}
	if got, _ := s.GetAutomation(ctx, b.ID, true, nil); got.Added != 0 || got.AddedToday != 0 {
		t.Fatalf("a duplicate was counted: %+v", got)
	}
	// Failed sweeps keep the cursor and are counted; the twentieth pauses.
	for i := 0; i < AutomationMaxFailures; i++ {
		if err := s.RecordAutomationSweep(ctx, b.ID, AutomationSweep{CursorAt: got.CursorAt.Add(time.Hour), Error: "boom", Failed: true}); err != nil {
			t.Fatal(err)
		}
	}
	failing, _ := s.GetAutomation(ctx, b.ID, true, nil)
	if failing.Status != "paused" || failing.PausedReason != "sweep_failing" || failing.Failures != AutomationMaxFailures || !failing.CursorAt.Equal(b.CursorAt) {
		t.Fatalf("a failing automation: %+v", failing)
	}
	// Deleting it lets the purge drop what it remembered.
	if err := s.DeleteAutomation(ctx, b.ID, "u1", "req"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PurgeAutomationMatches(ctx, 30*24*time.Hour); err != nil || n != 1 {
		t.Fatal("purge of a deleted automation's matches", n, err)
	}
}

// An automation looks forward from the moment it is created or resumed on
// the gateway's clock, the one that stamps the traces it matches, even
// when the database's clock runs ahead: a trace recorded right after a
// resume is never passed over.
func TestAutomationForwardBoundaryOnGatewayClockPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	// The database's clock an hour ahead of the gateway's: in what its
	// statements compute and in its column defaults.
	for _, stmt := range []string{
		`CREATE SCHEMA clock_ahead`,
		`CREATE FUNCTION clock_ahead.clock_timestamp() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$SELECT pg_catalog.clock_timestamp()+interval '1 hour'$$`,
		`CREATE FUNCTION clock_ahead.now() RETURNS timestamptz LANGUAGE sql STABLE AS $$SELECT pg_catalog.now()+interval '1 hour'$$`,
		`ALTER TABLE gateway_automations ALTER COLUMN active_from SET DEFAULT pg_catalog.clock_timestamp()+interval '1 hour', ALTER COLUMN cursor_at SET DEFAULT pg_catalog.clock_timestamp()+interval '1 hour'`,
	} {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			t.Fatal(stmt, err)
		}
	}
	cfg := s.pool.Config()
	cfg.ConnConfig.RuntimeParams["search_path"] = "clock_ahead,pg_catalog,public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ahead := &Store{pool: pool}
	t.Cleanup(ahead.Close)
	var db time.Time
	if err := ahead.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&db); err != nil {
		t.Fatal(err)
	}
	if skew := time.Until(db); skew < 50*time.Minute {
		t.Fatalf("the database's clock is not ahead: %v", skew)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_queues(id,team_id,name,score_names) VALUES('q1','team-a','failures','{helpful}')`); err != nil {
		t.Fatal(err)
	}
	within := func(what string, got Automation, from, to time.Time) {
		t.Helper()
		if got.ActiveFrom.Before(from) || got.ActiveFrom.After(to) || !got.CursorAt.Equal(got.ActiveFrom) {
			t.Fatalf("%s: looks forward from %v (cursor %v), not from the call (%v to %v) on the gateway's clock", what, got.ActiveFrom, got.CursorAt, from, to)
		}
	}
	from := time.Now()
	a, err := ahead.CreateAutomation(ctx, Automation{ID: "auto_" + "ab12cd34ef56ab12cd34ef56", TeamID: "team-a", Name: "boundary", Scope: "traces", Destination: "queue", DestinationID: "q1", SampleRate: 1, MaxItems: 5, Status: "active", Owner: "u1"}, 20, "req")
	if err != nil {
		t.Fatal(err)
	}
	within("created", a, from, time.Now())
	a.Status, a.PausedReason = "paused", "cap_reached"
	if a, err = ahead.UpdateAutomation(ctx, a, false, "req"); err != nil {
		t.Fatal(err)
	}
	a.Status, a.PausedReason = "active", ""
	from = time.Now()
	resumed, err := ahead.UpdateAutomation(ctx, a, true, "req")
	if err != nil {
		t.Fatal(err)
	}
	within("resumed", resumed, from, time.Now())
}

// "My items" lists an item only while it still has a seat for the person,
// by NextQueueItem's rule; and the final lock of a field is held by one
// writer at a time.
func TestReviewWorkSeatsAndFinalLockPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_queues(id,team_id,name,score_names,annotators_per_item,assignees) VALUES('qw','team-a','three named','{helpful}',2,'{u1,u2,u3}')`); err != nil {
		t.Fatal(err)
	}
	q, err := s.GetQueue(ctx, "qw", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	trace := "cccccccccccccccccccccccccccccccc"
	if _, err := s.AddQueueItems(ctx, "qw", []QueueItem{{TargetType: "trace", TargetID: trace}}, 2, "admin"); err != nil {
		t.Fatal(err)
	}
	pending := func(who string) int {
		t.Helper()
		work, err := s.ReviewWorkFor(ctx, who, true, nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, w := range work {
			n += w.Pending
		}
		return n
	}
	if pending("u3") != 1 {
		t.Fatal("the item is u3's to take")
	}
	claim := func(who string) ReviewClaim { return ReviewClaim{Queue: q, Reviewer: who, Multi: true} }
	for _, who := range []string{"u1", "u2"} {
		if _, _, err := s.ClaimQueueItem(ctx, claim(who), "trace", trace); err != nil {
			t.Fatal(who, err)
		}
	}
	// Both seats held: nothing for u3, though the item is still pending.
	if pending("u3") != 0 {
		t.Fatal("My items lists an item whose seats are all held")
	}
	if _, err := s.CompleteReview(ctx, claim("u1"), "trace", trace, []ReviewAnswer{{Name: "helpful", DataType: "boolean"}}, nil); err != nil {
		t.Fatal(err)
	}
	// u2's lock expires: its seat is free again for u3.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_eval_queue_reviews SET locked_until=now()-interval '1 second' WHERE reviewer='u2'`); err != nil {
		t.Fatal(err)
	}
	if pending("u3") != 1 {
		t.Fatal("an expired lock did not free its seat in My items")
	}

	// The final lock: a second holder waits for the first to release.
	release, err := s.LockQueueItemFinal(ctx, "qw", "trace", trace, "helpful")
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan struct{})
	go func() {
		second, err := s.LockQueueItemFinal(ctx, "qw", "trace", trace, "helpful")
		if err == nil {
			second()
		}
		close(acquired)
	}()
	select {
	case <-acquired:
		t.Fatal("two writers held the final lock of one field")
	case <-time.After(300 * time.Millisecond):
	}
	// Another field of the item is not held.
	other, err := s.LockQueueItemFinal(ctx, "qw", "trace", trace, "tone")
	if err != nil {
		t.Fatal(err)
	}
	other()
	release()
	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("the final lock was not released")
	}
}
