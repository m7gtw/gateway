package evals

import (
	"encoding/json"
	"math"
	"sort"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestPercentileNearestRank(t *testing.T) {
	if percentile(nil, 0.5) != nil {
		t.Fatal("empty has no percentile")
	}
	v := []int64{10, 20, 30, 40}
	if *percentile(v, 0.5) != 20 || *percentile(v, 0.95) != 40 || *percentile([]int64{5}, 0.95) != 5 {
		t.Fatal(*percentile(v, 0.5), *percentile(v, 0.95))
	}
}

func TestScoreTallyHigherIsBetter(t *testing.T) {
	one, zero := 1.0, 0.0
	var tally scoreTally
	for _, pair := range [][2]store.EvalScore{
		{{Value: &one}, {Value: &zero}},              // improved
		{{Value: &zero}, {Value: &one}},              // regressed
		{{Value: &one}, {Value: &one}},               // unchanged
		{{StringVal: "polite"}, {StringVal: "rude"}}, // label changed
		{{StringVal: "rude"}, {StringVal: "rude"}},   // label unchanged
	} {
		tally.add(scoreDelta(pair[0], pair[1]))
	}
	if tally != (scoreTally{Improved: 1, Regressed: 1, Unchanged: 2, Changed: 1}) {
		t.Fatalf("%+v", tally)
	}
}

func TestAgreementAddsRMSEAndMacroF1(t *testing.T) {
	v := func(f float64) *float64 { return &f }
	pairs := [][2]store.EvalScore{
		{{Value: v(1)}, {Value: v(1)}},
		{{Value: v(1)}, {Value: v(0)}},
		{{Value: v(0)}, {Value: v(0)}},
		{{Value: v(0)}, {Value: v(0)}},
	}
	out := agreementOf(pairs)
	// F1("1") = 2·1·0.5/1.5 = 0.667; F1("0") = 2·(2/3)·1/(5/3) = 0.8.
	if math.Abs(out["rmse"].(float64)-0.5) > 1e-9 || math.Abs(out["macro_f1"].(float64)-(2.0/3+0.8)/2) > 1e-9 {
		t.Fatalf("%+v", out)
	}
	// A label only the judge (B) used still counts, with F1 zero.
	labels := agreementOf([][2]store.EvalScore{
		{{StringVal: "polite"}, {StringVal: "polite"}},
		{{StringVal: "polite"}, {StringVal: "rude"}},
	})
	if math.Abs(labels["macro_f1"].(float64)-1.0/3) > 1e-9 {
		t.Fatalf("%+v", labels)
	}
}

// Every template must be a valid evaluator as shipped, read only the
// variables it declares, and keep "higher is better" for numeric scores.
func TestEvaluatorTemplatesAreValidEvaluators(t *testing.T) {
	c := &config.Config{Models: []config.Model{{ID: "judge", Capabilities: []string{"chat"}}}}
	seen := map[string]bool{}
	for _, tpl := range evaluatorTemplates {
		// Decision models, code and rules are checked by
		// TestEvaluatorTemplateFixtures.
		if tpl.Kind != "llm_judge" {
			continue
		}
		output, _ := json.Marshal(tpl.Output)
		if _, err := validateEvaluator(c, store.EvalEvaluator{Name: tpl.Name, JudgeModel: "judge", Prompt: tpl.Prompt, Output: output, EvaluatorLive: store.EvaluatorLive{Scope: tpl.Scope}}); err != nil {
			t.Fatalf("%s: %v", tpl.ID, err)
		}
		// promptVariables is the parser the judge itself uses: distinct
		// and sorted.
		declared := append([]string{}, tpl.Variables...)
		sort.Strings(declared)
		used := promptVariables(tpl.Prompt)
		if strings.Join(declared, ",") != strings.Join(used, ",") || seen[tpl.ID] || tpl.Description == "" {
			t.Fatalf("%s: declared %v, used %v", tpl.ID, declared, used)
		}
		seen[tpl.ID] = true
	}
	if len(seen) < 8 {
		t.Fatal("gallery shrank", len(seen))
	}
}
