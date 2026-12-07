package gateway

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// deferredDB is a database the deferred writer's records go to: while down
// every write times out; up, it records each ID once, as the write paths'
// ON CONFLICT keys do, and counts every write that reached it.
type deferredDB struct {
	mu      sync.Mutex
	down    atomic.Bool
	written []string
	seen    map[string]bool
	tries   atomic.Int64
}

func (d *deferredDB) write(id string) func(context.Context) error {
	return func(context.Context) error {
		d.tries.Add(1)
		if d.down.Load() {
			return context.DeadlineExceeded
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.seen == nil {
			d.seen = map[string]bool{}
		}
		if !d.seen[id] {
			d.seen[id] = true
			d.written = append(d.written, id)
		}
		return nil
	}
}

func (d *deferredDB) rows() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.written...)
}

// passFakeTime lets d pass on the fake clock of the synctest bubble it is
// called from, then returns once every goroutine of the bubble is blocked
// again: the deferred writer's timers fire in order and no wall time
// passes. It stands for a span of time the assertion is about (a database
// down for a minute, a retry window, a step's duration), never for an
// event: those are awaited (awaitUsageRetries). Only inside synctest.Test,
// where time.After reads the bubble's clock.
func passFakeTime(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

// deferredServer logs to a locked buffer: the deferred writers log from
// their own goroutines while a test reads what they wrote.
func deferredServer() (*Server, *syncBuffer) {
	logs := &syncBuffer{}
	return &Server{log: slog.New(slog.NewJSONHandler(logs, nil)), metrics: telemetry.NewMetrics()}, logs
}

// dropped reads gateway_deferred_writes_dropped_total for one series.
func dropped(t *testing.T, s *Server, record, reason string) string {
	t.Helper()
	var out bytes.Buffer
	s.metrics.Write(&out)
	prefix := fmt.Sprintf("gateway_deferred_writes_dropped_total{record=%q,reason=%q} ", record, reason)
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimPrefix(line, prefix)
		}
	}
	t.Fatal("series not exported", prefix)
	return ""
}

// Every record and reason series is exported at 0 before anything is
// dropped, so a rate or an alert on it reads 0 rather than no data.
func TestDeferredWriteDropSeriesStartAtZero(t *testing.T) {
	s, _ := deferredServer()
	for _, record := range []string{"usage", "code_mode_audit", "extension_audit"} {
		for _, reason := range []string{"queue_full", "retry_window", "rejected", "refused_kept", "shutdown"} {
			if got := dropped(t, s, record, reason); got != "0" {
				t.Fatal(record, reason, got)
			}
		}
	}
	s.metrics.DeferredWriteDropped("usage", "not_a_reason")
	var out bytes.Buffer
	s.metrics.Write(&out)
	if strings.Contains(out.String(), "not_a_reason") {
		t.Fatal("an unknown reason became a series")
	}
}

// A refused batch goes back to the head of the queue, in order: when the
// database answers again every record is written once, in the order the
// requests finished, and none is lost or doubled. The writer backs off
// while the database refuses instead of hammering it. Records queued while
// the refused batch was being written stay behind it: a batch put back at
// the tail would be written after them.
func TestDeferredWriterRetriesRefusedBatchesAtTheHead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := deferredServer()
		db := &deferredDB{}
		db.down.Store(true)
		r := s.usageRetries()
		var want []string
		for i := range 5 {
			id := fmt.Sprintf("req-%d", i)
			want = append(want, id)
			write := db.write(id)
			if i == 0 {
				// While the first batch is being written, three more
				// requests finish and queue their records.
				var once sync.Once
				write = func(ctx context.Context) error {
					once.Do(func() {
						for j := 5; j < 8; j++ {
							late := fmt.Sprintf("req-%d", j)
							r.add(late, true, db.write(late))
						}
					})
					return db.write("req-0")(ctx)
				}
			}
			r.add(id, i%2 == 0, write)
		}
		for j := 5; j < 8; j++ {
			want = append(want, fmt.Sprintf("req-%d", j))
		}
		passFakeTime(time.Minute)
		if got := db.rows(); len(got) != 0 {
			t.Fatal("written while down", got)
		}
		// Backoff: 0.5 s doubling to 30 s, two tries per refused batch.
		if tries := db.tries.Load(); tries > 20 {
			t.Fatal("the writer hammered a refusing database", tries)
		}
		db.down.Store(false)
		// Within a minute of the database answering again, on the fake
		// clock: the writer's backoff is at most 30 s.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if !s.awaitUsageRetries(ctx, want) {
			t.Fatal("retries still pending a minute after the database answered", db.rows())
		}
		if got := db.rows(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("written %v, want %v in order", got, want)
		}
		if err := s.FlushUsageRetries(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, reason := range []string{"queue_full", "retry_window", "rejected", "shutdown"} {
			if got := dropped(t, s, "usage", reason); got != "0" {
				t.Fatal("dropped", reason, got)
			}
		}
	})
}

// One record the database keeps refusing (a row-level lock, say) does not
// hold the records behind it: they are written while it waits.
func TestDeferredWriterOneFailingRecordDoesNotBlockTheQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := deferredServer()
		db := &deferredDB{}
		r := s.usageRetries()
		r.add("stuck", true, func(context.Context) error { return context.DeadlineExceeded })
		var behind []string
		for i := range 3 {
			id := fmt.Sprintf("req-%d", i)
			behind = append(behind, id)
			r.add(id, true, db.write(id))
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if !s.awaitUsageRetries(ctx, behind) {
			t.Fatal("records behind a failing one still queued after a minute", db.rows())
		}
		synctest.Wait()
		if got := db.rows(); len(got) != 3 {
			t.Fatal("records behind a failing one were held", got)
		}
		if r.charged.Load() != 1 {
			t.Fatal("the failing charged record must stay queued", r.charged.Load())
		}
		_ = s.FlushUsageRetries(context.Background())
		if got := dropped(t, s, "usage", "shutdown"); got != "1" {
			t.Fatal("the record left at shutdown must be counted", got)
		}
	})
}

// A record without a charge that keeps failing past the retry window is
// dropped, counted and logged; a record with a charge never is. A record
// the database refuses for good (a conflict) is counted as rejected.
func TestDeferredWriterDropsOnlyRecordsWithoutACharge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, logs := deferredServer()
		fail := func(context.Context) error { return context.DeadlineExceeded }
		r := s.usageRetries()
		r.add("plain", false, fail)
		r.add("charged", true, fail)
		r.add("conflict", true, func(context.Context) error { return store.ErrConflict })
		passFakeTime(usageRetryWindow + 2*time.Minute)
		if got := dropped(t, s, "usage", "retry_window"); got != "1" {
			t.Fatal("retry_window", got)
		}
		if got := dropped(t, s, "usage", "rejected"); got != "1" {
			t.Fatal("rejected", got)
		}
		r.mu.Lock()
		left := len(r.queue)
		r.mu.Unlock()
		if left != 1 || r.charged.Load() != 1 {
			t.Fatal("the charged record must still be queued", left, r.charged.Load())
		}
		if !strings.Contains(logs.String(), `"msg":"usage_record_lost","request_id":"plain","reason":"retry_window","carries_charge":false`) {
			t.Fatal("drop not logged", logs.String())
		}
		_ = s.FlushUsageRetries(context.Background())
	})
}

// A full queue evicts its oldest record without a charge, or refuses a
// new one without a charge; a record with a charge is kept past the
// queue's size, and while charged records fill it new inference is
// refused (usageBacklogFull). Evicted records no longer hold a reader of
// the ledger waiting.
func TestDeferredWriterFullQueueKeepsEveryCharge(t *testing.T) {
	s, _ := deferredServer()
	r := s.usageRetries()
	r.once.Do(func() {}) // the queue alone: no worker takes from it
	fail := func(context.Context) error { return context.DeadlineExceeded }
	for i := range usageRetryQueue - 1 {
		r.add(fmt.Sprintf("charged-%d", i), true, fail)
	}
	r.add("plain-1", false, fail)
	if s.usageBacklogFull() {
		t.Fatal("a queue with a record without a charge is not a charged backlog")
	}
	r.add("plain-2", false, fail)  // evicts plain-1
	r.add("charged-x", true, fail) // evicts plain-2
	r.add("plain-3", false, fail)  // refused: every queued record is charged
	r.add("charged-y", true, fail) // kept past the queue's size
	if got := dropped(t, s, "usage", "queue_full"); got != "3" {
		t.Fatal("queue_full", got)
	}
	r.mu.Lock()
	size := len(r.queue)
	r.mu.Unlock()
	if size != usageRetryQueue+1 || r.charged.Load() != usageRetryQueue+1 {
		t.Fatal("a charged record was dropped", size, r.charged.Load())
	}
	if !s.usageBacklogFull() {
		t.Fatal("a queue full of charged records must refuse new inference")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if !s.awaitUsageRetries(ctx, []string{"plain-1", "plain-2", "plain-3"}) {
		t.Fatal("a dropped record still holds the ledger's readers")
	}
	if s.awaitUsageRetries(ctx, []string{"charged-y"}) {
		t.Fatal("a queued record must hold them")
	}
}

// At shutdown every queued record gets one attempt; what the database does
// not take by then, and what arrives after, is counted as shutdown.
func TestDeferredWriterFlushAtShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := deferredServer()
		db := &deferredDB{}
		db.down.Store(true)
		r := s.usageRetries()
		r.add("a", true, db.write("a"))
		r.addAudit(telemetry.DeferredCodeModeAudit, "xe_1", db.write("xe_1"))
		passFakeTime(time.Second)
		db.down.Store(false)
		if err := s.FlushUsageRetries(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := db.rows(); len(got) != 2 {
			t.Fatal("flush did not write the queue", got)
		}
		r.add("late", true, db.write("late"))
		r.addAudit(telemetry.DeferredExtensionAudit, "xe_2", db.write("xe_2"))
		if got := dropped(t, s, "usage", "shutdown"); got != "1" {
			t.Fatal("usage shutdown", got)
		}
		if got := dropped(t, s, "extension_audit", "shutdown"); got != "1" {
			t.Fatal("audit shutdown", got)
		}
	})
	// A database that never answers: the flush gives up within its
	// budget and counts what it could not write.
	synctest.Test(t, func(t *testing.T) {
		s, _ := deferredServer()
		r := s.usageRetries()
		block := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		for i := range 3 {
			r.add(fmt.Sprintf("b-%d", i), true, block)
		}
		passFakeTime(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.FlushUsageRetries(ctx); err == nil {
			t.Fatal("an unfinished flush must say so")
		}
		passFakeTime(time.Minute)
		if got := dropped(t, s, "usage", "shutdown"); got != "3" {
			t.Fatal("records left at shutdown", got)
		}
	})
}

// A charged record the database refuses for good (an answer, not a
// silence: a constraint) leaves the queue at its next attempt, counted and
// logged: it never pins the head, never keeps the writer backing off, and
// never counts toward the backlog that refuses inference. Before, every
// error but a conflict was retried for ever: a queue full of such records
// kept refusing all inference with a healthy database, and the records
// behind one of them were written at a growing backoff.
func TestDeferredWriterRefusedRecordLeavesTheQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, logs := deferredServer()
		db := &deferredDB{}
		r := s.usageRetries()
		refused := func(context.Context) error { return &pgconn.PgError{Code: "23514", Message: "check violation"} }
		for i := range usageRetryQueue {
			r.add(fmt.Sprintf("refused-%d", i), true, refused)
		}
		if !s.usageBacklogFull() {
			t.Fatal("the backlog must be full before the writer runs")
		}
		var good []string
		for i := range 200 {
			id := fmt.Sprintf("good-%d", i)
			good = append(good, id)
			r.add(id, true, db.write(id))
		}
		// The first attempt comes usageRetryFirstDelay after the records
		// were queued; a writer that backs off after each batch with a
		// refused record has written at most two batches a second later.
		passFakeTime(usageRetryFirstDelay + 700*time.Millisecond)
		if got := db.rows(); len(got) != len(good) {
			t.Fatalf("%d of %d records behind refused ones written", len(got), len(good))
		}
		if s.usageBacklogFull() || r.charged.Load() != 0 {
			t.Fatal("refused records still count toward the backlog", r.charged.Load())
		}
		if got := dropped(t, s, "usage", "rejected"); got != fmt.Sprint(usageRetryQueue) {
			t.Fatal("refused records not counted", got)
		}
		if !strings.Contains(logs.String(), `"msg":"usage_record_lost","request_id":"refused-0","reason":"rejected","carries_charge":true`) {
			t.Fatal("refusal not logged")
		}
		// One record the database does not answer, alone among records it
		// takes, goes to the tail and does not slow the others down.
		r.add("stuck", true, func(context.Context) error { return context.DeadlineExceeded })
		var behind []string
		for i := range 200 {
			id := fmt.Sprintf("behind-%d", i)
			behind = append(behind, id)
			r.add(id, true, db.write(id))
		}
		passFakeTime(usageRetryFirstDelay + 700*time.Millisecond)
		if got := len(db.rows()) - len(good); got != len(behind) {
			t.Fatalf("%d of %d records behind an unanswered one written", got, len(behind))
		}
		_ = s.FlushUsageRetries(context.Background())
	})
}

// A usage record the database refuses for good is kept by its keep (the
// accounting-only row of keepRefusedUsage), given the refusal, and counted
// as refused_kept; a record whose first write was already refused goes
// straight to its keep. A keep the database does not answer is retried;
// one it refuses too is counted as rejected.
func TestDeferredWriterKeepsARefusedUsageRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, logs := deferredServer()
		r := s.usageRetries()
		refusal := &pgconn.PgError{Code: "23514", Message: "check violation"}
		var mu sync.Mutex
		kept := map[string]error{}
		keep := func(id string) func(context.Context, error) error {
			return func(_ context.Context, cause error) error {
				mu.Lock()
				defer mu.Unlock()
				kept[id] = cause
				return nil
			}
		}
		r.addUsage("timed-out-then-refused", true, func(context.Context) error { return refusal }, keep("timed-out-then-refused"), context.DeadlineExceeded)
		var fullWrites atomic.Int64
		r.addUsage("refused-first", true, func(context.Context) error { fullWrites.Add(1); return nil }, keep("refused-first"), refusal)
		var down atomic.Bool
		down.Store(true)
		r.addUsage("keep-waits", true, func(context.Context) error { return refusal }, func(context.Context, error) error {
			if down.Load() {
				return context.DeadlineExceeded
			}
			return nil
		}, refusal)
		r.addUsage("keep-refused", true, func(context.Context) error { return refusal }, func(context.Context, error) error { return store.ErrConflict }, refusal)
		passFakeTime(time.Minute)
		mu.Lock()
		if len(kept) != 2 || kept["timed-out-then-refused"] != refusal || kept["refused-first"] != refusal {
			t.Fatal("keeps", kept)
		}
		mu.Unlock()
		if fullWrites.Load() != 0 {
			t.Fatal("a record refused at its first write was written again")
		}
		if r.charged.Load() != 1 {
			t.Fatal("only the keep the database did not answer is still queued", r.charged.Load())
		}
		down.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if !s.awaitUsageRetries(ctx, []string{"keep-waits"}) {
			t.Fatal("the keep was not retried")
		}
		// The writer logs and counts after it settles: let it finish.
		synctest.Wait()
		if got := dropped(t, s, "usage", "refused_kept"); got != "3" {
			t.Fatal("refused_kept", got)
		}
		if got := dropped(t, s, "usage", "rejected"); got != "1" {
			t.Fatal("rejected", got)
		}
		if !strings.Contains(logs.String(), `"msg":"usage_record_refused","request_id":"refused-first"`) {
			t.Fatal("refusal not logged", logs.String())
		}
		_ = s.FlushUsageRetries(context.Background())
	})
}

// At shutdown the records being written end with the shutdown budget, and
// FlushUsageRetries counts every one of them: before, a batch's attempts
// kept their own 10 s bounds past the budget, and the count raced the
// writes the budget's end cancelled, so the error said fewer records were
// left than the drain then counted as shutdown, and a halt stopped as it
// fired left the writes running past the flush. Both places a write can
// be when the budget ends: in a batch, and in the drain.
func TestDeferredWriterFlushCountsTheBatchInFlight(t *testing.T) {
	for name, before := range map[string]time.Duration{
		// The batch is taken and its first write is waiting.
		"a batch": time.Second,
		// The flush comes before the first retry: the drain writes.
		"the drain": 0,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _ := deferredServer()
				r := s.usageRetries()
				block := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
				for i := range 3 {
					r.add(fmt.Sprintf("b-%d", i), true, block)
				}
				passFakeTime(before)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				err := s.FlushUsageRetries(ctx)
				if err == nil || !strings.Contains(err.Error(), "3 still queued or being written") {
					t.Fatal("the records in flight were not counted", err)
				}
				// The writes in flight end with the budget: everything is
				// counted within a second of it, not after the attempts'
				// own bounds.
				passFakeTime(time.Second)
				if got := dropped(t, s, "usage", "shutdown"); got != "3" {
					t.Fatal("records left at shutdown", got)
				}
			})
		})
	}
}

// The slow-step report: a step past half its bound is logged once per step
// and interval, with how many slow runs it left out; a fast step is not.
func TestSlowDatabaseStepsAreReportedOncePerInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		s := &Server{log: slog.New(slog.NewJSONHandler(&logs, nil))}
		step := func(name string, took time.Duration) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			cancel = s.watchStep(ctx, name, cancel)
			passFakeTime(took)
			cancel()
		}
		step("fast", 900*time.Millisecond)
		step("slow", 1500*time.Millisecond)
		step("slow", 1500*time.Millisecond)
		step("slow", 1500*time.Millisecond)
		if n := strings.Count(logs.String(), `"msg":"database_step_slow"`); n != 1 {
			t.Fatal("reports in one interval", n, logs.String())
		}
		if !strings.Contains(logs.String(), `"step":"slow","took_ms":1500,"bound_ms":2000,"slow_since_last_report":0`) {
			t.Fatal("report", logs.String())
		}
		passFakeTime(slowStepInterval)
		step("slow", 1500*time.Millisecond)
		if !strings.Contains(logs.String(), `"slow_since_last_report":2`) {
			t.Fatal("the next report must count the runs left out", logs.String())
		}
		// No deadline: nothing to compare with, nothing reported.
		ctx, cancel := context.WithCancel(context.Background())
		s.watchStep(ctx, "unbounded", cancel)()
	})
}

// add queues a usage record whose first write failed for a reason that
// can pass, with no accounting fallback.
func (r *usageRetrier) add(requestID string, charge bool, write func(context.Context) error) {
	r.addUsage(requestID, charge, write, nil, nil)
}

// fillUsageBacklog queues usageRetryQueue charged records the database does
// not answer until the returned func is called: new inference is refused
// for the usage backlog until they drain.
func fillUsageBacklog(s *Server) (answer func()) {
	var down atomic.Bool
	down.Store(true)
	write := func(context.Context) error {
		if down.Load() {
			return context.DeadlineExceeded
		}
		return nil
	}
	r := s.usageRetries()
	for range usageRetryQueue {
		r.add("backlog", true, write)
	}
	return func() { down.Store(false) }
}

// waitUntil polls cond every 20 ms until it holds, failing after within.
func waitUntil(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for", what)
		}
		<-tick.C
	}
}

// Under overload a full queue drops the record of every refused request.
// Each drop is counted; they share one log line a second, which says how
// many it stands for, and what a burst leaves over is logged by the writer
// a second later, so the log never becomes load of its own and never keeps
// a count to itself.
func TestDeferredWriterLogsQueueFullDropsOnceASecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, logs := deferredServer()
		fail := func(context.Context) error { return context.DeadlineExceeded }
		r := s.usageRetries()
		for i := range usageRetryQueue + 50 {
			r.add(fmt.Sprintf("plain-%d", i), false, fail)
		}
		if got := dropped(t, s, "usage", "queue_full"); got != "50" {
			t.Fatal("every drop is counted", got)
		}
		if n := strings.Count(logs.String(), `"msg":"usage_record_lost"`); n != 1 {
			t.Fatalf("%d lines for 50 drops within a second, want 1", n)
		}
		if !strings.Contains(logs.String(), `"msg":"usage_record_lost","reason":"queue_full","carries_charge":false,"records":1`) {
			t.Fatal("the first drop is logged at once", logs.String())
		}
		passFakeTime(3 * time.Second)
		if n := strings.Count(logs.String(), `"msg":"usage_record_lost"`); n != 2 || !strings.Contains(logs.String(), `"reason":"queue_full","carries_charge":false,"records":49`) {
			t.Fatalf("the writer logs what the burst left over: %d lines\n%s", n, logs.String())
		}
		// A charged record, or another reason, always has its own line.
		r.drop(usageRetryJob{record: telemetry.DeferredUsage, id: "charged", charge: true}, telemetry.DropQueueFull)
		r.drop(usageRetryJob{record: telemetry.DeferredUsage, id: "old"}, telemetry.DropRetryWindow)
		if !strings.Contains(logs.String(), `"request_id":"charged","reason":"queue_full","carries_charge":true`) || !strings.Contains(logs.String(), `"request_id":"old","reason":"retry_window"`) {
			t.Fatal("other drops keep their own line", logs.String())
		}
		_ = s.FlushUsageRetries(context.Background())
	})
}

// The count a burst leaves over is logged by an idle writer a second later,
// and by a writer that stops, wherever it was waiting.
func TestDeferredWriterLogsLeftoverDropsWhenIdleAndAtStop(t *testing.T) {
	leftover := func(t *testing.T, s *Server, r *usageRetrier) {
		t.Helper()
		// One line now, and four drops it does not carry.
		for i := range 5 {
			r.drop(usageRetryJob{record: telemetry.DeferredUsage, id: fmt.Sprintf("d%d", i)}, telemetry.DropQueueFull)
		}
		if r.lostUnlogged.Load() != 4 {
			t.Fatal("drops within the second wait for the next line", r.lostUnlogged.Load())
		}
	}
	synctest.Test(t, func(t *testing.T) {
		s, logs := deferredServer()
		r := s.usageRetries()
		// The queue drains: the writer is idle, waiting for a job.
		r.add("written", false, func(context.Context) error { return nil })
		passFakeTime(2 * time.Second)
		leftover(t, s, r)
		// The writer is woken, as an enqueue wakes it, and sees the count.
		r.wake <- struct{}{}
		passFakeTime(2 * time.Second)
		if !strings.Contains(logs.String(), `"reason":"queue_full","carries_charge":false,"records":4`) || r.lostUnlogged.Load() != 0 {
			t.Fatal("an idle writer logs what the burst left over", logs.String())
		}
		_ = s.FlushUsageRetries(context.Background())
	})
	synctest.Test(t, func(t *testing.T) {
		s, logs := deferredServer()
		r := s.usageRetries()
		// A record that keeps failing: the writer waits in its backoff.
		r.add("failing", true, func(context.Context) error { return context.DeadlineExceeded })
		passFakeTime(1500 * time.Millisecond)
		leftover(t, s, r)
		_ = s.FlushUsageRetries(context.Background())
		synctest.Wait()
		if !strings.Contains(logs.String(), `"reason":"queue_full","carries_charge":false,"records":4`) {
			t.Fatal("a writer stopped in its backoff logs what was left over", logs.String())
		}
	})
}

// The records of requests refused for overload hold at most their share of
// the queue: past it a new one is dropped, never an older record, and the
// charged records queued behind them are never delayed by more than that
// share. Their deferred write is not announced one line each.
func TestDeferredWriterBoundsTheRecordsOfRefusedRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, logs := deferredServer()
		var written atomic.Int32
		block := make(chan struct{})
		write := func(ctx context.Context) error {
			select {
			case <-block:
				written.Add(1)
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		r := s.usageRetries()
		r.add("failed-earlier", false, write)
		for i := range usageShedQueue + 30 {
			r.addUsage(fmt.Sprintf("shed-%d", i), false, write, nil, errUsageDeferred)
		}
		r.mu.Lock()
		queued, shed := len(r.queue)+r.inflight, r.shedQueued
		r.mu.Unlock()
		if queued != usageShedQueue+1 || shed != usageShedQueue {
			t.Fatalf("queued %d (shed %d), want %d and %d", queued, shed, usageShedQueue+1, usageShedQueue)
		}
		if got := dropped(t, s, "usage", "queue_full"); got != "30" {
			t.Fatal("the refused requests past their share are dropped and counted", got)
		}
		if strings.Contains(logs.String(), `"request_id":"shed-`) || strings.Count(logs.String(), "usage_record_retrying") != 1 {
			t.Fatal("a deferred record is queued without a warning of its own", logs.String())
		}
		close(block)
		passFakeTime(time.Minute)
		r.mu.Lock()
		queued, shed = len(r.queue)+r.inflight, r.shedQueued
		r.mu.Unlock()
		if queued != 0 || shed != 0 || int(written.Load()) != usageShedQueue+1 {
			t.Fatalf("after the database answers: %d queued, %d shed, %d written", queued, shed, written.Load())
		}
		// Only the record whose first write had failed is a recovery.
		if n := strings.Count(logs.String(), "deferred_record_written"); n != 1 {
			t.Fatalf("%d deferred_record_written lines, want 1", n)
		}
		_ = s.FlushUsageRetries(context.Background())
	})
}
