package evals

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// A decision model answers one question; yes/no becomes a
// boolean at 0.5 and a choice the most probable category.
func TestDecisionJudgeScores(t *testing.T) {
	boolean := evaltypes.EvaluatorOutput{DataType: "boolean"}
	for body, want := range map[string]float64{
		`{"model":"clef","answers":{"verdict":{"type":"noul","noul":0.99}}}`: 1,
		`{"model":"clef","answers":{"verdict":{"type":"noul","noul":0.5}}}`:  1,
		`{"model":"clef","answers":{"verdict":{"type":"noul","noul":0.49}}}`: 0,
	} {
		v, err := decisionScore([]byte(body), boolean, defaultDecisionYes)
		if err != nil || *v.Value != want || !strings.Contains(v.Explanation, "probability") {
			t.Fatalf("%s: %+v %v", body, v, err)
		}
	}
	// A judge guardrail moves where yes begins (its score_threshold); the
	// result keeps the probability and the threshold it was read with.
	for _, c := range []struct {
		noul, yes string
		want      float64
	}{{"0.79", "0.8", 0}, {"0.8", "0.8", 1}, {"0.3", "0.25", 1}, {"0.2", "0.25", 0}} {
		yes, _ := strconv.ParseFloat(c.yes, 64)
		v, err := decisionScore([]byte(`{"answers":{"verdict":{"type":"noul","noul":`+c.noul+`}}}`), boolean, yes)
		if err != nil || *v.Value != c.want || string(v.ValueJSON) != `{"probability":`+c.noul+`,"threshold":`+c.yes+`}` {
			t.Fatalf("probability %s from %s: %+v %s %v", c.noul, c.yes, v, v.ValueJSON, err)
		}
	}
	cat := evaltypes.EvaluatorOutput{DataType: "categorical", Categories: []string{"polite", "neutral", "rude"}}
	v, err := decisionScore([]byte(`{"answers":{"verdict":{"type":"choice","confidence":0.9,"probabilities":{"polite":0.05,"neutral":0.15,"rude":0.8}}}}`), cat, defaultDecisionYes)
	if err != nil || v.StringValue != "rude" || !strings.Contains(v.Explanation, "0.80") {
		t.Fatalf("choice %+v %v", v, err)
	}
	for _, bad := range []string{`{}`, `{"answers":{}}`, `{"answers":{"verdict":{"type":"noul","noul":1.5}}}`, `{"answers":{"verdict":{"type":"choice","probabilities":{"other":1}}}}`, `not json`} {
		out := boolean
		if strings.Contains(bad, "choice") {
			out = cat
		}
		if _, err := decisionScore([]byte(bad), out, defaultDecisionYes); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
	q := judgeDecisionQuestion(cat)
	if q["type"] != "choice" || len(q["criteria"].(map[string]string)) != 3 || judgeDecisionQuestion(boolean)["type"] != "noul" {
		t.Fatalf("questions %+v", q)
	}
}

func TestDecisionJudgeValidation(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"systemone_decisions": true}, Models: []config.Model{
		{ID: "clef", Capabilities: []string{"systemone"}},
		{ID: "chat"},
		{ID: "both", Capabilities: []string{"chat", "systemone"}},
	}}
	ev := func(model, out string) store.EvalEvaluator {
		return store.EvalEvaluator{Name: "j", JudgeModel: model, Prompt: "Answer: {{output}} ok?", Output: json.RawMessage(out)}
	}
	if _, err := validateEvaluator(c, ev("clef", `{"data_type":"boolean"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := validateEvaluator(c, ev("clef", `{"data_type":"categorical","categories":["a","b"]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := validateEvaluator(c, ev("clef", `{"data_type":"numeric","min":0,"max":1}`)); err == nil {
		t.Fatal("numeric decision judge accepted")
	}
	c.Features["systemone_decisions"] = false
	if _, err := validateEvaluator(c, ev("clef", `{"data_type":"boolean"}`)); err == nil {
		t.Fatal("decision judge without the route flag accepted")
	}
	s := moduleOn(t, c, nil)
	// An alias that also chats stays an LLM judge.
	if !s.decisionJudge("clef") || s.decisionJudge("chat") || s.decisionJudge("both") || s.decisionJudge("ghost") {
		t.Fatal("decisionJudge")
	}
}
