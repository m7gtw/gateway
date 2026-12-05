package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func organizationEntitlementFixture(t *testing.T) rotationFixture {
	t.Helper()
	f := entitlementFixture(t)
	f.server.base.Features["organizations"] = true
	f.server.base.Features["organization_plan_entitlements"] = true
	f.server.base.PlanEntitlements.Plans = append(f.server.base.PlanEntitlements.Plans, config.EntitlementPlan{ID: "denied", Name: "Denied", Rights: []string{}})
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestOrganizationEntitlementsRealHTTPPostgres(t *testing.T) {
	f := organizationEntitlementFixture(t)
	ctx := context.Background()
	server := httptest.NewServer(f.server.Handler())
	defer server.Close()
	request := func(method, path, cookie, csrf, body string) (int, string) {
		t.Helper()
		r, e := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Content-Type", "application/json")
		response, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		raw, e := io.ReadAll(response.Body)
		if e != nil {
			t.Fatal(e)
		}
		if response.Header.Get("X-Request-Id") == "" {
			t.Fatal("missing request correlation")
		}
		return response.StatusCode, string(raw)
	}
	path := "/api/v1/admin/entitlements/organizations"
	body := entitlementBody(t, f, map[string]any{"version": 0, "binding": config.OrganizationPlanBinding{OrganizationID: "org_default", PlanID: "denied"}})
	if code, _ := request("PUT", path, f.cookie, "", body); code != 403 {
		t.Fatal("CSRF bypass", code)
	}
	viewer := entitlementConsoleUser(t, f, "viewer", nil)
	if code, _ := request("PUT", path, viewer.Cookie, viewer.CSRF, body); code != 403 {
		t.Fatal("viewer wrote organization plan", code)
	}
	for _, malformed := range []string{
		strings.Replace(body, `"disabled":false`, `"disabled":null`, 1),
		strings.Replace(body, `"organization_id"`, `"team_id"`, 1),
		strings.Replace(body, `"organization_id"`, `"Organization_ID"`, 1),
		strings.Replace(body, `"version":0`, `"version":0,"version":1`, 1),
		strings.TrimSuffix(body, "}") + `,"team_id":null}`,
	} {
		if code, _ := request("PUT", path, f.cookie, f.csrf, malformed); code != 400 {
			t.Fatal("invalid canonical body accepted", code)
		}
	}
	if code, _ := request("PUT", path, f.cookie, f.csrf, body); code != 204 {
		t.Fatal("org assignment", code)
	}
	if code, _ := request("PUT", path, f.cookie, f.csrf, body); code != 409 {
		t.Fatal("stale entity accepted", code)
	}
	if entitlementCheck(f, "platform", "mcp_execution") != 403 {
		t.Fatal("organization failed to restrict team rights")
	}
	code, raw := request("GET", "/api/v1/admin/entitlements", f.cookie, "", "")
	var catalog store.EntitlementCatalog
	if code != 200 || json.Unmarshal([]byte(raw), &catalog) != nil || len(catalog.OrganizationBindings) != 1 || catalog.OrganizationBindings[0].Version != 1 || catalog.OrganizationBindings[0].Source != "console" {
		t.Fatal("catalog source/version missing", code)
	}
	// Revert restores absence, not a cached denial.
	revert := entitlementBody(t, f, map[string]any{"version": 1, "organization_id": "org_default"})
	if code, _ = request("DELETE", path, f.cookie, f.csrf, revert); code != 204 {
		t.Fatal("org revert", code)
	}
	if entitlementCheck(f, "platform", "mcp_execution") != 200 {
		t.Fatal("absent org binding failed to preserve team rights")
	}
	// An organization ceiling never grants a right omitted from the team plan.
	grant := entitlementBody(t, f, map[string]any{"version": 2, "binding": config.OrganizationPlanBinding{OrganizationID: "org_default", PlanID: "premium"}})
	if code, _ = request("PUT", path, f.cookie, f.csrf, grant); code != 204 {
		t.Fatal("set ceiling", code)
	}
	if entitlementCheck(f, "platform", "exact_cache") != 403 {
		t.Fatal("organization elevated team")
	}
	// The DB is the authority for current organization membership.
	other, e := f.db.CreateOrganization(ctx, "Other organization", false, nil, "org-create")
	if e != nil {
		t.Fatal(e)
	}
	teams, e := f.db.ListTeamsInScope(ctx, []string{"platform"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.db.MoveTeam(ctx, "platform", other.ID, teams[0].Version, "org-move"); e != nil {
		t.Fatal(e)
	}
	base := f.server.config.Load().EntitlementPolicy()
	if _, e = f.db.SetOrganizationEntitlement(ctx, base, config.OrganizationPlanBinding{OrganizationID: other.ID, PlanID: "denied"}, 0, false, "", "deny-new-org"); e != nil {
		t.Fatal(e)
	}
	if entitlementCheck(f, "platform", "mcp_execution") != 403 {
		t.Fatal("new organization not applied immediately")
	}
	// Flag-off restores only the additional ceiling; the team plan still applies.
	disabled, e := cloneConfig(f.server.config.Load())
	if e != nil {
		t.Fatal(e)
	}
	disabled.Features["organization_plan_entitlements"] = false
	f.server.config.Store(disabled)
	if entitlementCheck(f, "platform", "mcp_execution") != 200 || entitlementCheck(f, "platform", "exact_cache") != 403 {
		t.Fatal("flag-off changed team ceiling")
	}
	if code, _ = request("PUT", path, f.cookie, f.csrf, grant); code != 404 {
		t.Fatal("flag-off mutation allowed", code)
	}
}

func TestOrganizationEntitlementConcurrentCASReferenceAndCorruptionPostgres(t *testing.T) {
	f := organizationEntitlementFixture(t)
	ctx := context.Background()
	base := f.server.config.Load().EntitlementPolicy()
	plan := config.EntitlementPlan{ID: "only-org", Name: "Organization plan", Rights: []string{"mcp_execution"}}
	if _, e := f.db.SetEntitlementPlan(ctx, base, plan, 0, false, "", "org-plan"); e != nil {
		t.Fatal(e)
	}
	binding := config.OrganizationPlanBinding{OrganizationID: "org_default", PlanID: plan.ID}
	results := make(chan error, 2)
	var group sync.WaitGroup
	for i := 0; i < 2; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			_, e := f.db.SetOrganizationEntitlement(ctx, base, binding, 0, false, "", "org-race")
			results <- e
		}()
	}
	group.Wait()
	close(results)
	success, conflict := 0, 0
	for e := range results {
		if e == nil {
			success++
		} else if e == store.ErrConflict {
			conflict++
		} else {
			t.Fatal(e)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal("organization CAS not atomic", success, conflict)
	}
	dormant := base
	dormant.OrganizationCeilings = false
	if _, e := f.db.SetEntitlementPlan(ctx, dormant, plan, 1, true, "", "dormant-reference"); e != store.ErrEntitlementReferenced {
		t.Fatal("dormant organization reference removed", e)
	}
	pool, e := pgx.Connect(ctx, f.url)
	if e != nil {
		t.Fatal(e)
	}
	defer pool.Close(ctx)
	for _, raw := range []string{
		`{"organization_id":"org_default","plan_id":"only-org","disabled":null}`,
		`{"organization_id":"foreign","plan_id":"only-org","disabled":false}`,
		`{"organization_id":"org_default","plan_id":"missing","disabled":false}`,
		`{"organization_id":"org_default","plan_id":"only-org","disabled":"false"}`,
		`{"organization_id":"org_default","plan_id":"only-org","Disabled":true}`,
		`{"organization_id":"org_default","plan_id":"only-org","disabled":false,"future_policy":true}`,
	} {
		if _, e = pool.Exec(ctx, `UPDATE gateway_organization_entitlements SET body=$1::jsonb`, raw); e != nil {
			t.Fatal(e)
		}
		if got := entitlementCheck(f, "platform", "mcp_execution"); got == 200 {
			t.Fatal("corrupt organization assignment granted")
		}
		// Never advertise malformed disabled fields as an enabled assignment.
		if strings.Contains(raw, `"disabled":null`) || strings.Contains(raw, `"disabled":"false"`) {
			got := adminProviderRequest(f.server, "GET", "/api/v1/admin/entitlements", f.cookie, "", "")
			if got.Code != 503 {
				t.Fatal("corrupt catalog presented as enabled", got.Code)
			}
		}

	}
}

func TestOrganizationPromptScopedReadCeilingPostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	f.save(t, "own", "platform")
	c := f.s.config.Load()
	c.Features["organization_plan_entitlements"] = true
	c.Features["organizations"] = true
	c.PlanEntitlements.OrganizationBindings = []config.OrganizationPlanBinding{{OrganizationID: "org_default", PlanID: "other"}}
	_, cookie := f.user(t, "team_viewer", "platform")
	assert := func(allowed bool) {
		t.Helper()
		got := adminGet(f.s, "/api/v1/admin/prompts", cookie)
		reviewPromptStatus(t, got, 200)
		if strings.Contains(got.Body.String(), `"id":"own"`) != allowed {
			t.Fatal("scoped inventory bypassed organization")
		}
		got = adminGet(f.s, "/api/v1/admin/prompts/own", cookie)
		want := 404
		if allowed {
			want = 200
		}
		reviewPromptStatus(t, got, want)
	}
	assert(false)
	base := c.EntitlementPolicy()
	if _, e := f.db.SetOrganizationEntitlement(context.Background(), base, config.OrganizationPlanBinding{OrganizationID: "org_default", PlanID: "reader"}, 0, false, "", "org-prompts"); e != nil {
		t.Fatal(e)
	}
	assert(true)
	if _, e := f.db.SetOrganizationEntitlement(context.Background(), base, config.OrganizationPlanBinding{OrganizationID: "org_default", PlanID: "reader", Disabled: true}, 1, false, "", "org-prompts-disable"); e != nil {
		t.Fatal(e)
	}
	assert(false)
}

func TestOrganizationEntitlementScopedConfigurationPublishesOnlySafeFlagPostgres(t *testing.T) {
	f := organizationEntitlementFixture(t)
	reader := entitlementConsoleUser(t, f, "team_viewer", []string{"platform"})
	got := adminProviderRequest(f.server, "GET", "/api/v1/admin/config", reader.Cookie, "", "")
	var body struct {
		Features map[string]bool `json:"features"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &body) != nil || !body.Features["organization_plan_entitlements"] {
		t.Fatal("scoped reader misses changed ceiling context", got.Code)
	}
	if strings.Contains(got.Body.String(), `"organization_bindings"`) || strings.Contains(got.Body.String(), `"team_bindings"`) {
		t.Fatal("scoped configuration exposed private plan catalog")
	}
}
