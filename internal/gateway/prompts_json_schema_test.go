package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func typedManagedPrompt(t *testing.T) config.PromptDefinition {
	t.Helper()
	p := managedPrompt()
	p.SchemaProfile = config.PromptJSONSchemaProfile
	p.Variables = nil
	p.Messages = []config.PromptMessage{{Role: "user", Content: "Hello {{name}}; count={{count}}; optional={{extra}}"}}
	if err := json.Unmarshal([]byte(`{"type":"object","additionalProperties":false,"properties":{"name":{"type":"string","minLength":1,"maxLength":100},"count":{"type":"integer","minimum":0,"maximum":100},"extra":{"type":["boolean","null"]}},"required":["name","count"]}`), &p.InputSchema); err != nil {
		t.Fatal(err)
	}
	return p
}

// What an experiment reads of the prompt at each of these states is
// TestTeamPromptPublicationProfileAndPlanPostgres in ee/evals.
func TestPromptJSONSchemaPublishedLifecyclePlanAndEvalPostgres(t *testing.T) {
	f, flat, state := publicPromptFixture(t)
	s := f.server
	ctx := context.Background()
	for _, name := range []string{"prompt_management", "prompt_render"} {
		s.base.Features[name] = true
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[name] = true })
	}
	state, err := f.db.PublishPrompt(ctx, flat.ID, "", state.Version, state.CurrentRevision, store.PromptBase{}, "flat-publish")
	if err != nil {
		t.Fatal(err)
	}
	typed := typedManagedPrompt(t)
	state, err = f.db.SavePrompt(ctx, typed, state.Version, store.PromptBase{}, "typed-draft")
	if err != nil {
		t.Fatal(err)
	}
	get := func() int { return call(s, "GET", "/v1/prompts/support", testToken, "").Code }
	if get() != 200 {
		t.Fatal("disabled typed draft shadowed flat publication")
	}
	if got := call(s, "POST", "/v1/prompts/support/render", testToken, `{"variables":{"name":null}}`); got.Code != 400 {
		t.Fatal("v1 malformed variable status changed", got.Code)
	}
	publish := func(version int64, revision int) int {
		body := fmt.Sprintf(`{"version":%d,"expected_base_fingerprint":"","revision":%d}`, version, revision)
		return adminProviderRequest(s, "POST", "/api/v1/admin/prompts/support/publish", f.cookie, f.csrf, body).Code
	}
	if publish(state.Version, 2) != 404 {
		t.Fatal("typed publish allowed with flag disabled")
	}
	s.base.Features["prompt_json_schema"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["prompt_json_schema"] = true })
	if code := publish(state.Version, 2); code != 200 {
		t.Fatal("typed publish failed", code)
	}
	state.Version++
	response := call(s, "GET", "/v1/prompts/support", testToken, "")
	var fields map[string]json.RawMessage
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &fields) != nil || len(fields) != 6 || fields["input_schema"] == nil || fields["variables"] != nil || fields["schema_profile"] == nil {
		t.Fatal("typed public projection", response.Code, response.Body.String())
	}
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"variables":{"name":"{{name}}","count":1.0,"extra":null}}`, 200},
		{`{"variables":{"name":"ok","count":1.5}}`, 422},
		{`{"variables":{"name":"ok","count":0.10000000000000001}}`, 422},
		{`{"variables":{"name":"ok","count":0e999}}`, 422},
		{`{"variables":{"name":"ok","count":1,"unknown":true}}`, 422},
		{`{"variables":{"name":"ok","count":1,"count":2}}`, 400},
		{`{"variables":{"name":"\ud800","count":1}}`, 422},
		{`{"variables":null}`, 400},
	} {
		got := call(s, "POST", "/v1/prompts/support/render", testToken, tc.body)
		if got.Code != tc.status {
			t.Fatal("typed render", tc.status, got.Code, got.Body.String())
		}
		if strings.Contains(got.Body.String(), "schemaPath") || strings.Contains(got.Body.String(), "instanceLocation") {
			t.Fatal("validator internals disclosed")
		}
	}
	state, err = f.db.SavePrompt(ctx, flat, state.Version, store.PromptBase{}, "flat-draft")
	if err != nil {
		t.Fatal(err)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["prompt_json_schema"] = false })
	if get() != 404 {
		t.Fatal("flat draft bypassed typed publication flag")
	}
	if got := adminGet(s, "/api/v1/admin/prompts/support/versions/2", f.cookie); got.Code != 200 {
		t.Fatal("admin recovery history blocked", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["prompt_json_schema"] = true })
	c := s.config.Load()
	c.Features["feature_plan_entitlements"] = true
	c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "sdk", Name: "SDK", Rights: []string{"prompt_registry", "prompt_api", "prompt_api_render", "prompt_scoped_read"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "sdk"}}}
	if get() != 403 {
		t.Fatal("typed plan right not enforced")
	}
	digest := sha256.Sum256([]byte("synthetic scoped schema reader"))
	user, e := f.db.CreateConsoleUser(ctx, "Typed reader", "team_viewer", []string{"platform"}, digest[:], "test", "request")
	if e != nil {
		t.Fatal(e)
	}
	actor := store.WithAuditActor(ctx, user.ID)
	policy := c.EntitlementPolicy()
	if _, _, e = f.db.ScopedPromptDetail(actor, flat.ID, "", 2, []string{"platform"}, nil, &policy, store.PromptProfileAccess{JSONSchema: true}); !errors.Is(e, store.ErrPromptEntitlement) {
		t.Fatal("scoped history content bypassed typed right", e)
	}
	c.PlanEntitlements.Plans[0].Rights = append(c.PlanEntitlements.Plans[0].Rights, "prompt_json_schema")
	policy = c.EntitlementPolicy()
	if get() != 200 {
		t.Fatal("typed plan grant not applied")
	}
	if _, _, e = f.db.ScopedPromptDetail(actor, flat.ID, "", 2, []string{"platform"}, nil, &policy, store.PromptProfileAccess{JSONSchema: true}); e != nil {
		t.Fatal("scoped typed read", e)
	}
	if _, _, e = f.db.ScopedPromptDetail(actor, flat.ID, "", 2, []string{"platform"}, nil, &policy); !errors.Is(e, store.ErrPromptProfileDisabled) {
		t.Fatal("scoped typed flag bypass", e)
	}
	// Restore the flat publication while a typed draft exists, with the typed
	// plan right removed. Publication selection must precede its profile ceiling.
	if code := publish(state.Version, 1); code != 200 {
		t.Fatal("flat republish", code)
	}
	state.Version++
	state, err = f.db.SavePrompt(ctx, typed, state.Version, store.PromptBase{}, "typed-draft-again")
	if err != nil {
		t.Fatal(err)
	}
	c.PlanEntitlements.Plans[0].Rights = c.PlanEntitlements.Plans[0].Rights[:4]
	c.Features["prompt_json_schema"] = false
	if get() != 200 {
		t.Fatal("typed draft imposed entitlement on flat publication")
	}
}
