package store

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type detailReviewSQLKey struct{}
type detailReviewBarrier struct {
	captured, resume chan struct{}
	used             atomic.Bool
}

func (b *detailReviewBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, detailReviewSQLKey{}, d.SQL)
}
func (b *detailReviewBarrier) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	q, _ := ctx.Value(detailReviewSQLKey{}).(string)
	if strings.Contains(q, "FROM gateway_managed_keys k JOIN gateway_teams") && b.used.CompareAndSwap(false, true) {
		close(b.captured)
		select {
		case <-b.resume:
		case <-ctx.Done():
		}
	}
}

func TestIdentityDetailsReviewMetadataPolicyUsageAndAuditShareSnapshotPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	from := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source)VALUES('detail_team','Old team','console');INSERT INTO gateway_managed_keys(id,alias,kind,principal,team_id,secret_sha256,allowed_models,scopes)VALUES('detail_key','Old key','virtual','synthetic','detail_team',decode(repeat('ab',32),'hex'),ARRAY['chat'],ARRAY['route:chat']);INSERT INTO gateway_team_policy_overrides(team_id,allowed_models,scopes)VALUES('detail_team',ARRAY['chat'],ARRAY['route:chat'])`); e != nil {
		t.Fatal(e)
	}
	if e := s.Record(ctx, UsageEvent{At: from.Add(time.Minute), RequestID: "review-old", KeyID: "detail_key", Team: "detail_team", Status: 200}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,occurred_at)VALUES('key.create','detail_key','review-old-actor','review-old-audit',$1)`, from.Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	b := &detailReviewBarrier{captured: make(chan struct{}), resume: make(chan struct{})}
	cfg := s.pool.Config()
	cfg.ConnConfig.Tracer = b
	old := s.pool
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	s.pool = pool
	old.Close()
	f := IdentityDetailRead{Kind: "keys", ID: "detail_key", From: from, To: from.Add(time.Hour), Summary: true, Recent: true, Audit: true}
	type result struct {
		snap IdentityDetailSnapshot
		err  error
	}
	done := make(chan result, 1)
	go func() { snap, err := s.IdentityDetail(ctx, f); done <- result{snap, err} }()
	select {
	case <-b.captured:
	case <-time.After(5 * time.Second):
		t.Fatal("detail did not reach metadata barrier")
	}
	writer, e := s.pool.Begin(ctx)
	if e != nil {
		close(b.resume)
		t.Fatal(e)
	}
	defer writer.Rollback(ctx)
	for _, q := range []string{`UPDATE gateway_managed_keys SET alias='New key' WHERE id='detail_key'`, `UPDATE gateway_teams SET name='New team' WHERE id='detail_team'`, `UPDATE gateway_team_policy_overrides SET scopes=ARRAY['route:models'] WHERE team_id='detail_team'`} {
		if _, e = writer.Exec(ctx, q); e != nil {
			close(b.resume)
			t.Fatal(e)
		}
	}
	if _, e = writer.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms)VALUES($1,'review-new','','','detail_key','detail_team','','','',200,0);`, from.Add(2*time.Minute)); e != nil {
		close(b.resume)
		t.Fatal(e)
	}
	if _, e = writer.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,occurred_at)VALUES('key.revoke','detail_key','review-new-actor','review-new-audit',$1)`, from.Add(2*time.Minute)); e != nil {
		close(b.resume)
		t.Fatal(e)
	}
	if e = writer.Commit(ctx); e != nil {
		close(b.resume)
		t.Fatal(e)
	}
	close(b.resume)
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		v := got.snap
		if v.Key.Alias != "Old key" || v.Team.Name != "Old team" || v.TeamPolicy.Scopes[0] != "route:chat" || v.Summary.Requests != 1 || len(v.Recent) != 1 || len(v.Audit) != 1 || v.Audit[0].Actor != "review-old-actor" {
			t.Fatalf("detail mixed snapshots: %+v", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("detail blocked after committed writer")
	}
	next, e := s.IdentityDetail(ctx, f)
	if e != nil || next.Key.Alias != "New key" || next.Team.Name != "New team" || next.TeamPolicy.Scopes[0] != "route:models" || next.Summary.Requests != 2 || len(next.Recent) != 2 || len(next.Audit) != 2 {
		t.Fatalf("next detail did not observe committed state: %+v %v", next, e)
	}
}
