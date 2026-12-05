package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/querylang"
)

// EvaluationConfig is the YAML block `evaluation`. It holds the evaluator
// runtime of evaluators (features.evaluators): when an
// evaluator of a trace or a session runs, how many judge runs the worker
// makes at once, and the bounds of the editor's test pane and of the
// variables a judge reads (an evaluator may override the two idle windows
// for itself); and the bounds of the evaluation metrics
// (features.evaluation_metrics) and the evaluation monitors
// (features.evaluation_monitors). Unset values take their
// defaults; the block is read at startup, like trace_query, and is not
// part of a configuration revision.
type EvaluationConfig struct {
	// TraceIdle is how long a trace must stay without a new span before a
	// trace evaluator judges it.
	TraceIdle string `yaml:"trace_idle" json:"trace_idle,omitempty"`
	// SessionIdle is the same wait for a session evaluator.
	SessionIdle string `yaml:"session_idle" json:"session_idle,omitempty"`
	// SpanDelay is the wait before a span evaluator judges a span, so the
	// request's captured content is stored first.
	SpanDelay string `yaml:"span_delay" json:"span_delay,omitempty"`
	// WorkerConcurrency is the number of judge runs one replica makes at a
	// time.
	WorkerConcurrency int `yaml:"worker_concurrency" json:"worker_concurrency,omitempty"`
	// TestMaxTargets bounds the targets of one automatic test.
	TestMaxTargets int `yaml:"test_max_targets" json:"test_max_targets,omitempty"`
	// MaxVariableBytes bounds the value of one variable of a judge prompt
	// (a trace's spans, a session's transcript); a longer value skips the
	// run with content_truncated.
	MaxVariableBytes int `yaml:"max_variable_bytes" json:"max_variable_bytes,omitempty"`
	// JobRetentionDays keeps finished evaluation jobs (the execution log).
	JobRetentionDays int `yaml:"job_retention_days" json:"job_retention_days,omitempty"`
	// MaxRunTargets bounds the targets of one on-demand run: Evaluate
	// selection, a query over past traffic or a run on one trace
	// (features.code_evaluators).
	MaxRunTargets int `yaml:"max_run_targets" json:"max_run_targets,omitempty"`
	// Code bounds the runs of JavaScript code evaluators.
	Code EvaluationCodeConfig `yaml:"code" json:"code"`
	// Evaluators are the evaluators the configuration file declares:
	// applied at startup, read-only elsewhere.
	Evaluators []EvaluatorDeclaration `yaml:"evaluators" json:"evaluators,omitempty"`
	// Metrics and Monitors: evaluation metrics and their monitors.
	Metrics  EvaluationMetricsConfig  `yaml:"metrics" json:"metrics"`
	Monitors EvaluationMonitorsConfig `yaml:"monitors" json:"monitors"`
	// RemoteExperiments bounds remote experiments.
	RemoteExperiments EvaluationRemoteConfig `yaml:"remote_experiments" json:"remote_experiments"`
}

// EvaluationMetricsConfig bounds the labels of the evaluation series: an
// evaluation name, a categorical value and a team are chosen by tenants,
// so each is capped and overflows into one fixed label value.
type EvaluationMetricsConfig struct {
	// MaxEvaluations is how many evaluation names a replica gives their
	// own label value; any further name is counted as "other".
	MaxEvaluations int `yaml:"max_evaluations" json:"max_evaluations,omitempty"`
	// MaxValueLabels is the most labels a boolean or categorical evaluator
	// may have and still get the value label; above it the label is left
	// out. A pointer so that an explicit 0 (never a value label) is not
	// read as "omitted".
	MaxValueLabels *int `yaml:"max_value_labels" json:"max_value_labels,omitempty"`
	// TeamLabel adds the team label to the evaluation series, for small
	// deployments; MaxTeams caps its values (further teams are "other").
	TeamLabel bool `yaml:"team_label" json:"team_label,omitempty"`
	MaxTeams  int  `yaml:"max_teams" json:"max_teams,omitempty"`
}

// EvaluationMonitorsConfig is the monitor scheduler and the monitors
// declared in YAML.
type EvaluationMonitorsConfig struct {
	// Tick is how often a replica looks for due monitors.
	Tick string `yaml:"tick" json:"tick,omitempty"`
	// MaxPerTeam caps the monitors one team keeps (YAML and stored).
	MaxPerTeam int `yaml:"max_per_team" json:"max_per_team,omitempty"`
	// BacktestDays is how far back a backtest replays a monitor.
	BacktestDays int `yaml:"backtest_days" json:"backtest_days,omitempty"`
	// ConsoleURL is the public address of the console, for the link an
	// alert carries to the matching traces; without it the link is the
	// console path alone.
	ConsoleURL string `yaml:"console_url" json:"console_url,omitempty"`
	// Items are the monitors declared in YAML; the console shows them
	// read-only.
	Items []Monitor `yaml:"items" json:"items,omitempty"`
}

// Bounds and defaults of the evaluation block.
const (
	DefaultEvaluationMetricEvaluations = 200
	MaxEvaluationMetricEvaluations     = 2000
	DefaultEvaluationMetricValueLabels = 32
	MaxEvaluationMetricValueLabels     = 64
	DefaultEvaluationMetricTeams       = 50
	MaxEvaluationMetricTeams           = 500

	DefaultMonitorTick     = 30 * time.Second
	MinMonitorTick         = 5 * time.Second
	MaxMonitorTick         = 5 * time.Minute
	DefaultMonitorsPerTeam = 50
	MaxMonitorsPerTeam     = 200
	MaxYAMLMonitors        = 500
	DefaultMonitorBacktest = 7
	MaxMonitorBacktest     = 7
	DefaultMonitorWindow   = time.Hour
	MinMonitorWindow       = 5 * time.Minute
	MaxMonitorWindow       = 24 * time.Hour
	DefaultMonitorEvery    = 5 * time.Minute
	MinMonitorEvery        = time.Minute
	MaxMonitorEvery        = time.Hour
	MinMonitorRenotify     = 5 * time.Minute
	MaxMonitorRenotify     = 7 * 24 * time.Hour
	MaxMonitorMinCount     = 1000000
	MaxMonitorChannels     = 8
	MaxMonitorQueryBytes   = 1024
	// MonitorHealthWindow is the window an evaluator's health is judged
	// over (the gateway's evaluator health rule).
	MonitorHealthWindow = 24 * time.Hour
)

// Clone copies the block with its own monitors and pointers.
func (e EvaluationConfig) Clone() EvaluationConfig {
	out := e
	if e.Metrics.MaxValueLabels != nil {
		n := *e.Metrics.MaxValueLabels
		out.Metrics.MaxValueLabels = &n
	}
	out.Monitors.Items = make([]Monitor, len(e.Monitors.Items))
	for i, m := range e.Monitors.Items {
		m.Channels = append([]string(nil), m.Channels...)
		if m.WarningThreshold != nil {
			w := *m.WarningThreshold
			m.WarningThreshold = &w
		}
		out.Monitors.Items[i] = m
	}
	if e.Monitors.Items == nil {
		out.Monitors.Items = nil
	}
	return out
}

// Evaluations is the effective cap of evaluation label values.
func (m EvaluationMetricsConfig) Evaluations() int {
	if m.MaxEvaluations == 0 {
		return DefaultEvaluationMetricEvaluations
	}
	return m.MaxEvaluations
}

// ValueLabels is the effective cap of an evaluator's labels for the value
// label; 0 leaves the label out of every series.
func (m EvaluationMetricsConfig) ValueLabels() int {
	if m.MaxValueLabels == nil {
		return DefaultEvaluationMetricValueLabels
	}
	return *m.MaxValueLabels
}

// Teams is the effective cap of team label values.
func (m EvaluationMetricsConfig) Teams() int {
	if m.MaxTeams == 0 {
		return DefaultEvaluationMetricTeams
	}
	return m.MaxTeams
}

// AppliedTick returns the effective scheduler tick.
func (m EvaluationMonitorsConfig) AppliedTick() time.Duration {
	return operationalDuration(m.Tick, DefaultMonitorTick)
}

// PerTeam is the effective number of monitors one team keeps.
func (m EvaluationMonitorsConfig) PerTeam() int {
	if m.MaxPerTeam == 0 {
		return DefaultMonitorsPerTeam
	}
	return m.MaxPerTeam
}

// Backtest is the effective backtest range.
func (m EvaluationMonitorsConfig) Backtest() time.Duration {
	days := m.BacktestDays
	if days == 0 {
		days = DefaultMonitorBacktest
	}
	return time.Duration(days) * 24 * time.Hour
}

// Monitor vocabulary.
const (
	MonitorPassRate  = "evaluation_pass_rate"
	MonitorCount     = "evaluation_count"
	MonitorJudgeCost = "evaluation_judge_cost"
	MonitorSpanQuery = "span_query"
	MonitorHealth    = "evaluator_health"
	// MonitorTraceLatency watches the average duration of the traces that
	// match its query (trace_latency_monitors), in milliseconds.
	MonitorTraceLatency = "trace_latency"

	MonitorStateOK    = "ok"
	MonitorStateWarn  = "warn"
	MonitorStateAlert = "alert"

	MonitorNoDataKeep  = "keep"
	MonitorNoDataOK    = "ok"
	MonitorNoDataAlert = "alert"

	// The channel events of a monitor: one when it enters warn or alert
	// (and at each renotification), one when it returns to ok.
	MonitorAlertEvent     = "evaluation_monitor_alert"
	MonitorRecoveredEvent = "evaluation_monitor_recovered"
)

// What a span_query monitor counts.
const (
	MonitorCountsSpans  = "spans"
	MonitorCountsTraces = "traces"
)

// MonitorCountScope is the query scope a span_query monitor counts in: the
// one Counts names, else traces when the query names a field only a trace
// has (a trace aggregate), else spans.
func (m Monitor) MonitorCountScope() string {
	switch m.Counts {
	case MonitorCountsTraces:
		return querylang.ScopeTraces
	case MonitorCountsSpans:
		return querylang.ScopeSpans
	}
	if m.Type != MonitorSpanQuery || m.Query == "" {
		return querylang.ScopeSpans
	}
	if _, err := ParseAlertRuleQuery(AlertSignalSpans, m.Query); err == nil {
		return querylang.ScopeSpans
	}
	e, err := parseTraceMonitorQuery(m.Query)
	if err != nil || e == nil {
		return querylang.ScopeSpans
	}
	traceOnly := false
	e.Walk(func(n *querylang.Expr) {
		if n.Kind != querylang.KindTerm {
			return
		}
		if _, _, inSpans := querylang.FieldOf(querylang.ScopeSpans, n.Term.Field); !inSpans {
			traceOnly = true
		}
	})
	if traceOnly {
		return querylang.ScopeTraces
	}
	return querylang.ScopeSpans
}

// parseTraceMonitorQuery reads a monitor's query in the traces scope,
// without captured content (a monitor runs with no reader).
func parseTraceMonitorQuery(query string) (*querylang.Expr, error) {
	vis := querylang.Everything
	vis.Text = false
	return querylang.Parse(query, querylang.Options{Scope: querylang.ScopeTraces, Vis: vis})
}

// ParseCountingQuery reads a span_query monitor's query in the scope it
// counts in, and returns that scope.
func (m Monitor) ParseCountingQuery() (*querylang.Expr, string, error) {
	if m.Type == MonitorTraceLatency {
		// An average latency is of traces; no query is every trace.
		if strings.TrimSpace(m.Query) == "" {
			return nil, querylang.ScopeTraces, nil
		}
		e, err := parseTraceMonitorQuery(m.Query)
		return e, querylang.ScopeTraces, err
	}
	if m.MonitorCountScope() == querylang.ScopeTraces {
		e, err := parseTraceMonitorQuery(m.Query)
		return e, querylang.ScopeTraces, err
	}
	e, err := ParseAlertRuleQuery(AlertSignalSpans, m.Query)
	return e, querylang.ScopeSpans, err
}

// MonitorTypes lists the monitor types, in the order the console offers
// them.
var MonitorTypes = []string{MonitorPassRate, MonitorCount, MonitorJudgeCost, MonitorSpanQuery, MonitorTraceLatency, MonitorHealth}

// MonitorNoDataPolicies are what a monitor does with a window that holds
// fewer results than min_count.
var MonitorNoDataPolicies = []string{MonitorNoDataKeep, MonitorNoDataOK, MonitorNoDataAlert}

// MonitorAssessments are the assessments an evaluation_count monitor may
// count; any counts every result.
var MonitorAssessments = []string{"fail", "pass", "none", "any"}

// MonitorHealthStates are the evaluator states an evaluator_health monitor
// may alert on: degraded alerts on degraded and blocked, blocked on blocked
// alone.
var MonitorHealthStates = []string{"degraded", "blocked"}

// Monitor is one evaluation monitor (YAML evaluation.monitors.items[], or
// stored by the API). It belongs to one team and reads only that team's
// results and spans.
type Monitor struct {
	ID          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description,omitempty"`
	TeamID      string `yaml:"team_id" json:"team_id"`
	Type        string `yaml:"type" json:"type"`
	// Evaluation is the name of the results a monitor reads (an
	// evaluator's name, or the name of API results and feedback);
	// EvaluatorID, when set, names the evaluator itself, so the monitor
	// follows a rename. evaluator_health needs EvaluatorID.
	Evaluation  string `yaml:"evaluation" json:"evaluation,omitempty"`
	EvaluatorID string `yaml:"evaluator_id" json:"evaluator_id,omitempty"`
	// Assessment and Value narrow an evaluation_count monitor: the
	// assessment counted (fail by default) and, for a categorical or
	// boolean evaluator, one label. For evaluator_health, Value is the
	// state that alerts (degraded by default).
	Assessment string `yaml:"assessment" json:"assessment,omitempty"`
	Value      string `yaml:"value" json:"value,omitempty"`
	// Query is, for span_query, the spans counted (the query language's
	// spans scope); for the evaluation types, an optional narrowing of the
	// judged traffic by model, key, session and end_user; for
	// trace_latency, the traces whose average duration is watched (the
	// traces scope; empty for every trace of the team).
	Query string `yaml:"query" json:"query,omitempty"`
	// Counts is, for span_query, what the monitor counts: spans (the
	// spans scope) or traces (the traces scope, where the query may name
	// the trace aggregates trace.spans, trace.llm_calls, trace.tool_calls,
	// trace.errors and trace.tokens; follow-up). Empty counts
	// traces when the query names a trace aggregate, spans otherwise.
	Counts string `yaml:"counts,omitempty" json:"counts,omitempty"`
	// Comparison is lt, lte, gt or gte; Threshold alerts and
	// WarningThreshold, when set, warns before it. A trace_latency
	// threshold is in milliseconds.
	Comparison       string   `yaml:"comparison" json:"comparison,omitempty"`
	Threshold        float64  `yaml:"threshold" json:"threshold"`
	WarningThreshold *float64 `yaml:"warning_threshold" json:"warning_threshold,omitempty"`
	// Window is the trailing range judged at each step and Every the
	// step; the window is a whole number of steps.
	Window string `yaml:"window" json:"window,omitempty"`
	Every  string `yaml:"every" json:"every,omitempty"`
	// MinCount is the fewest results a window needs to be judged (a pass
	// rate over two results says little); NoData is what a window below
	// it does: keep the state (default), read as ok, or alert.
	MinCount int    `yaml:"min_count" json:"min_count,omitempty"`
	NoData   string `yaml:"no_data" json:"no_data,omitempty"`
	// Renotify repeats the alert while the monitor stays in warn or
	// alert; empty sends it once.
	Renotify string   `yaml:"renotify" json:"renotify,omitempty"`
	Severity string   `yaml:"severity" json:"severity,omitempty"`
	Channels []string `yaml:"channels" json:"channels,omitempty"`
	Disabled bool     `yaml:"disabled" json:"disabled,omitempty"`
	// Source is yaml or console; never read from input.
	Source string `yaml:"-" json:"source,omitempty"`
}

// AppliedMonitor is a monitor with every default filled in.
type AppliedMonitor struct {
	Monitor
	WindowD, EveryD, RenotifyD time.Duration
}

// Steps is how many steps one window holds.
func (a AppliedMonitor) Steps() int { return int(a.WindowD / a.EveryD) }

// Applied fills the defaults of a valid monitor.
func (m Monitor) Applied() AppliedMonitor {
	a := AppliedMonitor{Monitor: m}
	if a.Comparison == "" {
		a.Comparison = "gt"
		if a.Type == MonitorPassRate {
			a.Comparison = "lt"
		}
	}
	switch a.Type {
	case MonitorCount:
		if a.Assessment == "" {
			a.Assessment = "fail"
		}
	case MonitorHealth:
		if a.Value == "" {
			a.Value = "degraded"
		}
		// A health monitor compares the evaluator's state (0 ok, 1
		// degraded, 2 blocked) with the state that alerts.
		a.Comparison, a.Threshold, a.WarningThreshold = "gte", 1, nil
		if a.Value == "blocked" {
			a.Threshold = 2
		}
	case MonitorPassRate, MonitorTraceLatency:
		if a.MinCount == 0 {
			a.MinCount = 1
		}
	}
	if a.NoData == "" {
		a.NoData = MonitorNoDataKeep
	}
	if a.Severity == "" {
		a.Severity = "warning"
	}
	a.WindowD = operationalDuration(a.Window, DefaultMonitorWindow)
	a.EveryD = operationalDuration(a.Every, DefaultMonitorEvery)
	if a.Type == MonitorHealth {
		// An evaluator's health is judged over its own fixed window.
		a.Window, a.WindowD = "", MonitorHealthWindow
	}
	if a.Renotify != "" {
		a.RenotifyD = operationalDuration(a.Renotify, 0)
	}
	return a
}

var monitorID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)
var monitorTeam = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)

// monitorPopulationFields are the fields an evaluation monitor's query may
// name: the ones every result records about the traffic it judged.
var monitorPopulationFields = []string{"model", "key", "session", "end_user"}

// ParseMonitorQuery reads a monitor's query. A span_query monitor counts
// spans by their own fields, as an alert rule does; an evaluation monitor
// narrows its results by the judged traffic's model, key, session and end
// user. A monitor runs with no reader: never captured content.
func ParseMonitorQuery(kind, query string) (*querylang.Expr, error) {
	if kind == MonitorSpanQuery {
		return ParseAlertRuleQuery(AlertSignalSpans, query)
	}
	vis := querylang.Everything
	vis.Text = false
	e, err := querylang.Parse(query, querylang.Options{Scope: querylang.ScopeRules, Vis: vis})
	if err != nil || e == nil {
		return e, err
	}
	var bad error
	e.Walk(func(n *querylang.Expr) {
		switch n.Kind {
		case querylang.KindAnd, querylang.KindOr, querylang.KindNot, querylang.KindTrue, querylang.KindFalse:
		case querylang.KindTerm:
			if !slices.Contains(monitorPopulationFields, n.Term.Field) {
				bad = fmt.Errorf("an evaluation monitor's query reads %s; %s is not one of them", strings.Join(monitorPopulationFields, ", "), n.Term.Field)
			}
		default:
			bad = fmt.Errorf("an evaluation monitor's query reads %s only", strings.Join(monitorPopulationFields, ", "))
		}
	})
	return e, bad
}

// Validate checks one monitor's shape. The team and the channels are
// checked where they are known (the configuration, or the store).
func (m Monitor) Validate() error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("monitor %s: "+format, append([]any{m.ID}, args...)...)
	}
	if !monitorID.MatchString(m.ID) {
		return errors.New("a monitor needs an id of a lowercase letter and up to 63 lowercase letters, digits, _ or -")
	}
	if strings.TrimSpace(m.Name) == "" || len(m.Name) > 200 || len(m.Description) > 1000 {
		return fail("name is required (at most 200 characters; description at most 1000)")
	}
	if !monitorTeam.MatchString(m.TeamID) {
		return fail("team_id is required")
	}
	if !slices.Contains(MonitorTypes, m.Type) {
		return fail("type must be one of %s", strings.Join(MonitorTypes, ", "))
	}
	if len(m.Evaluation) > 200 || len(m.EvaluatorID) > 128 || len(m.Value) > 200 {
		return fail("evaluation, evaluator_id or value is too long")
	}
	if len(m.Query) > MaxMonitorQueryBytes {
		return fail("query is longer than %d bytes", MaxMonitorQueryBytes)
	}
	switch m.Type {
	case MonitorSpanQuery:
		if strings.TrimSpace(m.Query) == "" {
			return fail("a span_query monitor needs a query")
		}
		if m.Evaluation != "" || m.EvaluatorID != "" || m.Assessment != "" || m.Value != "" {
			return fail("a span_query monitor takes no evaluation, assessment or value; name the result in the query (evaluation.<name>.assessment:fail)")
		}
		if m.Counts != "" && m.Counts != MonitorCountsSpans && m.Counts != MonitorCountsTraces {
			return fail("counts must be spans or traces")
		}
	case MonitorTraceLatency:
		// The query is optional: with none, every trace of the team.
		if m.Evaluation != "" || m.EvaluatorID != "" || m.Assessment != "" || m.Value != "" {
			return fail("a trace_latency monitor takes no evaluation, assessment or value; narrow the traces with the query")
		}
	case MonitorHealth:
		if m.EvaluatorID == "" {
			return fail("an evaluator_health monitor needs evaluator_id")
		}
		if m.Value != "" && !slices.Contains(MonitorHealthStates, m.Value) {
			return fail("value must be degraded or blocked")
		}
		if m.Query != "" || m.Assessment != "" || m.Comparison != "" || m.Threshold != 0 || m.WarningThreshold != nil || m.MinCount != 0 || m.Window != "" || m.NoData != "" {
			return fail("an evaluator_health monitor takes no query, assessment, comparison, threshold, window, min_count or no_data: it reads the evaluator's health over the last 24 hours")
		}
	default:
		if m.Evaluation == "" && m.EvaluatorID == "" {
			return fail("name the results with evaluation or evaluator_id")
		}
		if m.Type == MonitorCount {
			if m.Assessment != "" && !slices.Contains(MonitorAssessments, m.Assessment) {
				return fail("assessment must be one of %s", strings.Join(MonitorAssessments, ", "))
			}
		} else if m.Assessment != "" || m.Value != "" {
			return fail("assessment and value belong to an evaluation_count monitor")
		}
	}
	if m.Counts != "" && m.Type != MonitorSpanQuery {
		return fail("counts belongs to a span_query monitor")
	}
	if m.Query != "" {
		if m.Type == MonitorSpanQuery || m.Type == MonitorTraceLatency {
			if _, scope, err := m.ParseCountingQuery(); err != nil {
				if m.Type == MonitorSpanQuery && scope == querylang.ScopeSpans && m.Counts == "" {
					return fail("query: %v (to count traces by a trace aggregate such as trace.tokens, set counts: traces)", err)
				}
				return fail("query: %v", err)
			}
		} else if _, err := ParseMonitorQuery(m.Type, m.Query); err != nil {
			return fail("query: %v", err)
		}
	}
	if m.Comparison != "" && !slices.Contains(AlertRuleOperators, m.Comparison) {
		return fail("comparison must be one of %s", strings.Join(AlertRuleOperators, ", "))
	}
	a := m.Applied()
	if m.Type == MonitorPassRate {
		if m.Threshold < 0 || m.Threshold > 1 || m.WarningThreshold != nil && (*m.WarningThreshold < 0 || *m.WarningThreshold > 1) {
			return fail("a pass rate threshold is a fraction from 0 to 1")
		}
	} else if m.Threshold < 0 || m.Threshold > 1e12 || m.WarningThreshold != nil && (*m.WarningThreshold < 0 || *m.WarningThreshold > 1e12) {
		return fail("threshold must be 0 or more")
	}
	if w := m.WarningThreshold; w != nil {
		// The warning is crossed before the alert: nearer to normal.
		below := a.Comparison == "lt" || a.Comparison == "lte"
		if below && *w <= m.Threshold || !below && *w >= m.Threshold {
			return fail("warning_threshold must be crossed before threshold (above it for lt and lte, below it for gt and gte)")
		}
	}
	if err := monitorDuration("window", m.Window, MinMonitorWindow, MaxMonitorWindow); err != nil {
		return fail("%v", err)
	}
	if err := monitorDuration("every", m.Every, MinMonitorEvery, MaxMonitorEvery); err != nil {
		return fail("%v", err)
	}
	if a.WindowD < a.EveryD || a.WindowD%a.EveryD != 0 || a.EveryD%time.Minute != 0 {
		if m.Type == MonitorHealth {
			return fail("every must be a whole number of minutes that divides 24 hours")
		}
		return fail("window must be a whole number of every steps, and every a whole number of minutes")
	}
	if m.Type != MonitorPassRate && m.Type != MonitorTraceLatency && m.MinCount != 0 {
		return fail("min_count belongs to an evaluation_pass_rate or trace_latency monitor")
	}
	if m.Renotify != "" {
		if err := monitorDuration("renotify", m.Renotify, MinMonitorRenotify, MaxMonitorRenotify); err != nil {
			return fail("%v", err)
		}
	}
	if m.MinCount < 0 || m.MinCount > MaxMonitorMinCount {
		return fail("min_count must be 0 to %d", MaxMonitorMinCount)
	}
	if m.NoData != "" && !slices.Contains(MonitorNoDataPolicies, m.NoData) {
		return fail("no_data must be one of %s", strings.Join(MonitorNoDataPolicies, ", "))
	}
	if m.Severity != "" && !slices.Contains(AlertSeverities, m.Severity) {
		return fail("severity must be one of %s", strings.Join(AlertSeverities, ", "))
	}
	if len(m.Channels) > MaxMonitorChannels {
		return fail("at most %d channels", MaxMonitorChannels)
	}
	seen := map[string]bool{}
	for _, id := range m.Channels {
		if id == "" || len(id) > 64 || seen[id] {
			return fail("channels must be distinct channel IDs")
		}
		seen[id] = true
	}
	return nil
}

func monitorDuration(name, raw string, lo, hi time.Duration) error {
	if raw == "" {
		return nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < lo || d > hi || d%time.Second != 0 {
		return fmt.Errorf("%s must be a duration of whole seconds from %s to %s", name, lo, hi)
	}
	return nil
}

// ValidateMonitorConsoleURL checks the public console address of alert
// links: an absolute https URL (http for a loopback host when the
// alerting block allows it), without credentials, query or fragment.
func ValidateMonitorConsoleURL(raw string, allowLoopbackHTTP bool) error {
	bad := errors.New("evaluation.monitors.console_url must be an absolute https URL without credentials, query or fragment")
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, " \t\r\n\\#?") {
		return bad
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && allowLoopbackHTTP && LoopbackHost(u.Hostname())) {
		return bad
	}
	return nil
}

// MonitorChannelOpen reports whether a channel may carry a team's monitor
// events: enabled, subscribed to a monitor event and open to the team's
// rules (rule_teams, or rule_organizations with the team's organization).
// organization is "" when it is not known (YAML validation): a channel
// that lists some organization then passes, and delivery checks the
// team's organization as stored.
func MonitorChannelOpen(ch AlertChannel, team, organization string, known bool) bool {
	if ch.Disabled || !slices.Contains(ch.Events, MonitorAlertEvent) && !slices.Contains(ch.Events, MonitorRecoveredEvent) {
		return false
	}
	if slices.Contains(ch.RuleTeams, team) {
		return true
	}
	if !known {
		return len(ch.RuleOrganizations) > 0
	}
	return organization != "" && slices.Contains(ch.RuleOrganizations, organization)
}

func (c *Config) validateEvaluation() error {
	if err := c.Evaluation.Validate(); err != nil {
		return err
	}
	if err := c.Evaluation.RemoteExperiments.Validate(); err != nil {
		return err
	}
	m := c.Evaluation.Metrics
	if m.MaxEvaluations != 0 && (m.MaxEvaluations < 1 || m.MaxEvaluations > MaxEvaluationMetricEvaluations) {
		return fmt.Errorf("evaluation.metrics.max_evaluations must be 1 to %d", MaxEvaluationMetricEvaluations)
	}
	if n := m.MaxValueLabels; n != nil && (*n < 0 || *n > MaxEvaluationMetricValueLabels) {
		return fmt.Errorf("evaluation.metrics.max_value_labels must be 0 to %d", MaxEvaluationMetricValueLabels)
	}
	if m.MaxTeams != 0 && (m.MaxTeams < 1 || m.MaxTeams > MaxEvaluationMetricTeams) {
		return fmt.Errorf("evaluation.metrics.max_teams must be 1 to %d", MaxEvaluationMetricTeams)
	}
	mon := c.Evaluation.Monitors
	if mon.Tick != "" {
		if d, err := time.ParseDuration(mon.Tick); err != nil || d < MinMonitorTick || d > MaxMonitorTick {
			return fmt.Errorf("evaluation.monitors.tick must be a duration from %s to %s", MinMonitorTick, MaxMonitorTick)
		}
	}
	if mon.MaxPerTeam != 0 && (mon.MaxPerTeam < 1 || mon.MaxPerTeam > MaxMonitorsPerTeam) {
		return fmt.Errorf("evaluation.monitors.max_per_team must be 1 to %d", MaxMonitorsPerTeam)
	}
	if mon.BacktestDays != 0 && (mon.BacktestDays < 1 || mon.BacktestDays > MaxMonitorBacktest) {
		return fmt.Errorf("evaluation.monitors.backtest_days must be 1 to %d", MaxMonitorBacktest)
	}
	if mon.ConsoleURL != "" {
		if err := ValidateMonitorConsoleURL(mon.ConsoleURL, c.Alerting.AllowLoopbackHTTP); err != nil {
			return err
		}
	}
	if len(mon.Items) > MaxYAMLMonitors {
		return fmt.Errorf("evaluation.monitors.items supports at most %d monitors", MaxYAMLMonitors)
	}
	ids, perTeam := map[string]bool{}, map[string]int{}
	for _, item := range mon.Items {
		if err := item.Validate(); err != nil {
			return err
		}
		if ids[item.ID] {
			return fmt.Errorf("monitor IDs must be unique: %s", item.ID)
		}
		ids[item.ID] = true
		if perTeam[item.TeamID]++; perTeam[item.TeamID] > mon.PerTeam() {
			return fmt.Errorf("team %s declares more than evaluation.monitors.max_per_team (%d) monitors", item.TeamID, mon.PerTeam())
		}
		for _, id := range item.Channels {
			open := false
			for _, ch := range c.Alerting.Channels {
				open = open || ch.ID == id && MonitorChannelOpen(ch, item.TeamID, "", false)
			}
			if !open {
				return fmt.Errorf("monitor %s: channel %s is not declared with the %s or %s event, or is not open to the monitor's team (rule_teams, rule_organizations)", item.ID, id, MonitorAlertEvent, MonitorRecoveredEvent)
			}
		}
	}
	if c.Features["evaluation_metrics"] && !c.Features["evaluation_results"] {
		return errors.New("evaluation_metrics requires evaluation_results")
	}
	if c.Features["evaluation_monitors"] && !c.Features["evaluation_results"] {
		return errors.New("evaluation_monitors requires evaluation_results")
	}
	return nil
}
