// Package routeexperiments is the Enterprise comparison of a canary alias's
// two sides by a team's evaluator (route_experiments), under the m7gtw
// Enterprise License: the readout, its guarded rollback and the
// console routes.
package routeexperiments

import (
	"context"
	"errors"
	"math"
	"math/big"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Route experiments (route_experiments). A canary alias already
// splits its traffic in two sides (canary_routing); an experiment names
// one of the team's evaluators and reads, per side, the team's traces of
// the alias over a trailing window: how many, their errors, tokens, cost
// and p95 duration, and how many passed and failed the evaluator. The
// canary's lift is its pass rate minus stable's. With guarded rollback,
// a canary whose pass rate is more than max_drop points below stable,
// with at least min_samples judged traces on each side, is rolled back
// through the canary auto-rollback the operator enabled on the alias
// (canary.auto_rollback), as an audited routing version; the experiment
// ends as rolled_back. No feature flag service and no subject tag: the
// side of a trace is the gateway's own routing decision.

const routeExperimentsFlag = "route_experiments"

// The sides of a canary alias, as the router records them on a trace.
const (
	canarySideStable = "stable"
	canarySideCanary = "canary"
)

type module struct{ h eehooks.RouteExperimentHost }

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.RouteExperimentRoute {
		return eehooks.RouteExperimentRoute{Pattern: pattern, Handler: func(h eehooks.RouteExperimentHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.RouteExperimentRoutes = append(eehooks.RouteExperimentRoutes,
		route("GET /api/admin/route-experiments", func(m *module) http.HandlerFunc { return m.listRouteExperiments }),
		route("POST /api/admin/route-experiments", func(m *module) http.HandlerFunc { return m.createRouteExperiment }),
		route("GET /api/admin/route-experiments/{id}", func(m *module) http.HandlerFunc { return m.getRouteExperiment }),
		route("PUT /api/admin/route-experiments/{id}", func(m *module) http.HandlerFunc { return m.updateRouteExperiment }),
		route("POST /api/admin/route-experiments/{id}/stop", func(m *module) http.HandlerFunc { return m.stopRouteExperiment }),
		route("DELETE /api/admin/route-experiments/{id}", func(m *module) http.HandlerFunc { return m.deleteRouteExperiment }),
	)
	eehooks.WatchRouteExperiments = func(ctx context.Context, h eehooks.RouteExperimentHost, c *config.Config, now time.Time) {
		(&module{h: h}).watchRouteExperiments(ctx, c, now)
	}
}

// Defaults and bounds of an experiment.
const (
	defaultRouteExperimentMinSamples = 50
	defaultRouteExperimentMaxDrop    = 10.0
	defaultRouteExperimentWindow     = 1440
)

// routeSide is one side's figures over the window.
type routeSide struct {
	Side         string   `json:"side"`
	Traces       int64    `json:"traces"`
	Errors       int64    `json:"errors"`
	Pass         int64    `json:"pass"`
	Fail         int64    `json:"fail"`
	Judged       int64    `json:"judged"`
	PassRate     *float64 `json:"pass_rate"`
	CostUSD      *string  `json:"cost_usd"`
	CostPerTrace *string  `json:"cost_per_trace_usd"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	TokensPer    *float64 `json:"tokens_per_trace"`
	P95MS        float64  `json:"p95_ms"`
}

// routeReadout is an experiment's readout.
type routeReadout struct {
	From, To time.Time   `json:"-"`
	Stable   routeSide   `json:"stable"`
	Canary   routeSide   `json:"canary"`
	Lift     *float64    `json:"pass_rate_lift"`
	CostLift *float64    `json:"cost_per_trace_lift"`
	Decision string      `json:"decision"`
	Reason   string      `json:"reason,omitempty"`
	Window   [2]string   `json:"window"`
	Canaries *canaryInfo `json:"canary_policy,omitempty"`
	// Truncated: an evaluation read hit store.MaxTraceIDFilter, so the
	// counts are lower bounds and no rollback is decided on them.
	Truncated bool   `json:"truncated"`
	ReadStore string `json:"read_store"`
}

type canaryInfo struct {
	Percent      int  `json:"percent"`
	AutoRollback bool `json:"auto_rollback"`
}

// Readout decisions.
const (
	routeDecisionCollecting = "collecting"
	routeDecisionHolding    = "holding"
	routeDecisionRegressed  = "regressed"
	routeDecisionNoCanary   = "no_canary"
)

func rate(pass, fail int64) *float64 {
	if pass+fail == 0 {
		return nil
	}
	v := math.Round(float64(pass)/float64(pass+fail)*10000) / 100
	return &v
}

func perTrace(amount *string, n int64) *string {
	if amount == nil || n == 0 {
		return nil
	}
	x, ok := new(big.Rat).SetString(*amount)
	if !ok {
		return nil
	}
	out := x.Quo(x, new(big.Rat).SetInt64(n)).FloatString(12)
	out = strings.TrimRight(strings.TrimRight(out, "0"), ".")
	return &out
}

// routeExperimentModel is the alias with its canary, if any.
func routeExperimentModel(c *config.Config, alias string) *config.Model {
	for i := range c.Models {
		if c.Models[i].ID == alias && !c.Models[i].Disabled {
			return &c.Models[i]
		}
	}
	return nil
}

// readRouteExperiment computes the readout of x over its window ending at
// now, from the team's own traces and results.
func (m *module) readRouteExperiment(ctx context.Context, c *config.Config, x store.RouteExperiment, ev store.EvalEvaluator, now time.Time) (routeReadout, error) {
	to := now.UTC()
	from := to.Add(-time.Duration(x.WindowMinutes) * time.Minute)
	if x.StartedAt.After(from) {
		from = x.StartedAt.UTC()
	}
	if x.EndedAt != nil && x.EndedAt.Before(to) {
		to = x.EndedAt.UTC()
	}
	out := routeReadout{From: from, To: to, Window: [2]string{from.Format(time.RFC3339), to.Format(time.RFC3339)}, ReadStore: "database"}
	if m.h.Base().Spans.AnalyticsStoreEngine() {
		out.ReadStore = "analytics_store"
	}
	if model := routeExperimentModel(c, x.Alias); model != nil && model.Canary != nil {
		out.Canaries = &canaryInfo{Percent: model.Canary.Percent, AutoRollback: c.Features["canary_auto_rollback"] && model.Canary.AutoRollback != nil}
	}
	if !from.Before(to) {
		out.Stable, out.Canary = routeSide{Side: canarySideStable}, routeSide{Side: canarySideCanary}
		out.Decision = routeDecisionCollecting
		return out, nil
	}
	teams := []string{x.TeamID}
	// The traces the evaluator itself passed and failed: by its ID, never
	// a same-named client or reviewer score, never a guardrail's check. A
	// trace with any failing run fails, and passes only without one.
	failed, cutFail, err := m.evaluatorTraceSet(ctx, teams, ev.ID, "fail", from, to)
	if err != nil {
		return out, err
	}
	passed, cutPass, err := m.evaluatorTraceSet(ctx, teams, ev.ID, "pass", from, to)
	if err != nil {
		return out, err
	}
	out.Truncated = cutFail || cutPass
	sides := [2]*routeSide{&out.Stable, &out.Canary}
	for i, side := range []string{canarySideStable, canarySideCanary} {
		*sides[i] = routeSide{Side: side}
		base, err := querylang.Parse("model:"+quoteQueryValue(x.Alias)+" canary.side:"+side, querylang.Options{Scope: querylang.ScopeTraces, Vis: querylang.Everything})
		if err != nil {
			return out, err
		}
		stats, err := m.h.ExplorerStats(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: teams, From: from, To: to, Expr: base})
		if err != nil {
			return out, err
		}
		st := sides[i]
		st.Traces, st.Errors, st.InputTokens, st.OutputTokens, st.CostUSD = stats.Rows, stats.Errors, stats.InputTokens, stats.OutputTokens, stats.CostUSD
		st.P95MS = math.Round(float64(stats.DurationP95US)/100) / 10
		st.CostPerTrace = perTrace(stats.CostUSD, stats.Rows)
		if stats.Rows > 0 {
			v := math.Round(float64(stats.InputTokens+stats.OutputTokens)/float64(stats.Rows)*10) / 10
			st.TokensPer = &v
		}
		for _, set := range []struct {
			expr *querylang.Expr
			dst  *int64
		}{{querylang.And(base, passed, querylang.Not(failed)), &st.Pass}, {querylang.And(base, failed), &st.Fail}} {
			n, err := m.h.ExplorerStats(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: teams, From: from, To: to, Expr: set.expr})
			if err != nil {
				return out, err
			}
			*set.dst = n.Rows
		}
		st.Judged = st.Pass + st.Fail
		st.PassRate = rate(st.Pass, st.Fail)
	}
	if out.Stable.PassRate != nil && out.Canary.PassRate != nil {
		v := math.Round((*out.Canary.PassRate-*out.Stable.PassRate)*100) / 100
		out.Lift = &v
	}
	if a, b := out.Stable.CostPerTrace, out.Canary.CostPerTrace; a != nil && b != nil {
		x, _ := new(big.Rat).SetString(*a)
		y, _ := new(big.Rat).SetString(*b)
		if x != nil && y != nil && x.Sign() > 0 {
			f, _ := new(big.Rat).Quo(new(big.Rat).Sub(y, x), x).Float64()
			v := math.Round(f*10000) / 100
			out.CostLift = &v
		}
	}
	out.Decision, out.Reason = routeDecision(x, out)
	return out, nil
}

// evaluatorTraceSet is the traces with a result of the evaluator with an
// assessment, from both result engines, at most store.MaxTraceIDFilter
// (cut says more matched). Results are read from the window's start to a
// day after its end, as an evaluation term reads them.
func (m *module) evaluatorTraceSet(ctx context.Context, teams []string, evaluator, assessment string, from, to time.Time) (*querylang.Expr, bool, error) {
	ids, err := m.h.EvaluationTraceIDs(ctx, store.EvaluationTraceFilter{Teams: teams, From: from, To: to.Add(24 * time.Hour), EvaluatorID: evaluator, Assessment: assessment})
	if err != nil {
		return nil, false, err
	}
	cut := len(ids) > store.MaxTraceIDFilter
	if cut {
		ids = ids[:store.MaxTraceIDFilter]
	}
	return &querylang.Expr{Kind: querylang.KindTraces, IDs: ids}, cut, nil
}

// routeDecision decides from a readout: collecting until both sides have
// min_samples judged traces, regressed when the canary's pass rate is
// more than max_drop below stable's, holding otherwise. A truncated read
// never regresses.
func routeDecision(x store.RouteExperiment, r routeReadout) (string, string) {
	switch {
	case r.Canaries == nil:
		return routeDecisionNoCanary, "the alias has no canary policy"
	case r.Stable.Judged < int64(x.MinSamples) || r.Canary.Judged < int64(x.MinSamples):
		return routeDecisionCollecting, ""
	case r.Truncated:
		return routeDecisionCollecting, "an evaluation read was cut; shorten the window"
	case r.Lift != nil && -*r.Lift > x.MaxDrop:
		return routeDecisionRegressed, "canary pass rate is more than max_drop below stable"
	}
	return routeDecisionHolding, ""
}

// quoteQueryValue quotes a value for the query language when it needs it.
func quoteQueryValue(v string) string {
	if strings.ContainsAny(v, " \t\"():,\\") || v == "" {
		return `"` + strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), `"`, `\"`) + `"`
	}
	return v
}

// --- the watcher ---

func routeExperimentsOn(c *config.Config) bool {
	return c.Features[routeExperimentsFlag] && c.Features["canary_routing"] && c.Features["evaluators"] && c.Features["span_store"]
}

// watchRouteExperiments judges every running guarded experiment once.
func (m *module) watchRouteExperiments(ctx context.Context, c *config.Config, now time.Time) {
	if !routeExperimentsOn(c) || m.h.Store() == nil {
		return
	}
	lctx, cancel := m.h.BackgroundStoreContext(ctx, 5*time.Second)
	list, err := m.h.Store().RunningRouteExperiments(lctx)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			m.h.Log().WarnContext(ctx, "route_experiments_load_failed", "error", err)
		}
		return
	}
	for _, x := range list {
		if ctx.Err() != nil {
			return
		}
		m.judgeRouteExperiment(ctx, c, x, now)
	}
}

func (m *module) judgeRouteExperiment(ctx context.Context, c *config.Config, x store.RouteExperiment, now time.Time) {
	end := func(status, reason string) {
		wctx, cancel := m.h.BackgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, ended, err := m.h.Store().EndRouteExperiment(store.WithAuditActor(wctx, "system:route_experiment"), x.ID, status, reason, nil, ""); err != nil {
			m.h.Log().WarnContext(ctx, "route_experiment_end_failed", "experiment", x.ID, "error", err)
		} else if ended {
			m.h.Log().InfoContext(ctx, "route_experiment_ended", "experiment", x.ID, "team", x.TeamID, "alias", x.Alias, "status", status, "reason", reason)
		}
	}
	// The team's plan still includes the feature.
	if on, err := m.h.TeamsWithPlanFeature(ctx, c, routeExperimentsFlag, []string{x.TeamID}); err != nil || len(on) != 1 {
		return
	}
	model := routeExperimentModel(c, x.Alias)
	if model == nil || model.Canary == nil {
		end(store.RouteExperimentStopped, "canary_removed")
		return
	}
	if model.Canary.Percent == 0 {
		// Already rolled back (by its error rate, a human or another
		// replica): nothing to watch.
		end(store.RouteExperimentStopped, "canary_at_zero")
		return
	}
	rctx, cancel := m.h.BackgroundStoreContext(ctx, 20*time.Second)
	defer cancel()
	evs, err := m.h.Store().EvaluatorsByID(rctx, []string{x.EvaluatorID})
	if err != nil {
		return
	}
	ev, ok := evs[x.EvaluatorID]
	if !ok || ev.TeamID != x.TeamID {
		end(store.RouteExperimentStopped, "evaluator_removed")
		return
	}
	readout, err := m.readRouteExperiment(rctx, c, x, ev, now)
	if err != nil {
		if ctx.Err() == nil {
			m.h.Log().WarnContext(ctx, "route_experiment_read_failed", "experiment", x.ID, "error", err)
		}
		return
	}
	if readout.Decision != routeDecisionRegressed {
		return
	}
	if !c.Features["canary_auto_rollback"] || !model.Canary.AutoRollback.TrustsEvaluationOf(x.TeamID) {
		// The operator did not opt the alias in for this team: the
		// regression is reported, nothing is changed.
		return
	}
	// The experiment ends with what the rollback really did: rolled_back
	// once stored as a routing version every replica follows, stopped with
	// the reason otherwise.
	m.h.RollBackCanary(c, model, "evaluation_pass_rate", now, func() {
		m.h.Log().InfoContext(ctx, "route_experiment_regressed", "experiment", x.ID, "team", x.TeamID, "alias", x.Alias, "stable_pass_rate", *readout.Stable.PassRate, "canary_pass_rate", *readout.Canary.PassRate)
	}, func(state string) {
		if state == "stored" {
			end(store.RouteExperimentRolledBack, "canary pass rate fell more than max_drop below stable")
			return
		}
		// Not written for every replica (superseded by another change,
		// owned by the GitOps file, failed): the experiment ends stopped
		// with why, so nobody reads it as rolled back.
		m.h.Log().WarnContext(ctx, "route_experiment_rollback_not_written", "experiment", x.ID, "alias", x.Alias, "persisted", state)
		end(store.RouteExperimentStopped, "rollback_not_written:"+state)
	})
}

// --- the API ---

type routeExperimentView struct {
	store.RouteExperiment
	EvaluatorName string        `json:"evaluator_name,omitempty"`
	Readout       *routeReadout `json:"readout,omitempty"`
}

func (m *module) routeExperimentsReady(w http.ResponseWriter, r *http.Request, write bool) (eehooks.EvalScope, bool) {
	c := m.h.Config(r)
	if !routeExperimentsOn(c) {
		m.h.Problem(w, 404, "feature_disabled", "Route experiments (route_experiments) are disabled")
		return eehooks.EvalScope{}, false
	}
	return m.h.EvalReady(w, r, write)
}

// routeScopeTeams is the store scope of a read: nil for a global reader.
func routeScopeTeams(scope eehooks.EvalScope) []string {
	if scope.All {
		return nil
	}
	if scope.Teams == nil {
		return []string{}
	}
	return scope.Teams
}

func (m *module) listRouteExperiments(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.routeExperimentsReady(w, r, false)
	if !ok {
		return
	}
	items, err := m.h.Store().ListRouteExperiments(r.Context(), routeScopeTeams(scope))
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	ids := []string{}
	for _, x := range items {
		ids = append(ids, x.EvaluatorID)
	}
	evs, err := m.h.Store().EvaluatorsByID(r.Context(), ids)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	out := make([]routeExperimentView, 0, len(items))
	for _, x := range items {
		v := routeExperimentView{RouteExperiment: x}
		if ev, ok := evs[x.EvaluatorID]; ok && ev.TeamID == x.TeamID {
			v.EvaluatorName = ev.Name
		}
		out = append(out, v)
	}
	m.h.JSON(w, 200, map[string]any{"data": out, "limits": map[string]any{"per_team": store.MaxRouteExperimentsPerTeam, "min_samples": [2]int{5, 100000}, "max_drop": [2]float64{0.01, 100}, "window_minutes": [2]int{5, 10080}},
		"defaults": map[string]any{"min_samples": defaultRouteExperimentMinSamples, "max_drop": defaultRouteExperimentMaxDrop, "window_minutes": defaultRouteExperimentWindow, "guarded_rollback": false}})
}

func (m *module) getRouteExperiment(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.routeExperimentsReady(w, r, false)
	if !ok {
		return
	}
	x, err := m.h.Store().RouteExperimentByID(r.Context(), r.PathValue("id"), routeScopeTeams(scope))
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	v := routeExperimentView{RouteExperiment: x}
	evs, err := m.h.Store().EvaluatorsByID(r.Context(), []string{x.EvaluatorID})
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	if ev, ok := evs[x.EvaluatorID]; ok && ev.TeamID == x.TeamID {
		v.EvaluatorName = ev.Name
		ctx, cancel := m.h.AdminStoreContext(r.Context(), 20*time.Second)
		defer cancel()
		readout, err := m.readRouteExperiment(ctx, m.h.Config(r), x, ev, time.Now())
		if err != nil {
			m.h.ExplorerFailure(w, r, err)
			return
		}
		v.Readout = &readout
	}
	w.Header().Set("Cache-Control", "private, no-store")
	m.h.JSON(w, 200, v)
}

type routeExperimentInput struct {
	TeamID          string   `json:"team_id"`
	Name            string   `json:"name"`
	Alias           string   `json:"alias"`
	EvaluatorID     string   `json:"evaluator_id"`
	MinSamples      *int     `json:"min_samples"`
	MaxDrop         *float64 `json:"max_drop"`
	WindowMinutes   *int     `json:"window_minutes"`
	GuardedRollback *bool    `json:"guarded_rollback"`
	ExpectedVersion int64    `json:"expected_version"`
}

var routeExperimentFields = map[string]map[string]bool{"team_id": nil, "name": nil, "alias": nil, "evaluator_id": nil, "min_samples": nil, "max_drop": nil, "window_minutes": nil, "guarded_rollback": nil, "expected_version": nil}

// apply validates the input over x (defaults for a new one).
func (m *module) applyRouteExperiment(w http.ResponseWriter, r *http.Request, in routeExperimentInput, x *store.RouteExperiment) bool {
	c := m.h.Config(r)
	if in.Name != "" || x.Name == "" {
		x.Name = strings.TrimSpace(in.Name)
	}
	if in.EvaluatorID != "" {
		x.EvaluatorID = in.EvaluatorID
	}
	if in.MinSamples != nil {
		x.MinSamples = *in.MinSamples
	}
	if in.MaxDrop != nil {
		x.MaxDrop = *in.MaxDrop
	}
	if in.WindowMinutes != nil {
		x.WindowMinutes = *in.WindowMinutes
	}
	if in.GuardedRollback != nil {
		x.GuardedRollback = *in.GuardedRollback
	}
	switch {
	case utf8.RuneCountInString(x.Name) < 1 || utf8.RuneCountInString(x.Name) > 120:
		m.h.Problem(w, 400, "invalid_request", "name must be 1-120 characters")
		return false
	case x.MinSamples < 5 || x.MinSamples > 100000:
		m.h.Problem(w, 400, "invalid_request", "min_samples must be 5-100000")
		return false
	case x.MaxDrop <= 0 || x.MaxDrop > 100 || math.IsNaN(x.MaxDrop):
		m.h.Problem(w, 400, "invalid_request", "max_drop must be more than 0 and at most 100 percentage points")
		return false
	case x.WindowMinutes < 5 || x.WindowMinutes > 10080:
		m.h.Problem(w, 400, "invalid_request", "window_minutes must be 5-10080")
		return false
	case !m.h.ValidEvaluatorID(x.EvaluatorID):
		m.h.Problem(w, 400, "invalid_request", "evaluator_id is required")
		return false
	}
	model := routeExperimentModel(c, x.Alias)
	if model == nil || model.Canary == nil {
		m.h.Problem(w, 400, "invalid_request", "alias must be an enabled model alias with a canary policy")
		return false
	}
	if x.GuardedRollback && (!c.Features["canary_auto_rollback"] || !c.Features["routing_versions"] || !model.Canary.AutoRollback.TrustsEvaluationOf(x.TeamID)) {
		m.h.Problem(w, 400, "rollback_unavailable", "guarded_rollback needs canary_auto_rollback and routing_versions on (so the rollback reaches every replica) and the team in the alias's canary.auto_rollback.evaluation_teams: the operator opts a shared alias in, team by team")
		return false
	}
	// The evaluator is the team's own: its results judge the team's
	// traffic only.
	evs, err := m.h.Store().EvaluatorsByID(r.Context(), []string{x.EvaluatorID})
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return false
	}
	if ev, ok := evs[x.EvaluatorID]; !ok || ev.TeamID != x.TeamID {
		m.h.Problem(w, 400, "invalid_request", "evaluator_id must name an evaluator of the experiment's team")
		return false
	}
	return true
}

func (m *module) createRouteExperiment(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.routeExperimentsReady(w, r, true)
	if !ok {
		return
	}
	var in routeExperimentInput
	if !m.h.DecodeCanonical(w, r, &in, routeExperimentFields) {
		return
	}
	if !m.h.EvalWritableTeam(w, scope, in.TeamID) {
		return
	}
	if len(m.h.ScopeWithFeature(r, []string{in.TeamID}, routeExperimentsFlag)) != 1 {
		m.h.Problem(w, 403, "entitlement_forbidden", "Team and organization plans do not include this feature")
		return
	}
	x := store.RouteExperiment{ID: m.h.NewEvalID("rx"), TeamID: in.TeamID, Alias: in.Alias, MinSamples: defaultRouteExperimentMinSamples, MaxDrop: defaultRouteExperimentMaxDrop, WindowMinutes: defaultRouteExperimentWindow}
	if !m.applyRouteExperiment(w, r, in, &x) {
		return
	}
	out, err := m.h.Store().CreateRouteExperiment(store.WithAuditActor(r.Context(), m.h.ConsoleActor(r)), x, m.h.Config(r).Features["organizations"], m.h.RequestID(r))
	if errors.Is(err, store.ErrRouteExperimentLimit) {
		m.h.Problem(w, 409, "limit_reached", "The team holds the most route experiments it may; delete an ended one")
		return
	}
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 201, routeExperimentView{RouteExperiment: out})
}

func (m *module) updateRouteExperiment(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.routeExperimentsReady(w, r, true)
	if !ok {
		return
	}
	var in routeExperimentInput
	if !m.h.DecodeCanonical(w, r, &in, routeExperimentFields) {
		return
	}
	teams := routeScopeTeams(scope)
	x, err := m.h.Store().RouteExperimentByID(r.Context(), r.PathValue("id"), teams)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	if (in.TeamID != "" && in.TeamID != x.TeamID) || (in.Alias != "" && in.Alias != x.Alias) {
		m.h.Problem(w, 400, "invalid_request", "an experiment keeps its team and alias; create another one")
		return
	}
	if x.Status != store.RouteExperimentRunning {
		m.h.Problem(w, 409, "experiment_ended", "The experiment has ended; create another one")
		return
	}
	if !m.applyRouteExperiment(w, r, in, &x) {
		return
	}
	out, err := m.h.Store().UpdateRouteExperiment(store.WithAuditActor(r.Context(), m.h.ConsoleActor(r)), x, in.ExpectedVersion, teams, m.h.RequestID(r))
	if errors.Is(err, store.ErrConflict) {
		m.h.Problem(w, 409, "version_conflict", "The experiment changed since it was read; read it again")
		return
	}
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 200, routeExperimentView{RouteExperiment: out})
}

func (m *module) stopRouteExperiment(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.routeExperimentsReady(w, r, true)
	if !ok {
		return
	}
	out, ended, err := m.h.Store().EndRouteExperiment(store.WithAuditActor(r.Context(), m.h.ConsoleActor(r)), r.PathValue("id"), store.RouteExperimentStopped, "stopped", routeScopeTeams(scope), m.h.RequestID(r))
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	if !ended {
		m.h.Problem(w, 409, "experiment_ended", "The experiment has already ended")
		return
	}
	m.h.JSON(w, 200, routeExperimentView{RouteExperiment: out})
}

func (m *module) deleteRouteExperiment(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.routeExperimentsReady(w, r, true)
	if !ok {
		return
	}
	if err := m.h.Store().DeleteRouteExperiment(store.WithAuditActor(r.Context(), m.h.ConsoleActor(r)), r.PathValue("id"), routeScopeTeams(scope), m.h.RequestID(r)); err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}
