package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Evaluation monitors (flag evaluation_monitors, tenant).
//
// A monitor belongs to one team and judges, at a fixed step (every), one
// number over a trailing window that is a whole number of steps: an
// evaluator's pass rate, a count of its results, its judge spend, a count
// of spans matching a query, or an evaluator's health. The steps start at
// whole multiples of every since the Unix epoch, so a judgement at step T
// reads exactly the window [T-window, T), the backtest replays the same
// steps from the same per-step counts, and the two agree.
//
// Each judgement runs under a lease in gateway_monitor_states (one
// replica at a time), records a transition when the state changes, and in
// the same transaction queues evaluation_monitor_alert or
// evaluation_monitor_recovered for the monitor's own channels, through the
// outbox every other alert uses (signature, retries, history). With
// alert_rules on, a monitor in warn or alert also holds an alert on the
// Alerts screen (Server.RaiseAlertSignal).
//
// Isolation: every read is bound to the monitor's team and, of its
// recorded rows, to the team's current organization; a channel receives a
// monitor's events only when it is open to that team (rule_teams, or
// rule_organizations with the team's organization).

const (
	monitorLease          = 2 * time.Minute
	monitorReadTimeout    = 15 * time.Second
	monitorsPerTick       = 100
	monitorsPerTeamTick   = 20
	monitorSettle         = 5 * time.Second
	monitorHistoryKeep    = 90 * 24 * time.Hour
	monitorMaintenance    = time.Hour
	monitorAlertSource    = "evaluation_monitor"
	monitorErrorRetry     = time.Minute
	monitorBacktestPoints = 2016
)

// traceLatencyMonitorsFlag turns the trace_latency monitor type on.
const traceLatencyMonitorsFlag = "trace_latency_monitors"

// monitorEngine is the scheduler's in-memory side.
type monitorEngine struct {
	// kick asks the worker to look for due monitors now.
	kick        chan struct{}
	mu          sync.Mutex
	maintained  time.Time
	evaluations map[string]uint64
	transitions map[string]uint64
}

func newMonitorEngine() *monitorEngine {
	return &monitorEngine{kick: make(chan struct{}, 1), evaluations: map[string]uint64{}, transitions: map[string]uint64{}}
}

func (e *monitorEngine) count(family map[string]uint64, key string) {
	e.mu.Lock()
	family[key]++
	e.mu.Unlock()
}

// writeMonitorMetrics renders the scheduler's two counters. Monitor, team
// and organization IDs are never labels.
func (s *Server) writeMonitorMetrics(w io.Writer, c *config.Config) {
	if s.monitors == nil || !evaltypes.MonitorsOn(c) {
		return
	}
	e := s.monitors
	e.mu.Lock()
	defer e.mu.Unlock()
	fmt.Fprintln(w, "# HELP gateway_evaluation_monitor_evaluations_total Judgements of evaluation monitors by type and outcome: ok, warn, alert, no_data, error or lost_lease.")
	fmt.Fprintln(w, "# TYPE gateway_evaluation_monitor_evaluations_total counter")
	keys := make([]string, 0, len(e.evaluations))
	for k := range e.evaluations {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := strings.Split(k, "\x00")
		fmt.Fprintf(w, "gateway_evaluation_monitor_evaluations_total{type=%q,outcome=%q} %d\n", p[0], p[1], e.evaluations[k])
	}
	fmt.Fprintln(w, "# HELP gateway_evaluation_monitor_transitions_total Recorded transitions of evaluation monitors by type and kind: alert, warn, recovered or renotify.")
	fmt.Fprintln(w, "# TYPE gateway_evaluation_monitor_transitions_total counter")
	keys = keys[:0]
	for k := range e.transitions {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := strings.Split(k, "\x00")
		fmt.Fprintf(w, "gateway_evaluation_monitor_transitions_total{type=%q,kind=%q} %d\n", p[0], p[1], e.transitions[k])
	}
}

// effectiveMonitor is a monitor of either source; Stored is nil for YAML.
type effectiveMonitor struct {
	config.Monitor
	Stored *store.StoredMonitor
}

// effectiveMonitors lists the YAML monitors and the stored ones inside v.
// A stored monitor never shadows a YAML one: IDs of stored monitors are
// assigned by the gateway (mon_...), and a YAML ID that takes that form
// wins, as configuration does everywhere.
func (s *Server) effectiveMonitors(ctx context.Context, c *config.Config, v store.MonitorVisibility) ([]effectiveMonitor, error) {
	out := []effectiveMonitor{}
	seen := map[string]bool{}
	for _, m := range c.Evaluation.Monitors.Items {
		if !v.Allows(m.TeamID) {
			continue
		}
		m.Source = "yaml"
		seen[m.ID] = true
		out = append(out, effectiveMonitor{Monitor: m})
	}
	stored, err := s.store.ListMonitors(ctx, v)
	if err != nil {
		return nil, err
	}
	for i := range stored {
		if !seen[stored[i].ID] {
			out = append(out, effectiveMonitor{Monitor: stored[i].Monitor, Stored: &stored[i]})
		}
	}
	return out, nil
}

// teamsWithPlanFeature keeps the teams whose plan includes a tenant flag
// (every team without feature_plan_entitlements).
func (s *Server) teamsWithPlanFeature(ctx context.Context, c *config.Config, flag string, teams []string) ([]string, error) {
	if !c.Features[flag] || !keyPolicyLicenseAvailable(c, flag) {
		return []string{}, nil
	}
	if !c.Features["feature_plan_entitlements"] || len(teams) == 0 {
		return teams, nil
	}
	reader, ok := s.identityRepository().(corekit.ScopedFeatureReader)
	if !ok {
		return nil, errors.New("feature entitlement storage unavailable")
	}
	rights, err := reader.TeamFeatureAccess(ctx, c.EntitlementPolicy(), teams)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, team := range teams {
		if corekit.ContainsString(rights[team], flag) {
			out = append(out, team)
		}
	}
	return out, nil
}

// teamMonitorsOn reports whether a team's monitors run: the flag, the
// licence and the team's plan (monitors read evaluation results, so that
// right too). A failed lookup is "off" for this tick.
func (s *Server) teamMonitorsOn(ctx context.Context, c *config.Config, team string) bool {
	if !evaltypes.MonitorsOn(c) {
		return false
	}
	teams, err := s.teamsWithPlanFeature(ctx, c, evaltypes.EvaluationMonitorsFlag, []string{team})
	if err != nil || len(teams) != 1 {
		return false
	}
	on, err := s.teamResultsOn(ctx, team)
	return err == nil && on
}

// monitorChannels returns the channels of a monitor that may receive an
// event now: delivery on, the channel enabled, subscribed to the event and
// open to the monitor's team.
func monitorChannels(c *config.Config, m config.Monitor, organization, event string) []string {
	out := []string{}
	if !c.Features["alert_channels"] {
		return out
	}
	for _, id := range m.Channels {
		for _, ch := range c.Alerting.Channels {
			if ch.ID == id && slices.Contains(ch.Events, event) && config.MonitorChannelOpen(ch, m.TeamID, organization, true) {
				out = append(out, id)
			}
		}
	}
	return out
}

// StartMonitors runs the monitor scheduler. Every replica runs it;
// judgements are leased per monitor.
func (s *Server) StartMonitors(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartMonitors")
		defer close(done)
		for {
			if ctx.Err() != nil {
				return
			}
			tick := config.DefaultMonitorTick
			if !s.Panicked() {
				c := s.config.Load()
				tick = c.Evaluation.Monitors.AppliedTick()
				s.runMonitors(ctx, c)
			}
			// timeout-policy:local the scheduler's tick between runs, not a bound on any step
			timer := time.NewTimer(tick)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.monitors.kick:
				timer.Stop()
			case <-timer.C:
			}
		}
	}()
	return done
}

func (s *Server) kickMonitors() {
	select {
	case s.monitors.kick <- struct{}{}:
	default:
	}
}

// runMonitors is one tick: judge what is due, the longest overdue first,
// each team a bounded share, within the tick's own duration.
func (s *Server) runMonitors(ctx context.Context, c *config.Config) {
	if !evaltypes.MonitorsOn(c) || s.store == nil {
		return
	}
	lctx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	monitors, err := s.effectiveMonitors(lctx, c, store.MonitorVisibility{All: true})
	var states map[string]store.MonitorState
	if err == nil {
		ids := make([]string, 0, len(monitors))
		for _, m := range monitors {
			ids = append(ids, m.ID)
		}
		states, err = s.store.MonitorStates(lctx, ids)
	}
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "evaluation_monitors_load_failed", "error", err)
		}
		return
	}
	now := time.Now()
	due := []effectiveMonitor{}
	for _, m := range monitors {
		if m.Disabled || m.Validate() != nil {
			// A paused monitor that was in warning or alert is closed:
			// nothing would ever judge it back to ok.
			if st, ok := states[m.ID]; ok && st.State != config.MonitorStateOK && m.Validate() == nil {
				s.closeMonitor(ctx, c, m.Monitor, "paused")
			}
			continue
		}
		if st, ok := states[m.ID]; !ok || st.NextDueAt == nil || !st.NextDueAt.After(now.Add(time.Second)) {
			due = append(due, m)
		}
	}
	sort.SliceStable(due, func(i, j int) bool {
		a, b := states[due[i].ID].NextDueAt, states[due[j].ID].NextDueAt
		if a == nil || b == nil {
			return a == nil && b != nil
		}
		return a.Before(*b)
	})
	judged, perTeam, budget := 0, map[string]int{}, c.Evaluation.Monitors.AppliedTick()
	for _, m := range due {
		if ctx.Err() != nil || judged >= monitorsPerTick || time.Since(now) > budget {
			break
		}
		if perTeam[m.TeamID] >= monitorsPerTeamTick {
			continue
		}
		perTeam[m.TeamID]++
		if s.judgeMonitor(ctx, c, m.Monitor) {
			judged++
		}
	}
	e := s.monitors
	e.mu.Lock()
	maintain := time.Since(e.maintained) >= monitorMaintenance
	if maintain {
		e.maintained = time.Now()
	}
	e.mu.Unlock()
	if maintain {
		keep := []string{}
		for _, m := range c.Evaluation.Monitors.Items {
			keep = append(keep, m.ID)
		}
		mctx, cancel := s.backgroundStoreContext(ctx, 10*time.Second)
		removed, err := s.store.PruneMonitors(mctx, keep, monitorHistoryKeep)
		if err != nil && ctx.Err() == nil {
			s.log.WarnContext(ctx, "evaluation_monitors_prune_failed", "error", err)
		}
		// A monitor removed from the configuration leaves no alert open.
		for _, id := range removed {
			if err := s.ResolveAlertSignal(mctx, AlertSignal{Source: monitorAlertSource, MonitorID: id}, nil); err != nil && !errors.Is(err, ErrAlertRulesDisabled) {
				s.log.WarnContext(ctx, "evaluation_monitor_signal_failed", "monitor_id", id, "error", err)
			}
		}
		cancel()
	}
}

// monitorStep is the start of the step that holds t: a whole multiple of
// every since the Unix epoch.
func monitorStep(t time.Time, every time.Duration) time.Time {
	sec, step := t.Unix(), int64(every/time.Second)
	return time.Unix(sec-sec%step, 0).UTC()
}

// monitorCounts are the additive figures of one step, whatever the type:
// pass and fail for a pass rate, n for a count, usd for the judge spend,
// ok and errors for the health replay.
type monitorCounts struct {
	pass, fail, n, ok, errors int64
	usd                       *big.Rat
	// durationUS sums the durations of the n traces of a trace_latency
	// monitor.
	durationUS int64
}

func (a *monitorCounts) add(b monitorCounts) {
	a.pass, a.fail, a.n, a.ok, a.errors = a.pass+b.pass, a.fail+b.fail, a.n+b.n, a.ok+b.ok, a.errors+b.errors
	a.durationUS += b.durationUS
	if b.usd != nil {
		if a.usd == nil {
			a.usd = new(big.Rat)
		}
		a.usd.Add(a.usd, b.usd)
	}
}

// monitorJudgement is the number a window gives and what it means.
type monitorJudgement struct {
	// Value is nil when the window says nothing (no result for a rate).
	Value *float64
	// Count is how many results (or spans) the value stands on.
	Count  int64
	NoData bool
	State  string
}

// monitorValue turns a window's counts into the monitor's number.
func monitorValue(m config.AppliedMonitor, w monitorCounts) (*float64, int64) {
	switch m.Type {
	case config.MonitorPassRate:
		n := w.pass + w.fail
		if n == 0 {
			return nil, 0
		}
		v := float64(w.pass) / float64(n)
		return &v, n
	case config.MonitorJudgeCost:
		v := 0.0
		if w.usd != nil {
			v, _ = w.usd.Float64()
		}
		return &v, w.n
	case config.MonitorHealth:
		// The degraded rule of evaluator_health.go over the window.
		v := 0.0
		if judged := w.ok + w.errors; judged > 0 && w.errors > 0 && float64(w.errors)/float64(judged) >= evaltypes.EvaluatorDegradedRate {
			v = 1
		}
		return &v, w.ok + w.errors
	case config.MonitorTraceLatency:
		if eehooks.TraceLatencyValue == nil {
			return nil, 0
		}
		return eehooks.TraceLatencyValue(w.durationUS, w.n), w.n
	}
	v := float64(w.n)
	return &v, w.n
}

// monitorJudge is the state a value puts a monitor in, from the state it
// was in: the one rule the scheduler and the backtest both apply.
func monitorJudge(m config.AppliedMonitor, previous string, value *float64, count int64) monitorJudgement {
	j := monitorJudgement{Value: value, Count: count, State: config.MonitorStateOK}
	if value == nil || (m.Type == config.MonitorPassRate || m.Type == config.MonitorTraceLatency) && count < int64(m.MinCount) {
		j.NoData = true
		switch m.NoData {
		case config.MonitorNoDataOK:
		case config.MonitorNoDataAlert:
			j.State = config.MonitorStateAlert
		default:
			if j.State = previous; j.State == "" {
				j.State = config.MonitorStateOK
			}
		}
		return j
	}
	switch {
	case compareAlert(*value, m.Comparison, m.Threshold):
		j.State = config.MonitorStateAlert
	case m.WarningThreshold != nil && compareAlert(*value, m.Comparison, *m.WarningThreshold):
		j.State = config.MonitorStateWarn
	}
	return j
}

// evaluationGroups runs an evaluation query on both engines and adds the
// groups: each result lives in exactly one of them.
func (s *Server) evaluationGroups(ctx context.Context, q store.EvaluationQuery) ([]store.EvaluationGroup, string, error) {
	rows, err := s.store.EvaluationQuery(ctx, q)
	if err != nil || !s.resultsInAnalyticsStore() {
		return rows, "database", err
	}
	ch, err := s.resultSinkFor(ctx, q.ScopeTeams)
	if err != nil {
		return nil, "analytics_store", err
	}
	// Request fields (model, route, ...) come from the copy of the request
	// log; while no purpose keeps that copy (analytics_store_usage off) it
	// is absent or stale, so the judged requests' rows are read from the
	// request log itself and sent with the query: the same answer.
	var usage clickhousestore.UsageRows
	if !analyticsCopyWanted(s.config.Load()) && clickhousestore.UsesUsage(q) {
		usage = s.store.UsageRowsForRequests
	}
	more, err := ch.EvaluationQueryWith(ctx, q, usage)
	if err != nil {
		var fallback *clickhousestore.UsageFallbackError
		if errors.Is(err, clickhousestore.ErrEvaluationDimension) || errors.Is(err, store.ErrConflict) || errors.Is(err, clickhousestore.ErrUsageFallbackTooLarge) || errors.Is(err, context.DeadlineExceeded) {
			return nil, "analytics_store", err
		}
		if errors.As(err, &fallback) {
			// The request log read failed: the database's failure.
			return nil, "database", err
		}
		return nil, "analytics_store", &copyReadError{Err: err}
	}
	index := map[string]int{}
	key := func(g store.EvaluationGroup) string {
		return strconv.FormatInt(g.Bucket.UnixMicro(), 10) + "\x00" + strings.Join(g.Keys, "\x00")
	}
	for i, g := range rows {
		index[key(g)] = i
	}
	for _, g := range more {
		i, ok := index[key(g)]
		if !ok {
			index[key(g)] = len(rows)
			rows = append(rows, g)
			continue
		}
		a := &rows[i]
		a.Results, a.Pass, a.Fail, a.Feedback, a.Scored, a.ScoreSum = a.Results+g.Results, a.Pass+g.Pass, a.Fail+g.Fail, a.Feedback+g.Feedback, a.Scored+g.Scored, a.ScoreSum+g.ScoreSum
		a.Errors, a.Skipped, a.JudgeCostIncomplete = a.Errors+g.Errors, a.Skipped+g.Skipped, a.JudgeCostIncomplete+g.JudgeCostIncomplete
		a.JudgeCostUSD = addDecimal(a.JudgeCostUSD, g.JudgeCostUSD)
	}
	return rows, "database+analytics_store", nil
}

// addDecimal adds two decimal amounts exactly; an unreadable one is zero.
func addDecimal(a, b string) string {
	x, ok := new(big.Rat).SetString(a)
	if !ok {
		x = new(big.Rat)
	}
	y, ok := new(big.Rat).SetString(b)
	if !ok {
		y = new(big.Rat)
	}
	out := x.Add(x, y).FloatString(12)
	if strings.Contains(out, ".") {
		out = strings.TrimRight(strings.TrimRight(out, "0"), ".")
	}
	return out
}

var (
	errMonitorQueryDisabled  = errors.New("the monitor has a query and trace_query is off")
	errMonitorQueryTruncated = errors.New("a term of the monitor's query matches more traces than one query holds")
	errMonitorEvaluator      = errors.New("the monitor's evaluator does not exist")
	errMonitorLatencyOff     = eehooks.ErrTraceLatencyOff
)

// monitorErrorClass is the bounded class a failed judgement records.
func monitorErrorClass(err error) string {
	var unavailable *copyReadError
	switch {
	case errors.Is(err, errMonitorQueryDisabled):
		return "query_disabled"
	case errors.Is(err, errAlertSpanStore):
		return "span_store_off"
	case errors.Is(err, errMonitorQueryTruncated):
		return "query_truncated"
	case errors.Is(err, errMonitorEvaluator):
		return "evaluator_missing"
	case errors.Is(err, errMonitorLatencyOff):
		return "latency_disabled"
	case errors.As(err, &unavailable):
		return "analytics_store_unavailable"
	case errors.Is(err, context.DeadlineExceeded) || corekit.IsStatementTimeout(err):
		return "timeout"
	}
	var qe *querylang.Error
	if errors.As(err, &qe) {
		return "invalid_query"
	}
	return "read_failed"
}

// monitorTraceSteps counts the traces of the monitor's team that match a
// traces-scope query, per step from the Unix epoch; the team scope applies
// the organization rule of recorded data, as every explorer read does.
func (s *Server) monitorTraceSteps(ctx context.Context, c *config.Config, e *querylang.Expr, teams []string, from, to time.Time, step int64) (map[int64]monitorCounts, string, error) {
	if !c.Features["span_store"] {
		return nil, "", errAlertSpanStore
	}
	readStore := "database"
	if s.base.Spans.AnalyticsStoreEngine() {
		readStore = "analytics_store"
	}
	cctx, cancel := s.backgroundStoreContext(ctx, monitorReadTimeout)
	defer cancel()
	buckets, err := s.explorerHistogram(cctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: teams, From: from, To: to, Expr: e, StepSeconds: step})
	if err != nil {
		return nil, readStore, err
	}
	out := map[int64]monitorCounts{}
	for _, b := range buckets {
		out[b.At.Unix()] = monitorCounts{n: b.OK + b.Errors, durationUS: b.DurationUS}
	}
	return out, readStore, nil
}

// monitorSteps reads the per-step counts of a monitor over [from, to),
// both whole steps: the one read the scheduler and the backtest share.
// Steps without rows are absent from the map.
func (s *Server) monitorSteps(ctx context.Context, c *config.Config, m config.AppliedMonitor, from, to time.Time) (map[int64]monitorCounts, string, error) {
	out := map[int64]monitorCounts{}
	step := int64(m.EveryD / time.Second)
	teams := []string{m.TeamID}
	if m.Type == config.MonitorTraceLatency {
		// The average duration of the matching traces
		// (trace_latency_monitors): the Enterprise module's read
		// (ee/latencymonitors).
		if eehooks.TraceLatencySteps == nil {
			return nil, "", errMonitorLatencyOff
		}
		steps, readStore, err := eehooks.TraceLatencySteps(serverHost{s}, ctx, c, m, from, to)
		if err != nil {
			return nil, readStore, err
		}
		for at, st := range steps {
			out[at] = monitorCounts{n: st.Traces, durationUS: st.DurationUS}
		}
		return out, readStore, nil
	}
	if m.Type == config.MonitorSpanQuery {
		if !c.Features[corekit.TraceQueryFlag] {
			return nil, "", errMonitorQueryDisabled
		}
		e, scope, err := m.ParseCountingQuery()
		if err != nil {
			return nil, "", err
		}
		resolved, res, err := s.resolveQuery(ctx, scope, e, queryReader{teams: teams, resultTeams: teams}, from, to)
		if err != nil {
			return nil, "", err
		}
		if res.SpanTruncated || res.EvaluationTruncated {
			return nil, "", errMonitorQueryTruncated
		}
		if scope == querylang.ScopeTraces {
			// Traces matching the query, by the trace aggregates of their
			// summaries, counted at the step a trace
			// started in, from the span engine the explorer reads.
			return s.monitorTraceSteps(ctx, c, resolved, teams, from, to, step)
		}
		current, err := s.store.CurrentOrganizations(ctx, teams)
		if err != nil {
			return nil, "", err
		}
		buckets := int(to.Sub(from) / m.EveryD)
		rows, readStore, err := s.alertScan(ctx, c, store.AlertScan{Signal: config.AlertSignalSpans, From: from, To: to, Query: resolved, Teams: teams, Current: current, Metric: "count", BucketSeconds: step, MaxBuckets: max(buckets, 1), Limit: max(buckets, 1), Timeout: max(monitorReadTimeout, s.backgroundBound())})
		if err != nil {
			return nil, readStore, err
		}
		for _, r := range rows {
			at := from.Unix() + r.Bucket*step
			out[at] = monitorCounts{n: r.Rows}
		}
		return out, readStore, nil
	}
	q := store.EvaluationQuery{From: from, To: to, StepSeconds: step, ScopeTeams: teams, Filters: map[string][]string{}, Limit: store.EvaluationQueryMaxGroups, Timeout: max(monitorReadTimeout, s.backgroundBound())}
	if m.EvaluatorID != "" {
		q.Filters["evaluator_id"] = []string{m.EvaluatorID}
	} else {
		q.Filters["evaluation"] = []string{m.Evaluation}
	}
	switch m.Type {
	case config.MonitorCount:
		if m.Assessment != "any" {
			q.Filters["assessment"] = []string{m.Assessment}
		}
		if m.Value != "" {
			q.Filters["evaluation_value"] = []string{m.Value}
		}
	case config.MonitorHealth:
		// Health counts every run of the evaluator, experiments included.
		q.Experiments = true
	}
	if m.Query != "" && m.Type != config.MonitorHealth {
		e, err := config.ParseMonitorQuery(m.Type, m.Query)
		if err != nil {
			return nil, "", err
		}
		q.Population = e
	}
	groups, readStore, err := s.evaluationGroups(ctx, q)
	if err != nil {
		return nil, readStore, err
	}
	for _, g := range groups {
		usd, _ := new(big.Rat).SetString(g.JudgeCostUSD)
		out[g.Bucket.Unix()] = monitorCounts{pass: g.Pass, fail: g.Fail, n: g.Results, ok: g.Results, errors: g.Errors, usd: usd}
	}
	return out, readStore, nil
}

// monitorWindow sums the steps of the window that ends at step at.
func monitorWindow(m config.AppliedMonitor, steps map[int64]monitorCounts, at time.Time) monitorCounts {
	var w monitorCounts
	step := int64(m.EveryD / time.Second)
	for t := at.Add(-m.WindowD).Unix(); t < at.Unix(); t += step {
		if c, ok := steps[t]; ok {
			w.add(c)
		}
	}
	return w
}

// monitorNow reads the monitor's number for the window ending at step at.
// An evaluator_health monitor reads the evaluator's health as the
// Evaluators screen shows it (blocked included), as of now.
func (s *Server) monitorNow(ctx context.Context, c *config.Config, m config.AppliedMonitor, at time.Time) (*float64, int64, string, error) {
	if m.Type == config.MonitorHealth {
		evs, err := s.store.EvaluatorsByID(ctx, []string{m.EvaluatorID})
		if err != nil {
			return nil, 0, "", err
		}
		ev, ok := evs[m.EvaluatorID]
		if !ok || ev.TeamID != m.TeamID {
			return nil, 0, "", errMonitorEvaluator
		}
		health, err := s.evaluatorsHealth(ctx, false, []string{m.TeamID}, []store.EvalEvaluator{ev}, false)
		if err != nil {
			return nil, 0, "", err
		}
		h := health[ev.ID]
		v := map[string]float64{"degraded": 1, "blocked": 2}[h.State]
		return &v, h.Results + h.Errors, "database", nil
	}
	steps, readStore, err := s.monitorSteps(ctx, c, m, at.Add(-m.WindowD), at)
	if err != nil {
		return nil, 0, readStore, err
	}
	value, count := monitorValue(m, monitorWindow(m, steps, at))
	return value, count, readStore, nil
}

// monitorNotice is the typed body of a monitor's channel event: what the
// webhook receives under "monitor", what Slack, Teams, email and
// PagerDuty summarize, and what a transition keeps.
type monitorNotice struct {
	TransitionID string `json:"transition_id,omitempty"`
	MonitorID    string `json:"monitor_id"`
	Name         string `json:"name"`
	TeamID       string `json:"team_id"`
	Type         string `json:"type"`
	// Kind is alert, warn, recovered, renotify or test.
	Kind     string `json:"kind"`
	State    string `json:"state"`
	Previous string `json:"previous_state"`
	Severity string `json:"severity"`
	// What the monitor reads.
	Evaluation  string `json:"evaluation,omitempty"`
	EvaluatorID string `json:"evaluator_id,omitempty"`
	Assessment  string `json:"assessment,omitempty"`
	Label       string `json:"label,omitempty"`
	Query       string `json:"query,omitempty"`
	// The judgement: numbers are numbers.
	Comparison       string    `json:"comparison"`
	Threshold        float64   `json:"threshold"`
	WarningThreshold *float64  `json:"warning_threshold,omitempty"`
	Value            *float64  `json:"value"`
	Count            int64     `json:"count"`
	MinCount         int       `json:"min_count"`
	NoData           bool      `json:"no_data"`
	WindowSeconds    int64     `json:"window_seconds"`
	EverySeconds     int64     `json:"every_seconds"`
	WindowFrom       time.Time `json:"window_from"`
	WindowTo         time.Time `json:"window_to"`
	At               time.Time `json:"at"`
	// Link opens what the monitor judged in the console, with TracesQuery
	// and the window applied.
	Link        string `json:"link"`
	TracesQuery string `json:"traces_query,omitempty"`
}

var monitorPlainName = func(v string) bool {
	if v == "" || v == "any" {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// monitorTracesQuery is the query that lists what a monitor judged: the
// monitor's own query for span_query, the evaluator's failing (or
// counted) results otherwise. A name the query language cannot write
// falls back to every trace with a failed result.
func monitorTracesQuery(m config.AppliedMonitor, name string) (query, scope string) {
	if m.Type == config.MonitorTraceLatency {
		// The slowest of the watched traces come first on the link.
		return m.Query, "traces"
	}
	if m.Type == config.MonitorSpanQuery {
		if m.MonitorCountScope() == querylang.ScopeTraces {
			return m.Query, "traces"
		}
		return m.Query, "spans"
	}
	if !monitorPlainName(name) {
		return "trace.failed_evaluations>=1", "traces"
	}
	term := "evaluation." + name + ".assessment:fail"
	switch {
	case m.Type == config.MonitorJudgeCost || m.Type == config.MonitorHealth:
		term = "evaluation." + name + ":*"
	case m.Type == config.MonitorCount && m.Value != "" && monitorPlainName(m.Value):
		term = "evaluation." + name + ".value:" + m.Value
	case m.Type == config.MonitorCount && m.Assessment == "any":
		term = "evaluation." + name + ":*"
	case m.Type == config.MonitorCount:
		term = "evaluation." + name + ".assessment:" + m.Assessment
	}
	if m.Query != "" {
		// The narrowing may name a span field (key) that a trace does not
		// have: the link then lists the matching spans.
		return term + " " + m.Query, "spans"
	}
	return term, "traces"
}

// monitorLink is the console address of what a monitor judged in a
// window: the Traces screen with the query and the window applied, under
// evaluation.monitors.console_url (the console path alone without it).
func monitorLink(c *config.Config, query, scope string, from, to time.Time) string {
	p := url.Values{}
	if scope == "spans" {
		p.Set("scope", "spans")
	} else {
		p.Set("lens", "evaluations")
	}
	p.Set("q", query)
	p.Set("from", from.UTC().Format(time.RFC3339))
	p.Set("to", to.UTC().Format(time.RFC3339))
	return strings.TrimRight(c.Evaluation.Monitors.ConsoleURL, "/") + "/ui/#/traces?" + p.Encode()
}

// monitorNoticeOf builds the notice of a judgement.
func (s *Server) monitorNoticeOf(ctx context.Context, c *config.Config, m config.AppliedMonitor, kind, previous string, j monitorJudgement, at time.Time) monitorNotice {
	name := m.Evaluation
	if m.EvaluatorID != "" {
		// The evaluator's name of now: a monitor follows a rename.
		if evs, err := s.store.EvaluatorsByID(ctx, []string{m.EvaluatorID}); err == nil {
			if ev, ok := evs[m.EvaluatorID]; ok && ev.TeamID == m.TeamID {
				name = ev.Name
			}
		}
	}
	severity := m.Severity
	if j.State == config.MonitorStateWarn {
		severity = "warning"
	}
	if j.State == config.MonitorStateOK {
		severity = "info"
	}
	from := at.Add(-m.WindowD)
	query, scope := monitorTracesQuery(m, name)
	return monitorNotice{MonitorID: m.ID, Name: m.Name, TeamID: m.TeamID, Type: m.Type, Kind: kind, State: j.State, Previous: previous, Severity: severity,
		Evaluation: name, EvaluatorID: m.EvaluatorID, Assessment: m.Assessment, Label: m.Value, Query: m.Query, Comparison: m.Comparison, Threshold: m.Threshold, WarningThreshold: m.WarningThreshold,
		Value: j.Value, Count: j.Count, MinCount: m.MinCount, NoData: j.NoData, WindowSeconds: int64(m.WindowD / time.Second), EverySeconds: int64(m.EveryD / time.Second), WindowFrom: from, WindowTo: at, At: at,
		Link: monitorLink(c, query, scope, from, at), TracesQuery: query}
}

// monitorNumber prints a monitor's value for a sentence.
func monitorNumber(kind string, v *float64) string {
	if v == nil {
		return "no data"
	}
	switch kind {
	case config.MonitorPassRate:
		return strconv.FormatFloat(*v*100, 'f', 1, 64) + "%"
	case config.MonitorJudgeCost:
		return "$" + strconv.FormatFloat(*v, 'f', -1, 64)
	case config.MonitorHealth:
		return []string{"ok", "degraded", "blocked"}[min(max(int(*v), 0), 2)]
	case config.MonitorTraceLatency:
		return strconv.FormatFloat(*v, 'f', -1, 64) + " ms"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

// monitorSubject says what a monitor measures, for a sentence.
func monitorSubject(n monitorNotice) string {
	switch n.Type {
	case config.MonitorPassRate:
		return "pass rate of " + n.Evaluation
	case config.MonitorCount:
		what := n.Assessment + " results"
		if n.Assessment == "any" {
			what = "results"
		}
		if n.Label != "" {
			what = strconv.Quote(n.Label) + " results"
		}
		return what + " of " + n.Evaluation
	case config.MonitorJudgeCost:
		return "judge spend of " + n.Evaluation
	case config.MonitorHealth:
		return "health of " + n.Evaluation
	case config.MonitorTraceLatency:
		if n.Query == "" {
			return "average trace latency"
		}
		return "average latency of traces matching " + strconv.Quote(n.Query)
	}
	return "spans matching " + strconv.Quote(n.Query)
}

var monitorComparisonText = map[string]string{"lt": "<", "lte": "<=", "gt": ">", "gte": ">="}

// monitorText is the one-line message of a notice.
func monitorText(product string, n monitorNotice) string {
	window := corekit.ShortDuration(time.Duration(n.WindowSeconds) * time.Second)
	measured := fmt.Sprintf("%s is %s over %s (%d counted)", monitorSubject(n), monitorNumber(n.Type, n.Value), window, n.Count)
	threshold := n.Threshold
	if n.State == config.MonitorStateWarn && n.WarningThreshold != nil {
		threshold = *n.WarningThreshold
	}
	rule := fmt.Sprintf("%s %s", monitorComparisonText[n.Comparison], monitorNumber(n.Type, &threshold))
	if n.Type == config.MonitorHealth {
		rule = "alerts from " + map[bool]string{true: "blocked", false: "degraded"}[n.Threshold >= 2]
	}
	head := fmt.Sprintf("%s: monitor %s (team %s)", product, n.Name, n.TeamID)
	switch n.Kind {
	case "recovered":
		return fmt.Sprintf("%s recovered: %s; the rule is %s. %s", head, measured, rule, n.Link)
	case "test":
		return fmt.Sprintf("%s: test notification. A real one reads: %s; the rule is %s. %s", head, measured, rule, n.Link)
	case "renotify":
		return fmt.Sprintf("%s is still in %s: %s; the rule is %s. %s", head, n.State, measured, rule, n.Link)
	}
	return fmt.Sprintf("%s is in %s [%s]: %s; the rule is %s. %s", head, n.State, n.Severity, measured, rule, n.Link)
}

// judgeMonitor judges one due monitor under its lease. It reports whether
// a judgement ran (false: not due, or another replica holds it).
func (s *Server) judgeMonitor(ctx context.Context, c *config.Config, monitor config.Monitor) bool {
	m := monitor.Applied()
	token := corekit.RandomHex(16)
	cctx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	now, prev, err := s.store.ClaimMonitor(cctx, m.ID, m.TeamID, token, monitorLease)
	cancel()
	if err != nil {
		if !errors.Is(err, store.ErrMonitorNotDue) && ctx.Err() == nil {
			s.log.WarnContext(ctx, "evaluation_monitor_claim_failed", "monitor_id", m.ID, "error", err)
		}
		return false
	}
	started := time.Now()
	at := monitorStep(now, m.EveryD)
	rctx, cancel := s.backgroundStoreContext(ctx, monitorReadTimeout+5*time.Second)
	defer cancel()
	organization, orgErr := s.store.TeamOrganization(rctx, m.TeamID)
	// What the monitor saw while its team was in another organization, or
	// what another team's monitor of the same ID saw, is not continued:
	// the judgement starts afresh, and the alert it held is closed.
	moved := orgErr == nil && prev.StepAt != nil && (prev.Organization != organization || prev.Team != m.TeamID)
	if moved && prev.State != config.MonitorStateOK {
		if err := s.ResolveAlertSignal(rctx, AlertSignal{Source: monitorAlertSource, MonitorID: m.ID}, nil); err != nil && !errors.Is(err, ErrAlertRulesDisabled) {
			s.log.WarnContext(ctx, "evaluation_monitor_signal_failed", "monitor_id", m.ID, "team", m.TeamID, "error", err)
		}
	}
	if moved || prev.State == "" {
		prev.State, prev.StateSince, prev.NotifiedAt, prev.NoData, prev.Value, prev.Count, prev.Notifications = config.MonitorStateOK, nil, nil, false, nil, 0, 0
	}
	step := store.MonitorStep{Team: m.TeamID, Organization: organization, State: prev.State, NoData: prev.NoData, Value: prev.Value, Count: prev.Count, StepAt: at, NextDue: at.Add(m.EveryD + monitorSettle)}
	if prev.StateSince != nil {
		step.StateSince = *prev.StateSince
	} else {
		step.StateSince = now
	}
	// finish records the judgement; it reports whether it was stored (a
	// lost lease or a failed write stores nothing, and nothing follows).
	finish := func(outcome string) bool {
		step.Duration = time.Since(started)
		fctx, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		recorded, err := s.store.FinishMonitor(fctx, m.ID, token, step)
		if err != nil {
			outcome = "lost_lease"
			if !errors.Is(err, store.ErrConflict) {
				outcome = "error"
				s.log.WarnContext(ctx, "evaluation_monitor_finish_failed", "monitor_id", m.ID, "team", m.TeamID, "error", err)
			}
			s.monitors.count(s.monitors.evaluations, m.Type+"\x00"+outcome)
			return false
		}
		s.monitors.count(s.monitors.evaluations, m.Type+"\x00"+outcome)
		if recorded != nil {
			s.monitors.count(s.monitors.transitions, m.Type+"\x00"+recorded.Kind)
		}
		return true
	}
	if orgErr != nil {
		// The team's organization could not be read: nothing is judged
		// against a guess, and the state is kept.
		step.Organization, step.ErrorClass, step.NextDue = prev.Organization, "read_failed", now.Add(min(m.EveryD, monitorErrorRetry))
		finish("error")
		return true
	}
	if !s.teamMonitorsOn(rctx, c, m.TeamID) {
		// The team's plan does not include monitors: nothing is read, and
		// an alert it held is closed.
		step.ErrorClass = "plan"
		if finish("error") && prev.State != config.MonitorStateOK {
			s.closeMonitor(ctx, c, m.Monitor, "plan")
		}
		return true
	}
	value, count, readStore, err := s.monitorNow(rctx, c, m, at)
	step.ReadStore = readStore
	if err != nil {
		step.ErrorClass, step.NextDue = monitorErrorClass(err), now.Add(min(m.EveryD, monitorErrorRetry))
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "evaluation_monitor_read_failed", "monitor_id", m.ID, "team", m.TeamID, "error_class", step.ErrorClass, "error", err)
		}
		finish("error")
		return true
	}
	j := monitorJudge(m, prev.State, value, count)
	step.State, step.NoData, step.Value, step.Count = j.State, j.NoData, j.Value, j.Count
	muted := prev.MutedUntil != nil
	kind := ""
	switch {
	case j.State != prev.State && j.State == config.MonitorStateOK:
		kind = "recovered"
	case j.State != prev.State:
		kind = j.State
	case j.State != config.MonitorStateOK && m.RenotifyD > 0 && !muted && (prev.NotifiedAt == nil || now.Sub(*prev.NotifiedAt) >= m.RenotifyD):
		kind = "renotify"
	}
	var notice monitorNotice
	if kind != "" {
		if j.State != prev.State {
			step.StateSince = now
		}
		notice = s.monitorNoticeOf(rctx, c, m, kind, prev.State, j, at)
		detail, _ := json.Marshal(notice)
		step.Transition = &store.MonitorTransition{Kind: kind, From: prev.State, To: j.State, Value: j.Value, Count: j.Count, WindowFrom: notice.WindowFrom, WindowTo: notice.WindowTo, Detail: detail, Muted: muted}
		step.Event = config.MonitorAlertEvent
		if kind == "recovered" {
			step.Event = config.MonitorRecoveredEvent
		}
		step.Channels = monitorChannels(c, m.Monitor, organization, step.Event)
		// A muted monitor sends nothing, except the recovery of an alert
		// it had already announced: that closes what a channel holds open
		// (a PagerDuty incident), and is not noise.
		step.Notify = !muted || kind == "recovered" && prev.Notifications > 0
	}
	outcome := j.State
	if j.NoData {
		outcome = "no_data"
	}
	if !finish(outcome) || kind == "" {
		return true
	}
	s.log.WarnContext(ctx, "evaluation_monitor", "monitor_id", m.ID, "monitor", m.Name, "type", m.Type, "team", m.TeamID, "organization_id", organization, "kind", kind, "state", j.State, "previous_state", prev.State,
		"value", monitorNumber(m.Type, j.Value), "count", j.Count, "muted", muted, "channels", len(step.Channels))
	s.signalMonitor(ctx, m, notice, kind)
	return true
}

// closeMonitor returns a monitor in warning or alert to ok outside a
// judgement: it was paused, edited or deleted, or its team lost the plan
// right. The recovery is recorded, sent to the channels that were told of
// the alert, and the alert on the Alerts screen is resolved.
func (s *Server) closeMonitor(ctx context.Context, c *config.Config, monitor config.Monitor, reason string) {
	m := monitor.Applied()
	cctx, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	organization, err := s.store.TeamOrganization(cctx, m.TeamID)
	if err != nil {
		s.log.WarnContext(ctx, "evaluation_monitor_close_failed", "monitor_id", m.ID, "team", m.TeamID, "error", err)
		return
	}
	at := monitorStep(time.Now(), m.EveryD)
	notice := s.monitorNoticeOf(cctx, c, m, "recovered", config.MonitorStateAlert, monitorJudgement{State: config.MonitorStateOK}, at)
	detail, _ := json.Marshal(notice)
	was, err := s.store.CloseMonitor(cctx, m.ID, store.MonitorTransition{TeamID: m.TeamID, Organization: organization, WindowFrom: notice.WindowFrom, WindowTo: notice.WindowTo, Detail: detail}, config.MonitorRecoveredEvent, func(notifications int) []string {
		if notifications == 0 {
			return nil
		}
		return monitorChannels(c, m.Monitor, organization, config.MonitorRecoveredEvent)
	})
	if err != nil {
		s.log.WarnContext(ctx, "evaluation_monitor_close_failed", "monitor_id", m.ID, "team", m.TeamID, "error", err)
		return
	}
	if err := s.ResolveAlertSignal(cctx, AlertSignal{Source: monitorAlertSource, MonitorID: m.ID}, nil); err != nil && !errors.Is(err, ErrAlertRulesDisabled) {
		s.log.WarnContext(ctx, "evaluation_monitor_signal_failed", "monitor_id", m.ID, "team", m.TeamID, "error", err)
	}
	if was != "" {
		s.monitors.count(s.monitors.transitions, m.Type+"\x00recovered")
		s.log.WarnContext(ctx, "evaluation_monitor", "monitor_id", m.ID, "monitor", m.Name, "type", m.Type, "team", m.TeamID, "organization_id", organization, "kind", "recovered", "state", config.MonitorStateOK, "previous_state", was, "reason", reason)
	}
}

// signalMonitor mirrors a monitor's state on the Alerts screen (alert
// rules): an alert while it is in warn or alert, resolved when it
// recovers. The monitor's own channels already carry its events, so the
// alert names no channel.
func (s *Server) signalMonitor(ctx context.Context, m config.AppliedMonitor, n monitorNotice, kind string) {
	sig := AlertSignal{Source: monitorAlertSource, MonitorID: m.ID, Name: m.Name, TeamID: m.TeamID, Severity: n.Severity}
	sctx, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var err error
	if kind == "recovered" {
		err = s.ResolveAlertSignal(sctx, sig, nil)
	} else {
		if sig.Severity == "info" || sig.Severity == "" {
			sig.Severity = "warning"
		}
		sig.Title = strings.TrimSuffix(monitorSubject(n)+" is "+monitorNumber(m.Type, n.Value)+"; the rule is "+monitorComparisonText[n.Comparison]+" "+monitorNumber(m.Type, &n.Threshold), ".")
		detail := map[string]any{"metric": m.Type, "threshold": n.Threshold, "operator": n.Comparison, "window_from": n.WindowFrom.Format(time.RFC3339), "window_to": n.WindowTo.Format(time.RFC3339), "link": n.Link, "monitor_state": n.State}
		if n.Value != nil {
			detail["value"] = *n.Value
		}
		sig.Detail = detail
		_, err = s.RaiseAlertSignal(sctx, sig)
	}
	if err != nil && !errors.Is(err, ErrAlertRulesDisabled) {
		s.log.WarnContext(ctx, "evaluation_monitor_signal_failed", "monitor_id", m.ID, "team", m.TeamID, "error", err)
	}
}

// monitorBacktest is the replay of a monitor over the last days.
type monitorBacktest struct {
	From         time.Time `json:"from"`
	To           time.Time `json:"to"`
	EverySeconds int64     `json:"every_seconds"`
	// Alerts, Warnings and Recoveries count the transitions the monitor
	// would have recorded, from the state ok at From.
	Alerts     int `json:"alerts"`
	Warnings   int `json:"warnings"`
	Recoveries int `json:"recoveries"`
	// NoDataSteps counts the steps whose window was below min_count.
	NoDataSteps int    `json:"no_data_steps"`
	Steps       int    `json:"steps"`
	ReadStore   string `json:"read_store,omitempty"`
	// Transitions are the changes of state, oldest first (at most 200).
	Transitions []monitorBacktestTransition `json:"transitions"`
	// Points is the series for the chart: every step when they fit, else
	// the worst state and its value of each run of steps.
	Points        []monitorBacktestPoint `json:"points"`
	PointsSeconds int64                  `json:"points_seconds"`
	Note          string                 `json:"note,omitempty"`
}

type monitorBacktestTransition struct {
	At    time.Time `json:"at"`
	From  string    `json:"from"`
	To    string    `json:"to"`
	Value *float64  `json:"value"`
	Count int64     `json:"count"`
}

type monitorBacktestPoint struct {
	At     time.Time `json:"at"`
	Value  *float64  `json:"value"`
	Count  int64     `json:"count"`
	State  string    `json:"state"`
	NoData bool      `json:"no_data"`
}

var monitorStateRank = map[string]int{config.MonitorStateOK: 0, config.MonitorStateWarn: 1, config.MonitorStateAlert: 2}

// replayMonitor judges every step of (from, to] from the per-step counts,
// starting in the state ok: the judgements the scheduler would have made.
func replayMonitor(m config.AppliedMonitor, steps map[int64]monitorCounts, from, to time.Time) monitorBacktest {
	out := monitorBacktest{From: from, To: to, EverySeconds: int64(m.EveryD / time.Second), Transitions: []monitorBacktestTransition{}, Points: []monitorBacktestPoint{}}
	total := int(to.Sub(from) / m.EveryD)
	group := 1
	for total/group > monitorBacktestPoints {
		group++
	}
	out.PointsSeconds = out.EverySeconds * int64(group)
	state := config.MonitorStateOK
	// A running window: add the step that enters, drop the one that left.
	window := monitorWindow(m, steps, from)
	stepSeconds := out.EverySeconds
	var point *monitorBacktestPoint
	for i := 1; i <= total; i++ {
		at := from.Add(time.Duration(i) * m.EveryD)
		entered, left := at.Unix()-stepSeconds, at.Add(-m.WindowD).Unix()-stepSeconds
		if c, ok := steps[entered]; ok {
			window.add(c)
		}
		if c, ok := steps[left]; ok {
			window.pass, window.fail, window.n, window.ok, window.errors = window.pass-c.pass, window.fail-c.fail, window.n-c.n, window.ok-c.ok, window.errors-c.errors
			if c.usd != nil && window.usd != nil {
				window.usd.Sub(window.usd, c.usd)
			}
		}
		value, count := monitorValue(m, window)
		j := monitorJudge(m, state, value, count)
		out.Steps++
		if j.NoData {
			out.NoDataSteps++
		}
		if j.State != state {
			switch j.State {
			case config.MonitorStateAlert:
				out.Alerts++
			case config.MonitorStateWarn:
				out.Warnings++
			default:
				out.Recoveries++
			}
			if len(out.Transitions) < 200 {
				out.Transitions = append(out.Transitions, monitorBacktestTransition{At: at, From: state, To: j.State, Value: j.Value, Count: j.Count})
			}
			state = j.State
		}
		if point == nil {
			point = &monitorBacktestPoint{At: at, Value: j.Value, Count: j.Count, State: j.State, NoData: j.NoData}
		} else if monitorStateRank[j.State] > monitorStateRank[point.State] || monitorStateRank[j.State] == monitorStateRank[point.State] && point.Value == nil {
			// The worst state of the run of steps, with its value.
			point.Value, point.Count, point.State, point.NoData = j.Value, j.Count, j.State, j.NoData
		}
		if i%group == 0 || i == total {
			point.At = at
			out.Points = append(out.Points, *point)
			point = nil
		}
	}
	return out
}

// backtestMonitor replays a monitor over the configured range ending at
// the last whole step before now.
func (s *Server) backtestMonitor(ctx context.Context, c *config.Config, m config.AppliedMonitor, now time.Time) (monitorBacktest, error) {
	to := monitorStep(now, m.EveryD)
	from := to.Add(-c.Evaluation.Monitors.Backtest())
	// The first step's window reaches back one window before from.
	steps, readStore, err := s.monitorSteps(ctx, c, m, from.Add(-m.WindowD), to)
	if err != nil {
		return monitorBacktest{}, err
	}
	out := replayMonitor(m, steps, from, to)
	out.ReadStore = readStore
	if m.Type == config.MonitorHealth {
		out.Note = "The backtest replays the degraded rule from the evaluator's results. Blocked periods are not kept in history, so a monitor that alerts on blocked alone shows none."
	}
	return out, nil
}

// monitorNoticeByEvent reads the notice of a monitor's channel event from
// the transition it names.
func (s *Server) monitorNoticeByEvent(ctx context.Context, event store.AlertEvent) (*monitorNotice, error) {
	var detail map[string]string
	if err := json.Unmarshal(event.Detail, &detail); err != nil {
		return nil, err
	}
	t, err := s.store.MonitorTransitionByID(ctx, detail["transition_id"])
	if err != nil {
		return nil, err
	}
	return monitorNoticeOfTransition(t)
}

// monitorNoticeOfTransition is the notice a transition recorded.
func monitorNoticeOfTransition(t store.MonitorTransition) (*monitorNotice, error) {
	var n monitorNotice
	if err := json.Unmarshal(t.Detail, &n); err != nil {
		return nil, err
	}
	// The row is the authority for identity and time.
	n.TransitionID, n.MonitorID, n.TeamID, n.Kind, n.At = t.ID, t.MonitorID, t.TeamID, t.Kind, t.At
	return &n, nil
}

// monitorTraceBuckets reads the trace summaries a trace_latency monitor
// watches, per step: its query resolved over traces for its team.
func (s *Server) monitorTraceBuckets(ctx context.Context, c *config.Config, m config.AppliedMonitor, from, to time.Time) ([]store.TraceBucket, string, error) {
	teams := []string{m.TeamID}
	e, _, err := m.ParseCountingQuery()
	if err != nil {
		return nil, "", err
	}
	if e != nil && !c.Features[corekit.TraceQueryFlag] {
		return nil, "", errMonitorQueryDisabled
	}
	resolved, res, err := s.resolveQuery(ctx, querylang.ScopeTraces, e, queryReader{teams: teams, resultTeams: teams}, from, to)
	if err != nil {
		return nil, "", err
	}
	if res.SpanTruncated || res.EvaluationTruncated {
		return nil, "", errMonitorQueryTruncated
	}
	if !c.Features["span_store"] {
		return nil, "", errAlertSpanStore
	}
	readStore := "database"
	if s.base.Spans.AnalyticsStoreEngine() {
		readStore = "analytics_store"
	}
	cctx, cancel := s.backgroundStoreContext(ctx, monitorReadTimeout)
	defer cancel()
	buckets, err := s.explorerHistogram(cctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: teams, From: from, To: to, Expr: resolved, StepSeconds: int64(m.EveryD / time.Second)})
	return buckets, readStore, err
}
