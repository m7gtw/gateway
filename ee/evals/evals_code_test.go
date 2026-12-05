package evals

import (
	"encoding/json"
	"testing"

	"github.com/m7gtw/gateway/internal/evaltypes"
)

// Code evaluators score without a model.
func TestCodeVerdictRules(t *testing.T) {
	boolean := evaltypes.EvaluatorOutput{DataType: "boolean"}
	lo, hi := 0.0, 10.0
	numeric := evaltypes.EvaluatorOutput{DataType: "numeric", Min: &lo, Max: &hi}
	exp := json.RawMessage(`"Paris"`)
	cases := []struct {
		rule, output string
		expected     json.RawMessage
		out          evaltypes.EvaluatorOutput
		want         float64
	}{
		{`{"type":"exact_match"}`, " Paris ", exp, boolean, 1},
		{`{"type":"exact_match"}`, "paris", exp, boolean, 0},
		{`{"type":"exact_match","case_insensitive":true}`, "paris", exp, boolean, 1},
		{`{"type":"contains"}`, "It is Paris.", exp, numeric, 10},
		{`{"type":"contains"}`, "It is Lyon.", exp, numeric, 0},
		{`{"type":"contains","value":"Paris"}`, "Paris!", nil, boolean, 1},
		{`{"type":"not_contains","value":"As an AI"}`, "As an AI model…", nil, boolean, 0},
		{`{"type":"regex","pattern":"^\\d{5}-\\d{3}$"}`, "01310-100", nil, boolean, 1},
		{`{"type":"regex","pattern":"^abc$","case_insensitive":true}`, "ABC", nil, boolean, 1},
		{`{"type":"json_valid"}`, ` {"a":1} `, nil, boolean, 1},
		{`{"type":"json_valid"}`, `{"a":`, nil, boolean, 0},
		{`{"type":"json_field_equals","path":"user.country","value":"BR"}`, `{"user":{"country":"BR"}}`, nil, boolean, 1},
		{`{"type":"json_field_equals","path":"user.age","value":"30"}`, `{"user":{"age":30}}`, nil, boolean, 1},
		{`{"type":"json_field_equals","path":"user.missing","value":"x"}`, `{"user":{}}`, nil, boolean, 0},
		{`{"type":"length_between","min":2,"max":5}`, "olá", nil, boolean, 1},
		{`{"type":"length_between","min":2,"max":5}`, "olá mundo", nil, boolean, 0},
		{`{"type":"length_between","min":2,"max":5}`, "o", nil, boolean, 0},
	}
	for i, c := range cases {
		v, err := codeVerdict(json.RawMessage(c.rule), c.out, judgeSources{Output: c.output, Expected: c.expected})
		if err != nil || v.Value == nil || *v.Value != c.want || v.Explanation == "" {
			t.Fatalf("case %d %s on %q: %+v %v", i, c.rule, c.output, v, err)
		}
	}
	// contains with neither value nor expected output never passes.
	if v, _ := codeVerdict(json.RawMessage(`{"type":"contains"}`), boolean, judgeSources{Output: "x"}); *v.Value != 0 {
		t.Fatal("empty target passed")
	}
}

func TestCodeRuleValidation(t *testing.T) {
	for _, bad := range []string{
		`{"type":"eval"}`, `{"type":"regex"}`, `{"type":"regex","pattern":"("}`,
		`{"type":"not_contains"}`, `{"type":"json_field_equals"}`,
		`{"type":"length_between","min":5,"max":2}`, `{"type":"length_between"}`,
		`{"type":"contains","extra":1}`, `[]`,
	} {
		if _, err := decodeCodeRule(json.RawMessage(bad)); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}
