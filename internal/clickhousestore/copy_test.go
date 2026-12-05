package clickhousestore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func event(i int, team string, at time.Time) store.UsageEvent {
	in, out := int64(10+i), int64(20+i)
	return store.UsageEvent{At: at, RequestID: fmt.Sprintf("req-%s-%d", team, i), TraceID: fmt.Sprintf("%032x", i+1), Principal: "p" + team, KeyID: "k" + team, Team: team, Operation: "chat", Model: "m", Provider: "a", Status: 200, DurationMS: int64(100 + i), InputTokens: &in, OutputTokens: &out, EndUser: "u1", Tags: map[string]string{"env": "prod"}}
}

// crashAfterInsert writes to the real table and then fails, as a pass that
// crashed between the read-store write and its PostgreSQL commit.
type crashAfterInsert struct{ *Store }

func (c crashAfterInsert) Insert(ctx context.Context, rows []store.AnalyticsRow) error {
	if err := c.Store.Insert(ctx, rows); err != nil {
		return err
	}
	return errors.New("crash")
}

// TestCopyIdempotentResumableWithGapsAndChanges runs the copy against real
// PostgreSQL and ClickHouse: enable and empty, copy, a crash after the
// ClickHouse write repeated without duplicates, an identifier committed
// after a larger one, a rolled-back identifier that settles, redaction and
// deletion, and the full copy again after the copy was off.
func TestCopyIdempotentResumableWithGapsAndChanges(t *testing.T) {
	f := newFixture(t)
	o := store.AnalyticsCopyOptions{BatchSize: 100, GapGrace: time.Minute, GapSettle: time.Millisecond}
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i := 0; i < 10; i++ {
		if err := f.pg.Record(f.ctx, event(i, "alpha", now.Add(-time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	// Stale rows in ClickHouse are emptied by the first enable.
	if err := f.ch.Insert(f.ctx, []store.AnalyticsRow{{ID: 999999, UsageEvent: event(99, "stale", now)}}); err != nil {
		t.Fatal(err)
	}
	p := f.pass(t, f.ch, o)
	if !p.Enabled || !p.Truncated || p.Copied != 10 || !slices.Equal(f.chIDs(t), f.pgIDs(t)) {
		t.Fatalf("first copy %+v ch=%v pg=%v", p, f.chIDs(t), f.pgIDs(t))
	}
	status, err := f.pg.AnalyticsCopyStatus(f.ctx)
	if err != nil || !status.Enabled || status.LagSeconds == nil || *status.LagSeconds > 30 || status.PendingRows != 0 || status.CopiedTotal != 10 || status.Resets != 1 {
		t.Fatalf("status %+v %v", status, err)
	}
	if usable, lag, waiting, err := f.pg.AnalyticsCopyFreshness(f.ctx, time.Minute); err != nil || !usable || lag == nil || *lag > 30*time.Second || waiting {
		t.Fatal("freshness", usable, lag, err)
	}
	// A pass that crashed after its ClickHouse write is repeated exactly.
	for i := 10; i < 15; i++ {
		if err := f.pg.Record(f.ctx, event(i, "alpha", now)); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := f.pg.AnalyticsCopyStatus(f.ctx)
	if _, err := f.pg.CopyAnalyticsPass(f.ctx, crashAfterInsert{f.ch}, o); err == nil {
		t.Fatal("crashing sink must fail the pass")
	}
	after, _ := f.pg.AnalyticsCopyStatus(f.ctx)
	if after.Cursor != before.Cursor || after.PendingRows != 5 {
		t.Fatalf("cursor moved on a failed pass: %+v -> %+v", before, after)
	}
	if n, _ := f.ch.Count(f.ctx); n != 15 {
		t.Fatal("crashed write is in ClickHouse", n)
	}
	if p = f.pass(t, f.ch, o); p.Copied != 0 || !slices.Equal(f.chIDs(t), f.pgIDs(t)) {
		t.Fatalf("repeat after crash %+v", p)
	}
	// An identifier taken by a transaction still open when a larger one
	// commits is copied once it commits.
	open, err := f.conn(t).Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var late int64
	if err = open.QueryRow(f.ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms) VALUES($1,'late','','p','k','alpha','chat','m','a',200,5) RETURNING id`, now).Scan(&late); err != nil {
		t.Fatal(err)
	}
	if err = f.pg.Record(f.ctx, event(20, "alpha", now)); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.ch, o)
	if slices.Contains(f.chIDs(t), late) {
		t.Fatal("uncommitted row copied")
	}
	if s, _ := f.pg.AnalyticsCopyStatus(f.ctx); s.OpenGaps != 1 {
		t.Fatal("gap not recorded", s)
	}
	if err = open.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.ch, o)
	if !slices.Contains(f.chIDs(t), late) || !slices.Equal(f.chIDs(t), f.pgIDs(t)) {
		t.Fatal("late commit not copied", f.chIDs(t), f.pgIDs(t))
	}
	// A rolled-back identifier is never committed: the gap closes once every
	// transaction that was open when it was seen has ended.
	rolled, err := f.conn(t).Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = rolled.Exec(f.ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms) VALUES($1,'gone','','p','k','alpha','chat','m','a',200,5)`, now); err != nil {
		t.Fatal(err)
	}
	_ = rolled.Rollback(f.ctx)
	if err = f.pg.Record(f.ctx, event(21, "alpha", now)); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.ch, o)
	if s, _ := f.pg.AnalyticsCopyStatus(f.ctx); s.OpenGaps != 1 {
		t.Fatal("rolled-back identifier left no gap", s)
	}
	f.gapsClosed(t, f.ch, o)
	// Redaction and deletion reach ClickHouse through the change log.
	ids := f.pgIDs(t)
	f.exec(t, `UPDATE gateway_usage_events SET end_user=NULL WHERE id=$1`, ids[0])
	f.exec(t, `DELETE FROM gateway_usage_events WHERE id=ANY($1)`, ids[1:3])
	// A change waiting longer than the allowance keeps reads on PostgreSQL.
	f.exec(t, `UPDATE gateway_analytics_copy_changes SET logged_at=clock_timestamp()-interval '5 minutes'`)
	if _, _, waiting, err := f.pg.AnalyticsCopyFreshness(f.ctx, time.Minute); err != nil || !waiting {
		t.Fatal("waiting redaction not reported", waiting, err)
	}
	if p = f.pass(t, f.ch, o); p.Changed != 3 {
		t.Fatalf("changes %+v", p)
	}
	if !slices.Equal(f.chIDs(t), f.pgIDs(t)) {
		t.Fatal("deletes not applied", f.chIDs(t), f.pgIDs(t))
	}
	if _, _, waiting, _ := f.pg.AnalyticsCopyFreshness(f.ctx, time.Minute); waiting {
		t.Fatal("applied changes still reported waiting")
	}
	var endUser string
	if err = f.ch.conn.QueryRow(f.ctx, `SELECT end_user FROM `+f.ch.qualified()+` WHERE id=?`, ids[0]).Scan(&endUser); err != nil || endUser != "" {
		t.Fatal("redaction not applied", endUser, err)
	}
	var total, unique uint64
	if err = f.ch.conn.QueryRow(f.ctx, `SELECT count(), uniqExact(id) FROM `+f.ch.qualified()).Scan(&total, &unique); err != nil || total != unique {
		t.Fatal("duplicates", total, unique, err)
	}
	// Off: changes are no longer logged; on again: emptied and copied anew.
	if changed, err := f.pg.DisableAnalyticsCopy(f.ctx, 0); err != nil || !changed {
		t.Fatal(changed, err)
	}
	f.exec(t, `DELETE FROM gateway_usage_events WHERE id=$1`, ids[3])
	var logged int
	if err = f.sql.QueryRow(f.ctx, `SELECT count(*) FROM gateway_analytics_copy_changes`).Scan(&logged); err != nil || logged != 0 {
		t.Fatal("change logged while off", logged, err)
	}
	if usable, _, _, _ := f.pg.AnalyticsCopyFreshness(f.ctx, time.Minute); usable {
		t.Fatal("off copy reported usable")
	}
	if p = f.pass(t, f.ch, o); !p.Enabled || !p.Truncated || !slices.Equal(f.chIDs(t), f.pgIDs(t)) {
		t.Fatalf("re-enable %+v ch=%v pg=%v", p, f.chIDs(t), f.pgIDs(t))
	}
	if s, _ := f.pg.AnalyticsCopyStatus(f.ctx); s.Resets != 2 {
		t.Fatal("reset count", s)
	}
}

// TestCopySinglePassAcrossReplicas: passes of several replicas never
// overlap; the one that finds the state row locked reports busy and writes
// nothing.
//
// Each replica is a store of its own. One store has a single copy
// connection, so passes through it queue in the process and never meet at
// the state row: that is what this test did before, and it never saw a
// busy pass.
func TestCopySinglePassAcrossReplicas(t *testing.T) {
	f := newFixture(t)
	o := store.AnalyticsCopyOptions{BatchSize: 500}
	now := time.Now().UTC()
	record := func(from, to int) {
		t.Helper()
		for i := from; i < to; i++ {
			if err := f.pg.Record(f.ctx, event(i, "beta", now)); err != nil {
				t.Fatal(err)
			}
		}
	}
	replicas := make([]*store.Store, 8)
	for i := range replicas {
		r, err := store.OpenConfigured(f.ctx, f.dsn, config.Storage{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.Close)
		replicas[i] = r
	}
	record(0, 300)
	f.pass(t, f.ch, o)
	// A second replica asks while the first holds the pass, between its
	// read of PostgreSQL and its commit: busy, nothing written.
	record(300, 600)
	during := hookSink{Store: f.ch, once: &sync.Once{}, hook: func() {
		p, err := replicas[1].CopyAnalyticsPass(f.ctx, f.ch, o)
		if err != nil || !p.Busy || p.Copied != 0 || p.Changed != 0 {
			t.Errorf("pass of a second replica during the first: %+v %v", p, err)
		}
	}}
	if p, err := replicas[0].CopyAnalyticsPass(f.ctx, during, o); err != nil || p.Busy || p.Copied != 300 {
		t.Fatalf("pass of the first replica: %+v %v", p, err)
	}
	// All replicas at once: however they interleave, each new row is
	// written once.
	record(600, 900)
	var wg sync.WaitGroup
	var mu sync.Mutex
	busy, copied := 0, 0
	for _, r := range replicas {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := r.CopyAnalyticsPass(f.ctx, f.ch, o)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if p.Busy {
				busy++
				if p.Copied != 0 || p.Changed != 0 {
					t.Errorf("busy pass wrote: %+v", p)
				}
			}
			copied += p.Copied
		}()
	}
	wg.Wait()
	f.pass(t, f.ch, o)
	if copied > 300 || !slices.Equal(f.chIDs(t), f.pgIDs(t)) {
		t.Fatalf("busy=%d copied=%d", busy, copied)
	}
	var total, unique uint64
	if err := f.ch.conn.QueryRow(f.ctx, `SELECT count(), uniqExact(id) FROM `+f.ch.qualified()).Scan(&total, &unique); err != nil || total != unique || total != 900 {
		t.Fatal("duplicates", total, unique, err)
	}
}

type hookSink struct {
	*Store
	once *sync.Once
	hook func()
}

func (h hookSink) Present(ctx context.Context, ids []int64) (map[int64]bool, error) {
	m, err := h.Store.Present(ctx, ids)
	h.once.Do(h.hook)
	return m, err
}

const insLate = `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,end_user) SELECT $1,'late'||g,'','p','k','alpha','chat','m','a',200,5,'u1' FROM generate_series(1,$2::int) g`

// TestCopyGapLargerThanBatch: a transaction holding more identifiers than
// one batch, committed after a larger one, is copied in full over several
// passes (regression).
func TestCopyGapLargerThanBatch(t *testing.T) {
	f := newFixture(t)
	o := store.AnalyticsCopyOptions{BatchSize: 100, GapGrace: time.Minute, GapSettle: time.Millisecond}
	now := time.Now().UTC().Truncate(time.Microsecond)
	f.pass(t, f.ch, o)
	tx, err := f.conn(t).Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, insLate, now, 150); err != nil {
		t.Fatal(err)
	}
	if err = f.pg.Record(f.ctx, event(1, "alpha", now)); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.ch, o)
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	f.pass(t, f.ch, o)
	f.pass(t, f.ch, o)
	ch, pg := f.chIDs(t), f.pgIDs(t)
	if !slices.Equal(ch, pg) {
		t.Fatalf("LOST: pg=%d rows ch=%d rows", len(pg), len(ch))
	}
}

// TestCopyGapCommitDuringPass: a transaction that commits while a pass is
// between its gap read and its gap expiry does not close its gap unread.
func TestCopyGapCommitDuringPass(t *testing.T) {
	f := newFixture(t)
	o := store.AnalyticsCopyOptions{BatchSize: 100, GapGrace: time.Minute, GapSettle: time.Millisecond}
	now := time.Now().UTC().Truncate(time.Microsecond)
	f.pass(t, f.ch, o)
	t1, _ := f.conn(t).Begin(f.ctx)
	t2, _ := f.conn(t).Begin(f.ctx)
	if _, err := t1.Exec(f.ctx, insLate, now, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := t2.Exec(f.ctx, insLate, now, 1); err != nil {
		t.Fatal(err)
	}
	if err := f.pg.Record(f.ctx, event(1, "alpha", now)); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.ch, o)
	if err := t2.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	sink := hookSink{Store: f.ch, once: &sync.Once{}, hook: func() {
		if err := t1.Commit(context.Background()); err != nil {
			t.Error(err)
		}
	}}
	if _, err := f.pg.CopyAnalyticsPass(f.ctx, sink, o); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.ch, o)
	ch, pg := f.chIDs(t), f.pgIDs(t)
	st, _ := f.pg.AnalyticsCopyStatus(f.ctx)
	if !slices.Equal(ch, pg) {
		t.Fatalf("LOST: pg=%v ch=%v open_gaps=%d caught_up=%v", pg, ch, st.OpenGaps, st.CaughtUpThrough != nil)
	}
}

// TestCopyEnableWaitsForOlderRedaction: a redaction whose statement ran
// before the enable (so no trigger logged it) and commits after it still
// reaches ClickHouse, because the first copy waits for it to end.
func TestCopyEnableWaitsForOlderRedaction(t *testing.T) {
	f := newFixture(t)
	o := store.AnalyticsCopyOptions{BatchSize: 100, GapGrace: time.Minute, GapSettle: time.Millisecond}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := f.pg.Record(f.ctx, event(1, "alpha", now)); err != nil {
		t.Fatal(err)
	}
	red, _ := f.conn(t).Begin(f.ctx)
	if _, err := red.Exec(f.ctx, `UPDATE gateway_usage_events SET end_user=NULL`); err != nil {
		t.Fatal(err)
	}
	// Single passes, not f.pass: the transaction this one waits for is the
	// test's own, and stays open until the commit below.
	if p, err := f.pg.CopyAnalyticsPass(f.ctx, f.ch, o); err != nil || !p.Enabled {
		t.Fatalf("enable: %+v %v", p, err)
	}
	if p, err := f.pg.CopyAnalyticsPass(f.ctx, f.ch, o); err != nil || !p.Waiting || p.Truncated || p.Copied != 0 {
		t.Fatalf("the copy must wait for the open redaction: %+v %v", p, err)
	}
	if err := red.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.pass(t, f.ch, o)
	var eu string
	if err := f.ch.conn.QueryRow(f.ctx, `SELECT end_user FROM `+f.ch.qualified()+` LIMIT 1`).Scan(&eu); err != nil {
		t.Fatal(err)
	}
	if eu != "" {
		t.Fatalf("STALE: read store still holds end_user=%q after committed redaction", eu)
	}
}
