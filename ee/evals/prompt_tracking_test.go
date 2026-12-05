package evals

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

func TestPromptEvaluatorPaths(t *testing.T) {
	for _, ok := range []string{"prompt.id", "prompt.revision", "prompt.source", "prompt.query", "prompt.context", "prompt.variables.question"} {
		if err := validatePathVariable(store.EvaluatorScopeSpan, ok); err != nil {
			t.Fatal(ok, err)
		}
	}
	for _, bad := range []string{"prompt.text", "prompt.variables.a.b", "prompt.variables."} {
		if validatePathVariable(store.EvaluatorScopeTrace, bad) == nil {
			t.Fatal(bad, "accepted")
		}
	}
	if validatePathVariable(store.EvaluatorScopeSession, "prompt.id") == nil {
		t.Fatal("a session evaluator")
	}
	if !pathReadsContent("prompt.context") || pathReadsContent("prompt.id") {
		t.Fatal("content reads")
	}
	p := config.PromptDefinition{ID: "rag", Team: "t", Name: "r", SchemaProfile: "flat_strings_v1", Messages: []config.PromptMessage{{Role: "user", Content: "Q {{question}}"}}, Variables: map[string]config.PromptVariable{"question": {MaxLength: 9}}}
	tgt := &evaluationTarget{Prompt: newTargetPrompt("rag", 2, "declared", &p, map[string]string{"question": "why"})}
	text := "{{prompt.query}} {{prompt.variables.question}} {{prompt.revision}} {{prompt.source}}"
	values, _ := tgt.resolvePaths(text, 1000)
	if values["prompt.query"] != "why" || values["prompt.variables.question"] != "why" || values["prompt.revision"] != "2" || values["prompt.source"] != "declared" {
		t.Fatal(values)
	}
	if tgt.promptMissing(text) != "" {
		t.Fatal("nothing is missing")
	}
	if !strings.Contains(tgt.promptMissing("{{prompt.context}}"), "context") {
		t.Fatal("no variable of the context role")
	}
	msgs := evaltypes.SentTextMessages(json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"a"},{"type":"image_url"},{"type":"text","text":"b"}]}]`))
	if len(msgs) != 1 || msgs[0].Text != "a b" {
		t.Fatal(msgs)
	}
}

// newTargetPrompt is a target's prompt facts as a test states them.
func newTargetPrompt(id string, revision int, source string, def *config.PromptDefinition, values map[string]string) *targetPrompt {
	return &targetPrompt{id: id, revision: revision, source: source, def: def, values: values}
}
