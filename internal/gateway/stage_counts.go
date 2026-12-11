package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Stage denominators (stage_denominators). Each inference request is
// counted at every stage it reaches, with one atomic add per stage and no
// database write on the request path; a worker adds the counts to the
// current minute every stageFlushInterval. The stages, in order:
//
//   - received: an inference request reached the gateway;
//   - authenticated: its credential identified a key;
//   - admitted: every admission check passed and a provider send started,
//     or the cache answered;
//   - responded: an admitted request answered 2xx;
//   - persisted: its usage event was written;
//   - valued: that event carries a priced valuation;
//   - reconciled: its budget reservation settled from a proven measurement.
//
// Requests refused before persistence (authentication, admission, quota,
// guardrails, provider failures) show as the gap between two stages.

const (
	stageReceived = iota
	stageAuthenticated
	stageAdmitted
	stageResponded
	stagePersisted
	stageValued
	stageReconciled
	stageCount
)

// stageResourcePrefixes are /v1 routes that manage stored objects (files,
// batches, stores, jobs, lifecycle calls) rather than call a model: they
// are not counted, so a request that never sends is an admission refusal.
var stageResourcePrefixes = []string{"/v1/files", "/v1/batches", "/v1/vector_stores", "/v1/containers", "/v1/fine_tuning", "/v1/video-jobs", "/v1/responses/", "/v1/interactions/", "/v1beta/interactions/", "/v1/conversations", "/v1/evals", "/v1/passthrough/", "/v1/models"}

// stageCountedRequest is a model call: a POST to an inference route (or
// the realtime upgrade), not a resource route.
func stageCountedRequest(r *http.Request) bool {
	path := r.URL.Path
	if !inferencePath(path) || r.Method != http.MethodPost && path != "/v1/realtime" {
		return false
	}
	if path == "/v1/responses/compact" {
		// A compaction calls the model, under the lifecycle prefix.
		return true
	}
	for _, prefix := range stageResourcePrefixes {
		if strings.HasPrefix(path, prefix) {
			return false
		}
	}
	return true
}

// stageFlushInterval is how often counts reach the store; a count lands in
// the minute it was flushed, at most this much after the request.
const stageFlushInterval = 15 * time.Second

// stageRetention is how long stage minutes are kept.
const stageRetention = 90 * 24 * time.Hour

type stageCounters struct {
	counts [stageCount]atomic.Int64
}

func (c *stageCounters) add(stage int) { c.counts[stage].Add(1) }

// take moves the pending counts out, for one flush.
func (c *stageCounters) take() map[string]int64 {
	out := map[string]int64{}
	for i := range c.counts {
		if n := c.counts[i].Swap(0); n > 0 {
			out[store.Stages[i]] = n
		}
	}
	return out
}

// restore puts back counts a flush could not write, for the next one.
func (c *stageCounters) restore(counts map[string]int64) {
	for i, stage := range store.Stages {
		if n := counts[stage]; n > 0 {
			c.counts[i].Add(n)
		}
	}
}

// stageOutcome is what the end of a counted request proved.
type stageOutcome struct {
	status                     int
	persisted, valued, settled bool
}

// countStages adds a finished request's stages after received.
func (s *Server) countStages(u *usageState, o stageOutcome) {
	c := &s.stages
	if u.keyID == "" {
		return
	}
	c.add(stageAuthenticated)
	if !u.sent.Load() && u.cacheKind == "" {
		return
	}
	c.add(stageAdmitted)
	if o.status >= 200 && o.status < 300 {
		c.add(stageResponded)
	}
	if o.persisted {
		c.add(stagePersisted)
		if o.valued {
			c.add(stageValued)
		}
	}
	if o.settled {
		c.add(stageReconciled)
	}
}

type stageStore interface {
	AddStageCounts(ctx context.Context, bucket time.Time, counts map[string]int64) error
	StageCounts(ctx context.Context, from, to time.Time) (store.StageReport, error)
	PruneStageCounts(ctx context.Context, keep time.Duration) (int64, error)
}

func (s *Server) stageStore() stageStore {
	if s.store == nil {
		return nil
	}
	return s.store
}

// flushStages writes the pending counts to the current minute; a failed
// write keeps them for the next flush.
func (s *Server) flushStages(ctx context.Context) {
	st := s.stageStore()
	if st == nil {
		return
	}
	counts := s.stages.take()
	if len(counts) == 0 {
		return
	}
	writeCtx, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
	err := st.AddStageCounts(writeCtx, time.Now(), counts)
	cancel()
	if err != nil {
		s.stages.restore(counts)
		if ctx.Err() == nil {
			s.log.ErrorContext(ctx, "stage_counts_flush_failed", "error", err)
		}
	}
}

// StartStageCounts runs the flusher; it flushes once more on shutdown.
func (s *Server) StartStageCounts(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartStageCounts")
		defer close(done)
		ticker := time.NewTicker(stageFlushInterval)
		defer ticker.Stop()
		pruned := time.Time{}
		for {
			select {
			case <-ctx.Done():
				s.flushStages(ctx)
				return
			case <-ticker.C:
			}
			s.flushStages(ctx)
			if st := s.stageStore(); st != nil && time.Since(pruned) > time.Hour {
				pruneCtx, cancel := s.backgroundStoreContext(ctx, 20*time.Second)
				if _, err := st.PruneStageCounts(pruneCtx, stageRetention); err != nil && ctx.Err() == nil {
					s.log.ErrorContext(ctx, "stage_counts_prune_failed", "error", err)
				}
				cancel()
				pruned = time.Now()
			}
		}
	}()
	return done
}

// stageCoverage answers the stage counts of a range of whole minutes:
// GET /api/v1/admin/analytics/stages?from=&to= (RFC 3339, default the last
// 24 hours, at most 31 days). The counts are installation-wide, so a
// team-scoped session is refused.
func (s *Server) stageCoverage(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	if !s.current(r).Features["stage_denominators"] {
		problem(w, 404, "feature_disabled", "Stage denominators are disabled")
		return
	}
	session, _ := s.readSession(r)
	if corekit.ScopedConsoleRole(session.Role) {
		problem(w, 403, "team_forbidden", "Stage counts cover every team; a team-scoped session cannot read them")
		return
	}
	st := s.stageStore()
	if st == nil {
		s.fail(w, r, 503, "storage_unavailable", "Analytics storage unavailable", errNoStorage)
		return
	}
	q := r.URL.Query()
	to := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	from := to.Add(-24 * time.Hour)
	var err error
	if v := q.Get("from"); v != "" {
		if from, err = time.Parse(time.RFC3339, v); err != nil {
			problem(w, 400, "invalid_range", "from and to must be RFC 3339 times")
			return
		}
	}
	if v := q.Get("to"); v != "" {
		if to, err = time.Parse(time.RFC3339, v); err != nil {
			problem(w, 400, "invalid_range", "from and to must be RFC 3339 times")
			return
		}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	report, err := st.StageCounts(ctx, from.Truncate(time.Minute), to.Truncate(time.Minute))
	if errors.Is(err, store.ErrStageRange) {
		problem(w, 400, "invalid_range", err.Error())
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Stage counts unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"from": report.From, "to": report.To, "stages": report.Stages, "flush_seconds": int(stageFlushInterval.Seconds())})
}
