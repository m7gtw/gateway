package gateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// The cross-replica control sync. Every replica reads the shared control
// state on a fixed interval: the other replicas' console and API changes,
// licence expiry and the emergency stop all reach it this way.
//
// Each tick first reads the control version and the emergency stop in one
// round trip, bounded by controlSyncBound and never behind the control lock,
// and applies the stop at once. It then refreshes the configuration: one more
// round trip when the version did not move; a full snapshot read when it did.
// A full read is about fifty statements, one round trip each, so against a
// database far away it cannot fit in one tick: it runs on, within
// storage.database.startup_timeout (the budget of the same read at boot),
// while the following ticks keep checking the emergency stop and never start
// a second refresh beside it. The tick's reads take the connections reserved
// for admission (store.StepAdmission): the emergency stop and the freshness
// of the configuration never wait behind console or background work.
//
// A replica that could not hear from the database for controlStaleAfter
// (neither a refresh nor a definite refusal of one) may be missing an
// emergency stop or a revocation: it answers its data plane with 503
// stale_config until the database answers again. Its readiness stays up, so
// during a database outage the load balancer keeps reaching the gateway and
// clients get its 503 with Retry-After instead of connection errors, and
// the replica serves again as soon as one refresh succeeds, without waiting
// for a probe. A refresh the database answered but that this replica refused
// (a stored value a newer release wrote, say) is not an outage: the replica
// keeps the last valid configuration, keeps reading the stop, and says so
// (configuration_refresh_rejected, gateway_control_refresh_rejected).
const (
	// ControlSyncInterval is how often a replica reads the control state.
	ControlSyncInterval = 5 * time.Second
	// controlSyncBound bounds one tick, head read and refresh wait together,
	// below the interval, so ticks never overlap.
	controlSyncBound = ControlSyncInterval * 4 / 5
	// controlStaleAfter is how long a replica may go without hearing from
	// the database (a refresh applied or refused) before it refuses its data
	// plane: six intervals, so a few slow or failed syncs never refuse
	// anything, while one that keeps missing changes (a revocation, a
	// disabled model, an emergency stop) stops serving within half a minute.
	// A constant, not a setting: it only has to sit well above the interval
	// and below the time an operator expects a change to take.
	controlStaleAfter = 30 * time.Second
)

// controlEpoch anchors the sync's ages on the monotonic clock: a step of
// the wall clock (NTP) never makes a configuration look older or newer.
var controlEpoch = time.Now()

// controlHeadReader reads the control version and the emergency stop in one
// round trip (the PostgreSQL store does).
type controlHeadReader interface {
	ControlHead(context.Context) (int64, store.PanicState, error)
}

// controlSyncTickKey marks the refresh of a sync tick, the one caller that
// skips reading an unchanged snapshot (refreshControlSnapshotLocked).
type controlSyncTickKey struct{}

func controlSyncTick(ctx context.Context) bool {
	tick, _ := ctx.Value(controlSyncTickKey{}).(bool)
	return tick
}

// controlSync is the state of this replica's sync: whether a refresh is
// still running, how many ticks hit their bound, whether its data plane is
// refused for a stale configuration, when the database last answered a
// refresh and the emergency stop was last checked, and the delay of the
// last stop applied.
type controlSync struct {
	inflight atomic.Bool
	wg       sync.WaitGroup
	// trips counts ticks and refreshes that did not finish within their bound.
	trips atomic.Int64
	// stale refuses the data plane (guardPanic).
	stale atomic.Bool
	// refreshed and answered are monotonic readings (nanoseconds since
	// controlEpoch, through mono): the last refresh applied, and the last
	// one the database answered, applied or refused. stopChecked is when
	// the emergency stop was last read. Each is meaningful only once
	// controlRefreshOK is set (the first refresh applied).
	refreshed   atomic.Int64
	answered    atomic.Int64
	stopChecked atomic.Int64
	// rejected is set while the last refresh the database answered was
	// refused by this replica; the error is logged, not kept.
	rejected atomic.Bool
	// stopDelay is how long the last emergency stop this replica applied
	// took to reach it (nanoseconds), stopApplied when (unix nanoseconds);
	// both 0 before the first.
	stopDelay   atomic.Int64
	stopApplied atomic.Int64
	// Tests replace the clock, the tick bound and the refresh budget; nil
	// and 0 are time.Now, controlSyncBound and startup_timeout.
	now    func() time.Time
	bound  time.Duration
	budget time.Duration
}

func (c *controlSync) limit() time.Duration {
	if c.bound > 0 {
		return c.bound
	}
	// timeout-policy:fixed a sync tick is bounded by its own interval so ticks never overlap; the full refresh runs under startup_timeout
	return controlSyncBound
}

func (c *controlSync) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// mono is the clock as a monotonic reading, for the ages.
func (c *controlSync) mono() int64 { return int64(c.clock().Sub(controlEpoch)) }

// since is the time elapsed since a monotonic reading.
func (c *controlSync) since(reading int64) time.Duration {
	return max(time.Duration(c.mono()-reading), 0)
}

// refreshBudget bounds one configuration refresh: startup_timeout, never
// less than the tick.
func (s *Server) refreshBudget() time.Duration {
	if s.controlSync.budget > 0 {
		return s.controlSync.budget
	}
	opts := s.config.Load().Storage.Database.Normalized()
	return max(s.controlSync.limit(), opts.Duration(opts.StartupTimeout))
}

// SyncControl runs one tick of the control sync. On failure the replica
// keeps the configuration it last applied, and the failure is logged with
// the configuration's age.
func (s *Server) SyncControl(ctx context.Context) {
	repo := s.controlRepository()
	if repo == nil {
		return
	}
	cs := &s.controlSync
	bound := cs.limit()
	started := time.Now()
	if head, ok := repo.(controlHeadReader); ok {
		tick, cancel := context.WithTimeout(ctx, bound)
		version, state, err := head.ControlHead(store.WithStepClass(tick, store.StepAdmission))
		tripped := errors.Is(tick.Err(), context.DeadlineExceeded)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.controlSyncFailed(err, tripped, bound)
				s.noteControlStaleness()
			}
			return
		}
		cs.stopChecked.Store(cs.mono())
		s.applyPanicAt(state, version)
	}
	if !cs.inflight.CompareAndSwap(false, true) {
		cs.trips.Add(1)
		s.log.Error("configuration_sync_tripped", "reason", "previous_refresh_running", "bound_ms", bound.Milliseconds(), "age_ms", s.controlAge().Milliseconds())
		s.noteControlStaleness()
		return
	}
	budget := s.refreshBudget()
	refresh, cancel := context.WithTimeout(ctx, budget)
	done := make(chan struct{})
	cs.wg.Add(1)
	go func() {
		defer cs.wg.Done()
		defer cs.inflight.Store(false)
		defer close(done)
		err := s.RefreshControl(store.WithStepClass(context.WithValue(refresh, controlSyncTickKey{}, true), store.StepAdmission))
		tripped := errors.Is(refresh.Err(), context.DeadlineExceeded)
		cancel()
		if err != nil && ctx.Err() == nil {
			s.controlSyncFailed(err, tripped, budget)
		}
	}()
	// The head read and this wait share the tick's bound, so a tick never
	// outlasts the interval.
	timer := time.NewTimer(max(bound-time.Since(started), 0))
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		// The refresh goes on within its budget (a full read against a
		// far database, or a wait for the control lock a slow console write
		// holds); this tick ends here.
		cs.trips.Add(1)
		s.log.Warn("configuration_sync_tripped", "reason", "refresh_running", "bound_ms", bound.Milliseconds(), "budget_ms", budget.Milliseconds(), "age_ms", s.controlAge().Milliseconds())
	case <-ctx.Done():
		return
	}
	s.noteControlStaleness()
}

// controlSyncFailed logs a failed read with the age of the configuration
// kept, and counts one cut by its bound as a trip.
func (s *Server) controlSyncFailed(err error, tripped bool, bound time.Duration) {
	if tripped {
		s.controlSync.trips.Add(1)
		s.log.Error("configuration_sync_tripped", "reason", "deadline", "bound_ms", bound.Milliseconds(), "age_ms", s.controlAge().Milliseconds(), "error", err)
		return
	}
	s.log.Error("configuration_sync_failed", "age_ms", s.controlAge().Milliseconds(), "error", err)
}

// WaitControlSync waits for a refresh still running, for an orderly shutdown
// before the database closes.
func (s *Server) WaitControlSync() { s.controlSync.wg.Wait() }

// controlAge is how long ago this replica last applied a control refresh;
// 0 before the first.
func (s *Server) controlAge() time.Duration {
	if s.controlRefreshOK.Load() == 0 {
		return 0
	}
	return s.controlSync.since(s.controlSync.refreshed.Load())
}

// controlRefreshDone records the end of a refresh that was not cut short by
// its caller: applied (err nil), refused by this replica although the
// database answered (a definite error), or not answered (the database was
// unreachable, too slow or restarting: store.StartupRetryable). Only the
// last kind lets the configuration grow stale; the first two put a stale
// replica back in service at once.
func (s *Server) controlRefreshDone(err error) {
	cs := &s.controlSync
	now := cs.mono()
	switch {
	case err == nil:
		s.controlRefreshOK.Store(cs.clock().UnixNano())
		cs.refreshed.Store(now)
		cs.answered.Store(now)
		if cs.rejected.Swap(false) {
			s.log.Info("configuration_refresh_accepted")
		}
	case store.StartupRetryable(err):
		s.controlRefreshFailures.Add(1)
		return
	default:
		s.controlRefreshFailures.Add(1)
		if s.controlRefreshOK.Load() == 0 {
			// Nothing applied yet (the boot's first read): nothing to keep.
			return
		}
		cs.answered.Store(now)
		if !cs.rejected.Swap(true) {
			s.log.Error("configuration_refresh_rejected", "age_ms", s.controlAge().Milliseconds(), "error", err, "serving", "last_valid_configuration")
		}
	}
	if cs.stale.Swap(false) {
		s.log.Info("configuration_fresh", "data_plane", "restored")
	}
}

// noteControlStaleness refuses the data plane once this replica has not
// heard from the database for controlStaleAfter, and reports whether it is
// refused.
func (s *Server) noteControlStaleness() bool {
	if s.controlRepository() == nil || s.controlRefreshOK.Load() == 0 {
		return false
	}
	if silent := s.controlSync.since(s.controlSync.answered.Load()); silent > controlStaleAfter {
		if !s.controlSync.stale.Swap(true) {
			s.log.Error("configuration_stale", "age_ms", s.controlAge().Milliseconds(), "stale_after_ms", controlStaleAfter.Milliseconds(), "data_plane", "refused")
		}
	}
	return s.controlSync.stale.Load()
}

// refuseStaleDataPlane answers a data-plane request with 503 stale_config
// while this replica's configuration is stale (control_sync.go): one
// atomic read on the request path.
func (s *Server) refuseStaleDataPlane(w http.ResponseWriter) bool {
	if !s.controlSync.stale.Load() {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(ControlSyncInterval/time.Second)))
	// gateway:problem-policy a replica that cannot hear from its database may be missing an emergency stop or a revocation; it refuses new work until its sync recovers
	problem(w, 503, "stale_config", "This replica could not refresh its configuration from the database; retry")
	return true
}

// emergencyStopReached records how long an emergency stop took to reach
// this replica: from the moment it was recorded (the database clock) to the
// moment this replica applied it (its own clock). A stop engaged here
// reads about zero; one engaged on another replica reads its sync delay.
// A stop found engaged by this replica's first refresh (its boot) did not
// propagate to it and is not recorded.
func (s *Server) emergencyStopReached(at time.Time) time.Duration {
	if at.IsZero() || s.controlRefreshOK.Load() == 0 {
		return 0
	}
	now := s.controlSync.clock()
	delay := max(now.Sub(at), 0)
	s.controlSync.stopDelay.Store(int64(delay))
	s.controlSync.stopApplied.Store(now.UnixNano())
	return delay
}

// stopCheckAge is how long ago this replica last read the emergency stop,
// on its own or in a refresh; false before the first refresh.
func (s *Server) stopCheckAge() (time.Duration, bool) {
	if s.controlRefreshOK.Load() == 0 {
		return 0, false
	}
	cs := &s.controlSync
	return cs.since(max(cs.stopChecked.Load(), cs.refreshed.Load())), true
}

// controlSyncView is this replica's sync state for the console: the
// process it describes, the age of its configuration, whether its data
// plane is refused for it, whether the last refresh was refused, when it
// last checked the emergency stop and how long a stop engaged elsewhere
// would take to reach it now.
func (s *Server) controlSyncView() map[string]any {
	view := map[string]any{
		"process_instance_id": s.breakers.instanceID,
		"interval":            ControlSyncInterval.String(),
		"bound":               s.controlSync.limit().String(),
		"stale_after":         controlStaleAfter.String(),
		"shared":              s.controlRepository() != nil,
		"last_success":        nil,
		"age_seconds":         nil,
		"stale":               false,
		"refresh_rejected":    false,
		"failures":            s.controlRefreshFailures.Load(),
		"trips":               s.controlSync.trips.Load(),
		"emergency_stop":      nil,
		// stop_check_age_seconds: when this replica last read the emergency
		// stop; propagation_bound_seconds: a stop engaged on another replica
		// now would reach this one within that many seconds, if its next
		// sync succeeds.
		"stop_check_age_seconds":    nil,
		"propagation_bound_seconds": nil,
	}
	if s.controlRepository() == nil {
		return view
	}
	if ok := s.controlRefreshOK.Load(); ok > 0 {
		view["last_success"] = time.Unix(0, ok).UTC()
		view["age_seconds"] = s.controlAge().Seconds()
		view["stale"] = s.noteControlStaleness()
		view["refresh_rejected"] = s.controlSync.rejected.Load()
	}
	if age, ok := s.stopCheckAge(); ok {
		view["stop_check_age_seconds"] = age.Seconds()
		view["propagation_bound_seconds"] = (age + ControlSyncInterval).Seconds()
	}
	if applied := s.controlSync.stopApplied.Load(); applied > 0 {
		view["emergency_stop"] = map[string]any{"applied_at": time.Unix(0, applied).UTC(), "delay_seconds": time.Duration(s.controlSync.stopDelay.Load()).Seconds()}
	}
	return view
}
