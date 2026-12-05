package evals

import (
	"encoding/json"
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
		v, err := decisionScore([]byte(body), boolean)
		if err != nil || *v.Value != want || !strings.Contains(v.Explanation, "probability") {
			t.Fatalf("%s: %+v %v", body, v, err)
		}
	}
	cat := evaltypes.EvaluatorOutput{DataType: "categorical", Categories: []string{"polite", "neutral", "rude"}}
	v, err := decisionScore([]byte(`{"answers":{"verdict":{"type":"choice","confidence":0.9,"probabilities":{"polite":0.05,"neutral":0.15,"rude":0.8}}}}`), cat)
	if err != nil || v.StringValue != "rude" || !strings.Contains(v.Explanation, "0.80") {
		t.Fatalf("choice %+v %v", v, err)
	}
	for _, bad := range []string{`{}`, `{"answers":{}}`, `{"answers":{"verdict":{"type":"noul","noul":1.5}}}`, `{"answers":{"verdict":{"type":"choice","probabilities":{"other":1}}}}`, `not json`} {
		out := boolean
		if strings.Contains(bad, "choice") {
			out = cat
		}
		if _, err := decisionScore([]byte(bad), out); err == nil {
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
