package gateway

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Background work: batches, evaluation runs and capture writes outlive the
// request that started them. They have an owner (this process, through a
// lease in PostgreSQL for batches and runs), a limit, and a shutdown: on
// drain they stop taking new work, and StopBackgroundWork waits for what is
// in flight before the process exits.

// workTiming paces leased work. Each server holds its own, so tests can
// shorten it without touching other servers.
type workTiming struct {
	// leaseTTL is how long a batch or run stays owned without a renewal;
	// leaseRenew is the heartbeat. A replica that stops renewing loses the
	// work to another one after the TTL.
	leaseTTL, leaseRenew time.Duration
	// resumeEvery is the sweep that claims open batches and runs whose lease
	// is free or expired: work of replicas that stopped, crashed, or were
	// full when it was created.
	resumeEvery time.Duration
	// writeBackoff spaces the attempts to store a paid result.
	writeBackoff []time.Duration
	// cancelGrace is how long cancelled work may take to return after the
	// shutdown deadline.
	cancelGrace time.Duration
}

var defaultWorkTiming = workTiming{leaseTTL: time.Minute, leaseRenew: 15 * time.Second, resumeEvery: 30 * time.Second, writeBackoff: []time.Duration{0, 250 * time.Millisecond, time.Second, 3 * time.Second}, cancelGrace: 3 * time.Second}

const (
	// maxLocalWork bounds the batches and runs one replica executes at once;
	// the rest waits, claimable by any replica.
	maxLocalWork = 16
	// maxCapturesInFlight bounds the capture writes waiting on the database;
	// a capture is a sample, so overflow is dropped, never queued.
	maxCapturesInFlight = 64
)

// errWorkInterrupted reports work left resumable: the process is draining,
// or a result could not be stored. Its items stay pending and the lease is
// released, so this or another replica resumes it; it is never "failed".
var errWorkInterrupted = evaltypes.ErrWorkInterrupted

type backgroundWork struct {
	timing   workTiming // zero: defaultWorkTiming
	once     sync.Once
	ctx      context.Context
	cancel   context.CancelFunc
	captures chan struct{}
	mu       sync.Mutex
	active   int
	idle     chan struct{} // closed when active drops to zero
}

func (b *backgroundWork) init() {
	b.once.Do(func() {
		if b.timing.leaseTTL == 0 {
			b.timing = defaultWorkTiming
		}
		b.ctx, b.cancel = context.WithCancel(context.Background())
		b.captures = make(chan struct{}, maxCapturesInFlight)
	})
}

func (b *backgroundWork) add() {
	b.mu.Lock()
	b.active++
	b.mu.Unlock()
}

func (b *backgroundWork) done() {
	b.mu.Lock()
	b.active--
	if b.active == 0 && b.idle != nil {
		close(b.idle)
		b.idle = nil
	}
	b.mu.Unlock()
}

// wait blocks until no work is in flight or ctx ends.
func (b *backgroundWork) wait(ctx context.Context) bool {
	b.mu.Lock()
	if b.active == 0 {
		b.mu.Unlock()
		return true
	}
	if b.idle == nil {
		b.idle = make(chan struct{})
	}
	idle := b.idle
	b.mu.Unlock()
	select {
	case <-idle:
		return true
	case <-ctx.Done():
		return false
	}
}

func (b *backgroundWork) inFlight() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active
}

// StopBackgroundWork waits, until ctx ends, for the batch items, run items
// and capture writes in flight; BeginDrain already stopped new ones. Past
// the deadline it cancels them: an item cut short stays pending and resumes
// on another replica. Call it after the HTTP server shut down.
func (s *Server) StopBackgroundWork(ctx context.Context) {
	b := &s.bg
	b.init()
	if b.wait(ctx) {
		return
	}
	s.log.WarnContext(ctx, "background_work_cancelled", "reason", "shutdown deadline", "in_flight", b.inFlight())
	b.cancel()
	grace, cancel := context.WithTimeout(context.Background(), b.timing.cancelGrace)
	defer cancel()
	if !b.wait(grace) {
		s.log.ErrorContext(ctx, "background_work_abandoned", "in_flight", b.inFlight())
	}
}

// goCapture saves a capture off the request path, bounded and awaited on
// shutdown.
func (s *Server) goCapture(save func()) {
	b := &s.bg
	b.init()
	select {
	case b.captures <- struct{}{}:
	default:
		s.log.Warn("eval_capture_dropped", "reason", "capture writes saturated", "limit", maxCapturesInFlight)
		return
	}
	b.add()
	go func() {
		defer corekit.RecoverWorker(s.log, "goCapture")
		defer b.done()
		defer func() { <-b.captures }()
		save()
	}()
}

func (s *Server) workTiming() workTiming {
	s.bg.init()
	return s.bg.timing
}

// workOwner is the lease owner: this process instance.
func (s *Server) workOwner() string { return s.breakers.instanceID }

// leasedWork is a batch or an evaluation run as the lease runner sees it.
type leasedWork = eehooks.LeasedWork

func (s *Server) batchWork() leasedWork {
	return leasedWork{Kind: "batch", Claim: s.store.ClaimBatch, Renew: s.store.RenewBatchLease, Release: s.store.ReleaseBatchLease, Execute: s.executeBatch,
		Fail: func(ctx context.Context, id, reason string) error {
			if b, err := s.store.GetBatch(ctx, id, ""); err == nil && b.Mode == "provider" {
				return s.failProviderBatch(ctx, b, reason)
			}
			return s.store.SetBatchStatus(ctx, id, "failed", reason)
		}}
}

// localWork is the number of batches and runs this process executes.
func (s *Server) localWork() int {
	s.runsMu.Lock()
	defer s.runsMu.Unlock()
	return len(s.runs)
}

// startWork executes a batch or run in the background under its lease.
// claimed means the caller already holds the lease (a resume sweep). It does
// nothing while draining or when this replica is full: the work stays
// claimable, and a sweep of any replica picks it up.
func (s *Server) startWork(w leasedWork, id string, claimed bool) {
	owner := s.workOwner()
	unclaim := func() {
		if !claimed {
			return
		}
		ctx, cancel := s.backgroundStoreContext(context.Background(), 5*time.Second)
		defer cancel()
		if err := w.Release(ctx, id, owner); err != nil {
			s.log.Warn(w.Kind+"_lease_release_failed", w.Kind, id, "error", err)
		}
	}
	if s.store == nil || s.stopping() {
		unclaim()
		return
	}
	b := &s.bg
	b.init()
	s.runsMu.Lock()
	if s.runs == nil {
		s.runs = map[string]context.CancelFunc{}
	}
	if _, running := s.runs[id]; running {
		// Already ours and running: its own worker keeps the lease.
		s.runsMu.Unlock()
		return
	}
	if len(s.runs) >= maxLocalWork {
		s.runsMu.Unlock()
		unclaim()
		return
	}
	ctx, cancel := context.WithCancel(b.ctx)
	s.runs[id] = cancel
	b.add()
	s.runsMu.Unlock()
	go func() {
		defer corekit.RecoverWorker(s.log, "startWork")
		defer b.done()
		defer func() {
			s.runsMu.Lock()
			delete(s.runs, id)
			s.runsMu.Unlock()
			cancel()
		}()
		if !claimed {
			ok, err := w.Claim(ctx, id, owner, s.workTiming().leaseTTL)
			if err != nil {
				s.log.Warn(w.Kind+"_claim_failed", w.Kind, id, "error", err)
				return
			}
			if !ok {
				return // another replica owns it, or it is closed
			}
		}
		heartbeat := s.holdLease(ctx, cancel, w, id, owner)
		err := w.Execute(ctx, id)
		stopped := ctx.Err() != nil
		cancel()
		<-heartbeat
		// The lease is released whatever happened: a finished item is closed
		// anyway, and an interrupted one resumes at once elsewhere.
		rctx, rcancel := s.backgroundStoreContext(context.Background(), 5*time.Second)
		defer rcancel()
		switch {
		case err == nil:
		case errors.Is(err, errWorkWaiting):
			// Due again at its next poll (provider batches).
		case errors.Is(err, errWorkInterrupted):
			s.log.Info(w.Kind+"_interrupted", w.Kind, id, "reason", err.Error())
		case stopped || errors.Is(err, store.ErrBatchClosed):
			// Cancelled, lease lost, shut down, or closed by someone else:
			// not a failure of the work.
		default:
			s.log.Error(w.Kind+"_failed", w.Kind, id, "error", err)
			if ferr := w.Fail(rctx, id, err.Error()); ferr != nil {
				s.log.Error(w.Kind+"_status_write_failed", w.Kind, id, "error", ferr)
			}
		}
		if rerr := w.Release(rctx, id, owner); rerr != nil {
			s.log.Warn(w.Kind+"_lease_release_failed", w.Kind, id, "error", rerr)
		}
	}()
}

// holdLease renews the lease until ctx ends. Losing it (the work was
// cancelled on another replica, or the lease expired and was taken) or
// failing to renew it for too long cancels the work, so two replicas never
// pay for the same item. The returned channel closes when it stops.
func (s *Server) holdLease(ctx context.Context, stop context.CancelFunc, w leasedWork, id, owner string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "holdLease")
		defer close(done)
		timing := s.workTiming()
		if w.TTL > 0 && w.Every > 0 {
			timing.leaseTTL, timing.leaseRenew = w.TTL, w.Every
		}
		tick := time.NewTicker(timing.leaseRenew)
		defer tick.Stop()
		renewed := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			rctx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
			ok, err := w.Renew(rctx, id, owner, timing.leaseTTL)
			cancel()
			switch {
			case err == nil && ok:
				renewed = time.Now()
			case err == nil:
				s.log.InfoContext(ctx, w.Kind+"_lease_lost", w.Kind, id, "reason", "cancelled, closed or taken by another replica")
				stop()
				return
			case ctx.Err() != nil:
				return
			default:
				s.log.WarnContext(ctx, w.Kind+"_lease_renew_failed", w.Kind, id, "error", err)
				if time.Since(renewed) > timing.leaseTTL-timing.leaseRenew {
					s.log.WarnContext(ctx, w.Kind+"_lease_expiring", w.Kind, id, "reason", "renewal failing; stopping before another replica takes it")
					stop()
					return
				}
			}
		}
	}()
	return done
}

// resumeWork claims open batches or runs whose lease is free or expired, up
// to this replica's free capacity, and runs them.
func (s *Server) resumeWork(ctx context.Context, w leasedWork, claim func(ctx context.Context, owner string, ttl time.Duration, limit int) ([]string, error)) {
	free := maxLocalWork - s.localWork()
	if free <= 0 || s.stopping() {
		return
	}
	ids, err := claim(ctx, s.workOwner(), s.workTiming().leaseTTL, free)
	if err != nil {
		if ctx.Err() == nil {
			s.log.ErrorContext(ctx, w.Kind+"_resume_failed", "error", err)
		}
		return
	}
	for _, id := range ids {
		s.startWork(w, id, true)
	}
}

// persistResult stores a paid result, retrying a failed write: losing it
// would show a paid answer as failed and pay for it again. The write
// outlives cancellation of the work, which only stops new calls.
func (s *Server) persistResult(ctx context.Context, write func(context.Context) error) error {
	base := context.WithoutCancel(ctx)
	var err error
	for _, wait := range s.workTiming().writeBackoff {
		if wait > 0 {
			time.Sleep(wait)
		}
		wctx, cancel := s.backgroundStoreContext(base, 5*time.Second)
		err = write(wctx)
		cancel()
		if err == nil {
			return nil
		}
	}
	return err
}

// cancelLocalWork stops a batch or run this process executes, if any.
func (s *Server) cancelLocalWork(id string) {
	s.runsMu.Lock()
	defer s.runsMu.Unlock()
	if cancel, ok := s.runs[id]; ok {
		cancel()
	}
}

// isInternalCall reports a request made by internalCall. Only in-process
// code sets the context value; a client cannot.
func isInternalCall(r *http.Request) bool {
	k, ok := r.Context().Value(internalCallerKey{}).(*config.Key)
	return ok && k != nil
}
