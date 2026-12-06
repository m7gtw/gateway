package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// StartRollups rebuilds today and yesterday (UTC) every five minutes so late
// events are folded in. Replicas serialize on a database advisory lock.
func (s *Server) StartRollups(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartRollups")
		defer close(done)
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			if !s.Panicked() {
				s.runRollups(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

func (s *Server) runRollups(ctx context.Context) {
	c := s.config.Load()
	if !c.Features["analytics_rollups"] || s.store == nil {
		return
	}
	bounded, cancel := s.backgroundStoreContext(ctx, time.Minute)
	defer cancel()
	now := time.Now().UTC()
	// A build that handed days to the queue (a day built in slices, or a
	// build that ran out of its minute) did not fail: the rebuild below
	// goes on with them.
	var queued *store.RollupQueuedError
	if err := s.store.BuildRollups(bounded, now.Add(-24*time.Hour), now); err != nil && !errors.As(err, &queued) && ctx.Err() == nil {
		s.log.ErrorContext(ctx, "rollup_build_failed", "error", err)
		if bounded.Err() == nil {
			return
		}
	} else if queued != nil && queued.Err != nil {
		// The build ran out of its time: its days wait in the queue.
		s.log.InfoContext(ctx, "rollup_build_queued", "queued_days", queued.Days, "timed_out", true)
	}
	// The queued days are rebuilt a bounded number per run with a time
	// bound of their own: the days built before the organization joined
	// the rollup key (migration 213), any day a build could not finish in
	// time, and the days known to need slices. Such a day is staged a
	// slice at a time, so a run that ends keeps what it staged; what is
	// left waits for the next run, and readers answer a day with no
	// marker from the request log meanwhile. The order, and how today
	// and yesterday share a run with older days, is the store's
	// (RebuildPendingRollups).
	rebuild, done := s.backgroundStoreContext(ctx, rollupRebuildBudget)
	defer done()
	rebuilt, slices, remaining, err := s.store.RebuildPendingRollups(rebuild, rollupRebuildDaysPerRun)
	if rebuilt > 0 || slices > 0 || remaining > 0 {
		s.log.InfoContext(ctx, "rollup_organization_rebuild", "rebuilt_days", rebuilt, "staged_slices", slices, "remaining_days", remaining)
	}
	// A run that only ran out of its budget is not a failure: the line
	// above says what is left. A day that failed is reported here while
	// the others went on.
	if err != nil && rebuild.Err() == nil {
		s.log.ErrorContext(ctx, "rollup_build_failed", "error", err)
	}
}

// rollupRebuildDaysPerRun bounds the queued rebuild of a run: at most a
// month of days every five minutes, so the 90 days a range may hold are
// done in three runs when a day's request log aggregates in time.
const rollupRebuildDaysPerRun = 31

// rollupRebuildBudget ends a run of the queued rebuild before the next
// periodic build is due.
const rollupRebuildBudget = 4 * time.Minute

func (s *Server) rollupsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["analytics_rollups"] {
		problem(w, 404, "feature_disabled", "Analytics rollups are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Analytics storage unavailable", errNoStorage)
		return false
	}
	return true
}

func parseRollupDays(r *http.Request) (time.Time, time.Time, bool) {
	q := r.URL.Query()
	to := time.Now().UTC()
	from := to.Add(-6 * 24 * time.Hour)
	var err error
	if v := q.Get("from"); v != "" {
		if from, err = time.Parse("2006-01-02", v); err != nil {
			return from, to, false
		}
	}
	if v := q.Get("to"); v != "" {
		if to, err = time.Parse("2006-01-02", v); err != nil {
			return from, to, false
		}
	}
	return from, to, true
}

// listRollups returns daily aggregates and the days not yet built, within
// the session's team scope.
func (s *Server) listRollups(w http.ResponseWriter, r *http.Request) {
	if !s.rollupsReady(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	team, ok := recordedScope(w, r, s.current(r), session)
	if !ok {
		return
	}
	// ?organization= as on GET /analytics: a gateway-wide role reads
	// that organization's days, and a team role, whose team is already
	// fixed, is refused. Unread, it answered the role's own scope under a
	// request that named an organization.
	team, ok = organizationFilter(w, r.URL.Query(), s.current(r), team)
	if !ok {
		return
	}
	from, to, ok := parseRollupDays(r)
	if !ok {
		problem(w, 400, "invalid_range", "from and to must be YYYY-MM-DD")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	report, err := s.store.Rollups(ctx, from, to, team)
	if errors.Is(err, store.ErrRollupRange) {
		problem(w, 400, "invalid_range", err.Error())
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Rollups unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, report)
}

// rollupRebuildTimeout bounds the manual rebuild of a range. It is a
// variable so a test can make a range that does not fit.
var rollupRebuildTimeout = 2 * time.Minute

// rollupRebuildQueued is the body of the 202 the manual rebuild answers
// when days of the range were left to the background rebuild.
type rollupRebuildQueued struct {
	Queued bool   `json:"queued"`
	From   string `json:"from"`
	To     string `json:"to"`
	Days   int    `json:"days"`
}

// rebuildRollups rebuilds an explicit range of whole days on request and
// answers 204 when every day was rebuilt by the call. When days were left
// to the queue (store.RollupQueuedError: a day that is built in slices, or
// a range that did not fit rollupRebuildTimeout) it answers 202 with their
// number: the periodic job rebuilds them, so asking again is not required.
// 503 is left for a failure that queued nothing.
func (s *Server) rebuildRollups(w http.ResponseWriter, r *http.Request) {
	if !s.rollupsReady(w, r, true) {
		return
	}
	from, to, ok := parseRollupDays(r)
	if !ok {
		problem(w, 400, "invalid_range", "from and to must be YYYY-MM-DD")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), rollupRebuildTimeout)
	defer cancel()
	err := s.store.BuildRollups(ctx, from, to)
	if errors.Is(err, store.ErrRollupRange) {
		problem(w, 400, "invalid_range", err.Error())
		return
	}
	var queued *store.RollupQueuedError
	if errors.As(err, &queued) {
		s.log.InfoContext(r.Context(), "rollup_rebuild_queued", "request_id", requestIDOf(r), "from", from.Format("2006-01-02"), "to", to.Format("2006-01-02"), "queued_days", queued.Days, "timed_out", queued.Err != nil)
		corekit.WriteJSON(w, 202, rollupRebuildQueued{Queued: true, From: from.UTC().Format("2006-01-02"), To: to.UTC().Format("2006-01-02"), Days: queued.Days})
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Rollups could not be rebuilt", err)
		return
	}
	s.log.InfoContext(r.Context(), "rollup_rebuild", "request_id", requestIDOf(r), "from", from.Format("2006-01-02"), "to", to.Format("2006-01-02"))
	w.WriteHeader(204)
}
