package evals

import (
	"errors"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// An experiment reads a team prompt as a published reader does: the
// publication and not a later draft, under the typed profile's flag and the
// team's plan. These were four steps of
// TestPromptJSONSchemaPublishedLifecyclePlanAndEvalPostgres in
// internal/gateway, which called the module through a bridge; the
// same prompt states are built here on the store.
func TestTeamPromptPublicationProfileAndPlanPostgres(t *testing.T) {
	s, db, _ := ownershipFixture(t, "http://127.0.0.1:1")
	m, ctx := moduleOf(s), store.WithAuditActor(t.Context(), "bootstrap_admin")
	if err := db.EnsureDeclaredTeams(ctx, []config.Key{{Team: "platform"}}); err != nil {
		t.Fatal(err)
	}
	flat := config.PromptDefinition{ID: "support", Team: "platform", Name: "Support", SchemaProfile: config.PromptSchemaProfile,
		Messages:  []config.PromptMessage{{Role: "system", Content: "hello {{name}}"}},
		Variables: map[string]config.PromptVariable{"name": {Required: true, MaxLength: 100}}}
	typed := typedManagedPrompt(t)
	must := func(state store.PromptState, err error) store.PromptState {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	// with is the running configuration with the typed profile's flag and,
	// when rights is not nil, a plan of the team with those rights.
	with := func(jsonSchema bool, rights []string) *config.Config {
		c := *m.Running()
		c.Features = map[string]bool{"prompt_json_schema": jsonSchema}
		if rights != nil {
			c.Features["feature_plan_entitlements"] = true
			c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "sdk", Name: "SDK", Rights: rights}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "sdk"}}}
		}
		return &c
	}
	base := []string{"prompt_registry", "prompt_api", "prompt_api_render", "prompt_scoped_read"}
	typedAccess := store.PromptProfileAccess{JSONSchema: true}

	// The flat prompt is published; a typed draft comes after it.
	state := must(db.SavePrompt(ctx, flat, 0, store.PromptBase{}, "flat"))
	state = must(db.PublishPrompt(ctx, flat.ID, "", state.Version, state.CurrentRevision, store.PromptBase{}, "flat-publish"))
	state = must(db.SavePrompt(ctx, typed, state.Version, store.PromptBase{}, "typed-draft"))
	if p, revision, err := m.teamPrompt(ctx, with(false, nil), "platform", flat.ID, 0); err != nil || p.SchemaProfile != config.PromptSchemaProfile || revision != 1 {
		t.Fatal("an experiment read the latest draft instead of the publication", revision, err)
	}
	// The typed revision is published, a flat draft comes after it, and
	// the typed profile goes off: the publication is refused, not replaced
	// by the draft.
	state = must(db.PublishPrompt(ctx, flat.ID, "", state.Version, 2, store.PromptBase{}, "typed-publish", typedAccess))
	state = must(db.SavePrompt(ctx, flat, state.Version, store.PromptBase{}, "flat-draft"))
	if _, _, err := m.teamPrompt(ctx, with(false, nil), "platform", flat.ID, 0); !errors.Is(err, store.ErrPromptProfileDisabled) {
		t.Fatal("an experiment read a typed publication with its flag off", err)
	}
	// With the flag on, a plan without the typed right is the ceiling.
	if _, _, err := m.teamPrompt(ctx, with(true, base), "platform", flat.ID, 0); !errors.Is(err, store.ErrPromptEntitlement) {
		t.Fatal("an experiment read a typed publication outside the team's plan", err)
	}
	if p, _, err := m.teamPrompt(ctx, with(true, append(append([]string{}, base...), "prompt_json_schema")), "platform", flat.ID, 0); err != nil || p.SchemaProfile != config.PromptJSONSchemaProfile {
		t.Fatal("an experiment could not read a typed publication in the team's plan", err)
	}
	// The flat revision is published again while a typed draft exists,
	// with the typed right and flag gone: the publication is chosen before
	// its profile's ceiling.
	state = must(db.PublishPrompt(ctx, flat.ID, "", state.Version, 1, store.PromptBase{}, "flat-republish", typedAccess))
	must(db.SavePrompt(ctx, typed, state.Version, store.PromptBase{}, "typed-draft-again"))
	if p, _, err := m.teamPrompt(ctx, with(false, base), "platform", flat.ID, 0); err != nil || p.SchemaProfile != config.PromptSchemaProfile {
		t.Fatal("a typed draft imposed its plan right on a flat publication", err)
	}
}
