package evals

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestJudgeVariableValidation(t *testing.T) {
	ok := map[string]judgeVariable{"question": {From: "input", Path: "$.messages[-1].content"}, "lang": {From: "metadata", Path: "$.lang"}}
	if err := validateJudgeVariables("Q {{question}} in {{lang}} answer {{output}}", ok); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		prompt string
		vars   map[string]judgeVariable
		want   string
	}{
		"unmapped":   {"Rate {{tone}} of {{output}}", nil, "{{tone}} has no source"},
		"unused":     {"Rate {{output}}", map[string]judgeVariable{"x": {From: "input"}}, "does not appear"},
		"bad source": {"{{x}} {{output}}", map[string]judgeVariable{"x": {From: "trace"}}, "from must be"},
		"no dollar":  {"{{x}} {{output}}", map[string]judgeVariable{"x": {From: "input", Path: "messages"}}, "start with $"},
		"bad step":   {"{{x}} {{output}}", map[string]judgeVariable{"x": {From: "input", Path: "$..all"}}, "steps"},
		"filter":     {"{{x}} {{output}}", map[string]judgeVariable{"x": {From: "input", Path: "$[?(@.a)]"}}, "steps"},
	} {
		err := validateJudgeVariables(c.prompt, c.vars)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestJudgeVariablePaths(t *testing.T) {
	doc := json.RawMessage(`{"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"capital of France?"}],"meta data":{"k":[1,2,3]}}`)
	for path, want := range map[string]string{
		"$":                      string(doc),
		"$.messages[0].role":     `"system"`,
		"$.messages[-1].content": `"capital of France?"`,
		"$['meta data'].k[2]":    `3`,
		"$['meta data'].k[-3]":   `1`,
	} {
		got, ok := resolveJSONPath(doc, path)
		if !ok || string(got) != want {
			t.Fatalf("%s = %s (%v), want %s", path, got, ok, want)
		}
	}
	for _, missing := range []string{"$.nope", "$.messages[2]", "$.messages[-3]", "$.messages.role", "$['meta data'].k.x"} {
		if got, ok := resolveJSONPath(doc, missing); ok {
			t.Fatalf("%s resolved to %s", missing, got)
		}
	}
}

func TestJudgeReplacementsFillMappedAndBuiltinVariables(t *testing.T) {
	prompt := "Q: {{question}}\nLang: {{lang}}\nAnswer: {{output}}\nRef: {{expected}}\nMissing: {{nothing}}"
	vars := map[string]judgeVariable{
		"question": {From: "input", Path: "$.messages[-1].content"},
		"lang":     {From: "metadata", Path: "$.lang"},
		"nothing":  {From: "metadata", Path: "$.absent"},
	}
	src := judgeSources{
		Input:    json.RawMessage(`{"messages":[{"role":"user","content":"capital of France?"}]}`),
		Output:   "Paris.",
		Expected: json.RawMessage(`"Paris"`),
		Metadata: json.RawMessage(`{"lang":"en"}`),
	}
	got := strings.NewReplacer(judgeReplacements(prompt, vars, src)...).Replace(prompt)
	want := "Q: capital of France?\nLang: en\nAnswer: Paris.\nRef: Paris\nMissing: "
	if got != want {
		t.Fatalf("rendered %q, want %q", got, want)
	}
	// Spaces inside the braces are the same variable.
	if got := strings.NewReplacer(judgeReplacements("{{ output }}", nil, src)...).Replace("{{ output }}"); got != "Paris." {
		t.Fatalf("spaced variable: %q", got)
	}
}

func TestInputImagesCapsAndFilters(t *testing.T) {
	parts := []string{}
	for i := 0; i < 7; i++ {
		parts = append(parts, `{"type":"image_url","image_url":{"url":"https://img.example/`+string(rune('a'+i))+`.png"}}`)
	}
	got := inputImages(json.RawMessage(`[` + strings.Join(parts, ",") + `]`))
	if len(got) != maxJudgeImages || got[0] != "https://img.example/a.png" || got[4] != "https://img.example/e.png" {
		t.Fatalf("cap %v", got)
	}
	for _, none := range []string{`"just text"`, `{"url":"https://x"}`, `{"type":"image_url","image_url":{"url":"file:///etc/passwd"}}`, `not json`} {
		if got := inputImages(json.RawMessage(none)); len(got) != 0 {
			t.Fatalf("%s found %v", none, got)
		}
	}
}
