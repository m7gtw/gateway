package evals

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Code evaluators: deterministic checks that score an answer
// without calling a model, for what a judge would only make slower, costlier
// and less repeatable: exact answers, required words, formats and lengths.
// Here they are a kind of evaluator, usable wherever an LLM judge is.

type codeRule struct {
	Type            string `json:"type"`
	Value           string `json:"value,omitempty"`
	Pattern         string `json:"pattern,omitempty"`
	Path            string `json:"path,omitempty"`
	Min             *int   `json:"min,omitempty"`
	Max             *int   `json:"max,omitempty"`
	CaseInsensitive bool   `json:"case_insensitive,omitempty"`
}

var codeRuleTypes = map[string]string{
	"exact_match":       "the answer equals the value, or the expected output when no value is set",
	"contains":          "the answer contains the value, or the expected output",
	"not_contains":      "the answer does not contain the value",
	"regex":             "the answer matches the RE2 pattern",
	"json_valid":        "the answer is valid JSON",
	"json_field_equals": "the JSON answer has the value at the dotted path",
	"length_between":    "the answer has between min and max characters",
}

func decodeCodeRule(raw json.RawMessage) (codeRule, error) {
	var r codeRule
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil {
		return r, errors.New("rule must be an object with type and its parameters")
	}
	if codeRuleTypes[r.Type] == "" {
		return r, errors.New("rule.type must be exact_match, contains, not_contains, regex, json_valid, json_field_equals or length_between")
	}
	if len(r.Value) > 2000 || len(r.Pattern) > 500 || len(r.Path) > 200 {
		return r, errors.New("rule value is up to 2000 characters, pattern 500, path 200")
	}
	switch r.Type {
	case "not_contains":
		if r.Value == "" {
			return r, errors.New("not_contains needs a value")
		}
	case "regex":
		if _, err := regexp.Compile(r.Pattern); r.Pattern == "" || err != nil {
			return r, errors.New("regex needs a valid RE2 pattern")
		}
	case "json_field_equals":
		if r.Path == "" {
			return r, errors.New("json_field_equals needs a path")
		}
	case "length_between":
		if r.Min == nil || r.Max == nil || *r.Min < 0 || *r.Max < *r.Min {
			return r, errors.New("length_between needs 0 <= min <= max")
		}
	}
	return r, nil
}

// validateCodeEvaluator checks a code evaluator: a rule, no judge, and a
// boolean or numeric score (a pass is true or the maximum).
func validateCodeEvaluator(e store.EvalEvaluator) (evaltypes.EvaluatorOutput, error) {
	var out evaltypes.EvaluatorOutput
	if !corekit.ValidName(e.Name, 80) {
		return out, errors.New("name must be 1-80 characters")
	}
	if e.JudgeModel != "" || e.Prompt != "" || len(e.Variables) > 0 && string(e.Variables) != "null" {
		return out, errors.New("a code evaluator has a rule instead of judge_model, prompt and variables")
	}
	if _, err := decodeCodeRule(e.Rule); err != nil {
		return out, err
	}
	if json.Unmarshal(e.Output, &out) != nil {
		return out, errors.New("output must describe the score")
	}
	switch out.DataType {
	case "boolean":
	case "numeric":
		if out.Min == nil || out.Max == nil || *out.Min >= *out.Max {
			return out, errors.New("a numeric code evaluator needs min below max (a fail scores min, a pass max)")
		}
	default:
		return out, errors.New("code evaluators produce boolean or numeric scores")
	}
	return out, validatePass(out)
}

func expectedText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	return string(raw)
}

func jsonPath(doc any, path string) (any, bool) {
	for _, part := range strings.Split(path, ".") {
		m, ok := doc.(map[string]any)
		if !ok {
			return nil, false
		}
		if doc, ok = m[part]; !ok {
			return nil, false
		}
	}
	return doc, true
}

// codeVerdict runs a rule; the explanation says what was checked.
func codeVerdict(raw json.RawMessage, out evaltypes.EvaluatorOutput, src judgeSources) (judgeVerdict, error) {
	r, err := decodeCodeRule(raw)
	if err != nil {
		return judgeVerdict{}, err
	}
	answer, target := src.Output, r.Value
	if target == "" && (r.Type == "exact_match" || r.Type == "contains") {
		target = expectedText(src.Expected)
	}
	norm := func(s string) string {
		s = strings.TrimSpace(s)
		if r.CaseInsensitive {
			return strings.ToLower(s)
		}
		return s
	}
	pass, why := false, ""
	switch r.Type {
	case "exact_match":
		pass, why = norm(answer) == norm(target), "the answer equals the expected text"
	case "contains":
		pass, why = target != "" && strings.Contains(norm(answer), norm(target)), fmt.Sprintf("the answer contains %q", target)
	case "not_contains":
		pass, why = !strings.Contains(norm(answer), norm(target)), fmt.Sprintf("the answer does not contain %q", target)
	case "regex":
		pattern := r.Pattern
		if r.CaseInsensitive {
			pattern = "(?i)" + pattern
		}
		pass, why = regexp.MustCompile(pattern).MatchString(answer), "the answer matches "+r.Pattern
	case "json_valid":
		pass, why = json.Valid([]byte(strings.TrimSpace(answer))), "the answer is valid JSON"
	case "json_field_equals":
		var doc any
		if json.Unmarshal([]byte(strings.TrimSpace(answer)), &doc) == nil {
			if v, ok := jsonPath(doc, r.Path); ok {
				got, _ := json.Marshal(v)
				if s, isString := v.(string); isString {
					got = []byte(s)
				}
				pass = norm(string(got)) == norm(r.Value)
			}
		}
		why = fmt.Sprintf("%s equals %q", r.Path, r.Value)
	case "length_between":
		n := utf8.RuneCountInString(answer)
		pass, why = n >= *r.Min && n <= *r.Max, fmt.Sprintf("%d characters, between %d and %d", n, *r.Min, *r.Max)
	}
	v := judgeVerdict{Explanation: map[bool]string{true: "Pass: ", false: "Fail: not "}[pass] + why}
	score := 0.0
	if out.DataType == "numeric" {
		score = *out.Min
		if pass {
			score = *out.Max
		}
	} else if pass {
		score = 1
	}
	v.Value = &score
	return v, nil
}
