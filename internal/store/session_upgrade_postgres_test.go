package store

import (
	"context"
	"testing"
	"time"
)

// A rolling upgrade from the release whose session summaries were
// keyed by team and session (migration 280) to the one keyed by team,
// organization and session (migration 281), with two replicas sharing one
// database: replica A still runs the previous release and writes the old
// table with its own statement (copied below as it shipped), replica B runs
// this release. The new table must be exact whichever replica wrote a
// batch, and a team that moves keeps each organization's part apart.

const previousSessionMoved = `(t.organization_id<>'' AND EXCLUDED.organization_id<>'' AND t.organization_id<>EXCLUDED.organization_id)`

const previousSessionSummaryUpsert = `INSERT INTO gateway_session_summaries AS t(team_id,session_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,parent_session_id,first_trace_id,agents,organization_id)
SELECT team_id,session_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,parent_session_id,first_trace_id,
 CASE WHEN agents='' THEN '{}'::text[] ELSE string_to_array(agents,E'\x1f') END,organization_id
FROM unnest($1::text[],$2::text[],$3::timestamptz[],$4::timestamptz[],$5::int[],$6::int[],$7::text[],$8::numeric[],$9::bigint[],$10::text[],$11::text[],$12::text[],$13::text[],$14::text[])
 WITH ORDINALITY AS d(team_id,session_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,parent_session_id,first_trace_id,agents,organization_id,ord)
ORDER BY ord
ON CONFLICT(team_id,session_id) DO UPDATE SET
 first_trace_id=CASE WHEN ` + previousSessionMoved + ` OR EXCLUDED.first_at<t.first_at THEN EXCLUDED.first_trace_id ELSE t.first_trace_id END,
 first_at=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.first_at ELSE least(t.first_at,EXCLUDED.first_at) END,
 last_at=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.last_at ELSE greatest(t.last_at,EXCLUDED.last_at) END,
 traces=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.traces ELSE t.traces+EXCLUDED.traces END,
 requests=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.requests ELSE t.requests+EXCLUDED.requests END,
 cost_state=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.cost_state ELSE ` + mergedCostStateSQL + ` END,
 cost_usd=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.cost_usd WHEN t.cost_usd IS NULL THEN EXCLUDED.cost_usd WHEN EXCLUDED.cost_usd IS NULL THEN t.cost_usd ELSE t.cost_usd+EXCLUDED.cost_usd END,
 tokens=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.tokens WHEN t.tokens IS NULL THEN EXCLUDED.tokens WHEN EXCLUDED.tokens IS NULL THEN t.tokens ELSE t.tokens+EXCLUDED.tokens END,
 end_user=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.end_user ELSE coalesce(t.end_user,EXCLUDED.end_user) END,
 parent_session_id=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.parent_session_id ELSE coalesce(t.parent_session_id,EXCLUDED.parent_session_id) END,
 agents=CASE WHEN ` + previousSessionMoved + ` THEN EXCLUDED.agents ELSE (SELECT coalesce(array_agg(a ORDER BY a),'{}') FROM (SELECT DISTINCT a FROM unnest(t.agents||EXCLUDED.agents) a ORDER BY a LIMIT 16) x) END,
 organization_id=CASE WHEN t.organization_id='' THEN EXCLUDED.organization_id WHEN EXCLUDED.organization_id='' THEN t.organization_id ELSE EXCLUDED.organization_id END,
 updated_at=clock_timestamp()`

// previousReplicaWrite is one batch of the previous release's writer for
// one session: what its upsertSessionSummaries sent.
func previousReplicaWrite(t *testing.T, s *Store, team, session, org string, at time.Time, traces, requests int, cost string, tokens int64, endUser string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, previousSessionSummaryUpsert, []string{team}, []string{session}, []time.Time{at}, []time.Time{at.Add(time.Second)}, []int{traces}, []int{requests},
		[]string{"known"}, []*string{&cost}, []*int64{&tokens}, []*string{&endUser}, []*string{nil}, []string{"trace-" + session}, []string{""}, []string{org}); err != nil {
		t.Fatal("previous replica", err)
	}
}

func currentReplicaWrite(t *testing.T, s *Store, team, session, org, trace string, at time.Time, cost string, tokens int64, endUser string) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	in := tokens
	d := &traceDelta{team: team, trace: trace, organization: org, first: at, last: at.Add(time.Second), requests: 1, costState: "known", costs: []string{cost}, input: &in, session: session, endUser: endUser}
	if err := upsertSessionSummaries(ctx, tx, []*traceDelta{d}, map[[2]string]bool{{team, trace}: true}); err != nil {
		t.Fatal("current replica", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

type orgPart struct {
	traces, requests int
	cost             string
	tokens           int64
	endUser          string
}

func sessionParts(t *testing.T, s *Store, team, session string) map[string]orgPart {
	t.Helper()
	rows, err := s.pool.Query(context.Background(), `SELECT organization_id,traces,requests,coalesce(cost_usd::text,''),coalesce(tokens,0),coalesce(end_user,'') FROM gateway_session_org_summaries WHERE team_id=$1 AND session_id=$2`, team, session)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]orgPart{}
	for rows.Next() {
		var org string
		var p orgPart
		if err := rows.Scan(&org, &p.traces, &p.requests, &p.cost, &p.tokens, &p.endUser); err != nil {
			t.Fatal(err)
		}
		out[org] = p
	}
	return out
}

func TestSessionSummariesRollingUpgradePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	// Before the upgrade: what the previous release stored is carried over
	// by the migration (the store under test is already at 281, so the row
	// is written through the old table and its trigger).
	previousReplicaWrite(t, s, "team-a", "sess-1", "org-x", now, 2, 2, "0.010", 20, "bob")
	if got := sessionParts(t, s, "team-a", "sess-1"); got["org-x"] != (orgPart{2, 2, "0.010", 20, "bob"}) || len(got) != 1 {
		t.Fatalf("carried over: %+v", got)
	}
	// During the upgrade both replicas write the same session.
	currentReplicaWrite(t, s, "team-a", "sess-1", "org-x", "t-b1", now.Add(time.Minute), "0.005", 5, "bob")
	previousReplicaWrite(t, s, "team-a", "sess-1", "org-x", now.Add(2*time.Minute), 1, 1, "0.001", 1, "bob")
	currentReplicaWrite(t, s, "team-a", "sess-1", "org-x", "t-b2", now.Add(3*time.Minute), "0.002", 2, "bob")
	if got := sessionParts(t, s, "team-a", "sess-1"); got["org-x"] != (orgPart{5, 5, "0.018", 28, "bob"}) || len(got) != 1 {
		t.Fatalf("both replicas: %+v", got)
	}
	// The team moves to org-y. The previous release restarts its old row
	// for the new organization; the new table keeps org-x's part and adds
	// org-y's, as this release does for its own batches.
	previousReplicaWrite(t, s, "team-a", "sess-1", "org-y", now.Add(4*time.Minute), 1, 1, "0.100", 10, "bob")
	currentReplicaWrite(t, s, "team-a", "sess-1", "org-y", "t-b3", now.Add(5*time.Minute), "0.200", 3, "bob")
	previousReplicaWrite(t, s, "team-a", "sess-1", "org-y", now.Add(6*time.Minute), 1, 1, "0.300", 4, "bob")
	got := sessionParts(t, s, "team-a", "sess-1")
	if got["org-x"] != (orgPart{5, 5, "0.018", 28, "bob"}) || got["org-y"] != (orgPart{3, 3, "0.600", 17, "bob"}) || len(got) != 2 {
		t.Fatalf("after the move: %+v", got)
	}
	// Each organization's reader sees its own part. An erasure run by the
	// previous release (it clears the label in the old table only) clears
	// it in the new table too.
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_session_org_summaries WHERE team_id='team-a' AND session_id='sess-1'`).Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_session_summaries SET end_user=NULL WHERE team_id='team-a' AND end_user='bob'`); err != nil {
		t.Fatal(err)
	}
	for org, p := range sessionParts(t, s, "team-a", "sess-1") {
		if p.endUser != "" {
			t.Fatal("erased label came back in", org)
		}
	}
	// After the upgrade only this release writes: the old table stays as it
	// was and the new one moves on.
	currentReplicaWrite(t, s, "team-a", "sess-1", "org-y", "t-b4", now.Add(7*time.Minute), "0.050", 1, "")
	if got := sessionParts(t, s, "team-a", "sess-1"); got["org-y"].traces != 4 || got["org-y"].cost != "0.650" {
		t.Fatalf("after the upgrade: %+v", got)
	}
}
