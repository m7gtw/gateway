package gateway

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// A served request's usage event is never dropped because one write was
// slow. The first write keeps its short bound (the answer is already
// delivered, and a stuck database must not pile up handlers); when it fails
// for a reason that can pass (a timeout, a lost connection, a busy pool) the
// write is retried in the background with backoff for up to
// usageRetryWindow. Every write path is keyed on the event's internal ID
// (ON CONFLICT on internal_event_id, the durable receipt's fingerprint), so
// a first write that did commit makes a retry a no-op and never a second
// row. Before this, a database slower than 1.5 s lost the row of a request
// that had been served: measured with the table locked for 3 s, the request
// answered 200 and its usage was never recorded.

const (
	usageRetryQueue   = 4096
	usageRetryWindow  = 5 * time.Minute
	usageRetryAttempt = 10 * time.Second
)

type usageRetryJob struct {
	requestID string
	write     func(context.Context) error
	added     time.Time
}

type usageRetrier struct {
	s       *Server
	jobs    chan usageRetryJob
	once    sync.Once
	wg      sync.WaitGroup
	closed  atomic.Bool
	stop    chan struct{}
	pending atomic.Int64
	// queued counts the retries of each request ID not yet settled, and
	// settled is closed (and replaced) each time one settles: a reader of
	// the ledger waits on them for a row the retry is still writing.
	mu      sync.Mutex
	queued  map[string]int
	settled chan struct{}
}

// usageRetries is the server's retrier, started on first use.
func (s *Server) usageRetries() *usageRetrier {
	s.usageRetryOnce.Do(func() {
		s.usageRetry = &usageRetrier{s: s, jobs: make(chan usageRetryJob, usageRetryQueue), stop: make(chan struct{}), queued: map[string]int{}, settled: make(chan struct{})}
	})
	return s.usageRetry
}

// retryableUsageWrite says whether a failed write can pass on a later try:
// not a refusal of the event itself (a conflict, missing storage).
func retryableUsageWrite(err error) bool {
	return err != nil && !errors.Is(err, store.ErrConflict) && !errors.Is(err, errNoStorage)
}

func (r *usageRetrier) add(requestID string, write func(context.Context) error) {
	r.s.log.Warn("usage_record_retrying", "request_id", requestID)
	if r.closed.Load() {
		r.s.log.Error("usage_record_lost", "request_id", requestID, "reason", "the gateway is stopping")
		return
	}
	r.once.Do(func() {
		r.wg.Add(1)
		go r.run()
	})
	// Counted and queued under the lock FlushUsageRetries closes the
	// retrier under, so a job is either refused or queued before stop and
	// drained: none stays counted with no one to settle it.
	r.mu.Lock()
	if r.closed.Load() {
		r.mu.Unlock()
		r.s.log.Error("usage_record_lost", "request_id", requestID, "reason", "the gateway is stopping")
		return
	}
	select {
	case r.jobs <- usageRetryJob{requestID: requestID, write: write, added: time.Now()}:
		r.queued[requestID]++
		r.pending.Add(1)
		r.mu.Unlock()
	default:
		r.mu.Unlock()
		r.s.log.Error("usage_record_lost", "request_id", requestID, "reason", "the retry queue is full")
	}
}

// work runs one job and settles it, whatever becomes of it.
func (r *usageRetrier) work(job usageRetryJob, do func(usageRetryJob)) {
	defer r.settle(job.requestID)
	defer r.pending.Add(-1)
	do(job)
}

// settle marks one retry of a request as over, written or lost.
func (r *usageRetrier) settle(requestID string) {
	r.mu.Lock()
	if r.queued[requestID]--; r.queued[requestID] <= 0 {
		delete(r.queued, requestID)
	}
	close(r.settled)
	r.settled = make(chan struct{})
	r.mu.Unlock()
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
	for {
		select {
		case job := <-r.jobs:
			r.work(job, r.retry)
		case <-r.stop:
			// Drain what is queued with one attempt each.
			for {
				select {
				case job := <-r.jobs:
					r.work(job, func(job usageRetryJob) { r.attempt(job, 1) })
				default:
					return
				}
			}
		}
	}
}

func (r *usageRetrier) retry(job usageRetryJob) {
	delay := 500 * time.Millisecond
	for n := 1; ; n++ {
		select {
		case <-time.After(delay):
		case <-r.stop:
			r.attempt(job, n)
			return
		}
		if r.attempt(job, n) {
			return
		}
		if time.Since(job.added) > usageRetryWindow {
			r.s.log.Error("usage_record_lost", "request_id", job.requestID, "reason", "the database did not take the write within the retry window", "attempts", n)
			return
		}
		delay = min(delay*2, 30*time.Second)
	}
}

// attempt writes once; true when the event is recorded (or refused for good).
func (r *usageRetrier) attempt(job usageRetryJob, n int) bool {
	ctx, cancel := context.WithTimeout(context.Background(), usageRetryAttempt)
	defer cancel()
	err := job.write(ctx)
	switch {
	case err == nil:
		r.s.log.Info("usage_record_recovered", "request_id", job.requestID, "attempts", n)
		return true
	case !retryableUsageWrite(err):
		r.s.log.Error("usage_record_lost", "request_id", job.requestID, "error", err)
		return true
	}
	return false
}

// FlushUsageRetries writes what is still queued before the database closes,
// one attempt each, within ctx.
func (s *Server) FlushUsageRetries(ctx context.Context) error {
	r := s.usageRetries()
	r.mu.Lock()
	closed := r.closed.Swap(true)
	r.mu.Unlock()
	if closed {
		return nil
	}
	close(r.stop)
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return errors.New("usage retries not written: " + ctx.Err().Error())
	}
}
