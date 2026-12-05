package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func eventuallyTrue(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("condition not reached")
}

// alertFixture is a server with a real store and one YAML channel that
// subscribes to the given events and posts to hookURL.
func alertFixture(t *testing.T, hookURL string, events ...string) (*Server, string) {
	t.Helper()
	db, databaseURL := isolatedPostgresStore(t)
	s := fixture(t)
	s.SetStore(db, 0)
	t.Setenv("TEST_ALERT_HOOK", hookURL)
	c := s.config.Load()
	c.Features["alert_channels"] = true
	c.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{{ID: "ops", Name: "Ops", Kind: "webhook", URLEnv: "TEST_ALERT_HOOK", Events: events}}}
	return s, databaseURL
}

func connect(t *testing.T, ctx context.Context, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// The dispatcher's context is cancelled by shutdown while a delivery is in
// flight; the outcome must still be recorded, or a delivered alert is sent
// again after the restart.
func TestAlertOutcomeSurvivesDispatchCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dispatch, shutdown := context.WithCancel(ctx)
	defer shutdown()
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		shutdown() // the process starts shutting down while the alert is sent
		w.WriteHeader(200)
	}))
	defer hook.Close()
	s, databaseURL := alertFixture(t, hook.URL, "quota_budget_threshold")
	s.runAlertDispatch(ctx) // pins the channel cursor
	time.Sleep(5 * time.Millisecond)
	conn := connect(t, ctx, databaseURL)
	var alert string
	if err := conn.QueryRow(ctx, `INSERT INTO gateway_quota_alerts(policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id) VALUES('team-budget','team','platform','budget_day',date_trunc('day',now()),80,800000000000,1000000000000,'settlement','req-alert','trace-alert') RETURNING id`).Scan(&alert); err != nil {
		t.Fatal(err)
	}
	s.runAlertDispatch(dispatch)
	if dispatch.Err() == nil {
		t.Fatal("the delivery was not attempted")
	}
	var status, class string
	if err := conn.QueryRow(ctx, `SELECT status,COALESCE(last_error_class,'') FROM gateway_alert_deliveries WHERE alert_id=$1`, alert).Scan(&status, &class); err != nil {
		t.Fatal(err)
	}
	// Whether the send itself finished before the cancellation reached it
	// is a race; either way the attempt is on record, not left leased.
	if status != "delivered" && class == "" {
		t.Fatalf("outcome not recorded: status=%s class=%q", status, class)
	}
}

// lockAlertEvents holds a lock that makes inserts into the event table wait
// (reads still pass), as a slow or busy database does.
func lockAlertEvents(t *testing.T, ctx context.Context, databaseURL string) (release func()) {
	t.Helper()
	conn := connect(t, ctx, databaseURL)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_alert_events IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Commit(ctx) }
}

func countAlertEvents(t *testing.T, ctx context.Context, databaseURL string) int {
	t.Helper()
	var n int
	if err := connect(t, ctx, databaseURL).QueryRow(ctx, `SELECT count(*) FROM gateway_alert_events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Shutdown waits on the dispatcher after the HTTP drain; the dispatcher
// must not report done while an operational event is still being written.
func TestAlertDispatcherWaitsForEventWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, databaseURL := alertFixture(t, "http://127.0.0.1:1/hook", "guardrail_blocked")
	release := lockAlertEvents(t, ctx, databaseURL)
	s.recordAlertEvent(s.config.Load(), "guardrail_blocked", "g1", map[string]string{"model": "public"}, time.Minute)
	dispatch, stop := context.WithCancel(ctx)
	done := s.StartAlertDispatcher(dispatch)
	stop()
	select {
	case <-done:
		release()
		t.Fatal("dispatcher stopped before the event write finished")
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("dispatcher never stopped")
	}
	if n := countAlertEvents(t, ctx, databaseURL); n != 1 {
		t.Fatalf("events written %d", n)
	}
}

// A burst of events while the database is slow does not start one
// goroutine per event: writes are bounded and the excess is shed.
func TestAlertEventWritesAreBounded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, databaseURL := alertFixture(t, "http://127.0.0.1:1/hook", "guardrail_blocked")
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewJSONHandler(logs, nil))
	release := lockAlertEvents(t, ctx, databaseURL)
	before := runtime.NumGoroutine()
	const burst = 200
	for i := 0; i < burst; i++ {
		s.recordAlertEvent(s.config.Load(), "guardrail_blocked", "g"+strconv.Itoa(i), map[string]string{"model": "public"}, time.Minute)
	}
	grown := runtime.NumGoroutine() - before
	release()
	// Each pending write holds a few goroutines (the write, its connection
	// wait or context watcher); far fewer than one per event.
	if grown > 100 {
		t.Fatalf("%d goroutines for %d events", grown, burst)
	}
	wait, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if !s.alertEvents.wait(wait) {
		t.Fatal("writes never finished")
	}
	if n := countAlertEvents(t, ctx, databaseURL); n != alertEventWriteLimit {
		t.Fatalf("written %d, want the %d admitted", n, alertEventWriteLimit)
	}
	if n := strings.Count(logs.text(), `"msg":"alert_event_dropped"`); n != burst-alertEventWriteLimit {
		t.Fatalf("dropped reported %d times", n)
	}
	// Capacity comes back once the writes finish.
	s.recordAlertEvent(s.config.Load(), "guardrail_blocked", "after", map[string]string{"model": "public"}, time.Minute)
	if !s.alertEvents.wait(wait) || countAlertEvents(t, ctx, databaseURL) != alertEventWriteLimit+1 {
		t.Fatal("no capacity after the burst")
	}
}

// The writer pool is reusable: waiting with nothing running returns at
// once, a wait bounded by a context gives up, and many concurrent callers
// never exceed the limit.
func TestAlertEventWritersBoundAndWait(t *testing.T) {
	var w alertEventWriters
	if !w.wait(context.Background()) {
		t.Fatal("idle wait")
	}
	block := make(chan struct{})
	var peak, running atomic.Int32
	var callers sync.WaitGroup
	var admitted atomic.Int32
	for i := 0; i < 64; i++ {
		callers.Add(1)
		go func() {
			defer callers.Done()
			if w.start(func() {
				n := running.Add(1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				<-block
				running.Add(-1)
			}) {
				admitted.Add(1)
			}
		}()
	}
	callers.Wait()
	if admitted.Load() != alertEventWriteLimit {
		t.Fatalf("admitted %d", admitted.Load())
	}
	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if w.wait(short) {
		t.Fatal("wait returned while writes were blocked")
	}
	close(block)
	if !w.wait(context.Background()) || peak.Load() > alertEventWriteLimit {
		t.Fatalf("peak %d", peak.Load())
	}
	if !w.start(func() {}) || !w.wait(context.Background()) {
		t.Fatal("not reusable")
	}
}

// Background failures say why: every error log carries the cause under the
// same "error" key as the rest of the gateway.
func TestAlertAndRollupFailuresLogTheCause(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, _ := alertFixture(t, "http://127.0.0.1:1/hook", "guardrail_blocked")
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewJSONHandler(logs, nil))
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["analytics_rollups"] = true })
	s.store.Close() // the database goes away
	s.runAlertDispatch(ctx)
	s.recordAlertEvent(s.config.Load(), "guardrail_blocked", "g1", map[string]string{"model": "public"}, time.Minute)
	s.runRollups(ctx)
	eventuallyTrue(t, func() bool { return strings.Contains(logs.text(), "alert_event_record_failed") })
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(logs.text()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil {
			t.Fatal("not JSON", line)
		}
		msg, _ := rec["msg"].(string)
		if rec["level"] == "ERROR" || rec["level"] == "WARN" {
			if cause, _ := rec["error"].(string); cause == "" {
				t.Fatalf("%s without the cause: %s", msg, line)
			}
		}
		seen[msg] = true
	}
	for _, msg := range []string{"alert_enqueue_failed", "alert_event_record_failed", "rollup_build_failed"} {
		if !seen[msg] {
			t.Fatalf("%s not logged: %s", msg, logs.text())
		}
	}
}
