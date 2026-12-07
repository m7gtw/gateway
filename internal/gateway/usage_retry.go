package gateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// A served request's usage record, and the execution audit record of a
// code-mode or extension run, is not lost because one write was slow. The
// first write has its bound (usageWriteTimeout: never below the admission
// bound); when it fails for a reason that can pass (a timeout, a lost
// connection, a busy pool), the record goes to the deferred writer, one
// goroutine that drains a queue in batches:
//
//   - A record is first retried usageRetryFirstDelay (0.5 s) after it was
//     queued. A batch is taken from the head of the queue and written in order,
//     each record with its own attempt bound. A write is tried again only
//     when the database did not answer (retryableUsageWrite: a bound, a lost
//     connection, a busy pool, a lock not granted, a serialization failure).
//     Records written, or refused for good, leave the queue. When the
//     database does not answer twice in a row, the batch's unwritten records
//     go back to the head, in their order, and the writer backs off (0.5 s
//     doubling to 30 s); any record that leaves the queue resets the
//     backoff. One record that keeps failing alone goes to the tail: it
//     never holds the head, nor the records behind it.
//   - A usage record the database refuses for good (an answer, not a
//     silence: a constraint, a receipt retention removed) is not retried
//     for ever and is not dropped silently: the request is kept as an
//     accounting-only row, its tokens and an unknown cost
//     (keepRefusedUsage), or by its durable receipt, which recovery records
//     as unknown. It is logged (usage_record_refused) and counted
//     (refused_kept), and it no longer counts toward the backlog.
//   - A usage record that carries a charge (a provider send, a valuation,
//     a durable receipt, a quota reservation, measured tokens or media
//     units) is never dropped while the gateway runs: unknown usage or cost
//     is not zero. A full queue evicts its oldest record without a charge,
//     or refuses the new one when it has none; a record without a charge
//     still failing after usageRetryWindow is dropped.
//   - Charged records past the queue's size are kept, and the gateway
//     refuses new inference with 503 before the provider is called until
//     the backlog drains (usageBacklogFull): without the database the
//     gateway stops serving, it does not pile up usage only in memory. Its
//     memory is therefore bounded by usageRetryQueue records plus the
//     requests in flight when the backlog filled.
//   - Every drop is logged and counted by record and reason in
//     gateway_deferred_writes_dropped_total.
//   - At shutdown (FlushUsageRetries) every queued record gets one attempt
//     within the shutdown budget; what is left is counted as shutdown.
//
// Every write is idempotent: usage writes are keyed on the event's internal
// ID (ON CONFLICT on internal_event_id, the durable receipt's fingerprint)
// and execution records on their ID, so a first write that did commit makes
// a retry a no-op and never a second row.

const (
	usageRetryQueue = 4096
	// usageShedQueue is the share of the queue the records of requests
	// refused for overload may hold (shedUsage).
	usageShedQueue       = 1024
	usageRetryBatch      = 64
	usageRetryWindow     = 5 * time.Minute
	usageRetryAttempt    = 10 * time.Second
	usageRetryMaxBackoff = 30 * time.Second
	// usageRetryFirstDelay is how long a record waits after its first
	// write failed before the writer tries it again: the database that
	// just refused it gets a moment, and the request that queued it has
	// finished with its state.
	usageRetryFirstDelay = 500 * time.Millisecond
	// afterResponseSlots bounds the request records written off the
	// handler at once (afterResponse).
	afterResponseSlots = 64
)

// errUsageBacklog is the cause of the 503 that refuses new inference while
// the charged records waiting for the database fill the queue.
var errUsageBacklog = errors.New("charged usage records waiting for the database fill the deferred writer")

// errUsageDeferred stands for the first write of a usage record that was
// not tried: the record goes to the deferred writer at once.
var errUsageDeferred = errors.New("usage record deferred: the request was refused for overload")

// shedUsage says whether a finished request's usage record skips its
// synchronous write and goes straight to the deferred writer: a 503 the
// gateway answered because it is overloaded (usageState.shed: no inference
// slot in time, no durable receipt because the database did not answer,
// the usage backlog), for a request that carries no charge. Shedding load
// must not cost the saturated database a write per refused request: with
// one, the writes of the refused requests queue for the pool ahead of the
// receipts of the requests being served, those receipts time out, and the
// answered rate falls far below what the database can do (measured: 134
// answers per second at 1,500 arrivals per second on a host that serves
// 750). The deferred writer is one goroutine, so the refused requests
// together add one writer, and it holds at most usageShedQueue of their
// records: past that a new one is dropped, counted and logged.
func shedUsage(status int, u *usageState) bool {
	return status == http.StatusServiceUnavailable && u.shed && !u.carriesCharge()
}

type usageRetryJob struct {
	// record is the job's class (telemetry.DeferredUsage, ...), id the
	// request ID of a usage record or the execution ID of an audit record.
	record, id string
	// requestID is set for a usage record: awaitUsageRetries waits on it.
	requestID string
	// charge marks a usage record that carries a charge: never dropped
	// while the gateway runs.
	charge bool
	write  func(context.Context) error
	// keep, for a usage record, preserves it when the database refuses
	// the full record for good (keepRefusedUsage); it is given the
	// refusal. refused marks a job whose write is now that keep.
	keep    func(context.Context, error) error
	refused bool
	// shed marks the record of a request refused for overload, queued
	// without a first write (shedUsage).
	shed  bool
	added time.Time
}

type usageRetrier struct {
	s    *Server
	once sync.Once
	wg   sync.WaitGroup
	stop chan struct{}
	// wake has room for one signal: a job was queued.
	wake chan struct{}
	// halt ends every write in flight once the shutdown budget is spent
	// (FlushUsageRetries): an attempt never outlives it. It is the one
	// place the budget ends for the writer: FlushUsageRetries counts what
	// is left and only then halts, so no write the budget cuts settles
	// between the budget's end and the count.
	halt       context.Context
	haltWrites context.CancelFunc
	// mu guards queue, inflight, closed, queued, settled and shedQueued.
	mu    sync.Mutex
	queue []usageRetryJob
	// shedQueued counts the records of refused requests queued or being
	// written (job.shed), bounded by usageShedQueue.
	shedQueued int
	// inflight counts the jobs taken from the queue and not yet settled
	// or put back: FlushUsageRetries counts them with the queue.
	inflight int
	closed   bool
	// charged counts the charged usage records queued or being written,
	// read without the lock by every inference admission.
	charged atomic.Int64
	// queued counts the retries of each request ID not yet settled, and
	// settled is closed (and replaced) each time one settles: a reader of
	// the ledger waits on them for a row the retry is still writing.
	queued  map[string]int
	settled chan struct{}
	// lostLogged is when the uncharged records dropped by a full queue
	// were last logged (Unix nanoseconds), and lostUnlogged how many were
	// dropped since: flushLost logs them at most once a second.
	lostLogged   atomic.Int64
	lostUnlogged atomic.Int64
	// backlogged is set while new inference is refused for the backlog,
	// so the refusal is logged once each time it starts.
	backlogged atomic.Bool
	// afterSlots bounds the request records written off the handler at
	// once (afterResponse); afterRunning counts them (under mu) and
	// afterIdle is closed, and replaced, each time none is left.
	afterSlots   chan struct{}
	afterRunning int
	afterIdle    chan struct{}
}

// usageRetries is the server's deferred writer, started on first use.
func (s *Server) usageRetries() *usageRetrier {
	s.usageRetryOnce.Do(func() {
		halt, haltWrites := context.WithCancel(context.Background())
		s.usageRetry = &usageRetrier{s: s, stop: make(chan struct{}), wake: make(chan struct{}, 1), queued: map[string]int{}, settled: make(chan struct{}), halt: halt, haltWrites: haltWrites, afterSlots: make(chan struct{}, afterResponseSlots), afterIdle: make(chan struct{})}
	})
	return s.usageRetry
}

// retryableUsageWrite says whether a failed write can pass on a later try:
// the database did not answer (store.Unavailable: a step bound, a lost or
// refused connection, a busy pool, a lock not granted in time) or lost a
// race it wins on a retry (serialization failure, deadlock). Any other
// error is the database's answer about this record (a conflict, a
// constraint, a receipt that is gone, missing storage): the same write
// would be refused again, so it is never retried.
func retryableUsageWrite(err error) bool {
	if store.Unavailable(err) {
		return true
	}
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "40001" || pg.Code == "40P01")
}

// carriesCharge says whether the request's usage record carries a charge:
// a provider send, its valuation or charge lines, a durable receipt, a
// quota reservation, or measured tokens or media units. Losing such a
// record would turn a cost into nothing, so it is never dropped.
func (u *usageState) carriesCharge() bool {
	return u.sent.Load() || u.valuation != nil || len(u.chargeLines) > 0 || u.durable != nil || u.quota != nil || u.chargeReservation != "" || u.inputTokens != nil || u.outputTokens != nil || u.mediaUnits != nil
}

// addUsage queues a usage record whose first write failed with cause.
// keep preserves the record if the database refuses it for good (nil: no
// fallback). When cause already is such a refusal, the full write is not
// tried again: the job starts as its keep.
func (r *usageRetrier) addUsage(requestID string, charge bool, write func(context.Context) error, keep func(context.Context, error) error, cause error) {
	// A record deferred on purpose (shedUsage) failed no write: it is
	// queued without the warning, one line per refused request being what
	// an overloaded gateway can least afford.
	deferred := errors.Is(cause, errUsageDeferred)
	if !deferred {
		r.s.log.Warn("usage_record_retrying", "request_id", requestID, "carries_charge", charge)
	}
	job := usageRetryJob{record: telemetry.DeferredUsage, id: requestID, requestID: requestID, charge: charge, write: write, keep: keep, shed: deferred, added: time.Now()}
	if !deferred && cause != nil && !retryableUsageWrite(cause) && keep != nil {
		job = r.refuse(job, cause)
	}
	r.enqueue(job)
}

// refuse turns a usage record the database refused for good into its
// keep: the full write is not tried again, the keep is.
func (r *usageRetrier) refuse(job usageRetryJob, cause error) usageRetryJob {
	r.s.log.Error("usage_record_refused", "request_id", job.id, "carries_charge", job.charge, "error", cause)
	keep := job.keep
	job.write = func(ctx context.Context) error { return keep(ctx, cause) }
	job.keep, job.refused = nil, true
	return job
}

// addAudit queues an execution audit record whose first write failed.
func (r *usageRetrier) addAudit(record, executionID string, write func(context.Context) error) {
	r.s.log.Warn("execution_record_retrying", "record", record, "execution_id", executionID)
	r.enqueue(usageRetryJob{record: record, id: executionID, write: write, added: time.Now()})
}

func (r *usageRetrier) enqueue(job usageRetryJob) {
	r.once.Do(func() {
		r.wg.Add(1)
		go r.run()
	})
	// Counted and queued under the lock FlushUsageRetries closes the
	// writer under, so a job is either refused or queued before the stop
	// and drained: none stays counted with no one to settle it.
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.drop(job, telemetry.DropShutdown)
		return
	}
	if job.shed && r.shedQueued >= usageShedQueue {
		// The records of refused requests never take more than their
		// share of the queue: the charged records behind them are not
		// delayed by more than that, and a long overload costs no
		// eviction scan per refused request.
		r.mu.Unlock()
		r.drop(job, telemetry.DropQueueFull)
		return
	}
	var evicted *usageRetryJob
	if len(r.queue) >= usageRetryQueue {
		oldest := -1
		for i := range r.queue {
			if !r.queue[i].charge {
				oldest = i
				break
			}
		}
		switch {
		case oldest >= 0:
			lost := r.queue[oldest]
			evicted = &lost
			r.queue = append(r.queue[:oldest], r.queue[oldest+1:]...)
			r.settleLocked(lost)
		case !job.charge:
			r.mu.Unlock()
			r.drop(job, telemetry.DropQueueFull)
			return
		}
		// Otherwise every queued record carries a charge, as this one
		// does: it is kept past the queue's size (usageBacklogFull).
	}
	r.queue = append(r.queue, job)
	if job.requestID != "" {
		r.queued[job.requestID]++
	}
	if job.charge {
		r.charged.Add(1)
	}
	if job.shed {
		r.shedQueued++
	}
	r.mu.Unlock()
	if evicted != nil {
		r.drop(*evicted, telemetry.DropQueueFull)
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// drop gives a record up: it is logged and counted, never silent.
func (r *usageRetrier) drop(job usageRetryJob, reason string) {
	if r.s.metrics != nil {
		r.s.metrics.DeferredWriteDropped(job.record, reason)
	}
	if job.record == telemetry.DeferredUsage {
		if !job.charge && reason == telemetry.DropQueueFull {
			// A full queue under overload drops the record of every
			// refused request: one line a second with how many, since a
			// line per record is itself load on a gateway that is
			// shedding it. The counter above stays exact, and the
			// writer logs what a burst left over (flushLost).
			r.lostUnlogged.Add(1)
			r.flushLost(false)
			return
		}
		r.s.log.Error("usage_record_lost", "request_id", job.id, "reason", reason, "carries_charge", job.charge)
		return
	}
	r.s.log.Error("execution_record_lost", "record", job.record, "execution_id", job.id, "reason", reason)
}

// flushLost logs the records without a charge a full queue dropped since
// the last such line, when a second has passed since it (or at once with
// force, at shutdown). A clock set back never silences it.
func (r *usageRetrier) flushLost(force bool) {
	if r.lostUnlogged.Load() == 0 {
		return
	}
	now, last := time.Now().UnixNano(), r.lostLogged.Load()
	if elapsed := now - last; !force && elapsed >= 0 && elapsed < int64(time.Second) {
		return
	}
	if !r.lostLogged.CompareAndSwap(last, now) {
		return
	}
	if n := r.lostUnlogged.Swap(0); n > 0 {
		r.s.log.Error("usage_record_lost", "reason", telemetry.DropQueueFull, "carries_charge", false, "records", n)
	}
}

// settleLocked marks one queued job as over, written or lost. r.mu is held.
func (r *usageRetrier) settleLocked(job usageRetryJob) {
	if job.charge {
		r.charged.Add(-1)
	}
	if job.shed {
		r.shedQueued--
	}
	if job.requestID == "" {
		return
	}
	if r.queued[job.requestID]--; r.queued[job.requestID] <= 0 {
		delete(r.queued, job.requestID)
	}
	close(r.settled)
	r.settled = make(chan struct{})
}

// settle marks a job taken from the queue as over.
func (r *usageRetrier) settle(job usageRetryJob) {
	r.mu.Lock()
	r.inflight--
	r.settleLocked(job)
	r.mu.Unlock()
}

// take removes up to n jobs from the head of the queue.
func (r *usageRetrier) take(n int) []usageRetryJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	n = min(n, len(r.queue))
	batch := append([]usageRetryJob(nil), r.queue[:n]...)
	r.queue = append(r.queue[:0], r.queue[n:]...)
	r.inflight += n
	return batch
}

// headWait is how long the record at the head of the queue still waits
// for its first retry (usageRetryFirstDelay).
func (r *usageRetrier) headWait() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queue) == 0 {
		return 0
	}
	return time.Until(r.queue[0].added.Add(usageRetryFirstDelay))
}

// putBack returns unwritten jobs to the head of the queue, in their order.
func (r *usageRetrier) putBack(jobs []usageRetryJob) {
	if len(jobs) == 0 {
		return
	}
	r.mu.Lock()
	r.queue = append(append(make([]usageRetryJob, 0, len(jobs)+len(r.queue)), jobs...), r.queue...)
	r.inflight -= len(jobs)
	r.mu.Unlock()
}

// putLast returns jobs that failed alone, while the database took the
// records around them, to the tail of the queue: they never hold the head.
func (r *usageRetrier) putLast(jobs []usageRetryJob) {
	if len(jobs) == 0 {
		return
	}
	r.mu.Lock()
	r.queue = append(r.queue, jobs...)
	r.inflight -= len(jobs)
	r.mu.Unlock()
}

// stopping reports whether FlushUsageRetries has stopped the writer: the
// batch in flight hands what it has not written to the drain.
func (r *usageRetrier) stopping() bool {
	select {
	case <-r.stop:
		return true
	default:
		return false
	}
}

// afterResponse runs a request's records that follow its usage write (the
// client source, the agent step and run, an MCP tool step) off the
// handler: a client's response ends only when the handler returns (an
// HTTP/2 END_STREAM, the last chunk), so a slow database must not hold
// it. Each write keeps its own bound. At most afterResponseSlots run at
// once; past that, and once the gateway is stopping, the write runs in
// the handler as before, so none is dropped and the memory stays bounded.
// FlushUsageRetries waits for them, and the shutdown budget ends them.
func (s *Server) afterResponse(write func(context.Context)) {
	r := s.usageRetries()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		write(r.halt)
		return
	}
	select {
	case r.afterSlots <- struct{}{}:
	default:
		r.mu.Unlock()
		write(r.halt)
		return
	}
	r.afterRunning++
	r.mu.Unlock()
	go func() {
		defer r.afterDone()
		defer corekit.RecoverWorker(s.log, "afterResponse")
		write(r.halt)
	}()
}

func (r *usageRetrier) afterDone() {
	r.mu.Lock()
	<-r.afterSlots
	if r.afterRunning--; r.afterRunning == 0 {
		close(r.afterIdle)
		r.afterIdle = make(chan struct{})
	}
	r.mu.Unlock()
}

// awaitAfterResponse waits until no request record runs off the handler,
// or ctx ends; it reports whether none does.
func (s *Server) awaitAfterResponse(ctx context.Context) bool {
	r := s.usageRetries()
	for {
		r.mu.Lock()
		running, idle := r.afterRunning, r.afterIdle
		r.mu.Unlock()
		if running == 0 {
			return true
		}
		select {
		case <-idle:
		case <-ctx.Done():
			return false
		}
	}
}

// refuseForUsageBacklog answers 503 storage_unavailable, before anything
// is reserved or sent, while the charged usage records waiting for the
// database fill the deferred writer (usageBacklogFull), and reports
// whether it did. callerFor runs it for every route that can reach a
// provider (realtime responses check the backlog themselves). A provider
// batch pass is never refused: staging sends nothing, and a replay carries
// an answer the provider already ran and billed, whose tokens must be
// recorded. A gateway-run batch line refused here stays pending
// (backlogRefusal).
func (s *Server) refuseForUsageBacklog(w http.ResponseWriter, r *http.Request) bool {
	if !s.usageBacklogFull() || providerBatchPass(r) {
		return false
	}
	if refused, _ := r.Context().Value(backlogRefusalKey{}).(*atomic.Bool); refused != nil {
		refused.Store(true)
	}
	if u := usageFor(r); u != nil {
		u.shed = true
	}
	s.fail(w, r, 503, "storage_unavailable", "Usage records of earlier requests are waiting for the database; provider was not called", errUsageBacklog)
	return true
}

// backlogRefusalKey carries a flag an internal caller (a gateway-run
// batch line) reads to tell the backlog's refusal, which leaves its work
// pending, from an answer.
type backlogRefusalKey struct{}

// usageBacklogFull says whether the charged records waiting for the
// database fill the queue: new inference is then refused before the
// provider is called (beginDurableUsage). Two atomic reads.
func (s *Server) usageBacklogFull() bool {
	r := s.usageRetries()
	full := r.charged.Load() >= usageRetryQueue
	// Written only when it changes: every inference request reads it.
	if r.backlogged.Load() != full && r.backlogged.Swap(full) != full && full {
		s.log.Error("usage_backlog_refusing_inference", "charged_records_waiting", r.charged.Load())
	}
	return full
}

// awaitUsageRetries waits until no usage write of the given requests is
// queued for a retry, or ctx ends; it reports whether none is. A reader of
// the ledger that finds a row missing right after the request returned
// (the first write outlasted its bound under a slow database) waits for
// the retry instead of calling the cost unknown.
func (s *Server) awaitUsageRetries(ctx context.Context, requestIDs []string) bool {
	r := s.usageRetries()
	for {
		r.mu.Lock()
		queued := false
		for _, id := range requestIDs {
			if r.queued[id] > 0 {
				queued = true
				break
			}
		}
		settled := r.settled
		r.mu.Unlock()
		if !queued {
			return true
		}
		select {
		case <-settled:
		case <-ctx.Done():
			return false
		}
	}
}

func (r *usageRetrier) run() {
	defer corekit.RecoverWorker(r.s.log, "usageRetrier")
	defer r.wg.Done()
	// However the writer stops, the drops not yet logged get their line.
	defer r.flushLost(true)
	var backoff time.Duration
	for {
		select {
		case <-r.stop:
			r.drain()
			return
		default:
		}
		r.flushLost(false)
		if backoff > 0 {
			// timeout-policy:local a retry pause between batches while the database is not answering, not a step bound; the stop ends it
			timer := time.NewTimer(backoff)
			select {
			case <-timer.C:
			case <-r.stop:
				timer.Stop()
				r.drain()
				return
			}
		}
		if wait := r.headWait(); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-r.stop:
				timer.Stop()
				r.drain()
				return
			}
		}
		batch := r.take(usageRetryBatch)
		if len(batch) == 0 {
			// With drops not yet logged, the idle writer wakes to log
			// them: the last of a burst never waits for the next one.
			var flush <-chan time.Time
			if r.lostUnlogged.Load() > 0 {
				flush = time.After(time.Second)
			}
			select {
			case <-r.wake:
				continue
			case <-flush:
				continue
			case <-r.stop:
				r.drain()
				return
			}
		}
		if r.writeBatch(batch) {
			backoff = 0
		} else {
			backoff = min(max(2*backoff, 500*time.Millisecond), usageRetryMaxBackoff)
		}
	}
}

// writeBatch writes a batch in order and reports whether any record left
// the queue (written, kept or refused for good: the database answered).
// Two records in a row the database did not answer mean it is not taking
// writes: the failed and unwritten jobs go back to the head of the queue,
// in order. A record that failed alone goes to the tail.
func (r *usageRetrier) writeBatch(batch []usageRetryJob) bool {
	var back []usageRetryJob
	failures, progress := 0, false
	for i, job := range batch {
		if r.stopping() {
			// Shutdown: the drain gives what is left one attempt each
			// within the shutdown budget.
			r.putBack(append(back, batch[i:]...))
			return progress
		}
		job, err := r.try(r.halt, job)
		switch {
		case err == nil:
			failures, progress = 0, true
			r.settle(job)
			if job.refused {
				r.drop(job, telemetry.DropRefusedKept)
			}
			continue
		case !retryableUsageWrite(err):
			failures, progress = 0, true
			r.settle(job)
			r.s.log.Error("deferred_record_refused", "record", job.record, "id", job.id, "error", err)
			r.drop(job, telemetry.DropRejected)
			continue
		case !job.charge && time.Since(job.added) > usageRetryWindow:
			progress = true
			r.settle(job)
			r.drop(job, telemetry.DropRetryWindow)
			continue
		}
		back = append(back, job)
		if failures++; failures >= 2 {
			r.putBack(append(back, batch[i+1:]...))
			return progress
		}
	}
	r.putLast(back)
	return progress
}

// try writes one job once; a usage record the database refuses for good
// is turned into its keep (refuse), which is tried at once.
func (r *usageRetrier) try(parent context.Context, job usageRetryJob) (usageRetryJob, error) {
	err := r.attempt(parent, job)
	if err == nil || retryableUsageWrite(err) || job.keep == nil {
		return job, err
	}
	job = r.refuse(job, err)
	return job, r.attempt(parent, job)
}

// attempt writes one job once, within its bound and parent. The bound
// covers the whole job: the usage write and the request's records that
// follow it.
func (r *usageRetrier) attempt(parent context.Context, job usageRetryJob) error {
	ctx, cancel := context.WithTimeout(parent, max(usageRetryAttempt, r.s.usageWriteTimeout()))
	cancel = r.s.watchStep(ctx, "deferred_"+job.record+"_write", cancel)
	defer cancel()
	err := job.write(ctx)
	if err == nil && !job.shed {
		// The record of a refused request was deferred on purpose: its
		// write is the expected path, not a recovery worth a line each.
		r.s.log.Info("deferred_record_written", "record", job.record, "id", job.id, "waited_ms", time.Since(job.added).Milliseconds())
	}
	return err
}

// drain gives every queued job one attempt within the shutdown budget
// (halt), as the gateway stops; a job it cannot reach in time is counted
// as lost.
func (r *usageRetrier) drain() {
	for _, job := range r.take(math.MaxInt) {
		err := r.halt.Err()
		if err == nil {
			job, err = r.try(r.halt, job)
		}
		r.settle(job)
		switch {
		case err == nil:
			if job.refused {
				r.drop(job, telemetry.DropRefusedKept)
			}
		case retryableUsageWrite(err):
			r.s.log.Error("deferred_record_refused", "record", job.record, "id", job.id, "error", err)
			r.drop(job, telemetry.DropShutdown)
		default:
			r.s.log.Error("deferred_record_refused", "record", job.record, "id", job.id, "error", err)
			r.drop(job, telemetry.DropRejected)
		}
	}
}

// FlushUsageRetries writes what is still queued before the database closes,
// one attempt each, within ctx. A record not written by then is counted
// and logged as lost (shutdown); when ctx ends first, the writes in flight
// end with it and the error counts the records left, queued or in flight.
func (s *Server) FlushUsageRetries(ctx context.Context) error {
	r := s.usageRetries()
	r.mu.Lock()
	closed := r.closed
	r.closed = true
	r.mu.Unlock()
	if closed {
		return nil
	}
	close(r.stop)
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		s.awaitAfterResponse(ctx)
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		// Counted before the writes are halted: a write the halt ends
		// settles, and leaves the count, only after it. Halted here and
		// not by a context.AfterFunc, whose stop, deferred, could win the
		// race with ctx's cancellation and leave the writes running.
		r.mu.Lock()
		left, after := len(r.queue)+r.inflight, r.afterRunning
		r.mu.Unlock()
		r.haltWrites()
		return fmt.Errorf("deferred records not written (%d still queued or being written, %d request records being written): %w", left, after, ctx.Err())
	}
}
