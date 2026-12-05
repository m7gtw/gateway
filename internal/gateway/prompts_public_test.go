package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func publicPromptFixture(t *testing.T) (rotationFixture, config.PromptDefinition, store.PromptState) {
	t.Helper()
	f := newRotationFixture(t)
	for _, name := range []string{"prompt_registry", "prompt_api", "prompt_api_render"} {
		f.server.base.Features[name] = true
		editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features[name] = true })
	}
	f.server.base.Keys[0].Scopes = []string{"prompts:read", "prompts:render"}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"prompts:read", "prompts:render"} })
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	p := managedPrompt()
	state, err := f.db.SavePrompt(context.Background(), p, 0, store.PromptBase{}, "save")
	if err != nil {
		t.Fatal(err)
	}
	return f, p, state
}

func TestPublicPromptPublishedSnapshotScopeAndStrictInputPostgres(t *testing.T) {
	f, p, state := publicPromptFixture(t)
	ctx := context.Background()
	s := f.server
	var logs bytes.Buffer
	s.log = slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(&logs, nil)))
	get := func(path string) *httptest.ResponseRecorder { return call(s, "GET", path, testToken, "") }
	if got := get("/v1/prompts/support"); got.Code != 404 {
		t.Fatal("draft exposed", got.Code)
	}
	state, err := f.db.PublishPrompt(ctx, p.ID, "", state.Version, 1, store.PromptBase{}, "publish")
	if err != nil {
		t.Fatal(err)
	}
	got := get("/v1/prompts/support?revision=1")
	var content map[string]json.RawMessage
	if got.Code != 200 || got.Header().Get("Cache-Control") != "private, no-store" || json.Unmarshal(got.Body.Bytes(), &content) != nil || len(content) != 6 || content["variables"] == nil || content["actor"] != nil || content["team"] != nil {
		t.Fatal("unsafe projection", got.Code, got.Body.String())
	}
	r := httptest.NewRequest("POST", "/v1/prompts/support/render", strings.NewReader(`{"variables":{"name":"PRIVATE_VARIABLE {{name}}"},"revision":1}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", "prompt-client-render")
	r.Header.Set("traceparent", "00-12345678901234567890123456789012-1234567890123456-01")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "PRIVATE_VARIABLE {{name}}") || w.Header().Get("X-Request-Id") != "prompt-client-render" {
		t.Fatal("render or correlation", w.Code, w.Body.String())
	}
	if !strings.Contains(logs.String(), "prompt-client-render") || !strings.Contains(logs.String(), "12345678901234567890123456789012") || strings.Contains(logs.String(), "PRIVATE_TEMPLATE_MARKER") || strings.Contains(logs.String(), "PRIVATE_VARIABLE") || strings.Contains(logs.String(), testToken) {
		t.Fatal("missing journey or private log data")
	}
	for _, suffix := range []string{"?revision=2", "?revision=99"} {
		if got := get("/v1/prompts/support" + suffix); got.Code != 409 {
			t.Fatal("revision is not a publication assertion", got.Code)
		}
	}
	for _, suffix := range []string{"?revision=%zz", "?revision=1&revision=1", "?revision=0", "?revision=101", "?revision=", "?team=foreign"} {
		if got := get("/v1/prompts/support" + suffix); got.Code != 400 || strings.Contains(got.Body.String(), "PRIVATE_TEMPLATE") {
			t.Fatal("bad revision/query accepted", suffix, got.Code)
		}
	}
	for _, body := range []string{`{"Variables":{"name":"a"}}`, `{"variables":{"name":"a"},"Variables":{"name":"b"}}`, `{"variables":{"name":"a","name":"b"}}`, `{"variables":{"name":null}}`, `{"variables":null}`, `{"revision":1}`, `{"variables":{},"revision":null}`, `{"variables":{},"revision":true}`, `{"variables":{},"revision":1.0}`, `{"variables":{},"team":"foreign"}`} {
		if got := call(s, "POST", "/v1/prompts/support/render", testToken, body); got.Code != 400 {
			t.Fatal("bad render shape accepted", body, got.Code)
		}
	}
	if got := call(s, "POST", "/v1/prompts/support/render", testToken, `{"variables":{}}`); got.Code != 422 {
		t.Fatal("required variable ignored", got.Code)
	}
	// A newer draft must not replace the prior explicit publication.
	p.Messages[0].Content = "PRIVATE_DRAFT_MARKER {{name}}"
	state, err = f.db.SavePrompt(ctx, p, state.Version, store.PromptBase{}, "draft")
	if err != nil {
		t.Fatal(err)
	}
	if got := get("/v1/prompts/support"); got.Code != 200 || strings.Contains(got.Body.String(), "PRIVATE_DRAFT") {
		t.Fatal("draft replaced publication")
	}
	if _, err = f.db.PublishPrompt(ctx, p.ID, "", state.Version, 2, store.PromptBase{}, "publish2"); err != nil {
		t.Fatal(err)
	}
	if got := get("/v1/prompts/support?revision=1"); got.Code != 409 {
		t.Fatal("obsolete revision silently resolved", got.Code)
	}
	if got := call(s, "GET", "/v1/prompts/support", "", ""); got.Code != 401 {
		t.Fatal("anonymous accepted")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"route:*"} })
	if got := get("/v1/prompts/support"); got.Code != 403 {
		t.Fatal("route wildcard granted resource scope")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"prompts:read", "prompts:render"} })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Team = "foreign" })
	if err = f.db.EnsureDeclaredTeams(ctx, []config.Key{{Team: "foreign"}}); err != nil {
		t.Fatal(err)
	}
	if got := get("/v1/prompts/support?revision=99"); got.Code != 404 {
		t.Fatal("foreign publication/revision existence leaked", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Team = "platform" })
	for _, flag := range []string{"prompt_api", "prompt_registry"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = false })
		if got := get("/v1/prompts/support"); got.Code != 404 || got.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("disabled read exposed", flag, got.Code)
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["prompt_api_render"] = false })
	if got := call(s, "POST", "/v1/prompts/support/render", testToken, `{"variables":{"name":"a"}}`); got.Code != 404 {
		t.Fatal("disabled render accepted")
	}
	if got := get("/v1/prompts/support"); got.Code != 200 {
		t.Fatal("render flag disabled independent read")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["prompt_api_render"] = true })
	for range cap(s.heavyLimit) {
		s.heavyLimit <- struct{}{}
	}
	if got := call(s, "POST", "/v1/prompts/support/render", testToken, `{"variables":{"name":"a"}}`); got.Code != 503 {
		t.Fatal("bounded render admission ignored", got.Code)
	}
	for range cap(s.heavyLimit) {
		<-s.heavyLimit
	}
	// Public feature rights are separate ceilings; enabling a flag grants none.
	c := s.config.Load()
	c.Features["feature_plan_entitlements"] = true
	if got := get("/v1/prompts/support"); got.Code != 403 {
		t.Fatal("missing team plan granted public prompt", got.Code)
	}
	c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "sdk", Name: "SDK", Rights: []string{"prompt_registry", "prompt_api"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "sdk"}}}
	if got := get("/v1/prompts/support"); got.Code != 200 {
		t.Fatal("explicit plan read failed", got.Code)
	}
	if got := call(s, "POST", "/v1/prompts/support/render", testToken, `{"variables":{"name":"a"}}`); got.Code != 403 {
		t.Fatal("read plan granted render", got.Code)
	}
	c.PlanEntitlements.Plans[0].Rights = append(c.PlanEntitlements.Plans[0].Rights, "prompt_api_render")
	if got := call(s, "POST", "/v1/prompts/support/render", testToken, `{"variables":{"name":"a"}}`); got.Code != 200 {
		t.Fatal("explicit render plan failed", got.Code)
	}
	fixed := p
	fixed.ID, fixed.Name, fixed.Messages, fixed.Variables = "fixed", "Fixed", []config.PromptMessage{{Role: "user", Content: "Fixed text"}}, nil
	fixedState, err := f.db.SavePrompt(ctx, fixed, 0, store.PromptBase{}, "fixed-save")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.PublishPrompt(ctx, fixed.ID, "", fixedState.Version, 1, store.PromptBase{}, "fixed-publish"); err != nil {
		t.Fatal(err)
	}
	if got := get("/v1/prompts/fixed"); got.Code != 200 || !strings.Contains(got.Body.String(), `"variables":{}`) {
		t.Fatal("empty definitions must remain an object", got.Code, got.Body.String())
	}
}

func TestPublicPromptStoreOwnerBaseEntitlementAndCancellationPostgres(t *testing.T) {
	f, p, state := publicPromptFixture(t)
	ctx := context.Background()
	base := store.PromptBase{}
	if _, err := f.db.PublishPrompt(ctx, p.ID, "", state.Version, 1, base, "publish"); err != nil {
		t.Fatal(err)
	}
	read := func(team string, b store.PromptBase, policy *config.PlanEntitlementsConfig, rights []string) error {
		_, _, err := f.db.PublishedPromptForTeam(ctx, p.ID, team, 1, b, policy, rights, nil)
		return err
	}
	if err := read("missing", base, nil, nil); !errors.Is(err, store.ErrPromptNotFound) {
		t.Fatal("inactive/missing owner", err)
	}
	changed := p
	changed.Name = "Changed YAML"
	fingerprint, _ := config.PromptFingerprint(changed)
	if err := read("platform", store.PromptBase{Definition: &changed, Fingerprint: fingerprint}, nil, nil); !errors.Is(err, store.ErrPromptNotFound) {
		t.Fatal("stale base published", err)
	}
	policy := config.PlanEntitlementsConfig{FeatureCeilings: true, Plans: []config.EntitlementPlan{{ID: "sdk", Name: "SDK", Rights: []string{"prompt_registry", "prompt_api"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "sdk"}}}
	if err := read("platform", base, &policy, []string{"prompt_registry", "prompt_api"}); err != nil {
		t.Fatal("plan read failed", err)
	}
	if err := read("platform", base, &policy, []string{"prompt_registry", "prompt_api", "prompt_api_render"}); !errors.Is(err, store.ErrPromptEntitlement) {
		t.Fatal("missing render entitlement accepted", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := f.db.PublishedPromptForTeam(cancelled, p.ID, "platform", 0, base, nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation not propagated", err)
	}
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err = conn.Exec(ctx, `UPDATE gateway_teams SET deleted_at=clock_timestamp() WHERE id='platform'`); err != nil {
		t.Fatal(err)
	}
	if err := read("platform", base, nil, nil); !errors.Is(err, store.ErrPromptNotFound) {
		t.Fatal("deleted owner read", err)
	}
}
