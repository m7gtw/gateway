package evals

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Evaluators on live traffic (flag evaluators).
//
// Match. After each batch of spans is written, the span writer matches the
// published version of every active evaluator of the batch's teams, in
// memory: a span evaluator takes each span its filter matches; a trace
// evaluator and a session evaluator take the batch's traces and sessions.
// Sampling is a keyed hash of the target per evaluator version, so every
// replica decides the same. The matching runs are queued as jobs.
//
// Wait. A span run starts after evaluation.span_delay (the request's
// captured content is stored off the request path). A trace run starts
// evaluation.trace_idle after the trace's last span and a session run
// evaluation.session_idle after the session's: every new span pushes the
// pending run forward. A span that arrives after the run is not judged
// again.
//
// Run. The worker reads the target, checks a trace or a session against
// the evaluator's filter with the same compiler the Traces screen uses,
// reads the captured content, fills the variables, calls the judge and
// writes the result with the judge span.

// liveEvaluator is an active evaluator ready to be matched.
type liveEvaluator struct {
	id, team string
	version  int64
	def      store.EvalEvaluator
	filter   *querylang.Expr
	// salt keys the sampling hash: the evaluator and its version.
	salt string
	idle time.Duration
	// topic: the filter names a topic. Such an evaluator is not
	// matched when a span is stored, since its unit has no topic yet: its
	// runs are queued when the unit is assigned (queueTopicEvaluators).
	topic bool
}

type liveEvaluatorSet struct {
	byTeam map[string][]*liveEvaluator
}

// evaluatorQueue is what the span writer hands to the queueing goroutine.
type evaluatorQueue struct {
	jobs   []store.EvaluatorJob
	pushes []evaluatorPush
}

type evaluatorPush struct {
	team, scope string
	targets     []string
	last        time.Time
}

// evaluatorsState is the process's view of the active evaluators.
type evaluatorsState struct {
	live      atomic.Pointer[liveEvaluatorSet]
	queue     chan evaluatorQueue
	dropped   atomic.Uint64
	refreshMu sync.Mutex
	// plans caches each team's plan right to the flag.
	plans sync.Map // team -> planEntry
	// foldMu holds foldAt, where the last fold pass of this replica
	// stopped: the next pass goes on from there, so the rules a pass
	// cannot fold yet (a team whose plan does not include the flag) never
	// keep the newer ones from being reached.
	foldMu sync.Mutex
	foldAt store.RuleCursor
	// code is the JavaScript engine of code evaluators, made
	// on first use.
	codeOnce sync.Once
	code     *codeRuntime
}

type planEntry struct {
	on bool
	at time.Time
}

const (
	evaluatorLiveRefresh  = 5 * time.Second
	evaluatorPlanTTL      = 30 * time.Second
	evaluatorQueueSize    = 256
	evaluatorFoldEvery    = 30 * time.Second
	evaluatorPurgeEvery   = time.Hour
	evaluatorPurgeBatch   = 5000
	evaluatorContentGrace = 30 * time.Second
	evaluatorTargetGrace  = 2 * time.Minute
)

func (s *module) evaluatorState() *evaluatorsState {
	if st := s.st().evaluatorRuntime.Load(); st != nil {
		return st
	}
	s.st().evaluatorRuntime.CompareAndSwap(nil, &evaluatorsState{queue: make(chan evaluatorQueue, evaluatorQueueSize)})
	return s.st().evaluatorRuntime.Load()
}

// teamEvaluatorsOn reports whether a team's evaluators run as v2: the
// flag, the licence and, with plan entitlements, the team's plan. The
// answer is cached for a short while: the span writer asks per batch.
func (s *module) teamEvaluatorsOn(ctx context.Context, team string) bool {
	c := s.Running()
	if !evaltypes.EvaluatorsOn(c) || !s.LicenseAvailable(c, evaltypes.EvaluatorsFlag) {
		return false
	}
	if !c.Features["feature_plan_entitlements"] {
		return true
	}
	st := s.evaluatorState()
	if v, ok := st.plans.Load(team); ok && time.Since(v.(planEntry).at) < evaluatorPlanTTL {
		return v.(planEntry).on
	}
	reader, ok := s.IdentityRepository().(corekit.ScopedFeatureReader)
	if !ok {
		return false
	}
	rights, err := reader.TeamFeatureAccess(ctx, c.EntitlementPolicy(), []string{team})
	if err != nil {
		s.Log().WarnContext(ctx, "evaluators_plan_lookup_failed", "team", team, "error", err)
		return false
	}
	on := corekit.ContainsString(rights[team], evaltypes.EvaluatorsFlag) && corekit.ContainsString(rights[team], evaltypes.EvaluationTracingFlag)
	st.plans.Store(team, planEntry{on: on, at: time.Now()})
	return on
}

// sessionEvaluators reports whether a console session sees what the flag
// adds for a team ("" asks for the gateway-wide switch alone).
func (s *module) sessionEvaluators(r *http.Request, team string) bool {
	c := s.Config(r)
	if !evaltypes.EvaluatorsOn(c) {
		return false
	}
	if team == "" || !c.Features["feature_plan_entitlements"] {
		return s.LicenseAvailable(c, evaltypes.EvaluatorsFlag)
	}
	// The same two rights the worker asks of the team's plan, so a team is
	// never v2 for the console and not for the worker.
	return s.KeyTeamFeature(r, team, evaltypes.EvaluatorsFlag) && s.KeyTeamFeature(r, team, evaltypes.EvaluationTracingFlag)
}

// evaluatorIdle is the evaluator's wait: its own override, else the
// evaluation block's window for its scope; the span delay for a span.
func evaluatorIdle(c *config.Config, def store.EvalEvaluator) time.Duration {
	switch def.Scope {
	case store.EvaluatorScopeTrace:
		if def.TraceIdleSeconds != nil {
			return time.Duration(*def.TraceIdleSeconds) * time.Second
		}
		return c.Evaluation.TraceIdleWindow()
	case store.EvaluatorScopeSession:
		if def.SessionIdleSeconds != nil {
			return time.Duration(*def.SessionIdleSeconds) * time.Second
		}
		return c.Evaluation.SessionIdleWindow()
	}
	return c.Evaluation.SpanDelayWindow()
}

// refreshLiveEvaluators reads the active evaluators and compiles their
// filters. A failed read keeps the previous set. The refresh loop calls it
// every few seconds; a publish, pause, resume or delete on this replica
// calls it before answering, so the change is in force here when the
// caller reads the answer (the other replicas follow within the period).
func (s *module) refreshLiveEvaluators(ctx context.Context) {
	st := s.evaluatorState()
	st.refreshMu.Lock()
	defer st.refreshMu.Unlock()
	c := s.Running()
	if !evaltypes.EvaluatorsOn(c) {
		st.live.Store(nil)
		return
	}
	rctx, cancel := s.BackgroundStoreContext(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.Store().LiveEvaluators(rctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log().WarnContext(ctx, "evaluators_live_refresh_failed", "error", err)
		}
		return
	}
	set := &liveEvaluatorSet{byTeam: map[string][]*liveEvaluator{}}
	for _, row := range rows {
		if !s.teamEvaluatorsOn(rctx, row.TeamID) {
			continue
		}
		def := row.Published
		filter, err := parseEvaluatorFilter(def.Scope, def.Filter)
		if err != nil {
			// A stored filter that no longer parses matches nothing: an
			// evaluator never judges more than its filter says.
			continue
		}
		set.byTeam[row.TeamID] = append(set.byTeam[row.TeamID], &liveEvaluator{id: row.ID, team: row.TeamID, version: def.Version, def: def, filter: filter,
			salt: "evaluator:" + row.ID + ":" + strconv.FormatInt(def.Version, 10), idle: evaluatorIdle(c, def), topic: filter != nil && filter.Has(querylang.KindTopic)})
	}
	st.live.Store(set)
}

// originRuns reports whether an evaluator set to runsOn judges traffic of
// an origin. Only client traffic and experiments are ever judged: a judge
// run, a test, a replay, a helper call or a shadow copy never is.
func originRuns(runsOn, origin string) bool {
	live := origin == "app" || origin == ""
	switch runsOn {
	case "experiments":
		return origin == "experiment"
	case "both":
		return live || origin == "experiment"
	}
	return live
}

// observeEvaluatorSpans matches a written batch against the active
// evaluators and queues the runs. It runs on the span writer's goroutine
// and on the transcript ingest's (its state is its own), and never waits: the database writes happen on another one, and a full
// queue drops the batch's runs and counts them.
func (s *module) observeEvaluatorSpans(rows []store.SpanRow) {
	st := s.st().evaluatorRuntime.Load()
	if st == nil {
		return
	}
	set := st.live.Load()
	if set == nil || len(set.byTeam) == 0 {
		return
	}
	var facts []spanQueryFacts
	now := time.Now()
	var out evaluatorQueue
	seen := map[string]bool{}
	pushes := map[string]*evaluatorPush{}
	pushed := map[string]bool{}
	for i := range rows {
		r := &rows[i]
		evs := set.byTeam[r.TeamID]
		if len(evs) == 0 || r.Kind == store.SpanKindJudge {
			continue
		}
		// The idle window counts from when the span was stored: a batch
		// that arrives late (a slow writer, an uploaded transcript) must
		// not make a run due while the rest of its trace is still
		// arriving.
		end := now
		for _, ev := range evs {
			if ev.topic || !originRuns(ev.def.RunsOn, r.Origin) {
				continue
			}
			job := store.EvaluatorJob{EvaluatorID: ev.id, EvaluatorVersion: ev.version, TeamID: ev.team, OrganizationID: r.OrganizationID, Scope: ev.def.Scope, Kind: store.EvaluatorJobLive}
			switch ev.def.Scope {
			case store.EvaluatorScopeSpan:
				if facts == nil {
					facts = newSpanQueryFacts(rows)
				}
				job.Target = store.SpanTarget(r.TraceID, r.SpanID)
				if !querylang.Match(ev.filter, facts[i]) || !evaltypes.Sampled(job.Target, ev.salt, ev.def.SampleRate) {
					continue
				}
				job.TraceID, job.SpanID, job.RequestID, job.SessionID, job.DueAt = r.TraceID, r.SpanID, r.RequestID, r.SessionID, now.Add(ev.idle)
				out.jobs = append(out.jobs, job)
				continue
			case store.EvaluatorScopeTrace:
				job.Target, job.TraceID = r.TraceID, r.TraceID
			case store.EvaluatorScopeSession:
				if r.SessionID == "" {
					continue
				}
				job.Target, job.SessionID = r.SessionID, r.SessionID
			}
			if job.Target == "" {
				continue
			}
			// The trace or the session: one run, pushed by every span.
			pkey := ev.team + "\x00" + ev.def.Scope
			p := pushes[pkey]
			if p == nil {
				p = &evaluatorPush{team: ev.team, scope: ev.def.Scope}
				pushes[pkey] = p
			}
			if !pushed[pkey+"\x00"+job.Target] {
				pushed[pkey+"\x00"+job.Target] = true
				p.targets = append(p.targets, job.Target)
			}
			if end.After(p.last) {
				p.last = end
			}
			key := ev.id + "\x00" + job.Target
			if seen[key] {
				continue
			}
			seen[key] = true
			if !evaltypes.Sampled(job.Target, ev.salt, ev.def.SampleRate) {
				continue
			}
			job.DueAt, job.IdleSeconds = end.Add(ev.idle), int(ev.idle/time.Second)
			out.jobs = append(out.jobs, job)
		}
	}
	for _, p := range pushes {
		out.pushes = append(out.pushes, *p)
	}
	if len(out.jobs) == 0 && len(out.pushes) == 0 {
		return
	}
	select {
	case st.queue <- out:
	default:
		if st.dropped.Add(uint64(len(out.jobs)))%1000 < uint64(len(out.jobs)) { // #nosec G115 -- a count
			s.Log().Warn("evaluator_runs_dropped", "reason", "the queue of matched runs is full", "dropped_total", st.dropped.Load())
		}
	}
}

// evaluatorQueueLoop writes the matched runs and pushes the waiting ones.
func (s *module) evaluatorQueueLoop(ctx context.Context) {
	st := s.evaluatorState()
	for {
		select {
		case <-ctx.Done():
			return
		case q := <-st.queue:
			wctx, cancel := s.BackgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
			if _, err := s.Store().QueueEvaluatorJobs(wctx, q.jobs); err != nil {
				s.Log().WarnContext(ctx, "evaluator_runs_not_queued", "runs", len(q.jobs), "error", err)
			}
			for _, p := range q.pushes {
				if _, err := s.Store().PushEvaluatorJobs(wctx, p.team, p.scope, p.targets, p.last); err != nil {
					s.Log().WarnContext(ctx, "evaluator_runs_not_pushed", "team", p.team, "scope", p.scope, "error", err)
				}
			}
			cancel()
		}
	}
}

// evaluatorRefreshLoop keeps the active evaluators current, folds the
// rules of before into evaluators and purges old finished runs. It is
// apart from the job loop, which may wait minutes on judges.
func (s *module) evaluatorRefreshLoop(ctx context.Context) {
	st := s.evaluatorState()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var refreshed, folded, purged time.Time
	// The first pass runs at once: a gateway that starts does not wait a
	// tick to load its live evaluators.
	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		} else if ctx.Err() != nil {
			return
		}
		if s.Panicked() || s.Stopping() {
			continue
		}
		c := s.Running()
		now := time.Now()
		// The live rules of before evaluators are converted once, whatever
		// the flag and the plans say: there is one model.
		if now.Sub(folded) >= evaluatorFoldEvery {
			folded = now
			if n := s.foldRules(ctx); n > 0 {
				refreshed = time.Time{}
				if !evaltypes.EvaluatorsOn(c) {
					// The converted rules judge again only once evaluators
					// (and what it requires) are on: say so where an
					// operator upgrading looks first.
					s.Log().WarnContext(ctx, "evaluator_rules_folded_while_off", "rules", n, "hint", "live rules became evaluators; turn on features.evaluators (with span_store, trace_query, evaluation_tracing and eval_capture) for them to judge live traffic again")
				}
			}
		}
		if !evaltypes.EvaluatorsOn(c) {
			if st.live.Load() != nil {
				st.live.Store(nil)
			}
			continue
		}
		if now.Sub(refreshed) >= evaluatorLiveRefresh {
			refreshed = now
			s.refreshLiveEvaluators(ctx)
		}
		if now.Sub(purged) >= evaluatorPurgeEvery {
			purged = now
			if n, err := s.Store().PurgeEvaluatorJobs(ctx, now.Add(-c.Evaluation.JobRetention()), evaluatorPurgeBatch); err != nil && ctx.Err() == nil {
				s.Log().WarnContext(ctx, "evaluator_jobs_purge_failed", "error", err)
			} else if n == evaluatorPurgeBatch {
				purged = time.Time{}
			}
		}
	}
}

// evaluatorJobLoop runs the due jobs, live runs before backfills.
func (s *module) evaluatorJobLoop(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	// The first pass runs at once: a gateway that starts does not wait a
	// tick to run the jobs that are due.
	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		} else if ctx.Err() != nil {
			return
		}
		if s.Panicked() || s.Stopping() {
			continue
		}
		c := s.Running()
		if !evaltypes.EvaluatorsOn(c) {
			continue
		}
		jobs, err := s.Store().ClaimEvaluatorJobs(ctx, s.WorkOwner(), c.Evaluation.Concurrency())
		if err != nil {
			if ctx.Err() == nil {
				s.Log().ErrorContext(ctx, "evaluator_jobs_claim_failed", "error", err)
			}
			continue
		}
		var wg sync.WaitGroup
		for _, job := range jobs {
			wg.Add(1)
			go func(job store.EvaluatorJob) {
				defer corekit.RecoverWorker(s.Log(), "evaluatorJobLoop")
				defer wg.Done()
				s.runEvaluatorJob(ctx, job)
			}(job)
		}
		wg.Wait()
	}
}

// evaluatorResultID names the result of an evaluator on a target: one per
// pair, so a later run of the evaluator on the target replaces it and
// keeps it as a revision.
func evaluatorResultID(evaluatorID, scope, target string) string {
	sum := sha256.Sum256([]byte(evaluatorID + "\x00" + scope + "\x00" + target))
	return "evr_" + hex.EncodeToString(sum[:12])
}

// evaluatorRequestID is the request ID of an evaluator's judge call: it
// names the evaluator and its version, so the ledger answers what each
// version cost, and the target by a digest (a session ID is the client's).
func evaluatorRequestID(evaluatorID string, version int64, scope, target string) string {
	sum := sha256.Sum256([]byte(scope + "\x00" + target))
	return "evaluator." + evaluatorID + ".v" + strconv.FormatInt(version, 10) + "." + hex.EncodeToString(sum[:8])
}

func evaluatorPrincipal(id string) string { return "eval:evaluator:" + id }

// targetInScope checks a trace or a session against the evaluator's filter
// with the compiler the Traces screen uses, on the engine that holds the
// spans: a trace is in scope when the filter selects it; a session when
// the filter selects one of its traces. A span was matched when queued.
func (s *module) targetInScope(ctx context.Context, def store.EvalEvaluator, job store.EvaluatorJob, now time.Time) (bool, error) {
	// An on-demand run judges the targets a person chose,
	// whatever the evaluator's filter selects for live traffic.
	if def.Scope == store.EvaluatorScopeSpan || job.Kind == store.EvaluatorJobOnDemand {
		return true, nil
	}
	filter, err := parseEvaluatorFilter(def.Scope, def.Filter)
	if err != nil {
		return false, nil
	}
	term := querylang.Term{Field: "trace_id", Op: querylang.TermEq, Value: job.Target}
	if def.Scope == store.EvaluatorScopeSession {
		term = querylang.Term{Field: "session", Op: querylang.TermEq, Value: job.Target}
	}
	expr, err := s.resolveEvaluatorTopics(ctx, job.TeamID, querylang.And(querylang.TermExpr(term), filter))
	if err != nil {
		return false, err
	}
	// A live trace run was queued by one of the trace's own spans: the
	// trace started within the day. A session lasts longer, and a backfill
	// reaches 31 days back.
	window := targetScopeWindow
	if job.Kind == store.EvaluatorJobLive && def.Scope == store.EvaluatorScopeTrace {
		window = 24 * time.Hour
	}
	stats, err := s.ExplorerStats(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{job.TeamID}, From: job.CreatedAt.Add(-window), To: now.Add(time.Minute), Expr: expr})
	if err != nil {
		return false, err
	}
	return stats.Rows > 0, nil
}

// targetScopeWindow is how far before a run was queued its trace, or a
// trace of its session, may have started: a backfill reaches 31 days back.
const targetScopeWindow = 32 * 24 * time.Hour

// needsContent reports whether the judge of a definition reads captured
// content: the input, the answer, or a session's turns.
func needsContent(def store.EvalEvaluator) bool {
	if isJSEvaluator(def) {
		return codeReadsContent.MatchString(def.Code)
	}
	if len(def.Rule) > 0 && string(def.Rule) != "null" {
		return true
	}
	messages, _ := decodeJudgeMessages(def.Messages)
	text := judgeText(def.Prompt, messages)
	if len(promptVariables(text)) > 0 {
		return true
	}
	for _, expr := range pathVariables(text) {
		if pathReadsContent(expr) {
			return true
		}
	}
	return false
}

// quotaRefusesKey marks the context of a judge call whose quota refusal
// is final: the evaluator's runs and tests of evaluators, where a
// team's exhausted budget skips the run instead of being retried.
type quotaRefusesKey struct{}

// refusalReason maps a judge refusal to the result's reason: the team's
// quota or budget refusing the call is judge_budget_refused.
func refusalReason(err error) string {
	if _, budget := judgeRefusal(err); budget {
		return "judge_budget_refused"
	}
	return "judge_refused"
}

// ceilingReached reports whether the evaluator's own judge calls of the
// current UTC day already cost its daily ceiling.
func (s *module) ceilingReached(ctx context.Context, def store.EvalEvaluator, now time.Time) (bool, error) {
	if def.MaxDailyCostUSD == nil {
		return false, nil
	}
	ceiling, ok := new(big.Rat).SetString(*def.MaxDailyCostUSD)
	if !ok {
		return false, nil
	}
	day := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	spent, _, err := s.Store().EvaluatorSpendSince(ctx, def.TeamID, def.ID, day)
	if err != nil {
		return false, err
	}
	used, ok := new(big.Rat).SetString(spent)
	return ok && used.Cmp(ceiling) >= 0, nil
}

// evaluatorJobMayRun: a live run or a backfill needs an active evaluator;
// an on-demand run was asked for explicitly and runs on an
// active or a paused one, never on a disabled one or a draft.
func evaluatorJobMayRun(head store.EvalEvaluator, job store.EvaluatorJob) bool {
	if job.Kind == store.EvaluatorJobOnDemand {
		return head.Status == store.EvaluatorActive || head.Status == store.EvaluatorPaused
	}
	return head.Status == store.EvaluatorActive
}

// runEvaluatorJob judges one target. A missing evaluator or target ends
// the job for good; a storage or judge error that may heal is retried with
// backoff; a stop of the worker returns the job without spending an
// attempt.
func (s *module) runEvaluatorJob(ctx context.Context, job store.EvaluatorJob) {
	write := func() (context.Context, context.CancelFunc) {
		return s.BackgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
	}
	finish := func(status, outcome, msg, resultID string, retry time.Duration) {
		wctx, cancel := write()
		defer cancel()
		if err := s.Store().FinishEvaluatorJob(wctx, job.ID, status, outcome, msg, resultID, retry); err != nil {
			s.Log().ErrorContext(ctx, "evaluator_job_finish_failed", "job", job.ID, "evaluator", job.EvaluatorID, "status", status, "error", err)
		}
	}
	retry := func(msg string, err error) {
		s.Log().WarnContext(ctx, "evaluator_job_retry", "job", job.ID, "evaluator", job.EvaluatorID, "attempts", job.Attempts, "reason", msg, "error", err)
		if job.Attempts < jobMaxAttempts {
			finish("pending", "", msg, "", evaltypes.JobBackoff(job.Attempts))
			return
		}
		finish("failed", "error", msg, "", 0)
	}
	wait := func(d time.Duration) {
		wctx, cancel := write()
		defer cancel()
		if err := s.Store().DeferEvaluatorJob(wctx, job.ID, d); err != nil {
			s.Log().ErrorContext(ctx, "evaluator_job_defer_failed", "job", job.ID, "error", err)
		}
	}
	stopped := func() bool {
		if ctx.Err() == nil {
			return false
		}
		wctx, cancel := write()
		defer cancel()
		if err := s.Store().ReleaseJob(wctx, job.ID); err != nil {
			s.Log().ErrorContext(ctx, "evaluator_job_release_failed", "job", job.ID, "error", err)
		}
		return true
	}
	pause := func(reason string) {
		wctx, cancel := write()
		defer cancel()
		if _, err := s.Store().SetEvaluatorStatus(wctx, job.EvaluatorID, true, nil, store.EvaluatorPaused, reason, "worker", ""); err != nil {
			s.Log().ErrorContext(ctx, "evaluator_pause_failed", "evaluator", job.EvaluatorID, "reason", reason, "error", err)
		}
		s.refreshLiveEvaluators(wctx)
	}
	head, err := s.Store().GetEvaluator(ctx, job.EvaluatorID, true, nil)
	// notRun ends a run the evaluator's state or the team's plan refuses.
	notRun := func() {
		// An on-demand run is ended with the reason, so its progress
		// counts it.
		if job.Kind == store.EvaluatorJobOnDemand {
			finish("done", "not_run", "the evaluator is disabled or the team's plan no longer includes code_evaluators", "", 0)
			return
		}
		// Nothing was decided about the target: the run goes away, and a
		// later span of the target queues it again once the evaluator is
		// active.
		wctx, cancel := write()
		if err := s.Store().DropEvaluatorJob(wctx, job.ID); err != nil {
			s.Log().ErrorContext(ctx, "evaluator_job_drop_failed", "job", job.ID, "error", err)
		}
		cancel()
	}
	switch {
	case stopped():
		return
	case errors.Is(err, store.ErrIdentityNotFound):
		finish("done", "evaluator_deleted", "", "", 0)
		return
	case err != nil:
		retry("evaluator unavailable", err)
		return
	case !evaluatorJobMayRun(head, job), !s.teamEvaluatorsOn(ctx, head.TeamID),
		(isJSEvaluator(head) || job.Kind == store.EvaluatorJobOnDemand) && !s.teamCodeEvaluatorsOn(ctx, head.TeamID):
		notRun()
		return
	}
	version, err := s.Store().EvaluatorVersionOf(ctx, job.EvaluatorID, job.EvaluatorVersion)
	if err == nil {
		head, err = version.Evaluator()
	}
	switch {
	case stopped():
		return
	case errors.Is(err, store.ErrIdentityNotFound):
		finish("failed", "version_missing", "the evaluator version is gone", "", 0)
		return
	case err != nil:
		retry("evaluator version unavailable", err)
		return
	case isJSEvaluator(head) && !s.teamCodeEvaluatorsOn(ctx, head.TeamID):
		// The job's own version is code although the head no longer is.
		notRun()
		return
	}
	def := head
	c := s.Running()
	out, err := s.checkEvaluatorDefinition(c, &def)
	if err != nil {
		pause("evaluator invalid: " + err.Error())
		s.alertEvaluatorHealth(ctx, c, def, "blocked", "evaluator invalid: "+err.Error())
		finish("failed", "evaluator_invalid", err.Error(), "", 0)
		return
	}
	if def.Scope != job.Scope {
		// The run was matched for another kind of target than this
		// version judges.
		finish("done", "not_in_scope", "", "", 0)
		return
	}
	now := time.Now()
	inScope, err := s.targetInScope(ctx, def, job, now)
	switch {
	case stopped():
		return
	case err != nil:
		retry("filter check failed", err)
		return
	case !inScope:
		// Outside the filter: no result exists for it.
		finish("done", "not_in_scope", "", "", 0)
		return
	}
	content := needsContent(def)
	target, err := s.loadTarget(ctx, job.TeamID, job.Scope, job.TraceID, job.SpanID, job.SessionID, content)
	switch {
	case stopped():
		return
	case errors.Is(err, errTargetGone):
		// An on-demand target was read when the run was queued.
		if job.Kind != store.EvaluatorJobOnDemand && now.Sub(job.CreatedAt) < evaluatorTargetGrace {
			// The span may still be on its way to the store's readers.
			wait(5 * time.Second)
			return
		}
		finish("done", "target_gone", "", "", 0)
		return
	case err != nil:
		retry("target unavailable", err)
		return
	}
	messages, _ := decodeJudgeMessages(def.Messages)
	promptText := judgeText(def.Prompt, messages)
	if err := s.loadTraceFacts(ctx, target, promptText); err != nil && !errors.Is(err, errTargetGone) {
		if stopped() {
			return
		}
		retry("trace unavailable", err)
		return
	}
	if job.Scope == store.EvaluatorScopeSpan && job.Target == job.SpanID && job.TraceID != "" {
		// A run queued in the earlier form (the span ID alone, by a
		// replica of an earlier release during a rollout) names the same
		// result and judge request as the same span's run in this one.
		job.Target = store.SpanTarget(job.TraceID, job.SpanID)
	}
	resultID := evaluatorResultID(def.ID, job.Scope, job.Target)
	base := func() store.EvalScore {
		meta, _ := json.Marshal(map[string]any{"evaluator_id": def.ID, "evaluator_version": def.Version, "job_kind": job.Kind})
		sc := store.EvalScore{ID: resultID, TeamID: job.TeamID, Name: def.Name, DataType: out.DataType, Metadata: meta, CreatedBy: "evaluator:" + def.ID}
		switch job.Scope {
		case store.EvaluatorScopeTrace:
			sc.TargetType, sc.TargetID = "trace", job.TraceID
		case store.EvaluatorScopeSession:
			sc.TargetType, sc.TargetID = "session", job.SessionID
		default:
			sc.TraceID, sc.SpanID, sc.RequestID = job.TraceID, job.SpanID, target.RequestID
			sc.TargetType, sc.TargetID = "span", store.SpanTarget(job.TraceID, job.SpanID)
			if target.Span != nil && target.Span.Kind == store.SpanKindRequest && target.RequestID != "" {
				sc.TargetType, sc.TargetID = "request", target.RequestID
			}
		}
		return sc
	}
	if job.Scope == store.EvaluatorScopeSpan && job.Target != job.SpanID {
		// A span's result written while runs were named by the span ID
		// alone keeps that ID: a later run replaces it, as it replaces
		// every result, instead of adding a second one for the same span.
		// Only the trace that result belongs to takes it. A read that
		// fails does not hold the run (as the write itself goes on while
		// the analytics store cannot be read): the result takes its own
		// ID.
		earlier := evaluatorResultID(def.ID, job.Scope, job.SpanID)
		probe := base()
		prev, err := s.getResult(ctx, earlier, false, []string{job.TeamID})
		switch {
		case stopped():
			return
		case err == nil:
			if prev.TargetType == probe.TargetType && prev.TargetID == probe.TargetID {
				resultID = earlier
			}
		case !errors.Is(err, store.ErrIdentityNotFound):
			s.Log().WarnContext(ctx, "evaluator_earlier_result_check_skipped", "job", job.ID, "evaluator", def.ID, "error_class", "result_store_unavailable")
		}
	}
	var judged *judgeRun
	failResult := func(status, reason, cause string) string {
		sc := base()
		applyFailure(&sc, def, out, status, reason, cause)
		judged.stamp(&sc)
		wctx, cancel := write()
		defer cancel()
		stored, err := s.writeJudgeResult(wctx, sc, nil)
		if err != nil {
			s.Log().ErrorContext(ctx, "evaluator_failure_result_not_stored", "job", job.ID, "evaluator", def.ID, "reason", reason, "error", err)
			stored = sc
		}
		if judged != nil {
			s.resolveJudgedSpan(wctx, &stored, 0)
			s.recordJudgeSpan(ctx, judged, def, stored, "evaluation")
			judged = nil
		}
		return stored.ID
	}
	if content && target.ContentReason != "" {
		if target.ContentReason == "content_not_captured" && job.Scope == store.EvaluatorScopeSpan && job.Kind != store.EvaluatorJobOnDemand && now.Sub(job.CreatedAt) < evaluatorContentGrace {
			// The capture is stored off the request path.
			wait(5 * time.Second)
			return
		}
		finish("done", target.ContentReason, "", failResult(statusOfReason(target.ContentReason), target.ContentReason, target.ContentCause), 0)
		return
	}
	paths, long := target.resolvePaths(promptText, c.Evaluation.VariableBytes())
	if len(long) > 0 {
		finish("done", "content_truncated", "", failResult("skipped", "content_truncated", "variable {{"+long[0]+"}} is longer than evaluation.max_variable_bytes"), 0)
		return
	}
	if missing := target.promptMissing(promptText); missing != "" {
		// A judge given an empty question or context would grade blind.
		finish("done", "prompt_variables_unavailable", "", failResult("skipped", "prompt_variables_unavailable", missing), 0)
		return
	}
	typ := s.evaluatorType(def)
	if typ != "code" {
		reached, err := s.ceilingReached(ctx, def, now)
		switch {
		case stopped():
			return
		case err != nil:
			retry("cost ceiling unavailable", err)
			return
		case reached:
			id := failResult("skipped", "judge_budget_refused", "the evaluator's daily cost ceiling of US$"+*def.MaxDailyCostUSD+" was reached")
			pause("cost_ceiling_reached")
			s.alertEvaluatorHealth(ctx, c, def, "blocked", "cost_ceiling_reached")
			finish("done", "judge_budget_refused", "", id, 0)
			return
		}
	}
	// timeout-policy:outbound one evaluator run waits for the judge model's answer; its database steps take their own bounds
	jctx, cancel := context.WithTimeout(context.WithValue(ctx, quotaRefusesKey{}, true), 2*time.Minute)
	defer cancel()
	principal := evaluatorPrincipal(def.ID)
	if def.TracingOn() {
		jctx, judged = s.startJudgeRun(jctx, job.TeamID, principal)
	}
	src := judgeSources{Input: target.Input, Output: target.Output, Tools: target.Tools, Paths: paths, Target: target}
	if def.IncludeReasoning {
		src.Reasoning = target.Reasoning
	} else if evaltypes.MayHoldReasoning(src.Input) {
		src.Input = s.ProjectMessages(src.Input, consolesession.ContentAccess{Sent: true, Media: true})
	}
	if def.Multimodal && target.Capture != nil {
		src.Input = s.InlineCaptureMedia(jctx, *target.Capture, src.Input)
	}
	verdict, err := s.judge(jctx, def, out, src, principal, evaluatorRequestID(def.ID, def.Version, job.Scope, job.Target))
	s.finishJudgeRun(ctx, judged)
	if err != nil {
		// A run that leaves no result (it will be retried, or the worker
		// is stopping) was still traffic that may have cost money: its
		// judge span is recorded as a failed run, naming no result.
		defer func() {
			if judged == nil {
				return
			}
			_, reason := judgeFailureReason(err)
			sc := base()
			sc.ID = ""
			applyFailure(&sc, def, out, "error", reason, err.Error())
			sc.Scope = job.Scope
			judged.stamp(&sc)
			wctx, cancel := write()
			defer cancel()
			s.resolveJudgedSpan(wctx, &sc, 0)
			s.recordJudgeSpan(ctx, judged, def, sc, "evaluation")
		}()
		if stopped() {
			return
		}
		// A code run that wrote no value: its error or skip is final, the
		// same source on the same data answers the same.
		var co *codeOutcome
		if errors.As(err, &co) && (!co.retry || job.Attempts >= jobMaxAttempts) {
			id := failResult(co.status, co.reason, co.msg)
			if co.status == "error" {
				s.alertEvaluatorHealth(ctx, c, def, "degraded", co.reason)
			}
			finish(map[bool]string{true: "failed", false: "done"}[co.retry], co.reason, co.msg, id, 0)
			return
		}
		if refused, _ := judgeRefusal(err); refused {
			// A refusal by the gateway (model, budget, quota) will not fix
			// itself: the evaluator pauses with the reason.
			reason := refusalReason(err)
			id := failResult("skipped", reason, err.Error())
			pause(err.Error())
			s.alertEvaluatorHealth(ctx, c, def, "blocked", err.Error())
			finish("done", reason, err.Error(), id, 0)
			return
		}
		if job.Attempts >= jobMaxAttempts {
			_, reason := judgeFailureReason(err)
			id := failResult("error", reason, err.Error())
			s.alertEvaluatorHealth(ctx, c, def, "degraded", reason)
			finish("failed", reason, err.Error(), id, 0)
			return
		}
		retry(err.Error(), err)
		return
	}
	score := base()
	score.Value, score.StringVal, score.Comment, score.Source = verdict.Value, verdict.StringValue, verdict.Explanation, "eval"
	meta, _ := json.Marshal(map[string]any{"evaluator_id": def.ID, "evaluator_version": def.Version, "job_kind": job.Kind, "judge_request_id": verdict.RequestID})
	score.Metadata = meta
	applyVerdict(&score, def, out, verdict)
	judged.stamp(&score)
	stored := score
	err = s.PersistResult(ctx, func(ctx context.Context) error {
		written, err := s.writeJudgeResult(ctx, score, target.ContentExpires)
		if err == nil {
			stored = written
		}
		return err
	})
	if judged != nil {
		wctx, cancel := write()
		s.resolveJudgedSpan(wctx, &stored, 0)
		cancel()
		s.recordJudgeSpan(ctx, judged, def, stored, "evaluation")
	}
	if err != nil {
		s.Log().ErrorContext(ctx, "evaluator_result_not_stored", "job", job.ID, "evaluator", def.ID, "error", err)
		// A retry judges again, and pays again: bounded like any other.
		if job.Attempts >= jobMaxAttempts {
			finish("failed", "result_not_stored", "the result could not be stored", "", 0)
			return
		}
		finish("pending", "", "result not stored", "", time.Minute)
		return
	}
	finish("done", "ok", "", stored.ID, 0)
}

// statusOfReason is the result status of a content reason: content that
// could not be decrypted is an error, the rest a skip.
func statusOfReason(reason string) string {
	if reason == "content_unreadable" {
		return "error"
	}
	return "skipped"
}

// --- the rules of before, folded into evaluators ---

// foldedRuleFilter writes a rule's models and filter as the evaluator
// filter that matches the same requests: the request span of the traffic
// the rule read.
func foldedRuleFilter(rule store.EvalRule) string {
	q := ruleFilterQuery(rule)
	if q == "" {
		return "span.kind:request"
	}
	return "span.kind:request " + q
}

// foldRules converts the live rules of before evaluators, once: the first rule of an
// evaluator becomes the evaluator's own live configuration; each further
// rule becomes a clone of the evaluator named "<evaluator> (<rule>)". It
// returns how many rules were folded. A rule whose evaluator is gone is
// only marked migrated.
//
// A pass reads the unfolded rules a page at a time, oldest first, until
// none is left, up to evaluatorFoldPassRules rules or 20 seconds; the next
// pass goes on after the last rule this one read, and starts again from
// the oldest once it reached the end. So every rule is reached however
// many rules before it cannot be folded yet.
func (s *module) foldRules(ctx context.Context) int {
	rctx, cancel := s.BackgroundStoreContext(ctx, 20*time.Second)
	defer cancel()
	st := s.evaluatorState()
	st.foldMu.Lock()
	defer st.foldMu.Unlock()
	folded, read := 0, 0
	for read < evaluatorFoldPassRules {
		limit := min(evaluatorFoldPage, evaluatorFoldPassRules-read)
		page, err := s.Store().UnfoldedRules(rctx, st.foldAt, limit)
		if err != nil {
			if ctx.Err() == nil {
				s.Log().WarnContext(ctx, "evaluator_rule_fold_read_failed", "error", err)
			}
			return folded
		}
		read += len(page)
		n, handled := s.foldRulePage(ctx, rctx, page)
		folded += n
		if handled < len(page) {
			// The pass ran out of time inside the page: the next pass
			// starts after the last rule this one handled.
			if handled > 0 {
				last := page[handled-1]
				st.foldAt = store.RuleCursor{CreatedAt: last.CreatedAt, ID: last.ID}
			}
			return folded
		}
		if len(page) < limit {
			// The end: the next pass starts from the oldest again.
			st.foldAt = store.RuleCursor{}
			return folded
		}
		last := page[len(page)-1]
		st.foldAt = store.RuleCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	return folded
}

// evaluatorFoldPage and evaluatorFoldPassRules bound one fold pass: rules
// read per statement, and rules read in all.
var (
	evaluatorFoldPage      = 500
	evaluatorFoldPassRules = 10000
)

// foldRulePage folds one page of rules and returns how many it folded and
// how many it handled: it stops at the first rule left once the pass's
// deadline passed, so the cursor never moves past a rule it did not try.
func (s *module) foldRulePage(ctx, rctx context.Context, rules []store.EvalRule) (folded, handled int) {
	c := s.Running()
	for _, rule := range rules {
		if rctx.Err() != nil {
			return folded, handled
		}
		handled++
		ev, err := s.Store().GetEvaluator(rctx, rule.EvaluatorID, true, nil)
		if errors.Is(err, store.ErrIdentityNotFound) || err == nil && ev.TeamID != rule.TeamID {
			if err := s.Store().MarkRuleFolded(rctx, rule.ID, ""); err != nil {
				s.Log().WarnContext(ctx, "evaluator_rule_fold_failed", "rule", rule.ID, "error", err)
			}
			continue
		}
		if err != nil {
			s.Log().WarnContext(ctx, "evaluator_rule_fold_failed", "rule", rule.ID, "error", err)
			continue
		}
		def := ev
		clone := ev.PublishedVersion != nil
		if clone {
			def.ID = evaltypes.EvalID("ev")
			def.Name = cloneName(ev.Name, rule.Name)
		}
		def.Scope, def.Filter, def.SampleRate, def.RunsOn = store.EvaluatorScopeSpan, foldedRuleFilter(rule), rule.SampleRate, "live"
		def.TraceIdleSeconds, def.SessionIdleSeconds = nil, nil
		def.Type = s.evaluatorType(ev)
		if def.Type == "code" {
			def.Type = store.EvaluatorTypeRule
		}
		status, reason := store.EvaluatorActive, ""
		if rule.Status != "active" {
			status, reason = store.EvaluatorPaused, rule.PausedReason
			if reason == "" {
				reason = "the rule was paused"
			}
		}
		if ruleHoldsQuote(rule) {
			// The query language has no way to write a double quote inside
			// a value: such a rule is never rewritten into a filter that
			// matches other traffic.
			status, reason, def.Filter = store.EvaluatorPaused, "the rule's filter could not be migrated: one of its values holds a double quote; write the filter on the evaluator and publish it", "span.kind:request"
		} else if _, err := s.checkEvaluatorDefinition(c, &def); err != nil {
			// A definition that is not valid as a v2 one (its prompt holds
			// text that reads as a path of another scope, its judge route
			// is gone) folds paused, with why, instead of pausing itself
			// on its first run.
			status, reason = store.EvaluatorPaused, "the evaluator could not be migrated as it is: "+err.Error()
		} else if _, err := parseEvaluatorFilter(def.Scope, def.Filter); err != nil {
			// A rule whose filter cannot be written as a query stays
			// paused, with why: it never judges more than it did.
			status, reason, def.Filter = store.EvaluatorPaused, "the rule's filter could not be migrated: "+err.Error(), "span.kind:request"
		}
		text := s.evaluatorSpecText(c, def)
		got, err := s.Store().FoldRule(rctx, store.RuleFold{RuleID: rule.ID, Evaluator: def, Clone: clone, SpecText: text, Status: status, PausedReason: reason}, "")
		if clone && errors.Is(err, store.ErrIdentityExists) {
			// Two rules of one evaluator with the same name: the rule's
			// own ID tells the clones apart.
			def.Name = cloneName(ev.Name, rule.Name+" "+rule.ID[max(0, len(rule.ID)-6):])
			text = s.evaluatorSpecText(c, def)
			got, err = s.Store().FoldRule(rctx, store.RuleFold{RuleID: rule.ID, Evaluator: def, Clone: clone, SpecText: text, Status: status, PausedReason: reason}, "")
		}
		if errors.Is(err, store.ErrIdentityNotFound) {
			continue
		}
		if err != nil {
			s.Log().WarnContext(ctx, "evaluator_rule_fold_failed", "rule", rule.ID, "evaluator", ev.ID, "error", err)
			continue
		}
		folded++
		s.Log().InfoContext(ctx, "evaluator_rule_folded", "rule", rule.ID, "team", rule.TeamID, "evaluator", got.ID, "clone_of", map[bool]string{true: ev.ID}[clone], "version", got.Version, "status", status)
	}
	return folded, handled
}

// cloneName names the clone a further rule of an evaluator becomes.
func cloneName(evaluator, rule string) string {
	name := evaluator + " (" + rule + ")"
	if r := []rune(name); len(r) > 80 {
		name = string(r[:79]) + ")"
	}
	return name
}

// ruleHoldsQuote reports whether a value of a rule's filter holds a double
// quote.
func ruleHoldsQuote(rule store.EvalRule) bool {
	values := append(append(append([]string{}, rule.Models...), rule.Filter.Keys...), rule.Filter.EndUsers...)
	for name, value := range rule.Filter.Tags {
		values = append(values, name, value)
	}
	for _, v := range values {
		if strings.Contains(v, `"`) {
			return true
		}
	}
	return false
}
