package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestAnalyticsGapReadUsesRangeScansPostgres: the gap read must scan the
// events index once per open range, never walk the whole index in id
// order (the flattened plan made every copy pass read all events; found
// by the benchmark at 10M events).
func TestAnalyticsGapReadUsesRangeScansPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,operation,model,provider,status,duration_ms)
SELECT now(),'r'||g,'','p','k','chat','m','a',200,1 FROM generate_series(1,20000) g;
INSERT INTO gateway_analytics_copy_gaps(from_id,to_id,first_seen,fence_xid) VALUES(100,105,now(),pg_current_xact_id());
ANALYZE gateway_usage_events; ANALYZE gateway_analytics_copy_gaps`); err != nil {
		t.Fatal(err)
	}
	rows, err := s.pool.Query(ctx, `EXPLAIN `+analyticsGapRowsSQL, 5000)
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, line)
	}
	rows.Close()
	text := strings.Join(plan, "\n")
	// The events scan is the inner side, parameterized by each range.
	if !strings.Contains(text, "Index Cond: ((id >= gateway_analytics_copy_gaps.from_id) AND (id <= gateway_analytics_copy_gaps.to_id))") || strings.Index(text, "gateway_analytics_copy_gaps") > strings.Index(text, "on gateway_usage_events") {
		t.Fatalf("gap read does not range-scan per gap:\n%s", text)
	}
}

// rangeSink records what a pass writes, for the gap tests.
type rangeSink struct{ have map[int64]bool }

func (r *rangeSink) Reset(context.Context) error { r.have = map[int64]bool{}; return nil }
func (r *rangeSink) Present(_ context.Context, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	for _, id := range ids {
		if r.have[id] {
			out[id] = true
		}
	}
	return out, nil
}
func (r *rangeSink) Insert(_ context.Context, rows []AnalyticsRow) error {
	for _, row := range rows {
		r.have[row.ID] = true
	}
	return nil
}
func (r *rangeSink) Delete(_ context.Context, ids []int64) error {
	for _, id := range ids {
		delete(r.have, id)
	}
	return nil
}

// TestAnalyticsGapsBeyondMaxGapsAreReadBeforeExpiryPostgres: with more open
// ranges than MaxGaps, every range is read before any expires, so rows that
// committed late in a range past the bound are copied (an adversarial
// case of the fenced gap read).
func TestAnalyticsGapsBeyondMaxGapsAreReadBeforeExpiryPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	sink := &rangeSink{have: map[int64]bool{}}
	o := AnalyticsCopyOptions{BatchSize: 100, MaxGaps: 3, GapSettle: time.Millisecond}
	// The enable waits until every transaction older than it ended, on the
	// whole server (the snapshot xmin): with other tests running on the
	// same PostgreSQL, that can take longer than a few immediate passes,
	// and a pass() that gave up while still waiting left the copy
	// unemptied and the gap ranges unrecorded. Wait for it, bounded.
	pass := func() {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			p, err := s.CopyAnalyticsPass(ctx, sink, o)
			if err != nil {
				t.Fatal(err)
			}
			if !p.More && !p.Waiting {
				return
			}
			if p.Waiting {
				time.Sleep(20 * time.Millisecond)
			}
		}
		t.Fatal("the copy still waits for older transactions")
	}
	pass() // enable and empty
	// Ten open transactions each hold one identifier; committed rows after
	// each of them leave ten gaps, more than MaxGaps.
	insert := `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,operation,model,provider,status,duration_ms) VALUES(now(),$1,'','p','k','chat','m','a',200,1)`
	var open []pgx.Tx
	for i := 0; i < 10; i++ {
		// Own connections: the test pool holds only four.
		conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, insert, fmt.Sprintf("late-%d", i)); err != nil {
			t.Fatal(err)
		}
		open = append(open, tx)
		if _, err = s.pool.Exec(ctx, insert, fmt.Sprintf("now-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	var gaps int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_analytics_copy_gaps`).Scan(&gaps); err != nil || gaps != 10 {
		t.Fatal("open gaps", gaps, err)
	}
	for _, tx := range open {
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(10 * time.Millisecond)
	pass()
	pass()
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if len(sink.have) != total || total != 20 {
		t.Fatalf("copied %d of %d events", len(sink.have), total)
	}
}
