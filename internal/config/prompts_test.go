package config

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func promptFixture() PromptDefinition {
	return PromptDefinition{ID: "support", Team: "team_example", Name: "Support", SchemaProfile: PromptSchemaProfile, Messages: []PromptMessage{{Role: "system", Content: `Answer {{name}} in {{language}}. Literal \{{escaped}}.`}}, Variables: map[string]PromptVariable{"name": {Required: true, MaxLength: 100}, "language": {Required: true, MinLength: 2, MaxLength: 10, Enum: []string{"en", "pt-BR"}}}}
}

func TestPromptRendererSinglePassAndUnicodeBounds(t *testing.T) {
	p := promptFixture()
	messages, err := RenderPrompt(p, map[string]string{"name": "{{language}} <script>日本語🙂", "language": "pt-BR"})
	if err != nil {
		t.Fatal(err)
	}
	if messages[0].Content != `Answer {{language}} <script>日本語🙂 in pt-BR. Literal {{escaped}}.` {
		t.Fatalf("recursive/executable substitution: %q", messages[0].Content)
	}
	p.Messages = []PromptMessage{{Role: "user", Content: "{{name}}"}}
	delete(p.Variables, "language")
	p.Variables["name"] = PromptVariable{Required: true, MinLength: 1, MaxLength: 2}
	if _, err := RenderPrompt(p, map[string]string{"name": "🙂界"}); err != nil {
		t.Fatalf("Unicode code points counted as bytes: %v", err)
	}
	if _, err := RenderPrompt(p, map[string]string{"name": "🙂界a"}); err == nil {
		t.Fatal("codepoint max ignored")
	}
}

func TestPromptValidationRejectsAmbiguityCodeAndResourceGrowth(t *testing.T) {
	for name, mutate := range map[string]func(*PromptDefinition){
		"unknown placeholder":  func(p *PromptDefinition) { p.Messages[0].Content = "{{secret}}" },
		"template expression":  func(p *PromptDefinition) { p.Messages[0].Content = "{{ env.SECRET }}" },
		"unclosed placeholder": func(p *PromptDefinition) { p.Messages[0].Content = "{{name" },
		"invalid UTF8":         func(p *PromptDefinition) { p.Messages[0].Content = string([]byte{255}) },
		"control":              func(p *PromptDefinition) { p.Messages[0].Content = "\x1b" },
		"unused variable":      func(p *PromptDefinition) { p.Variables["unused"] = PromptVariable{MaxLength: 10} },
		"oversize":             func(p *PromptDefinition) { p.Messages[0].Content = strings.Repeat("x", MaxPromptTemplateBytes+1) },
		"schema":               func(p *PromptDefinition) { p.SchemaProfile = "2020-12" },
		"tool role":            func(p *PromptDefinition) { p.Messages[0].Role = "tool" },
		"impossible bounds":    func(p *PromptDefinition) { p.Variables["name"] = PromptVariable{MinLength: 5, MaxLength: 4} },
	} {
		t.Run(name, func(t *testing.T) {
			p := promptFixture()
			mutate(&p)
			if err := ValidatePrompt(p); err == nil {
				t.Fatal("unsafe prompt accepted")
			}
		})
	}
	p := promptFixture()
	for name, vars := range map[string]map[string]string{"missing": {"language": "en"}, "extra": {"name": "a", "language": "en", "extra": "x"}, "enum": {"name": "a", "language": "xx"}, "control": {"name": "\x00", "language": "en"}} {
		t.Run(name, func(t *testing.T) {
			if _, err := RenderPrompt(p, vars); err == nil {
				t.Fatal("invalid variables rendered")
			}
		})
	}
	if err := ValidatePrompts([]PromptDefinition{p, p}); err == nil {
		t.Fatal("duplicate IDs accepted")
	}
	clone := ClonePrompts([]PromptDefinition{p})
	clone[0].Messages[0].Content = "modified"
	clone[0].Variables["language"].Enum[0] = "modified"
	if p.Messages[0].Content == "modified" || p.Variables["language"].Enum[0] == "modified" {
		t.Fatal("private clone aliases mutable source")
	}
}

func TestPromptRenderOutputBoundAndStableFingerprint(t *testing.T) {
	p := promptFixture()
	p.Messages = []PromptMessage{{Role: "user", Content: strings.Repeat("{{name}}", 32) + "{{language}}"}}
	p.Variables["name"] = PromptVariable{Required: true, MaxLength: 8192}
	if _, err := RenderPrompt(p, map[string]string{"name": strings.Repeat("x", 8192), "language": "en"}); err == nil {
		t.Fatal("unbounded expanded output accepted")
	}
	first, err := PromptFingerprint(promptFixture())
	if err != nil {
		t.Fatal(err)
	}
	p = promptFixture()
	p.Variables = map[string]PromptVariable{"language": p.Variables["language"], "name": p.Variables["name"]}
	second, _ := PromptFingerprint(p)
	if first != second {
		t.Fatal("map order changed fingerprint")
	}
}

func TestEntityPromptProfileIsRequiredAndContentCloneRemainsPrivate(t *testing.T) {
	for _, profile := range []string{"", "unknown", "flat_strings_v1"} {
		p := promptFixture()
		p.SchemaProfile = profile
		if (ValidatePrompt(p) == nil) != (profile == "flat_strings_v1") {
			t.Fatal("required profile", profile)
		}
	}
	p := promptFixture()
	clone := ClonePrompts([]PromptDefinition{p})
	clone[0].Messages[0].Content = "changed"
	v := clone[0].Variables["language"]
	v.Enum[0] = "changed"
	clone[0].Variables["language"] = v
	if p.Messages[0].Content == "changed" || p.Variables["language"].Enum[0] == "changed" {
		t.Fatal("private prompt aliases")
	}
}

func RenderPrompt(p PromptDefinition, variables map[string]string) ([]PromptMessage, error) {
	if p.SchemaProfile == PromptSchemaProfile {
		return renderFlatPrompt(p, variables)
	}
	for _, v := range variables {
		if !utf8.ValidString(v) {
			return nil, errPromptJSON
		}
	}
	raw, e := json.Marshal(variables)
	if e != nil {
		return nil, e
	}
	if variables == nil {
		raw = []byte("{}")
	}
	return RenderPromptJSON(p, raw)
}
