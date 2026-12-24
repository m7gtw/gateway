package gateway

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The evaluation family (experiments, evaluators, judges, review) is an
// Enterprise module (ee/evals). This file is what the core does on
// its behalf where the work needs the core's own state (an answer the
// module asks for through its host, ee_evals_host.go), and the background
// worker the module's loops run under. Where the core calls the module is
// ee_evals_hooks.go; what both name stays in eval_core.go.

// admittedFeature reads a plan right from the admission the request
// already made for its team: known is false when ctx carries none for it.
func admittedFeature(ctx context.Context, team, flag string) (on, known bool) {
	if access, _ := ctx.Value(featureAdmissionKey{}).(*featureAdmission); access != nil && access.team == team {
		return access.rights[flag], true
	}
	return false, false
}

// beginBackground counts one piece of work the shutdown waits for; the
// caller runs done when it ends.
func (s *Server) beginBackground() (done func()) {
	b := &s.bg
	b.init()
	b.add()
	return b.done
}

// hasInternalCustomer reports a context that charges a customer (a batch
// or a run made for one).
func hasInternalCustomer(ctx context.Context) bool {
	_, ok := ctx.Value(internalCustomerKey{}).(internalCustomer)
	return ok
}

// withNewSimulationSpend starts the spend counter of a simulation run.
func withNewSimulationSpend(ctx context.Context) context.Context {
	return withSimulationSpend(ctx, &simulationSpend{})
}

// resolveQueryFor is resolveQuery for a reader given by its parts: a
// console reader (r and session), or a scheduled read (r nil, the teams
// fixed by the caller).
func (s *Server) resolveQueryFor(ctx context.Context, scope string, e *querylang.Expr, r *http.Request, session adminSession, teams, resultTeams []string, from, to time.Time) (expr *querylang.Expr, evaluationTruncated, spanTruncated bool, err error) {
	expr, res, err := s.resolveQuery(ctx, scope, e, queryReader{request: r, session: session, teams: teams, resultTeams: resultTeams}, from, to)
	return expr, res.EvaluationTruncated, res.SpanTruncated, err
}

// monitorReadVisibility is the teams whose monitors a session reads.
func (s *Server) monitorReadVisibility(ctx context.Context, c *config.Config, session adminSession) (store.MonitorVisibility, error) {
	access, err := s.monitorAccessOf(ctx, c, session)
	return access.read, err
}

// aliasTokenRate is the price of an alias's first target per million
// input and output tokens, as the reports value it; known is false for a
// route with no price.
func (s *Server) aliasTokenRate(ctx context.Context, c *config.Config, alias string, inputTokens int64) (input, output float64, known bool) {
	rate := s.rateOf(c, alias, s.reportPrices(ctx, c), &inputTokens)
	return rate.Input, rate.Output, rate.Known
}

// aliasRateKnown reports whether the alias's route has a price.
func (s *Server) aliasRateKnown(ctx context.Context, c *config.Config, alias string) bool {
	_, _, known := s.aliasTokenRate(ctx, c, alias, 0)
	return known
}

// spanWriterOn reports whether this gateway writes spans.
func (s *Server) spanWriterOn() bool { return s.spans != nil }

// offerSpanRow queues one span row for the span store.
func (s *Server) offerSpanRow(row store.SpanRow) bool { return s.spans.offerRow(row) }

// moduleState is the state an Enterprise module keeps on this gateway
// between requests, made at its first use.
func (s *Server) moduleStateOf(name string, make func() any) any {
	if v, ok := s.moduleState.Load(name); ok {
		return v
	}
	v, _ := s.moduleState.LoadOrStore(name, make())
	return v
}

// purgeRetry spaces purge attempts after a failure, instead of an hour.
const purgeRetry = 5 * time.Minute

// StartEvalWorker runs the gateway's background loops that need a database
// until ctx ends: the Topics worker, the file and capture purges, the
// content purge, the sweep that resumes batches and runs, and the loops of
// the evaluation module when it is in the build.
func (s *Server) StartEvalWorker(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s.store == nil {
		close(done)
		return done
	}
	var wg sync.WaitGroup
	run := func(name string, loop func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer corekit.RecoverWorker(s.log, name)
			loop(ctx)
		}()
	}
	if eehooks.Evals != nil {
		eehooks.Evals.StartWorkers(serverHost{s}, ctx, run)
	}
	run("topicsWorkerLoop", s.topicsWorkerLoop)
	run("purgeLoop", s.purgeLoop)
	run("contentPurgeLoop", s.contentPurgeLoop)
	run("workSweepLoop", s.workSweepLoop)
	go func() { wg.Wait(); close(done) }()
	return done
}

// workSweepLoop claims open batches and runs whose lease is free or expired,
// and returns to the queue the jobs of replicas that stopped. It runs
// separately from the job loop, which may wait minutes on judges.
func (s *Server) workSweepLoop(ctx context.Context) {
	tick := time.NewTicker(s.workTiming().resumeEvery)
	defer tick.Stop()
	for {
		if !s.Panicked() && !s.stopping() {
			s.ResumeEvalRuns(ctx)
			s.ResumeBatches(ctx)
			if eehooks.Evals != nil {
				eehooks.Evals.RecoverJobs(serverHost{s}, ctx)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// purgeLoop removes expired files, message batch results and captures.
func (s *Server) purgeLoop(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	nextPurge := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if s.Panicked() || s.stopping() {
			continue
		}
		if !time.Now().Before(nextPurge) {
			nextPurge = time.Now().Add(s.purgeExpired(ctx, s.config.Load()))
		}
	}
}

// purgeExpired removes expired files and captures and returns when to
// purge next: in an hour, or sooner after a failure.
func (s *Server) purgeExpired(ctx context.Context, c *config.Config) time.Duration {
	next := time.Hour
	if c.Features["batches"] {
		if n, err := s.store.PurgeFiles(ctx); err != nil && ctx.Err() == nil {
			s.log.ErrorContext(ctx, "files_purge_failed", "error", err)
			next = purgeRetry
		} else if n > 0 {
			s.log.InfoContext(ctx, "files_purged", "count", n)
		}
		// Message batch results end with their 29-day retention.
		if n, err := s.store.PurgeMessageBatchResults(ctx); err != nil && ctx.Err() == nil {
			s.log.ErrorContext(ctx, "message_batch_results_purge_failed", "error", err)
			next = purgeRetry
		} else if n > 0 {
			s.log.InfoContext(ctx, "message_batch_results_purged", "count", n)
		}
	}
	if c.Features["eval_capture"] {
		// A failed purge keeps captures past their retention: say so.
		if n, err := s.store.PurgeCaptures(ctx); err != nil && ctx.Err() == nil {
			s.log.ErrorContext(ctx, "eval_captures_purge_failed", "error", err)
			next = purgeRetry
		} else if n > 0 {
			s.log.InfoContext(ctx, "eval_captures_purged", "count", n)
		}
	}
	return next
}
