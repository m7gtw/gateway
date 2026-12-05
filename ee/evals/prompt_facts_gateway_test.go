package evals

import (
	"encoding/json"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A span evaluator that reads the prompt's variables by role reads the
// revision only as one of its own team's: another team's evaluator over a
// span that names that prompt reads no definition. It was the
// last step of TestPromptVariablesInEvaluatorsPostgres in internal/gateway,
// which called the module through a bridge.
func TestPromptFactsStayInTheTeamPostgres(t *testing.T) {
	s, db, _ := ownershipFixture(t, "http://127.0.0.1:1")
	editConfig(s, func(c *config.Config) {
		c.Features["evals"], c.Features[config.PromptTrackingFlag], c.Features["prompt_registry"] = true, true, true
	})
	m, ctx := moduleOf(s), store.WithAuditActor(t.Context(), "bootstrap_admin")
	if err := db.EnsureDeclaredTeams(ctx, []config.Key{{Team: "acme"}, {Team: "globex"}}); err != nil {
		t.Fatal(err)
	}
	rag := config.PromptDefinition{ID: "rag", Team: "acme", Name: "RAG", SchemaProfile: config.PromptSchemaProfile,
		Messages:      []config.PromptMessage{{Role: "system", Content: "Use only these passages:\n{{passages}}"}, {Role: "user", Content: "{{ask}}"}},
		Variables:     map[string]config.PromptVariable{"ask": {Required: true, MaxLength: 500}, "passages": {Required: true, MaxLength: 4000}},
		VariableRoles: map[string]string{"ask": "query", "passages": "context"}}
	state, err := db.SavePrompt(ctx, rag, 0, store.PromptBase{}, "save")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishPrompt(ctx, rag.ID, "", state.Version, state.CurrentRevision, store.PromptBase{}, "publish"); err != nil {
		t.Fatal(err)
	}
	// facts reads what a span evaluator of team reads of the prompt behind
	// a request span that names rag's first revision.
	facts := func(team string) (read, definition bool, missing string) {
		const text = "{{prompt.context}}"
		target := &evaluationTarget{Scope: store.EvaluatorScopeSpan, TeamID: team,
			Input: json.RawMessage(`[{"role":"system","content":"Use only these passages:\nX"},{"role":"user","content":"Y"}]`),
			Span:  &store.SpanRow{Kind: store.SpanKindRequest, Attributes: json.RawMessage(`{"prompt_id":"rag","prompt_revision":1,"prompt_source":"declared"}`)}}
		m.loadPromptFacts(ctx, target, text)
		return target.Prompt != nil, target.Prompt != nil && target.Prompt.def != nil, target.promptMissing(text)
	}
	if read, definition, missing := facts("acme"); !read || !definition || missing != "" {
		t.Fatal("the owning team's evaluator did not read its prompt", read, definition, missing)
	}
	if read, definition, missing := facts("globex"); !read || definition || missing == "" {
		t.Fatal("another team's prompt was read", read, definition, missing)
	}
}
