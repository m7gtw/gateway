package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// quotaTestCounter inserts one counter row with a window relative to the
// database clock, so the test does not depend on the host clock.
func quotaTestCounter(t *testing.T, s *Store, ctx context.Context, subject, subjectID, dimension, window string, used int64) time.Time {
	t.Helper()
	var start time.Time
	if err := s.pool.QueryRow(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) VALUES($1,$2,$3,(`+window+`),$4) RETURNING window_start`, subject, subjectID, dimension, used).Scan(&start); err != nil {
		t.Fatal(err)
	}
	return start
}

func quotaTestReservation(t *testing.T, s *Store, ctx context.Context, id, state string, charges []quotaCharge) {
	t.Helper()
	raw, _ := json.Marshal(charges)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_reservations(id,request_id,trace_id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,charges) VALUES($1,'req','trace','key','team','m','p','um',$2,10,0,$3)`, id, state, raw); err != nil {
		t.Fatal(err)
	}
}

func quotaTestCounterExists(t *testing.T, s *Store, ctx context.Context, subject, subjectID, dimension string, window time.Time) bool {
	t.Helper()
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension=$3 AND window_start=$4)`, subject, subjectID, dimension, window).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func quotaTestCounterCount(t *testing.T, s *Store, ctx context.Context) int64 {
	t.Helper()
	var n int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_counters`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Every window of every subject, including each end user a client
// declares, used to stay in gateway_quota_counters forever. Ended windows
// go; current windows and the windows of open reservations stay.
func TestQuotaCountersPruneEndedWindowsAndKeepOpenReservations(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	const minute = `date_trunc('minute',clock_timestamp())`
	const day = `date_trunc('day',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`
	const month = `date_trunc('month',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`
	currentMinute := quotaTestCounter(t, s, ctx, "key", "k1", "tokens", minute, 5)
	currentDay := quotaTestCounter(t, s, ctx, "key", "k1", "tokens_day", day, 5)
	currentMonth := quotaTestCounter(t, s, ctx, "team", "t1", "month", month, 5)
	oldMinute := quotaTestCounter(t, s, ctx, "key", "k1", "tokens", minute+`-interval '2 hours'`, 5)
	oldDay := quotaTestCounter(t, s, ctx, "team", "t1", "day", day+`-interval '2 days'`, 5)
	oldMonth := quotaTestCounter(t, s, ctx, "team", "t1", "month", month+`-interval '2 months'`, 5)
	unknownWindow := quotaTestCounter(t, s, ctx, "key", "k2", "tokens", minute+`-interval '3 hours'`, 10)
	reservedWindow := quotaTestCounter(t, s, ctx, "key", "k3", "tokens", minute+`-interval '3 hours'`, 10)
	settledWindow := quotaTestCounter(t, s, ctx, "key", "k4", "tokens", minute+`-interval '3 hours'`, 10)
	quotaTestReservation(t, s, ctx, "00000000000000000000000000000001", "unknown", []quotaCharge{{Subject: "key", SubjectID: "k2", Dimension: "tokens", Window: unknownWindow, Reserved: 10}})
	quotaTestReservation(t, s, ctx, "00000000000000000000000000000002", "reserved", []quotaCharge{{Subject: "key", SubjectID: "k3", Dimension: "tokens", Window: reservedWindow, Reserved: 10}})
	quotaTestReservation(t, s, ctx, "00000000000000000000000000000003", "settled", []quotaCharge{{Subject: "key", SubjectID: "k4", Dimension: "tokens", Window: settledWindow, Reserved: 10}})
	// Client-declared end users: more rows than one batch, all of ended windows.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) SELECT 'end_user','team/user-'||n,'tokens',date_trunc('minute',clock_timestamp())-interval '2 hours',1 FROM generate_series(1,$1::int) n`, quotaCounterPruneBatch*2+5); err != nil {
		t.Fatal(err)
	}
	removed, err := s.PruneQuotaCounters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(quotaCounterPruneBatch*2 + 5 + 4); removed != want {
		t.Fatalf("removed %d counters, want %d", removed, want)
	}
	for name, c := range map[string]struct {
		subject, id, dimension string
		window                 time.Time
		keep                   bool
	}{
		"current minute": {"key", "k1", "tokens", currentMinute, true},
		"current day":    {"key", "k1", "tokens_day", currentDay, true},
		"current month":  {"team", "t1", "month", currentMonth, true},
		"old minute":     {"key", "k1", "tokens", oldMinute, false},
		"old day":        {"team", "t1", "day", oldDay, false},
		"old month":      {"team", "t1", "month", oldMonth, false},
		"unknown":        {"key", "k2", "tokens", unknownWindow, true},
		"reserved":       {"key", "k3", "tokens", reservedWindow, true},
		"settled":        {"key", "k4", "tokens", settledWindow, false},
	} {
		if got := quotaTestCounterExists(t, s, ctx, c.subject, c.id, c.dimension, c.window); got != c.keep {
			t.Errorf("%s: kept=%v, want %v", name, got, c.keep)
		}
	}
	if n := quotaTestCounterCount(t, s, ctx); n != 5 {
		t.Fatalf("%d counters left, want 5", n)
	}
	// The reservation that stayed open still settles against its counter.
	if err := s.SettleQuota(ctx, "00000000000000000000000000000002", nil, nil, false, true); err != nil {
		t.Fatal("open reservation lost its counter:", err)
	}
	// Once settled, a later run removes its window too; a run with nothing
	// to do is a no-op.
	if removed, err = s.PruneQuotaCounters(ctx); err != nil || removed != 1 {
		t.Fatal("second run", removed, err)
	}
	if removed, err = s.PruneQuotaCounters(ctx); err != nil || removed != 0 {
		t.Fatal("idle run", removed, err)
	}
}

// Replicas prune at the same time, and admission may hold a counter row:
// nobody waits on anybody, nothing is deleted twice, a locked row is left
// for the next run.
func TestQuotaCountersPruneConcurrentAndSkipsLockedRows(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	const rows = quotaCounterPruneBatch*3 + 17
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) SELECT 'end_user','team/u'||n,'tokens',date_trunc('minute',clock_timestamp())-interval '2 hours',1 FROM generate_series(1,$1::int) n`, rows); err != nil {
		t.Fatal(err)
	}
	held, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx)
	if _, err = held.Exec(ctx, `SELECT used FROM gateway_quota_counters WHERE subject_id='team/u1' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var total int64
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			n, err := s.PruneQuotaCounters(bounded)
			if err != nil {
				errs <- err
				return
			}
			mu.Lock()
			total += n
			mu.Unlock()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal("concurrent prune:", err)
	}
	if total != rows-1 {
		t.Fatalf("pruned %d, want %d", total, rows-1)
	}
	if n := quotaTestCounterCount(t, s, ctx); n != 1 {
		t.Fatalf("%d counters left, want only the locked one", n)
	}
	if err = held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneQuotaCounters(ctx); err != nil || n != 1 {
		t.Fatal("released row", n, err)
	}
}

// QuotaStatus filtered on subject||':'||subject_id, which no index
// matches; with many end-user rows every status read scanned the table.
func TestQuotaStatusCountersQueryUsesPrimaryKey(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) SELECT 'end_user','team/u'||n,'tokens',date_trunc('minute',clock_timestamp()),1 FROM generate_series(1,5000) n`); err != nil {
		t.Fatal(err)
	}
	window := quotaTestCounter(t, s, ctx, "key", "k:1", "tokens", `date_trunc('minute',clock_timestamp())`, 7)
	// A colon in the ID must not alias another subject.
	quotaTestCounter(t, s, ctx, "key:k", "1", "tokens", `date_trunc('minute',clock_timestamp())`, 9)
	if _, err := s.pool.Exec(ctx, `ANALYZE gateway_quota_counters`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `EXPLAIN `+quotaStatusCountersSQL, []string{"key"}, []string{"k:1"}, []time.Time{window})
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
	if strings.Contains(text, "Seq Scan on gateway_quota_counters") || !strings.Contains(text, "Index") {
		t.Fatalf("status read does not use an index:\n%s", text)
	}
	got, err := tx.Query(ctx, quotaStatusCountersSQL, []string{"key"}, []string{"k:1"}, []time.Time{window})
	if err != nil {
		t.Fatal(err)
	}
	var matched []string
	for got.Next() {
		var subject, id, dimension string
		var start time.Time
		var used int64
		if err := got.Scan(&subject, &id, &dimension, &start, &used); err != nil {
			t.Fatal(err)
		}
		matched = append(matched, fmt.Sprintf("%s/%s/%d", subject, id, used))
	}
	got.Close()
	if strings.Join(matched, ",") != "key/k:1/7" {
		t.Fatal("status read matched", matched)
	}
}
