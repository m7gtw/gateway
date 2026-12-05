package telemetry

import (
	"fmt"
	"strings"
	"testing"
)

func f(v float64) *float64 { return &v }

func evaluationText(m *EvaluationMetrics, pending map[string]int64) string {
	var b strings.Builder
	m.Write(&b, pending)
	return b.String()
}

func TestEvaluationValueLabel(t *testing.T) {
	for in, want := range map[string]string{"FAIL(OFF_TOPIC)": "fail_off_topic", "Excellent - All Goals Complete": "excellent_all_goals_complete", "true": "true", "  ": "", "çã": "", strings.Repeat("a", 100): strings.Repeat("a", 64)} {
		if got := EvaluationValueLabel(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// The documented names and labels, the exclusions and the pass-rate
// arithmetic over the counter.
func TestEvaluationMetricsSeriesAndLabels(t *testing.T) {
	m := NewEvaluationMetrics()
	l := EvaluationLimits{Evaluations: 200, Teams: 50, ValueLabels: 32}
	base := EvaluationSample{Evaluation: "helpfulness", Team: "t1", Source: "llm", MetricType: "boolean", Scope: "span", Model: "public", Status: "ok", Version: 3, Current: 3, JudgeModel: "judge", JudgeCostUSD: 0.002}
	for _, a := range []string{"pass", "pass", "pass", "fail", "none", ""} {
		s := base
		s.Assessment, s.Value = a, "true"
		m.Observe(s, l)
	}
	// An experiment result and a failed run stay out of the main series.
	exp := base
	exp.Assessment, exp.Experiment = "pass", true
	m.Observe(exp, l)
	failed := base
	failed.Status, failed.Reason, failed.JudgeCostUSD = "error", "judge_failed", -1
	m.Observe(failed, l)
	// A score on a 0-10 range, normalised by the caller.
	for _, v := range []float64{0.2, 0.7, 1} {
		m.Observe(EvaluationSample{Evaluation: "quality", Team: "t1", Source: "api", MetricType: "score", Scope: "trace", Model: "public", Status: "ok", Assessment: "none", Score: f(v), JudgeCostUSD: -1}, l)
	}
	m.Observe(EvaluationSample{Evaluation: "thumbs", Team: "t1", Source: "feedback", MetricType: "boolean", Scope: "span", Model: "public", Status: "ok", Assessment: "pass", Value: "true", JudgeCostUSD: -1}, l)
	m.Observe(EvaluationSample{Evaluation: "note", Team: "t1", Source: "human", MetricType: "text", Scope: "session", Status: "ok", JudgeCostUSD: -1}, l)
	text := evaluationText(m, map[string]int64{"span": 4})
	for _, want := range []string{
		`gateway_evaluations_total{evaluation="helpfulness",assessment="pass",value="true",source="llm",version="3",metric_type="boolean",is_feedback="false",scope="span",model="public"} 3`,
		`gateway_evaluations_total{evaluation="helpfulness",assessment="fail",value="true",source="llm",version="3",metric_type="boolean",is_feedback="false",scope="span",model="public"} 1`,
		`gateway_evaluations_total{evaluation="helpfulness",assessment="none",value="true",source="llm",version="3",metric_type="boolean",is_feedback="false",scope="span",model="public"} 2`,
		`gateway_evaluations_total{evaluation="thumbs",assessment="pass",value="true",source="feedback",metric_type="boolean",is_feedback="true",scope="span",model="public"} 1`,
		`gateway_evaluations_total{evaluation="quality",assessment="none",source="api",metric_type="score",is_feedback="false",scope="trace",model="public"} 3`,
		`gateway_evaluations_total{evaluation="note",assessment="none",source="human",metric_type="text",is_feedback="false",scope="session",model=""} 1`,
		`gateway_evaluation_score_bucket{evaluation="quality",source="api",model="public",le="0.2"} 1`,
		`gateway_evaluation_score_bucket{evaluation="quality",source="api",model="public",le="0.7"} 2`,
		`gateway_evaluation_score_bucket{evaluation="quality",source="api",model="public",le="1"} 3`,
		`gateway_evaluation_score_count{evaluation="quality",source="api",model="public"} 3`,
		`gateway_evaluation_runs_total{evaluation="helpfulness",status="ok",origin="app"} 6`,
		`gateway_evaluation_runs_total{evaluation="helpfulness",status="ok",origin="experiment"} 1`,
		`gateway_evaluation_runs_total{evaluation="helpfulness",status="error",reason="judge_failed",origin="app"} 1`,
		`gateway_evaluation_judge_cost_usd_total{evaluation="helpfulness",model="judge"} 0.014`,
		`gateway_evaluation_pending{scope="span"} 4`,
		"# TYPE gateway_evaluations_total counter", "# TYPE gateway_evaluation_score histogram", "# TYPE gateway_evaluation_runs_total counter", "# TYPE gateway_evaluation_judge_cost_usd_total counter", "# TYPE gateway_evaluation_pending gauge",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s\n%s", want, text)
		}
	}
	if strings.Contains(evaluationText(m, nil), "gateway_evaluation_pending") {
		t.Error("an unknown pending count must leave the gauge out")
	}
	// A text result is in the counter only.
	if strings.Contains(text, `gateway_evaluation_score_bucket{evaluation="note"`) {
		t.Error("text result in the histogram")
	}
}

func TestEvaluationMetricsCardinalityGuard(t *testing.T) {
	m := NewEvaluationMetrics()
	l := EvaluationLimits{Evaluations: 2, Teams: 1, ValueLabels: 3, TeamLabel: true}
	obs := func(name, team, value string, declared int, version, current int64) {
		m.Observe(EvaluationSample{Evaluation: name, Team: team, Source: "llm", MetricType: "categorical", Scope: "span", Model: "public", Status: "ok", Assessment: "none", Value: value, DeclaredValues: declared, Version: version, Current: current, JudgeCostUSD: -1}, l)
	}
	obs("a", "t1", "x", 0, 1, 3)
	obs("a", "t1", "x", 0, 2, 3)
	obs("a", "t1", "x", 0, 3, 3)
	obs("b", "t1", "y", 0, 0, 0)
	obs("c", "t1", "y", 0, 0, 0) // third evaluation name: other
	obs("a", "t2", "x", 0, 3, 3) // second team: other
	// An evaluator that declares more labels than the bound: no value.
	obs("b", "t1", "z", 40, 0, 0)
	// One that shows more distinct values than the bound: the fourth has
	// no label.
	for i := 0; i < 4; i++ {
		obs("a", "t1", fmt.Sprintf("v%d", i), 0, 3, 3)
	}
	text := evaluationText(m, nil)
	for _, want := range []string{
		`evaluation="a",assessment="none",value="x",source="llm",version="older"`,
		`evaluation="a",assessment="none",value="x",source="llm",version="2"`,
		`evaluation="a",assessment="none",value="x",source="llm",version="3"`,
		`evaluation="other",assessment="none",source="llm",metric_type="categorical",is_feedback="false",scope="span",model="public",team="t1"} 1`,
		`scope="span",model="public",team="other"} 1`,
		`evaluation="b",assessment="none",source="llm",metric_type="categorical"`,
		`evaluation="a",assessment="none",value="v1",source="llm"`,
		`gateway_evaluation_label_overflow_total{label="evaluation"} 1`,
		`gateway_evaluation_label_overflow_total{label="team"} 1`,
		`gateway_evaluation_label_overflow_total{label="value"} 3`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s\n%s", want, text)
		}
	}
	for _, not := range []string{`value="z"`, `value="v2"`, `value="v3"`, `evaluation="c"`, `team="t2"`} {
		if strings.Contains(text, not) {
			t.Errorf("unexpected %s", not)
		}
	}
}
