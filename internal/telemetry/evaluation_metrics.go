package telemetry

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Evaluation metrics (features.evaluation_metrics): every
// evaluation result is also a series on /metrics and the OTLP metrics
// push. The labels a tenant chooses (the evaluation name, a categorical
// value, the team) are bounded here: past the bound a value is counted
// under OverflowLabel or left out, and the overflow itself is counted, so
// the series never grow with what a client sends.

// scoreBuckets are the upper bounds of gateway_evaluation_score, a value
// normalised to 0-1.
var scoreBuckets = [...]float64{0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9, 1}

type scoreSeries struct {
	Count uint64
	Sum   float64
	Bins  [len(scoreBuckets)]uint64
}

// EvaluationLimits are the label bounds in effect (evaluation.metrics).
type EvaluationLimits struct {
	// Evaluations and Teams cap the distinct evaluation and team label
	// values of this replica.
	Evaluations, Teams int
	// ValueLabels is the most distinct values one evaluation may have and
	// still carry the value label; 0 leaves the label out.
	ValueLabels int
	// TeamLabel adds the team label.
	TeamLabel bool
}

// EvaluationSample is one written result as the metrics see it.
type EvaluationSample struct {
	// Evaluation is the result's name; Team its team.
	Evaluation, Team string
	// Assessment is pass, fail or none; Source llm, code, human, api or
	// feedback; MetricType boolean, score, categorical, json or text;
	// Scope span, trace, session, run_item or run.
	Assessment, Source, MetricType, Scope string
	// Value is the label of a boolean or categorical result (any text:
	// it is sanitised here); DeclaredValues how many labels the evaluator
	// declares, 0 when unknown.
	Value          string
	DeclaredValues int
	// Version is the evaluator version that produced the result and
	// Current the evaluator's version now; 0 when unknown.
	Version, Current int64
	// Model is the evaluated request's model alias, already limited to
	// configured names; JudgeModel the judge's alias, likewise.
	Model, JudgeModel string
	// Status is ok, error or skipped, with Reason its reason code.
	Status, Reason string
	// Experiment marks a result of an experiment run: counted in the run
	// series only.
	Experiment bool
	// Score is the value normalised to 0-1 with the evaluator's range;
	// nil when there is no number or no range.
	Score *float64
	// JudgeCostUSD is the known cost of the judge run; negative when not
	// known.
	JudgeCostUSD float64
}

// EvaluationMetrics holds the evaluation series of one replica.
type EvaluationMetrics struct {
	mu sync.Mutex
	// names and teams are the label values admitted so far; values and
	// versions what each evaluation has shown.
	names    map[string]bool
	teams    map[string]bool
	values   map[string]map[string]bool
	versions map[string]int64
	reasons  map[string]bool
	results  map[string]uint64
	scores   map[string]*scoreSeries
	runs     map[string]uint64
	cost     map[string]float64
	overflow map[string]uint64
}

// NewEvaluationMetrics returns an empty set of series.
func NewEvaluationMetrics() *EvaluationMetrics {
	return &EvaluationMetrics{names: map[string]bool{}, teams: map[string]bool{}, values: map[string]map[string]bool{}, versions: map[string]int64{}, reasons: map[string]bool{},
		results: map[string]uint64{}, scores: map[string]*scoreSeries{}, runs: map[string]uint64{}, cost: map[string]float64{}, overflow: map[string]uint64{}}
}

// maxEvaluationReasons bounds the reason label of the run series.
const maxEvaluationReasons = 48

// EvaluationValueLabel sanitises a boolean or categorical value into a
// label value: lower case, every run of other characters one underscore,
// none at the ends, at most 64 characters ("FAIL(OFF_TOPIC)" is
// fail_off_topic).
func EvaluationValueLabel(v string) string {
	var b strings.Builder
	pending := false
	for _, c := range strings.ToLower(v) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			if pending && b.Len() > 0 {
				b.WriteByte('_')
			}
			pending = false
			b.WriteRune(c)
			if b.Len() >= 64 {
				break
			}
			continue
		}
		pending = true
	}
	return strings.TrimRight(b.String(), "_")
}

// admit returns v when the set holds it or has room, else OverflowLabel,
// counting the overflow under label. Callers hold m.mu.
func (m *EvaluationMetrics) admit(set map[string]bool, v string, limit int, label string) string {
	if set[v] {
		return v
	}
	if limit > 0 && len(set) >= limit {
		m.overflow[label]++
		return OverflowLabel
	}
	set[v] = true
	return v
}

// Observe counts one written result.
func (m *EvaluationMetrics) Observe(s EvaluationSample, l EvaluationLimits) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := m.admit(m.names, s.Evaluation, l.Evaluations, "evaluation")
	team := ""
	if l.TeamLabel {
		team = m.admit(m.teams, s.Team, l.Teams, "team")
	}
	// The published version and the one before keep their number; any
	// older one is "older". The newest version seen stands for the
	// published one when the evaluator is not known.
	series := s.Team + "\x00" + s.Evaluation
	newest := max(m.versions[series], s.Current, s.Version)
	// The memory of what each evaluation has shown is bounded too: past
	// the bound a version is judged by the sample alone, and a value has
	// no label.
	tracked := name != OverflowLabel
	if _, ok := m.versions[series]; !ok && len(m.versions) >= MaxSeriesPerFamily {
		tracked = false
	}
	if tracked {
		m.versions[series] = newest
	}
	version := ""
	switch {
	case s.Version <= 0:
	case s.Version >= newest-1:
		version = strconv.FormatInt(s.Version, 10)
	default:
		version = "older"
	}
	status := s.Status
	if status == "" {
		status = "ok"
	}
	origin := "app"
	if s.Experiment {
		origin = "experiment"
	}
	reason := ""
	if status != "ok" {
		if reason = EvaluationValueLabel(s.Reason); reason == "" {
			reason = "unknown"
		}
		reason = m.admit(m.reasons, reason, maxEvaluationReasons, "reason")
	}
	m.runs[strings.Join([]string{name, status, reason, origin, team}, "\x00")]++
	if s.JudgeCostUSD >= 0 && s.JudgeModel != "" {
		m.cost[strings.Join([]string{name, s.JudgeModel, team}, "\x00")] += s.JudgeCostUSD
	}
	if status != "ok" || s.Experiment {
		return
	}
	value := ""
	if (s.MetricType == "boolean" || s.MetricType == "categorical") && l.ValueLabels > 0 && s.DeclaredValues <= l.ValueLabels && tracked {
		if v := EvaluationValueLabel(s.Value); v != "" {
			seen := m.values[series]
			if seen == nil {
				seen = map[string]bool{}
				m.values[series] = seen
			}
			if seen[v] || len(seen) < l.ValueLabels {
				seen[v] = true
				value = v
			} else {
				m.overflow["value"]++
			}
		}
	} else if s.MetricType == "boolean" || s.MetricType == "categorical" {
		if s.Value != "" && l.ValueLabels > 0 && s.DeclaredValues > l.ValueLabels {
			m.overflow["value"]++
		}
	}
	assessment := s.Assessment
	if assessment != "pass" && assessment != "fail" {
		assessment = "none"
	}
	feedback := "false"
	if s.Source == "feedback" {
		feedback = "true"
	}
	key := strings.Join([]string{name, assessment, value, s.Source, version, s.MetricType, feedback, s.Scope, s.Model, team}, "\x00")
	if _, ok := m.results[key]; !ok && len(m.results) >= MaxSeriesPerFamily {
		// Past the family bound every new label set is one series.
		m.overflow["series"]++
		key = strings.Join([]string{OverflowLabel, assessment, "", s.Source, "", s.MetricType, feedback, s.Scope, OverflowLabel, ""}, "\x00")
	}
	m.results[key]++
	if s.Score == nil || s.MetricType != "score" {
		return
	}
	v := min(max(*s.Score, 0), 1)
	skey := strings.Join([]string{name, s.Source, version, s.Model, team}, "\x00")
	h := m.scores[skey]
	if h == nil {
		if len(m.scores) >= MaxSeriesPerFamily {
			m.overflow["series"]++
			return
		}
		h = &scoreSeries{}
		m.scores[skey] = h
	}
	h.Count++
	h.Sum += v
	for i, bound := range scoreBuckets {
		// A value on a bound belongs to that bucket; the comparison
		// allows for the rounding of a normalised value (7/10).
		if v <= bound+1e-9 {
			h.Bins[i]++
		}
	}
}

// labels renders name="value" pairs, leaving out an empty optional one.
func evaluationLabels(pairs ...string) string {
	parts := []string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		name, value := pairs[i], pairs[i+1]
		if strings.HasPrefix(name, "?") {
			if value == "" {
				continue
			}
			name = name[1:]
		}
		parts = append(parts, fmt.Sprintf("%s=%q", name, value))
	}
	return strings.Join(parts, ",")
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Write renders the evaluation series in the Prometheus text format.
// pending is the number of evaluation jobs waiting by scope; nil leaves
// the gauge out (the count could not be read: unknown is never zero).
func (m *EvaluationMetrics) Write(w io.Writer, pending map[string]int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fmt.Fprintln(w, "# HELP gateway_evaluations_total Evaluation results with status ok, production only (experiment results are left out), by evaluation, assessment (pass, fail, none), value (boolean and categorical evaluations within the label bound), source, evaluator version, metric type, feedback, scope and the evaluated model.")
	fmt.Fprintln(w, "# TYPE gateway_evaluations_total counter")
	for _, key := range sortedMapKeys(m.results) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_evaluations_total{%s} %d\n", evaluationLabels("evaluation", p[0], "assessment", p[1], "?value", p[2], "source", p[3], "?version", p[4], "metric_type", p[5], "is_feedback", p[6], "scope", p[7], "model", p[8], "?team", p[9]), m.results[key])
	}
	fmt.Fprintln(w, "# HELP gateway_evaluation_score Score results normalised to 0-1 with the evaluator's range, production only.")
	fmt.Fprintln(w, "# TYPE gateway_evaluation_score histogram")
	for _, key := range sortedMapKeys(m.scores) {
		p, s := strings.Split(key, "\x00"), m.scores[key]
		labels := evaluationLabels("evaluation", p[0], "source", p[1], "?version", p[2], "model", p[3], "?team", p[4])
		for i, bound := range scoreBuckets {
			fmt.Fprintf(w, "gateway_evaluation_score_bucket{%s,le=%q} %d\n", labels, strconv.FormatFloat(bound, 'f', -1, 64), s.Bins[i])
		}
		fmt.Fprintf(w, "gateway_evaluation_score_bucket{%s,le=\"+Inf\"} %d\n", labels, s.Count)
		fmt.Fprintf(w, "gateway_evaluation_score_sum{%s} %g\n", labels, s.Sum)
		fmt.Fprintf(w, "gateway_evaluation_score_count{%s} %d\n", labels, s.Count)
	}
	fmt.Fprintln(w, "# HELP gateway_evaluation_runs_total Evaluation runs by evaluation, status (ok, error, skipped), reason code and origin (app, experiment).")
	fmt.Fprintln(w, "# TYPE gateway_evaluation_runs_total counter")
	for _, key := range sortedMapKeys(m.runs) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_evaluation_runs_total{%s} %d\n", evaluationLabels("evaluation", p[0], "status", p[1], "?reason", p[2], "origin", p[3], "?team", p[4]), m.runs[key])
	}
	fmt.Fprintln(w, "# HELP gateway_evaluation_judge_cost_usd_total Known cost in US dollars of the judge runs, by evaluation and judge model; a run whose cost is unknown adds nothing.")
	fmt.Fprintln(w, "# TYPE gateway_evaluation_judge_cost_usd_total counter")
	for _, key := range sortedMapKeys(m.cost) {
		p := strings.Split(key, "\x00")
		fmt.Fprintf(w, "gateway_evaluation_judge_cost_usd_total{%s} %s\n", evaluationLabels("evaluation", p[0], "model", p[1], "?team", p[2]), strconv.FormatFloat(m.cost[key], 'g', -1, 64))
	}
	fmt.Fprintln(w, "# HELP gateway_evaluation_label_overflow_total Evaluation results whose label value was past its bound: counted as other (evaluation, team, reason, series) or without the value label (value).")
	fmt.Fprintln(w, "# TYPE gateway_evaluation_label_overflow_total counter")
	for _, key := range sortedMapKeys(m.overflow) {
		fmt.Fprintf(w, "gateway_evaluation_label_overflow_total{label=%q} %d\n", key, m.overflow[key])
	}
	if pending != nil {
		fmt.Fprintln(w, "# HELP gateway_evaluation_pending Evaluation jobs waiting to run, by scope; the same on every replica (aggregate with max, not sum).")
		fmt.Fprintln(w, "# TYPE gateway_evaluation_pending gauge")
		for _, scope := range sortedMapKeys(pending) {
			fmt.Fprintf(w, "gateway_evaluation_pending{scope=%q} %d\n", scope, pending[scope])
		}
	}
}
