package store

import (
	"strings"
	"testing"
	"time"
)

func TestRequestJourneyFinancialRowsFollowTheRecordedOrganizationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	// The team is now in org_b. The requests in both organizations reused
	// the same request and trace IDs, so only the recorded organization
	// distinguishes their reservations and receipts.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_organizations(id,name,source) VALUES('org_a','A','console'),('org_b','B','console');
INSERT INTO gateway_teams(id,name,source,organization_id) VALUES('moved','Moved','console','org_b');
INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,organization_id)
VALUES(now()-interval '2 minutes','journey-reused','shared-trace','p','k','moved','chat','m','a',200,1,'org_a'),
      (now()-interval '1 minute','journey-reused','shared-trace','p','k','moved','chat','m','a',200,1,'org_b');
INSERT INTO gateway_quota_reservations(id,request_id,trace_id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,organization_id)
VALUES(repeat('a',32),'journey-reused','shared-trace','k','moved','m','a','m','reserved',1,100,'org_a'),
      (repeat('b',32),'journey-reused','shared-trace','k','moved','m','a','m','reserved',1,200,'org_b');
INSERT INTO gateway_durable_usage(internal_event_id,request_id,trace_id,principal,key_id,team,operation,model,reason,organization_id)
VALUES(repeat('a',32),'journey-reused','shared-trace','p','k','moved','chat','m','receipt-a','org_a'),
      (repeat('b',32),'journey-reused','shared-trace','p','k','moved','chat','m','receipt-b','org_b');`); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, scope, organization, reservation, receipt string
	}{
		{"former organization", OrganizationScope("org_a"), "org_a", strings.Repeat("a", 32), "receipt-a"},
		{"current organization", OrganizationScope("org_b"), "org_b", strings.Repeat("b", 32), "receipt-b"},
		{"current team", "moved", "org_b", strings.Repeat("b", 32), "receipt-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.RequestJourney(ctx, "journey-reused", []string{tc.scope}, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Events) != 1 || got.Events[0].Organization != tc.organization {
				t.Errorf("events for %s: %+v", tc.organization, got.Events)
			}
			if len(got.Reservations) != 1 || got.Reservations[0].ID != tc.reservation {
				t.Errorf("reservations for %s: %+v", tc.organization, got.Reservations)
			}
			if len(got.Receipts) != 1 || got.Receipts[0].Reason != tc.receipt {
				t.Errorf("receipts for %s: %+v", tc.organization, got.Receipts)
			}
		})
	}
}

// A session's captured turns are those recorded in the team's
// current organization. The team sent request ID R in its former
// organization, with a capture in each store, and again in a session after
// it moved. The session's request log row is the current organization's,
// so a join by request ID alone served the former organization's captures
// as the session's turns: the evaluation store keeps one capture per team
// and request ID (the new one is never written), and the content store had
// only the former one when the new request was not captured for
// evaluation. A capture that records no organization keeps the join alone.
func TestSessionCapturesFollowTheRecordedOrganizationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_organizations(id,name,source) VALUES('org_a','A','console'),('org_b','B','console');
INSERT INTO gateway_teams(id,name,source,organization_id) VALUES('moved','Moved','console','org_b')`); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	for _, row := range []struct {
		request, session, organization string
		at                             time.Time
	}{{"r-reused", "s-before", "org_a", before}, {"r-reused", "s-after", "org_b", before.Add(30 * time.Minute)}, {"r-legacy", "s-after", "org_b", before.Add(31 * time.Minute)}, {"r-reused2", "s-before", "org_a", before.Add(40 * time.Minute)}, {"r-reused2", "s-after", "org_b", before.Add(70 * time.Minute)}} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,session_id,organization_id) VALUES($1,$2,'','p','k','moved','chat','m','a',200,1,$3,$4)`, row.at, row.request, row.session, row.organization); err != nil {
			t.Fatal(err)
		}
	}
	until := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Microsecond)
	// The former organization's captures of the reused ID, and one of an
	// earlier release (no organization) of a request only the session made.
	if err := s.StoreCapture(ctx, Capture{RequestID: "r-reused", TeamID: "moved", Organization: "org_a", Model: "m", Content: []byte("former"), ExpiresAt: until}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.StoreCapture(ctx, Capture{RequestID: "r-legacy", TeamID: "moved", Model: "m", Content: []byte("legacy"), ExpiresAt: until}, nil); err != nil {
		t.Fatal(err)
	}
	if err := insertContentCapture(ctx, s.pool, ContentCapture{ID: "cc_" + strings.Repeat("a", 32), RequestID: "r-reused", TeamID: "moved", KeyID: "k", Model: "m", Operation: "chat", Status: 200, Captured: "both", KeyRef: strings.Repeat("b", 16), WrappedKey: []byte("w"), Ciphertext: []byte("c"), OccurredAt: before, ExpiresAt: until, Purposes: []string{"evaluation"}, Organization: "org_a"}); err != nil {
		t.Fatal(err)
	}
	// A content record of an earlier release (no organization) of the
	// other reused ID, captured with the former organization's request: the
	// time rule places it there, so it is not the session's either.
	if err := insertContentCapture(ctx, s.pool, ContentCapture{ID: "cc_" + strings.Repeat("c", 32), RequestID: "r-reused2", TeamID: "moved", KeyID: "k", Model: "m", Operation: "chat", Status: 200, Captured: "both", KeyRef: strings.Repeat("b", 16), WrappedKey: []byte("w"), Ciphertext: []byte("c"), OccurredAt: before.Add(40 * time.Minute), ExpiresAt: until, Purposes: []string{"evaluation"}}); err != nil {
		t.Fatal(err)
	}
	if n := 0; s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_team_captures WHERE organization_id IS NULL AND request_id='r-legacy'`).Scan(&n) != nil || n != 1 {
		t.Fatalf("a capture with no organization is written as NULL: %d", n)
	}
	got, total, err := s.SessionCaptures(ctx, "moved", "s-after", 10)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(got) != 1 || got[0].RequestID != "r-legacy" {
		t.Errorf("the session after the move: %d requests, captures %+v (want 3, only the earlier release's capture of a request only the session made)", total, got)
	}
	// The former organization's session is not the team's any more.
	if got, total, err := s.SessionCaptures(ctx, "moved", "s-before", 10); err != nil || total != 0 || len(got) != 0 {
		t.Errorf("the session before the move: %d requests, %+v, %v", total, got, err)
	}
	if kept, err := s.ContentCaptureKept(ctx, "moved", "r-reused"); err != nil || kept {
		t.Errorf("the former organization's content record answers for the team: %v %v", kept, err)
	}
}

// What a comment and a review queue item record as they are written,
// with no clock in the decision. The team is in org_b now.
func TestTargetOrganizationAtWritePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_organizations(id,name,source) VALUES('org_a','A','console'),('org_b','B','console');
INSERT INTO gateway_teams(id,name,source,organization_id) VALUES('moved','Moved','console','org_b');
INSERT INTO gateway_eval_queues(id,team_id,name,score_names) VALUES('q_moved','moved','review','{}')`); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour).UTC()
	// r-both: sent in org_a and again in org_b. r-former: only in org_a.
	// r-mixed: a row with no organization (organizations off at the time)
	// and one in org_a. r-none: only a row with no organization.
	for i, row := range [][2]string{{"r-both", "org_a"}, {"r-both", "org_b"}, {"r-former", "org_a"}, {"r-mixed", ""}, {"r-mixed", "org_a"}, {"r-none", ""}} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,organization_id) VALUES($1,$2,'','p','k','moved','chat','m','a',200,1,NULLIF($3,''))`, at.Add(time.Duration(i)*time.Minute), row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []struct {
		target, organization, want string
	}{
		{"r-both", "org_b", "org_b"},
		{"r-former", "org_b", "org_a"},
		// A row with no organization is admitted by the target check, so the
		// writer may be the team's own: the comment is current's, never the
		// former organization's.
		{"r-mixed", "org_b", "org_b"},
		{"r-none", "org_b", "org_b"},
		// Organizations off: the comment records none, as the request log.
		{"r-both", "", ""},
	} {
		comment := EvalComment{ID: "cm_" + strings.Repeat(string(rune('a'+i)), 24), TeamID: "moved", TargetType: "request", TargetID: c.target, Content: "note", Author: "admin", Organization: c.organization}
		if _, err := s.AddEvalComment(ctx, comment, ""); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := s.pool.QueryRow(ctx, `SELECT coalesce(organization_id,'') FROM gateway_eval_comments WHERE id=$1`, comment.ID).Scan(&got); err != nil || got != c.want {
			t.Errorf("a comment on %s with the team recorded in %q: %q (want %q), %v", c.target, c.organization, got, c.want, err)
		}
		if c.organization == "" {
			continue
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_eval_queue_items WHERE queue_id='q_moved'`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddQueueItems(ctx, "q_moved", []QueueItem{{TargetType: "request", TargetID: c.target, Organization: c.organization}}, 1, "admin"); err != nil {
			t.Fatal(err)
		}
		if err := s.pool.QueryRow(ctx, `SELECT coalesce(organization_id,'') FROM gateway_eval_queue_items WHERE queue_id='q_moved'`).Scan(&got); err != nil || got != c.want {
			t.Errorf("a queue item of %s: %q (want %q), %v", c.target, got, c.want, err)
		}
	}
	// A prompt is the team's configuration and records none.
	prompt := EvalComment{ID: "cm_" + strings.Repeat("p", 24), TeamID: "moved", TargetType: "prompt", TargetID: "pr_1", Content: "note", Author: "admin", Organization: "org_b"}
	if _, err := s.AddEvalComment(ctx, prompt, ""); err != nil {
		t.Fatal(err)
	}
	if n := 0; s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_comments WHERE id=$1 AND organization_id IS NULL`, prompt.ID).Scan(&n) != nil || n != 1 {
		t.Errorf("a comment on a prompt records an organization")
	}
}

// The page sweep walks a table one step of pages at a time (here one
// page, so the steps and their boundaries are exercised), places each row
// it can, marks the others, leaves the rows too recent for the index
// sweep, and finishes; a second run of either sweep tries nothing again.
func TestRecordedOrganizationSweepsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_organizations(id,name,source) VALUES('org_a','A','console'),('org_b','B','console');
INSERT INTO gateway_teams(id,name,source,organization_id) VALUES('moved','Moved','console','org_b')`); err != nil {
		t.Fatal(err)
	}
	// 600 comments of an earlier release, twelve hours old, on requests
	// the request log recorded in org_a (even) or never recorded (odd),
	// and 10 written an hour ago, too recent for the page sweep.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,organization_id)
 SELECT now()-interval '12 hours'-interval '1 minute','r'||g,'','p','k','moved','chat','m','a',200,1,'org_a' FROM generate_series(0,598,2) g;
INSERT INTO gateway_eval_comments(id,team_id,target_type,target_id,content,author,created_at)
 SELECT 'cm_'||md5('c'||g),'moved','request','r'||g,repeat('x',200),'admin',now()-interval '12 hours' FROM generate_series(0,599) g;
INSERT INTO gateway_eval_comments(id,team_id,target_type,target_id,content,author,created_at)
 SELECT 'cm_'||md5('recent'||g),'moved','request','r'||g,'x','admin',now()-interval '1 hour' FROM generate_series(0,9) g;
UPDATE gateway_recorded_organization_backfill SET last_page=pg_relation_size('gateway_eval_comments')/8192,step_pages=1 WHERE table_name='gateway_eval_comments'`); err != nil {
		t.Fatal(err)
	}
	var pages int64
	if err := s.pool.QueryRow(ctx, `SELECT last_page FROM gateway_recorded_organization_backfill WHERE table_name='gateway_eval_comments'`).Scan(&pages); err != nil || pages < 10 {
		t.Fatalf("the comments span %d pages (want 10 or more), %v", pages, err)
	}
	steps := 0
	for ; steps < 1000; steps++ {
		_, worked, done, err := s.BackfillRecordedOrganizations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if done || !worked {
			break
		}
	}
	count := func(where string) int {
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_comments WHERE `+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if placed, marked, waiting := count(`organization_id='org_a'`), count(`organization_unplaced`), count(`organization_id IS NULL AND organization_unplaced IS NULL`); placed != 300 || marked != 300 || waiting != 10 {
		t.Errorf("page sweep in %d steps: %d placed, %d marked, %d left (want 300, 300, 10)", steps, placed, marked, waiting)
	}
	// The index sweep tries only rows older than the settle time: the
	// recent ones stay, and nothing is tried twice.
	if _, err := s.EnsureRecordedOrganizationIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if p, u, err := s.SweepRecordedOrganizations(ctx, 1000); err != nil || p+u != 0 {
		t.Errorf("index sweep over rows already tried or too recent: %d placed, %d marked, %v", p, u, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_eval_comments SET created_at=created_at-interval '12 hours' WHERE organization_id IS NULL AND organization_unplaced IS NULL`); err != nil {
		t.Fatal(err)
	}
	if p, u, err := s.SweepRecordedOrganizations(ctx, 1000); err != nil || p != 5 || u != 5 {
		t.Errorf("index sweep: %d placed, %d marked (want 5 and 5), %v", p, u, err)
	}
	if p, u, err := s.SweepRecordedOrganizations(ctx, 1000); err != nil || p+u != 0 {
		t.Errorf("a second index sweep tried %d rows again, %v", p+u, err)
	}
	// The sweep's query is one the partial index answers.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var plan strings.Builder
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan=off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN SELECT y.ctid FROM gateway_eval_comments y WHERE `+recordedOrganizationTry("gateway_eval_comments", "'6 hours'")+` ORDER BY y.created_at LIMIT 10`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var line string
		_ = rows.Scan(&line)
		plan.WriteString(line + "\n")
	}
	rows.Close()
	if !strings.Contains(plan.String(), recordedOrganizationIndex("gateway_eval_comments")) {
		t.Errorf("the index sweep's query does not use its partial index:\n%s", plan.String())
	}
}
