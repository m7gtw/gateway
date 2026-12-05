package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// Reading a prompt's variables back from a request, the roles,
// the prompt_tracking block and the prompt events' configuration.

func ragPrompt() PromptDefinition {
	return PromptDefinition{ID: "rag", Team: "t1", Name: "RAG", SchemaProfile: "flat_strings_v1",
		Messages:  []PromptMessage{{Role: "system", Content: "Context:\n{{context}}\nEnd."}, {Role: "user", Content: "Q: {{question}} (be brief)"}},
		Variables: map[string]PromptVariable{"context": {MaxLength: 1000}, "question": {MaxLength: 100}}}
}

func TestExtractPromptVariables(t *testing.T) {
	p := ragPrompt()
	sent := []PromptTextMessage{{Role: "system", Text: "Context:\nShips in 2 days. End. really\nEnd."}, {Role: "user", Text: "Q: When? (be brief)"}, {Role: "assistant", Text: "later turn"}}
	values, found := ExtractPromptVariables(p, sent)
	if !found || values["question"] != "When?" || values["context"] != "Ships in 2 days. End. really" {
		t.Fatalf("values %v found %v", values, found)
	}
	// A message the client put first is skipped; the template still matches.
	values, found = ExtractPromptVariables(p, append([]PromptTextMessage{{Role: "user", Text: "prefix"}}, sent...))
	if !found || values["question"] != "When?" {
		t.Fatal("a leading message broke the match", values)
	}
	// Text that does not follow the template is no match at all.
	if _, found := ExtractPromptVariables(p, []PromptTextMessage{{Role: "system", Text: "Other"}, {Role: "user", Text: "Q: x (be brief)"}}); found {
		t.Fatal("an edited system message matched")
	}
	// Two adjacent placeholders cannot be told apart; a repeated one with
	// two values is dropped; an escaped brace is literal text.
	p.Messages = []PromptMessage{{Role: "user", Content: `{{a}}{{b}} and {{c}} or {{c}} \{{literal}}`}}
	p.Variables = map[string]PromptVariable{"a": {MaxLength: 9}, "b": {MaxLength: 9}, "c": {MaxLength: 9}}
	values, found = ExtractPromptVariables(p, []PromptTextMessage{{Role: "user", Text: "xy and 1 or 2 {{literal}}"}})
	if !found || len(values) != 0 {
		t.Fatalf("ambiguous or conflicting values kept: %v", values)
	}
	// A placeholder after an ambiguous one is not known either.
	values, _ = ExtractPromptVariables(p, []PromptTextMessage{{Role: "user", Text: "xy and 1 or 1 {{literal}}"}})
	if len(values) != 0 {
		t.Fatalf("after an ambiguous placeholder: %v", values)
	}
	p.Messages = []PromptMessage{{Role: "user", Content: `<{{c}}> or <{{c}}>`}}
	p.Variables = map[string]PromptVariable{"c": {MaxLength: 9}}
	values, _ = ExtractPromptVariables(p, []PromptTextMessage{{Role: "user", Text: "<1> or <1>"}})
	if values["c"] != "1" {
		t.Fatalf("a consistent repeat: %v", values)
	}
	values, _ = ExtractPromptVariables(p, []PromptTextMessage{{Role: "user", Text: "<1> or <2>"}})
	if len(values) != 0 {
		t.Fatalf("a repeat with two values: %v", values)
	}
}

func TestPromptRoleVariable(t *testing.T) {
	p := ragPrompt()
	if PromptRoleVariable(p, PromptRoleQuery) != "question" || PromptRoleVariable(p, PromptRoleContext) != "context" {
		t.Fatal("conventional names")
	}
	p.VariableRoles = map[string]string{"context": PromptRoleQuery}
	if PromptRoleVariable(p, PromptRoleQuery) != "context" {
		t.Fatal("a mark wins over the name")
	}
	p.Variables = map[string]PromptVariable{"x": {MaxLength: 1}}
	p.VariableRoles = nil
	if PromptRoleVariable(p, PromptRoleContext) != "" {
		t.Fatal("no variable of the role")
	}
}

func TestPromptVariableRoles(t *testing.T) {
	p := ragPrompt()
	before, err := PromptFingerprint(p)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), "variable_roles") {
		t.Fatal("an empty roles field is written, changing every fingerprint")
	}
	p.VariableRoles = map[string]string{"question": PromptRoleQuery}
	after, err := PromptFingerprint(p)
	if err != nil || after == before {
		t.Fatal("roles are part of the content", err)
	}
	var back PromptDefinition
	raw, _ = json.Marshal(p)
	if err := json.Unmarshal(raw, &back); err != nil || back.VariableRoles["question"] != PromptRoleQuery {
		t.Fatal("round trip", err, back.VariableRoles)
	}
	clone := ClonePrompts([]PromptDefinition{p})
	clone[0].VariableRoles["question"] = PromptRoleContext
	if p.VariableRoles["question"] != PromptRoleQuery {
		t.Fatal("the clone shares the roles")
	}
	for _, roles := range []map[string]string{{"nope": PromptRoleQuery}, {"question": "answer"}} {
		p.VariableRoles = roles
		if ValidatePrompt(p) == nil {
			t.Fatal("invalid roles accepted", roles)
		}
	}
}

func TestPromptTrackingConfig(t *testing.T) {
	var p PromptTrackingConfig
	if p.TokenTTL() != DefaultPromptRenderTokenTTL || !p.AcceptsDeclared() || p.Validate() != nil {
		t.Fatal("defaults")
	}
	off := false
	p = PromptTrackingConfig{RenderTokenTTL: "10m", DeclaredHeaders: &off}
	if p.TokenTTL().Minutes() != 10 || p.AcceptsDeclared() || p.Validate() != nil {
		t.Fatal("explicit values")
	}
	for _, ttl := range []string{"30s", "25h", "soon"} {
		if (PromptTrackingConfig{RenderTokenTTL: ttl}).Validate() == nil {
			t.Fatal("ttl accepted", ttl)
		}
	}
	ch := AlertChannel{ID: "p", Name: "P", Kind: "webhook", URLEnv: "X", Events: PromptEvents}
	if err := ch.ValidateShape(); err != nil {
		t.Fatal(err)
	}
	rule := AlertRule{ID: "r", Name: "r", Scope: AlertScopeGlobal, Mode: AlertModeScheduled, Signal: AlertSignalPrompts, Filters: []AlertRuleFilter{{Field: "event", Values: []string{PromptCreatedEvent}}}}
	if rule.Validate() == nil {
		t.Fatal("a scheduled prompts rule")
	}
	rule.Mode = AlertModeRealtime
	if err := rule.Validate(); err != nil {
		t.Fatal(err)
	}
	rule.Filters = []AlertRuleFilter{{Field: "model", Values: []string{"x"}}}
	if rule.Validate() == nil {
		t.Fatal("a request field on the prompts signal")
	}
}

// Regression: a context holding the text after its
// placeholder is ambiguous and left unresolved; a template rendered for
// the latest turn is read from the latest messages of a long history.
func TestExtractPromptVariablesReview(t *testing.T) {
	p := PromptDefinition{ID: "rag", Team: "t", Name: "r", SchemaProfile: "flat_strings_v1",
		Messages:  []PromptMessage{{Role: "user", Content: "{{context}}\n\nQuestion: {{query}}"}},
		Variables: map[string]PromptVariable{"context": {MaxLength: 999}, "query": {MaxLength: 99}}}
	faq := "Doc A\n\nQuestion: how long?\nAnswer: 5 days."
	values, found := ExtractPromptVariables(p, []PromptTextMessage{{Role: "user", Text: faq + "\n\nQuestion: can I cancel?"}})
	if !found || len(values) != 0 {
		t.Fatalf("an ambiguous reading was kept: %v", values)
	}
	values, _ = ExtractPromptVariables(p, []PromptTextMessage{{Role: "user", Text: "Doc A\n\nQuestion: can I cancel?"}})
	if values["context"] != "Doc A" || values["query"] != "can I cancel?" {
		t.Fatalf("the only reading: %v", values)
	}
	p.Messages = []PromptMessage{{Role: "system", Content: "Ctx: {{context}}"}, {Role: "user", Content: "{{query}}"}}
	history := []PromptTextMessage{{Role: "system", Text: "Ctx: docs"}, {Role: "user", Text: "first turn"}, {Role: "assistant", Text: "answer"}, {Role: "user", Text: "current turn"}}
	values, found = ExtractPromptVariables(p, history)
	if !found || values["query"] != "current turn" || values["context"] != "docs" {
		t.Fatalf("the latest turn: %v %v", values, found)
	}
}

// Regression: agreement of the shortest and longest reading proves a
// value only up to the first placeholder where they differ.
func TestExtractPromptVariablesPrefix(t *testing.T) {
	p := PromptDefinition{ID: "x", Team: "t", Name: "x", SchemaProfile: "flat_strings_v1",
		Messages:  []PromptMessage{{Role: "user", Content: "{{a}}X{{b}}Y{{c}}"}},
		Variables: map[string]PromptVariable{"a": {MaxLength: 99}, "b": {MaxLength: 99}, "c": {MaxLength: 99}}}
	values, found := ExtractPromptVariables(p, []PromptTextMessage{{Role: "user", Text: "1X2Y1X2Y3"}})
	if !found || len(values) != 0 {
		t.Fatalf("a value with another reading was kept: %v", values)
	}
	values, _ = ExtractPromptVariables(p, []PromptTextMessage{{Role: "user", Text: "1X2Y3"}})
	if values["a"] != "1" || values["b"] != "2" || values["c"] != "3" {
		t.Fatal(values)
	}
}
