package gateway

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Durable queues (durable_queues). A queue is a name registered here
// with a handler and a boot profile. Jobs live in PostgreSQL
// (store/durable_queues.go): an enqueue returns after its commit, admission
// is bounded per queue, and a worker holds each job under a lease renewed by
// the same heartbeat as batches and evaluation runs (holdLease). A failed
// attempt waits a bounded exponential delay with jitter; after max_attempts
// (or a permanent failure) the job is a dead letter an operator inspects,
// reprocesses or purges. On shutdown the loop stops claiming, and
// StopBackgroundWork waits for the jobs in flight; past its deadline they are
// cancelled and released with their attempt refunded.
//
// Logs carry the queue, job ID, attempt and error class only: never the
// payload or an error text that could quote it.

// durableQueue is one registered queue.
type durableQueue struct {
	name        string
	description string
	profile     func(config.DurableQueuesConfig) config.QueueProfile
	// ready reports whether the workload can run now; while false its jobs
	// wait without spending attempts.
	ready  func(*config.Config) bool
	handle func(ctx context.Context, job store.QueueJob) error
}

func (s *Server) durableQueueSet() []durableQueue {
	return []durableQueue{s.logDeliveryQueue(), s.alertDeliveryQueue(), s.fxRefreshQueue()}
}

func (s *Server) durableQueue(name string) (durableQueue, config.QueueProfile, bool) {
	for _, q := range s.durableQueueSet() {
		if q.name == name {
			return q, q.profile(s.base.DurableQueues.Effective()), true
		}
	}
	return durableQueue{}, config.QueueProfile{}, false
}

// queueRuntime is the per-process state of the queue workers.
type queueRuntime struct {
	mu       sync.Mutex
	inflight map[string]int
	pruned   map[string]time.Time
}

func (q *queueRuntime) take(name string, n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.inflight == nil {
		q.inflight = map[string]int{}
	}
	q.inflight[name] += n
}

func (q *queueRuntime) running(name string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.inflight[name]
}

// dueForPrune reports, once a minute per queue, that retention should run.
func (q *queueRuntime) dueForPrune(name string, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pruned == nil {
		q.pruned = map[string]time.Time{}
	}
	if now.Sub(q.pruned[name]) < time.Minute {
		return false
	}
	q.pruned[name] = now
	return true
}

// queueFailure is a handler's classified failure. class is a short
// identifier stored with the job and logged; permanent skips the retries.
type queueFailure struct {
	class     string
	permanent bool
}

func (e *queueFailure) Error() string { return "queue job failed: " + e.class }

func queueRetry(class string) error     { return &queueFailure{class: class} }
func queuePermanent(class string) error { return &queueFailure{class: class, permanent: true} }

func queueFailureOf(err error) (string, bool) {
	var f *queueFailure
	switch {
	case errors.As(err, &f):
		return store.QueueErrorClass(f.class), f.permanent
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", false
	}
	return "failed", false
}

// queueBackoff is base*2^(attempt-1) capped at max, with equal jitter: a
// uniform delay in its upper half, so replicas retrying the same failure
// spread out but never retry sooner than half the step.
func queueBackoff(p config.QueueProfile, attempt int) time.Duration {
	base := time.Duration(p.BackoffBaseSeconds) * time.Second
	ceiling := time.Duration(p.BackoffMaxSeconds) * time.Second
	d := base
	for i := 1; i < attempt && d < ceiling; i++ {
		d *= 2
	}
	d = min(d, ceiling)
	half := d / 2
	return half + time.Duration(rand.Int64N(int64(d-half)+1)) // #nosec G404 -- retry jitter, not a secret
}

var errQueuesDisabled = errors.New("durable queues are disabled")

// enqueueDurable admits a job of a registered queue under its profile and
// returns after the commit.
func (s *Server) enqueueDurable(ctx context.Context, queue, subject, key string, payload []byte) (store.QueueJob, bool, error) {
	if !s.config.Load().Features["durable_queues"] || s.store == nil {
		return store.QueueJob{}, false, errQueuesDisabled
	}
	_, p, ok := s.durableQueue(queue)
	if !ok {
		return store.QueueJob{}, false, errors.New("unknown queue")
	}
	return s.store.EnqueueQueueJob(ctx, store.QueueEnqueue{Queue: queue, Subject: subject, IdempotencyKey: key, Payload: payload, MaxDepth: p.MaxDepth, MaxAttempts: p.MaxAttempts, MaxPayload: p.MaxPayloadBytes})
}

// StartDurableQueues runs the queue workers until ctx ends.
func (s *Server) StartDurableQueues(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s.store == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(s.log, "StartDurableQueues")
		tick := time.NewTicker(s.base.DurableQueues.Poll())
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			s.runDurableQueues(ctx)
		}
	}()
	return done
}

// runDurableQueues claims due jobs up to each queue's free concurrency and
// starts them. Draining claims nothing.
func (s *Server) runDurableQueues(ctx context.Context) {
	c := s.config.Load()
	if !c.Features["durable_queues"] || s.store == nil || s.Panicked() || s.stopping() {
		return
	}
	all := s.base.DurableQueues.Effective()
	for _, q := range s.durableQueueSet() {
		p := q.profile(all)
		if s.queues.dueForPrune(q.name, time.Now()) {
			pctx, cancel := s.backgroundStoreContext(ctx, 10*time.Second)
			n, err := s.store.PruneQueueJobs(pctx, q.name, time.Duration(p.CompletedRetentionHours)*time.Hour, time.Duration(p.DeadLetterRetentionHours)*time.Hour, 1000)
			cancel()
			if err != nil && ctx.Err() == nil {
				s.log.ErrorContext(ctx, "queue_prune_failed", "queue", q.name, "error", err)
			} else if n > 0 {
				s.log.InfoContext(ctx, "queue_pruned", "queue", q.name, "count", n)
			}
		}
		if q.ready != nil && !q.ready(c) {
			continue
		}
		free := p.Concurrency - s.queues.running(q.name)
		// Checked again before each claim: a drain may have begun during
		// the prune or the previous queue's claim.
		if free <= 0 || s.stopping() || ctx.Err() != nil {
			continue
		}
		owner := s.workOwner() + "/" + corekit.RandomHex(8)
		cctx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
		jobs, err := s.store.ClaimQueueJobs(cctx, q.name, owner, time.Duration(p.VisibilityTimeoutSeconds)*time.Second, free)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.log.ErrorContext(ctx, "queue_claim_failed", "queue", q.name, "error", err)
			}
			continue
		}
		for _, job := range jobs {
			s.runQueueJob(q, p, job)
		}
	}
}

// runQueueJob delivers one leased job in the background, accounted in the
// background work that shutdown waits for.
func (s *Server) runQueueJob(q durableQueue, p config.QueueProfile, job store.QueueJob) {
	b := &s.bg
	b.init()
	if s.stopping() || b.ctx.Err() != nil {
		// Claimed while the drain began: give it back at once, refunded,
		// instead of starting work StopBackgroundWork may no longer wait for.
		ctx, cancel := s.backgroundStoreContext(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.store.ReleaseQueueJob(ctx, job.ID, job.LeaseOwner); err != nil && !errors.Is(err, store.ErrQueueLeaseLost) {
			s.log.Warn("queue_job_release_failed", "queue", q.name, "job_id", job.ID, "error", err)
		}
		return
	}
	b.add()
	s.queues.take(q.name, 1)
	go func() {
		defer corekit.RecoverWorker(s.log, "runQueueJob")
		defer b.done()
		defer s.queues.take(q.name, -1)
		ctx, cancel := context.WithCancel(b.ctx)
		defer cancel()
		lease := leasedWork{Kind: "queue_job", Renew: s.store.RenewQueueJobLease, TTL: time.Duration(p.VisibilityTimeoutSeconds) * time.Second, Every: time.Duration(p.HeartbeatSeconds) * time.Second}
		// The heartbeat stops one beat after the attempt's timeout: a handler
		// that ignores its context loses the lease instead of holding it
		// forever, and the job is delivered again after the visibility timeout.
		beat, stopBeat := context.WithTimeout(ctx, time.Duration(p.JobTimeoutSeconds+p.HeartbeatSeconds)*time.Second)
		defer stopBeat()
		heartbeat := s.holdLease(beat, cancel, lease, job.ID, job.LeaseOwner)
		attempt, stop := context.WithTimeout(ctx, time.Duration(p.JobTimeoutSeconds)*time.Second)
		err := q.handle(attempt, job)
		stop()
		// Cancelled from outside the attempt: shutdown past its deadline, or
		// the lease was lost (taken after expiry, or removed by an operator).
		stopped := ctx.Err() != nil
		cancel()
		<-heartbeat
		// Recording the outcome is a background step: its own budget or
		// storage.database.background_timeout, the larger. A job cancelled
		// by shutdown has what remains of the cancel grace to be released
		// before the database closes, so the grace bounds that release too
		// (a release cut short leaves the job to come back after its
		// visibility timeout).
		own, parent := 5*time.Second, context.Background()
		if stopped {
			own = 2 * time.Second
			if b.ctx.Err() != nil {
				var graceCancel context.CancelFunc
				parent, graceCancel = context.WithTimeout(parent, s.workTiming().cancelGrace)
				defer graceCancel()
			}
		}
		fctx, fcancel := s.backgroundStoreContext(parent, own)
		defer fcancel()
		switch {
		case err == nil:
			if cerr := s.store.CompleteQueueJob(fctx, job.ID, job.LeaseOwner); cerr != nil {
				// Delivered but not recorded: the job may run again
				// (at-least-once); consumers deduplicate by job content.
				s.log.WarnContext(fctx, "queue_job_complete_failed", "queue", q.name, "job_id", job.ID, "attempt", job.Attempts, "error", cerr)
			}
		case stopped:
			switch rerr := s.store.ReleaseQueueJob(fctx, job.ID, job.LeaseOwner); {
			case rerr == nil:
				s.log.InfoContext(fctx, "queue_job_released", "queue", q.name, "job_id", job.ID, "attempt", job.Attempts)
			case errors.Is(rerr, store.ErrQueueLeaseLost):
				// Another worker or an operator owns it now; nothing to give back.
			default:
				s.log.WarnContext(fctx, "queue_job_release_failed", "queue", q.name, "job_id", job.ID, "error", rerr)
			}
		default:
			class, permanent := queueFailureOf(err)
			dead, ferr := s.store.FailQueueJob(fctx, job.ID, job.LeaseOwner, class, permanent, queueBackoff(p, job.Attempts))
			if ferr != nil {
				s.log.WarnContext(fctx, "queue_job_fail_record_failed", "queue", q.name, "job_id", job.ID, "error_class", class, "error", ferr)
				return
			}
			if dead {
				s.log.WarnContext(fctx, "queue_job_dead_lettered", "queue", q.name, "job_id", job.ID, "attempt", job.Attempts, "error_class", class, "permanent", permanent)
			} else {
				s.log.InfoContext(fctx, "queue_job_retry", "queue", q.name, "job_id", job.ID, "attempt", job.Attempts, "error_class", class)
			}
		}
	}()
}

// --- administration ---

func (s *Server) durableQueueRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/queues", s.listDurableQueues)
	mux.HandleFunc("GET /api/admin/queues/{queue}/dead-letters", s.listQueueDeadLetters)
	mux.HandleFunc("GET /api/admin/queues/{queue}/dead-letters/{id}", s.inspectQueueDeadLetter)
	mux.HandleFunc("POST /api/admin/queues/{queue}/dead-letters/{id}/reprocess", s.reprocessQueueDeadLetter)
	mux.HandleFunc("DELETE /api/admin/queues/{queue}/dead-letters/{id}", s.purgeQueueDeadLetter)
	mux.HandleFunc("POST /api/admin/queues/{queue}/dead-letters/reprocess", s.bulkQueueDeadLetters(true))
	mux.HandleFunc("POST /api/admin/queues/{queue}/dead-letters/purge", s.bulkQueueDeadLetters(false))
}

func (s *Server) queuesReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	if !s.current(r).Features["durable_queues"] {
		problem(w, 404, "feature_disabled", "Durable queues are disabled")
		return adminSession{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	return session, true
}

// namedQueue resolves the {queue} path value of a ready request.
func (s *Server) namedQueue(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("queue")
	if _, _, ok := s.durableQueue(name); !ok {
		problem(w, 404, "not_found", "Queue not found")
		return "", false
	}
	return name, true
}

type durableQueueView struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Ready       bool                `json:"workload_ready"`
	Profile     config.QueueProfile `json:"profile"`
	Stats       store.QueueStats    `json:"stats"`
}

func (s *Server) listDurableQueues(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.queuesReady(w, r, false); !ok {
		return
	}
	c := s.current(r)
	set := s.durableQueueSet()
	names := make([]string, 0, len(set))
	for _, q := range set {
		names = append(names, q.name)
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	stats, err := s.store.QueueStatistics(ctx, names)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Queue statistics unavailable", err)
		return
	}
	all := s.base.DurableQueues.Effective()
	out := make([]durableQueueView, 0, len(set))
	for _, q := range set {
		out = append(out, durableQueueView{Name: q.name, Description: q.description, Ready: q.ready == nil || q.ready(c), Profile: q.profile(all), Stats: stats[q.name]})
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": out, "poll_interval_ms": all.PollIntervalMS})
}

func (s *Server) listQueueDeadLetters(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.queuesReady(w, r, false); !ok {
		return
	}
	queue, ok := s.namedQueue(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	class := q.Get("error_class")
	if class != "" && store.QueueErrorClass(class) != class {
		problem(w, 400, "invalid_filter", "error_class must be a lowercase identifier")
		return
	}
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			problem(w, 400, "invalid_filter", "limit must be 1-200")
			return
		}
		limit = n
	}
	cursor := q.Get("cursor")
	if len(cursor) > 512 {
		problem(w, 400, "invalid_cursor", "The cursor is not valid")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, next, err := s.store.ListDeadLetters(ctx, queue, class, cursor, limit)
	if errors.Is(err, store.ErrInvalidCursor) {
		problem(w, 400, "invalid_cursor", "The cursor is not valid")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Dead letters unavailable", err)
		return
	}
	body := map[string]any{"data": items}
	if next != "" {
		body["next_cursor"] = next
	}
	corekit.WriteManagedJSON(w, 200, body)
}

func (s *Server) inspectQueueDeadLetter(w http.ResponseWriter, r *http.Request) {
	session, ok := s.queuesReady(w, r, false)
	if !ok {
		return
	}
	queue, ok := s.namedQueue(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	job, err := s.store.InspectDeadLetter(ctx, queue, r.PathValue("id"), corekit.ConsoleActor(session), requestIDOf(r))
	if errors.Is(err, store.ErrQueueJobNotFound) {
		problem(w, 404, "not_found", "Dead letter not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Dead letters unavailable", err)
		return
	}
	corekit.WriteManagedJSON(w, 200, job)
}

func (s *Server) reprocessQueueDeadLetter(w http.ResponseWriter, r *http.Request) {
	s.singleDeadLetter(w, r, true)
}

func (s *Server) purgeQueueDeadLetter(w http.ResponseWriter, r *http.Request) {
	s.singleDeadLetter(w, r, false)
}

func (s *Server) singleDeadLetter(w http.ResponseWriter, r *http.Request, reprocess bool) {
	session, ok := s.queuesReady(w, r, true)
	if !ok {
		return
	}
	queue, ok := s.namedQueue(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !store.ValidQueueJobID(id) {
		problem(w, 404, "not_found", "Dead letter not found")
		return
	}
	ids, err := s.deadLetterAction(r, queue, store.DeadLetterSelection{IDs: []string{id}}, session, reprocess)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Dead letters unavailable", err)
		return
	}
	if len(ids) == 0 {
		problem(w, 404, "not_found", "Dead letter not found")
		return
	}
	corekit.WriteManagedJSON(w, 200, deadLetterResult(reprocess, ids))
}

func deadLetterResult(reprocess bool, ids []string) map[string]any {
	if reprocess {
		return map[string]any{"reprocessed": ids, "count": len(ids)}
	}
	return map[string]any{"purged": ids, "count": len(ids)}
}

func (s *Server) deadLetterAction(r *http.Request, queue string, sel store.DeadLetterSelection, session adminSession, reprocess bool) ([]string, error) {
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	if reprocess {
		return s.store.ReprocessDeadLetters(ctx, queue, sel, corekit.ConsoleActor(session), requestIDOf(r))
	}
	return s.store.PurgeDeadLetters(ctx, queue, sel, corekit.ConsoleActor(session), requestIDOf(r))
}

// bulkQueueDeadLetters reprocesses or purges explicit dead letters, or every
// dead letter of the queue (optionally of one error class), at most limit
// (default and ceiling 500) per call. A bulk purge of all needs confirm.
func (s *Server) bulkQueueDeadLetters(reprocess bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.queuesReady(w, r, true)
		if !ok {
			return
		}
		queue, ok := s.namedQueue(w, r)
		if !ok {
			return
		}
		var in struct {
			IDs        []string `json:"ids"`
			All        bool     `json:"all"`
			ErrorClass string   `json:"error_class"`
			Limit      int      `json:"limit"`
			Confirm    bool     `json:"confirm"`
		}
		if !decodeAdminJSON(w, r, &in, 64<<10) {
			return
		}
		if in.All == (len(in.IDs) > 0) || len(in.IDs) > 500 || in.Limit < 0 || in.Limit > 500 {
			problem(w, 400, "invalid_selection", "Send ids (at most 500) or all: true, and limit 1-500")
			return
		}
		if in.ErrorClass != "" && store.QueueErrorClass(in.ErrorClass) != in.ErrorClass {
			problem(w, 400, "invalid_selection", "error_class must be a lowercase identifier")
			return
		}
		for _, id := range in.IDs {
			if !store.ValidQueueJobID(id) {
				problem(w, 400, "invalid_selection", "Every id must be a queue job ID")
				return
			}
		}
		if !reprocess && in.All && !in.Confirm {
			problem(w, 400, "confirmation_required", "Purging every dead letter needs confirm: true")
			return
		}
		ids, err := s.deadLetterAction(r, queue, store.DeadLetterSelection{IDs: in.IDs, All: in.All, ErrorClass: in.ErrorClass, Limit: in.Limit}, session, reprocess)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Dead letters unavailable", err)
			return
		}
		corekit.WriteManagedJSON(w, 200, deadLetterResult(reprocess, ids))
	}
}
