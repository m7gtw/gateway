package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestSkillEntitlementsHTTPReviewFiveReadsAgreeOnSameTeamAndLivePlansPostgres(t *testing.T) {
	f := newRotationFixture(t)
	ctx := context.Background()
	c := f.server.config.Load()
	for _, flag := range []string{"skill_registry", "skill_management", "plan_entitlements", "skill_entitlements"} {
		c.Features[flag] = true
	}
	other, e := f.db.CreateTeam(ctx, "Independent entitled membership", "review-entitled-team")
	if e != nil {
		t.Fatal(e)
	}
	c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "review_paid", Name: "Paid", Rights: []string{"skill_registry"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: other.ID, PlanID: "review_paid"}}}
	c.Skills = []config.SkillDefinition{
		{ID: "review-allowed", Team: "platform", Name: "Authorized", Published: true, AllowedTeams: []string{"platform", other.ID}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "AUTHORIZED_REVIEW_FILE"}}},
		{ID: "review-confused", Team: "platform", Name: "UNENTITLED_REVIEW_METADATA", Published: true, AllowedTeams: []string{"platform"}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "UNENTITLED_REVIEW_FILE"}}},
	}
	paths := []string{"/skills/review-allowed", "/skills/review-allowed/versions", "/skills/review-allowed/versions/0", "/skills/review-allowed/bundle"}
	type reader struct {
		u      store.ConsoleUser
		cookie string
	}
	var readers []reader
	for _, role := range []string{"user", "team_viewer", "team_admin"} {
		u, cookie := inventoryReviewReader(t, f, role, "platform", other.ID)
		readers = append(readers, reader{u, cookie})
	}
	assertAll := func(cookie string, want int) {
		t.Helper()
		for _, path := range paths {
			got := adminGet(f.server, "/api/v1/admin"+path, cookie)
			if got.Code != want || !strings.Contains(got.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("read %s got%d want%d", path, got.Code, want)
			}
			if want != 200 && strings.Contains(got.Body.String(), "REVIEW_FILE") {
				t.Fatal("denied files escaped")
			}
		}
	}
	for _, r := range readers {
		assertAll(r.cookie, 200)
		got := adminGet(f.server, "/api/v1/admin/skills?limit=1", r.cookie)
		var page store.SkillPage
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &page) != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != "review-allowed" {
			t.Fatal("count/page before right filter", got.Code)
		}
		for _, suffix := range []string{"", "/versions", "/versions/0", "/bundle"} {
			if got := adminGet(f.server, "/api/v1/admin/skills/review-confused"+suffix, r.cookie); got.Code != 404 {
				t.Fatal("separate entitled membership supplied foreign grant", suffix, got.Code)
			}
		}
		got = adminGet(f.server, "/api/v1/admin/skills/review-allowed", r.cookie)
		var detail store.SkillDetail
		if json.Unmarshal(got.Body.Bytes(), &detail) != nil || len(detail.Skill.AllowedTeams) != 1 || detail.Skill.AllowedTeams[0] != other.ID || detail.DeclaredBase != nil {
			t.Fatal("projection exposed unentitled grant or YAML base")
		}
	}
	// A committed plan change affects all four content/history routes and the
	// next inventory, without requiring a new cookie or config refresh.
	v, e := f.db.SetEntitlementPlan(ctx, c.PlanEntitlements, config.EntitlementPlan{ID: "review_paid", Name: "Revoked", Rights: []string{}}, 0, false, "", "review-http-plan-revoke")
	if e != nil {
		t.Fatal(e)
	}
	for _, r := range readers {
		assertAll(r.cookie, 404)
		got := adminGet(f.server, "/api/v1/admin/skills", r.cookie)
		var page store.SkillPage
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &page) != nil || page.Total != 0 || len(page.Items) != 0 {
			t.Fatal("revoked inventory leaked", got.Code)
		}
	}
	_, viewer := inventoryReviewReader(t, f, "viewer")
	assertAll(viewer, 200)
	c.Features["skill_entitlements"] = false
	for _, r := range readers {
		if got := adminGet(f.server, "/api/v1/admin/skills/review-confused", r.cookie); got.Code != 200 {
			t.Fatal("flag off did not preserve prior explicit grant behavior", got.Code)
		}
	}
	c.Features["skill_entitlements"] = true
	if _, e = f.db.SetEntitlementPlan(ctx, c.PlanEntitlements, config.EntitlementPlan{ID: "review_paid"}, v, true, "", "review-http-plan-revert"); e != nil {
		t.Fatal(e)
	}
	for _, r := range readers {
		assertAll(r.cookie, 200)
		if _, e = f.db.UpdateConsoleUser(ctx, r.u.ID, r.u.Name, r.u.Role, []string{"platform"}, r.u.Version, "test", "review-remove-eligible-member"); e != nil {
			t.Fatal(e)
		}
		assertAll(r.cookie, 404)
	}
}
