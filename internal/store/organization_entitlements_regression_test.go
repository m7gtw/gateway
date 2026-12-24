package store

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// An entitlement for another membership cannot authorize this membership's
// grant. Current organization authority must be part of the scoped read.
func TestOrganizationSkillIndependentCeilingAndCorruptStatePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	owner, err := s.CreateTeam(ctx, "Review owner", "review-owner")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateTeam(ctx, "Review A", "review-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateTeam(ctx, "Review B", "review-b")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, "Review other", false, nil, "review-org")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.MoveTeam(ctx, b.ID, org.ID, b.Version, "review-move"); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("synthetic independent organization skill reader"))
	u, err := s.CreateConsoleUser(ctx, "Review reader", "user", []string{a.ID, b.ID}, digest[:], "test", "review-reader")
	if err != nil {
		t.Fatal(err)
	}
	reader := WithAuditActor(ctx, u.ID)
	scope := []string{a.ID, b.ID}
	skill := independentSkill("org-review-skill", owner.ID, "Review skill", a.ID, b.ID)
	skill.Published = true
	bases := []config.SkillDefinition{skill}
	policy := config.PlanEntitlementsConfig{
		OrganizationCeilings: true,
		Plans:                []config.EntitlementPlan{{ID: "allow", Name: "Allow", Rights: []string{"skill_registry"}}, {ID: "deny", Name: "Deny", Rights: []string{}}},
		TeamBindings:         []config.TeamPlanBinding{{TeamID: a.ID, PlanID: "allow"}, {TeamID: b.ID, PlanID: "allow"}},
		OrganizationBindings: []config.OrganizationPlanBinding{{OrganizationID: config.DefaultOrganizationID, PlanID: "deny"}},
	}
	page, err := s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 1}, &policy)
	if err != nil || page.Total != 1 || len(page.Items) != 1 {
		t.Fatal("unassigned organization must add no ceiling", page, err)
	}
	detail, err := s.SkillDetail(reader, bases, scope, skill.ID, -1, &policy)
	if err != nil || len(detail.Skill.AllowedTeams) != 1 || detail.Skill.AllowedTeams[0] != b.ID {
		t.Fatal("one organization granted another membership", err)
	}
	denied := func() {
		t.Helper()
		p, e := s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 1}, &policy)
		if e != nil || p.Total != 0 || len(p.Items) != 0 {
			t.Fatal("organization ceiling failed before counts/page", p, e)
		}
		d, e := s.SkillDetail(reader, bases, scope, skill.ID, -1, &policy)
		if !errors.Is(e, ErrSkillNotFound) || len(d.Skill.Files) != 0 {
			t.Fatal("organization ceiling exposed files", e)
		}
	}
	if _, err = s.SetOrganizationEntitlement(ctx, policy, config.OrganizationPlanBinding{OrganizationID: org.ID, PlanID: "deny"}, 0, false, "", "review-deny"); err != nil {
		t.Fatal(err)
	}
	denied()
	// Corrupt assigned state must deny even when its referenced plan allows.
	for _, malformed := range []map[string]any{
		{"organization_id": org.ID, "plan_id": "allow", "disabled": nil},
		{"organization_id": org.ID, "plan_id": "allow", "Disabled": true},
		{"organization_id": org.ID, "plan_id": "allow", "disabled": false, "future_policy": true},
		{"Organization_ID": org.ID, "plan_id": "allow", "disabled": false},
	} {
		raw, _ := json.Marshal(malformed)
		if _, err = s.pool.Exec(ctx, `UPDATE gateway_organization_entitlements SET body=$1::jsonb WHERE organization_id=$2`, raw, org.ID); err != nil {
			t.Fatal(err)
		}
		denied()
		if _, e := s.Entitlements(ctx, policy); e == nil {
			t.Fatal("malformed stored assignment returned as valid catalog")
		}
	}
	valid, _ := json.Marshal(config.OrganizationPlanBinding{OrganizationID: org.ID, PlanID: "allow"})
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_organization_entitlements SET body=$1::jsonb WHERE organization_id=$2`, valid, org.ID); err != nil {
		t.Fatal(err)
	}
	page, err = s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 1}, &policy)
	if err != nil || page.Total != 1 {
		t.Fatal("repaired canonical assignment remained denied", page, err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_organizations SET deleted_at=now() WHERE id=$1`, org.ID); err != nil {
		t.Fatal(err)
	}
	denied()
	legacy := policy
	legacy.OrganizationCeilings = false
	page, err = s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 1}, &legacy)
	if err != nil || page.Total != 1 {
		t.Fatal("organization flagoff changed prior scoped policy", page, err)
	}
}

func independentSkill(id, owner, name string, grants ...string) config.SkillDefinition {
	return config.SkillDefinition{ID: id, Team: owner, Name: name, AllowedTeams: grants, Files: []config.SkillFile{{Path: "SKILL.md", Content: "# independent-private-file-" + id + "\n"}}}
}
