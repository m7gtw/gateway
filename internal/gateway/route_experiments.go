package gateway

import (
	"context"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
)

// Route experiments (route_experiments) compare the two sides of
// a canary alias by a team's evaluator; the feature is ee/routeexperiments.
// The core keeps its flag and permissions, the routes' place in
// the console API and the tick its watcher runs on.

const routeExperimentsFlag = "route_experiments"

const (
	permRouteExperimentsRead   = "route_experiments:read"
	permRouteExperimentsManage = "route_experiments:manage"
)

// StartRouteExperiments runs the guarded-rollback watcher on the
// monitors' tick (evaluation.monitors.tick). Every replica runs it; the
// end of an experiment and the rollback are each written once (the
// experiment's row lock, the routing version's CAS).
func (s *Server) StartRouteExperiments(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartRouteExperiments")
		defer close(done)
		for {
			if ctx.Err() != nil {
				return
			}
			tick := config.DefaultMonitorTick
			if !s.Panicked() {
				c := s.config.Load()
				tick = c.Evaluation.Monitors.AppliedTick()
				s.watchRouteExperiments(ctx, c, time.Now())
			}
			timer := time.NewTimer(tick)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return done
}

// watchRouteExperiments judges every running guarded experiment once; it
// does nothing in a build without the module.
func (s *Server) watchRouteExperiments(ctx context.Context, c *config.Config, now time.Time) {
	if eehooks.WatchRouteExperiments != nil {
		eehooks.WatchRouteExperiments(ctx, serverHost{s}, c, now)
	}
}

// rollBackCanary trips the canary of an alias for a reason other than its
// error rate and writes the rollback for every replica. It reports whether
// this call started the rollback (false: the alias owns no canary state,
// or a rollback is already being written); started runs before the write
// and done receives what was written.
func (s *Server) rollBackCanary(c *config.Config, m *config.Model, reason string, now time.Time, started func(), done func(state string)) bool {
	a := s.canary
	a.mu.Lock()
	owner := a.ownerLocked(c, m)
	persist := owner != nil && !owner.persisting
	if persist {
		owner.tripped, owner.trippedAt, owner.reason = true, now.UTC(), reason
		owner.persisting = true
	}
	a.mu.Unlock()
	if !persist {
		return false
	}
	started()
	s.persistCanaryRollback(c, m.ID, owner, reason, done)
	return true
}
