package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestSkillEntitlementsPostgresGrantMembershipPlanIntersectionAndReversion(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	owner, e := s.CreateTeam(ctx, "Owner", "owner")
	if e != nil {
		t.Fatal(e)
	}
	a, e := s.CreateTeam(ctx, "Member free", "a")
	if e != nil {
		t.Fatal(e)
	}
	b, e := s.CreateTeam(ctx, "Member paid", "b")
	if e != nil {
		t.Fatal(e)
	}
	user, e := s.CreateConsoleUser(ctx, "Reader", "team_viewer", []string{a.ID, b.ID}, []byte(strings.Repeat("e", 32)), "bootstrap_admin", "reader")
	if e != nil {
		t.Fatal(e)
	}
	reader := WithAuditActor(ctx, user.ID)
	scope := []string{a.ID, b.ID}
	plans := config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "free", Name: "Free", Rights: []string{}}, {ID: "paid", Name: "Paid", Rights: []string{"skill_registry"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: a.ID, PlanID: "free"}, {TeamID: b.ID, PlanID: "paid"}}}
	p := storeSkillFixture(owner.ID, a.ID)
	state, e := s.SaveSkill(ctx, nil, p, 0, "", "save")
	if e != nil {
		t.Fatal(e)
	}
	state, e = s.PublishSkill(ctx, nil, p.ID, state.Version, "", 1, "publish")
	if e != nil {
		t.Fatal(e)
	}
	page, e := s.SkillInventory(reader, nil, scope, SkillFilter{Limit: 25}, &plans)
	if e != nil || page.Total != 0 {
		t.Fatal("rights on a different ungranted team authorized content", page, e)
	}
	legacy, e := s.SkillInventory(reader, nil, scope, SkillFilter{Limit: 25}, nil)
	if e != nil || legacy.Total != 1 {
		t.Fatal("flag-off legacy grant behavior changed", legacy, e)
	}
	p.AllowedTeams = []string{a.ID, b.ID}
	state, e = s.SaveSkill(ctx, nil, p, state.Version, "", "grant-b")
	if e != nil {
		t.Fatal(e)
	}
	state, e = s.PublishSkill(ctx, nil, p.ID, state.Version, "", 2, "publish-b")
	if e != nil {
		t.Fatal(e)
	}
	detail, e := s.SkillDetail(reader, nil, scope, p.ID, -1, &plans)
	if e != nil || len(detail.Skill.AllowedTeams) != 1 || detail.Skill.AllowedTeams[0] != b.ID {
		t.Fatal("grants not projected to same entitled membership", detail, e)
	}
	raw, _ := json.Marshal(detail)
	if strings.Contains(string(raw), a.ID) || strings.Contains(string(raw), "Paid") {
		t.Fatal("ineligible grants or plan data leaked")
	}
	if _, e = s.SkillVersion(reader, nil, scope, p.ID, 2, &plans); e != nil {
		t.Fatal("published revision should be visible", e)
	}
	history, e := s.SkillVersions(reader, nil, scope, p.ID, &plans)
	if e != nil || len(history.Items) != 1 || history.Items[0].Revision != 2 {
		t.Fatal(history, e)
	}
	// An empty effective catalog denies; global reads are governed by global
	// permissions and do not acquire a grant through this optional plan ceiling.
	empty := config.PlanEntitlementsConfig{}
	denied, e := s.SkillInventory(reader, nil, scope, SkillFilter{Limit: 25}, &empty)
	if e != nil || denied.Total != 0 {
		t.Fatal("missing plans opened global scope", denied, e)
	}
	global, e := s.SkillInventory(ctx, nil, nil, SkillFilter{Limit: 25}, &empty)
	if e != nil || global.Total != 1 {
		t.Fatal("global administrator unexpectedly needs a grant plan", global, e)
	}
	// Rights are read again on every request; no cached admission survives an
	// override or a return to the declarative base.
	v, e := s.SetEntitlementPlan(ctx, plans, config.EntitlementPlan{ID: "paid", Name: "Paid", Rights: []string{}}, 0, false, "", "plan-deny")
	if e != nil {
		t.Fatal(e)
	}
	denied, e = s.SkillInventory(reader, nil, scope, SkillFilter{Limit: 25}, &plans)
	if e != nil || denied.Total != 0 {
		t.Fatal("live plan revocation ignored", denied, e)
	}
	_, e = s.SetEntitlementPlan(ctx, plans, config.EntitlementPlan{ID: "paid"}, v, true, "", "plan-revert")
	if e != nil {
		t.Fatal(e)
	}
	detail, e = s.SkillDetail(reader, nil, scope, p.ID, -1, &plans)
	if e != nil {
		t.Fatal("plan reversion did not restore base", e)
	}
	bindingVersion, e := s.SetTeamEntitlement(ctx, plans, config.TeamPlanBinding{TeamID: b.ID, PlanID: "paid", Disabled: true}, 0, false, "", "binding-disable")
	if e != nil {
		t.Fatal(e)
	}
	denied, e = s.SkillInventory(reader, nil, scope, SkillFilter{Limit: 25}, &plans)
	if e != nil || denied.Total != 0 {
		t.Fatal("disabled binding granted", denied, e)
	}
	_, e = s.SetTeamEntitlement(ctx, plans, config.TeamPlanBinding{TeamID: b.ID}, bindingVersion, true, "", "binding-revert")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(reader, nil, scope, p.ID, -1, &plans); e != nil {
		t.Fatal("binding reversion", e)
	}
	// Even structurally corrupt persisted plans cannot convert object keys or a
	// JSON string into the right array. Empty legacy arrays remain valid denial.
	for _, body := range []string{
		`{"id":"paid","name":"Paid","rights":{"skill_registry":true},"disabled":false}`,
		`{"id":"paid","name":"Paid","rights":"skill_registry","disabled":false}`,
		`{"id":"paid","name":"Paid","rights":["skill_registry","skill_registry"],"disabled":false}`,
		`{"id":"different","name":"Paid","rights":["skill_registry"],"disabled":false}`,
		`{"id":"paid","name":"Paid","rights":[],"disabled":false}`,
	} {
		if _, e = s.pool.Exec(ctx, `UPDATE gateway_entitlement_plans SET body=$2::jsonb,is_override=true WHERE id=$1`, "paid", body); e != nil {
			t.Fatal(e)
		}
		page, e = s.SkillInventory(reader, nil, scope, SkillFilter{Limit: 25}, &plans)
		if e == nil && page.Total != 0 {
			t.Fatal("corrupt or empty plan granted content", body, page)
		}
	}
}
