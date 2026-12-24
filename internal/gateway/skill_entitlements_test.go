package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestSkillEntitlementsHTTPFlagInverseAndNoPrivatePlanLeakPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, admin := adminFixture(t)
	s.SetStore(db, 0)
	for _, flag := range []string{"skill_registry", "console_users", "team_scoped_console", "plan_entitlements", "skill_entitlements"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	if e := db.EnsureDeclaredTeams(context.Background(), s.config.Load().Keys); e != nil {
		t.Fatal(e)
	}
	p := gatewaySkillFixture()
	p.Published = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Skills = []config.SkillDefinition{p} })
	token := "gw_skill_plan_reader_token_with_enough_entropy"
	digest := sha256.Sum256([]byte(token))
	if _, e := db.CreateConsoleUser(context.Background(), "Plan reader", "team_viewer", []string{"platform"}, digest[:], "bootstrap_admin", "reader"); e != nil {
		t.Fatal(e)
	}
	login := httptest.NewRequest("POST", "/api/v1/admin/login", strings.NewReader(`{"token":"`+token+`"}`))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, login)
	if w.Code != 200 {
		t.Fatal("login", w.Code, w.Body.String())
	}
	cookie := w.Result().Cookies()[0].String()
	paths := []string{"/api/v1/admin/skills/" + p.ID, "/api/v1/admin/skills/" + p.ID + "/versions", "/api/v1/admin/skills/" + p.ID + "/versions/0", "/api/v1/admin/skills/" + p.ID + "/bundle"}
	for _, path := range paths {
		if got := adminGet(s, path, cookie); got.Code != 200 {
			t.Fatal("unbound plan enforcement must be inert", path, got.Code, got.Body.String())
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) {
		cfg.PlanEntitlements = config.PlanEntitlementsConfig{
			Plans:        []config.EntitlementPlan{{ID: "restricted", Name: "Restricted", Rights: []string{}}},
			TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "restricted"}},
		}
	})
	for _, path := range paths {
		if got := adminGet(s, path, cookie); got.Code != 404 || strings.Contains(got.Body.String(), "PRIVATE SKILL BODY") {
			t.Fatal("restricted plan granted content", path, got.Code)
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) {
		cfg.Features["skill_entitlements"] = false
		cfg.Features["feature_plan_entitlements"] = false
	})
	for _, path := range paths {
		if got := adminGet(s, path, cookie); got.Code != 200 {
			t.Fatal("legacy inverse", path, got.Code, got.Body.String())
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["skill_entitlements"] = true })
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "paid", Name: "PRIVATE PLAN NAME", Rights: []string{"skill_registry"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "paid"}}}
	})
	for _, path := range paths {
		if got := adminGet(s, path, cookie); got.Code != 200 {
			t.Fatal("explicit entitled grant missing", path, got.Code, got.Body.String())
		}
	}
	got := adminGet(s, "/api/v1/admin/config", cookie)
	if got.Code != 200 || strings.Contains(got.Body.String(), "PRIVATE PLAN NAME") || strings.Contains(got.Body.String(), "team_bindings") || strings.Contains(got.Body.String(), "PRIVATE SKILL BODY") {
		t.Fatal("scoped config private data", got.Code)
	}
	var projected struct {
		Features map[string]bool `json:"features"`
	}
	if json.Unmarshal(got.Body.Bytes(), &projected) != nil || !projected.Features["skill_entitlements"] || !projected.Features["plan_entitlements"] {
		t.Fatal("missing scope-invalidating flags", got.Body.String())
	}
	// Global resource permission is intentionally independent of the commercial
	// ceiling. A global viewer is validated by the existing role matrix.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.PlanEntitlements = config.PlanEntitlementsConfig{} })
	if got := adminGet(s, "/api/v1/admin/skills/"+p.ID, admin); got.Code != 200 {
		t.Fatal("global admin plan gate", got.Code)
	}
}
