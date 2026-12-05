package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func promptEntitlementFixture(t *testing.T) promptScopedReviewFixture {
	t.Helper()
	f := newPromptScopedReviewFixture(t)
	c := f.s.config.Load()
	c.Features["plan_entitlements"] = true
	c.Features["prompt_entitlements"] = true
	c.PlanEntitlements = config.PlanEntitlementsConfig{
		Plans: []config.EntitlementPlan{
			{ID: "reader", Name: "Prompt reader", Rights: []string{"prompt_scoped_read"}},
			{ID: "other", Name: "Other rights", Rights: []string{"exact_cache", "mcp_execution"}},
		},
		TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "reader"}, {TeamID: "foreign", PlanID: "other"}},
	}
	return f
}

func TestPromptEntitlementsFourGETsLiveOverridesAndNoRoleGrantsPostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	f.save(t, "own", "platform")
	f.save(t, "foreign", "foreign")
	ctx := context.Background()
	base := f.s.config.Load().PlanEntitlements
	_, cookie := f.user(t, "team_viewer", "platform", "foreign")
	paths := []string{"/own", "/own/versions", "/own/versions/1"}
	assert := func(want int) {
		t.Helper()
		for _, path := range paths {
			got := adminGet(f.s, "/api/v1/admin/prompts"+path, cookie)
			reviewPromptStatus(t, got, want)
			if want != 200 && strings.Contains(got.Body.String(), "PRIVATE_REVIEW") {
				t.Fatal("denied response exposed content")
			}
		}
		got := adminGet(f.s, "/api/v1/admin/prompts", cookie)
		reviewPromptStatus(t, got, 200)
		if strings.Contains(got.Body.String(), `"id":"own"`) != (want == 200) || strings.Contains(got.Body.String(), "Name foreign") {
			t.Fatalf("inventory entitlement ceiling mismatch: %s", got.Body.String())
		}
	}
	assert(200)
	for _, right := range []string{"prompt_scoped_read", "exact_cache", "mcp_execution"} {
		if !config.ValidEntitlementRight(right) {
			t.Fatalf("catalog rejected %s", right)
		}
	}
	// A live plan override removes the right, even though YAML still grants it.
	version, err := f.db.SetEntitlementPlan(ctx, base, config.EntitlementPlan{ID: "reader", Name: "No prompt right", Rights: []string{"exact_cache"}}, 0, false, "", "remove-right")
	if err != nil {
		t.Fatal(err)
	}
	assert(404)
	if _, err = f.db.SetEntitlementPlan(ctx, base, config.EntitlementPlan{ID: "reader"}, version, true, "", "restore-yaml-right"); err != nil {
		t.Fatal(err)
	}
	if ok, e := f.db.TeamEntitled(ctx, base, "platform", "prompt_scoped_read"); !ok || e != nil {
		t.Fatalf("reverted entitlement=%v %v", ok, e)
	}
	assert(200)
	catalog, err := f.db.Entitlements(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range catalog.Plans {
		if p.ID == "reader" {
			p.Rights[0] = "exact_cache"
		}
	}
	if base.Plans[0].Rights[0] != "prompt_scoped_read" {
		t.Fatal("catalog returned an alias to immutable YAML rights")
	}
	version, err = f.db.SetTeamEntitlement(ctx, base, config.TeamPlanBinding{TeamID: "platform", PlanID: "reader", Disabled: true}, 0, false, "", "disable-binding")
	if err != nil {
		t.Fatal(err)
	}
	assert(404)
	if _, err = f.db.SetTeamEntitlement(ctx, base, config.TeamPlanBinding{TeamID: "platform"}, version, true, "", "restore-yaml-binding"); err != nil {
		t.Fatal(err)
	}
	assert(200)
	for _, role := range []string{"viewer", "operator"} {
		_, c := f.user(t, role)
		if got := adminGet(f.s, "/api/v1/admin/prompts/own", c); got.Code != 403 {
			t.Fatalf("entitlement granted %s role content: %d", role, got.Code)
		}
	}
	for _, methodPath := range []struct{ method, path string }{{"PUT", "/own"}, {"DELETE", "/own"}, {"POST", "/own/publish"}, {"POST", "/own/render"}} {
		got := adminProviderRequest(f.s, methodPath.method, "/api/v1/admin/prompts"+methodPath.path, cookie, "review-csrf", `{"version":1,"revision":1,"variables":{"name":"test"}}`)
		if got.Code != 403 {
			t.Fatalf("right granted mutation/render: %s %s=%d", methodPath.method, methodPath.path, got.Code)
		}
	}
}

func TestPromptEntitlementsFilterBeforePaginationAndYAMLMergePostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	c := f.s.config.Load()
	for i := 0; i < 55; i++ {
		p := managedPrompt()
		p.ID = fmt.Sprintf("a-denied-%03d", i)
		p.Team = "foreign"
		if i%2 == 0 {
			c.Prompts = append(c.Prompts, p)
		} else {
			f.save(t, p.ID, p.Team)
		}
	}
	for i := 0; i < 51; i++ {
		p := managedPrompt()
		p.ID = fmt.Sprintf("z-allowed-%03d", i)
		if i%2 == 0 {
			c.Prompts = append(c.Prompts, p)
		} else {
			f.save(t, p.ID, p.Team)
		}
	}
	_, cookie := f.user(t, "user", "platform", "foreign")
	for _, page := range []struct{ offset, count int }{{0, 50}, {50, 1}} {
		got := adminGet(f.s, fmt.Sprintf("/api/v1/admin/prompts?offset=%d", page.offset), cookie)
		reviewPromptStatus(t, got, 200)
		var result struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Items) != page.count || strings.Contains(got.Body.String(), "a-denied") {
			t.Fatalf("filtered page offset%d: %s", page.offset, got.Body.String())
		}
	}
	// Membership alone never grants a right, while the administrator remains
	// able to administer every prompt without a team plan.
	c.PlanEntitlements = config.PlanEntitlementsConfig{}
	got := adminGet(f.s, "/api/v1/admin/prompts", cookie)
	reviewPromptStatus(t, got, 200)
	if strings.Contains(got.Body.String(), "z-allowed") {
		t.Fatal("empty catalog granted prompt rights")
	}
	_, admin := f.user(t, "admin")
	reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts/z-allowed-000", admin), 200)
	c.Features["prompt_entitlements"] = false
	reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts/a-denied-000", cookie), 200)
}

func TestPromptEntitlementsEmptyPolicyAndDatabaseFailurePostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	f.save(t, "own", "platform")
	u, _ := f.user(t, "team_admin", "platform")
	ctx := store.WithAuditActor(context.Background(), u.ID)
	policy := config.PlanEntitlementsConfig{}
	items, err := f.db.ScopedPromptInventory(ctx, []string{"platform"}, nil, &policy)
	if err != nil || len(items.States)+len(items.YAML) != 0 {
		t.Fatalf("empty policy: %+v %v", items, err)
	}
	f.db.Close()
	if _, err = f.db.ScopedPromptInventory(ctx, []string{"platform"}, nil, &policy); err == nil {
		t.Fatal("database failure returned an authorized inventory")
	}
}
