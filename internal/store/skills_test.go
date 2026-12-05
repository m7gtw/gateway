package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func storeSkillFixture(team, audience string) config.SkillDefinition {
	return config.SkillDefinition{ID: "example", Team: team, Name: "Published name", AllowedTeams: []string{audience}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "original text"}}}
}
func TestSkillRegistryPostgresLifecycleGrantsAndPublication(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	owner, e := s.CreateTeam(ctx, "Owner", "create-owner")
	if e != nil {
		t.Fatal(e)
	}
	audience, e := s.CreateTeam(ctx, "Audience", "create-audience")
	if e != nil {
		t.Fatal(e)
	}
	other, e := s.CreateTeam(ctx, "Other", "create-other")
	if e != nil {
		t.Fatal(e)
	}
	reader, e := s.CreateConsoleUser(ctx, "Reader", "team_viewer", []string{audience.ID}, []byte(strings.Repeat("r", 32)), "bootstrap_admin", "create-reader")
	if e != nil {
		t.Fatal(e)
	}
	readCtx := WithAuditActor(ctx, reader.ID)
	p := storeSkillFixture(owner.ID, audience.ID)
	state, e := s.SaveSkill(ctx, nil, p, 0, "", "draft-1")
	if e != nil || state.Version != 1 || state.PublishedRevision != nil {
		t.Fatal(state, e)
	}
	page, e := s.SkillInventory(readCtx, nil, []string{audience.ID}, SkillFilter{Limit: 25}, nil)
	if e != nil || page.Total != 0 {
		t.Fatal("draft visible", e, page)
	}
	state, e = s.PublishSkill(ctx, nil, p.ID, state.Version, "", 1, "publish-1")
	if e != nil || state.Version != 2 || state.PublishedRevision == nil {
		t.Fatal(state, e)
	}
	detail, e := s.SkillDetail(readCtx, nil, []string{audience.ID}, p.ID, -1, nil)
	if e != nil || detail.Skill.Files[0].Content != "original text" || detail.Entry.Version != 0 || detail.Entry.RevisionCount != 1 {
		t.Fatal(detail, e)
	}
	p.Name = "SECRET NEW DRAFT"
	p.Files[0].Content = "new text"
	p.AllowedTeams = []string{other.ID}
	state, e = s.SaveSkill(ctx, nil, p, state.Version, "", "draft-2")
	if e != nil || state.Version != 3 || *state.PublishedRevision != 1 {
		t.Fatal(state, e)
	}
	detail, e = s.SkillDetail(readCtx, nil, []string{audience.ID}, p.ID, -1, nil)
	if e != nil || detail.Skill.Name == p.Name || detail.Skill.Files[0].Content != "original text" {
		t.Fatal("draft metadata/content leaked", detail, e)
	}
	raw, _ := json.Marshal(detail)
	if strings.Contains(string(raw), other.ID) || strings.Contains(string(raw), "SECRET") {
		t.Fatal("foreign grant/draft leak")
	}
	if _, e = s.SkillVersion(readCtx, nil, []string{audience.ID}, p.ID, 2, nil); !errors.Is(e, ErrSkillNotFound) {
		t.Fatal("unpublished history visible", e)
	}
	history, e := s.SkillVersions(readCtx, nil, []string{audience.ID}, p.ID, nil)
	if e != nil || len(history.Items) != 1 || history.Items[0].Revision != 1 {
		t.Fatal(history, e)
	}
	state, e = s.PublishSkill(ctx, nil, p.ID, state.Version, "", 2, "publish-2")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(readCtx, nil, []string{audience.ID}, p.ID, -1, nil); !errors.Is(e, ErrSkillNotFound) {
		t.Fatal("old grant remained", e)
	}
	if _, e = s.SaveSkill(readCtx, nil, p, state.Version, "", "forbidden"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("scoped managed skill", e)
	}
	p.Team = audience.ID
	if _, e = s.SaveSkill(ctx, nil, p, state.Version, "", "owner-change"); !errors.Is(e, ErrConflict) {
		t.Fatal("owner mutated", e)
	}
	p.Team = owner.ID
	if _, e = s.SaveSkill(ctx, nil, p, state.Version-1, "", "stale"); !errors.Is(e, ErrConflict) {
		t.Fatal("lost version", e)
	}
	state, e = s.RemoveSkill(ctx, nil, p.ID, state.Version, "", "disable", "disable")
	if e != nil || !state.Deleted || !state.Disabled {
		t.Fatal(state, e)
	}
	global, e := s.SkillInventory(ctx, nil, nil, SkillFilter{Limit: 25}, nil)
	if e != nil || global.Total != 1 || !global.Items[0].Deleted {
		t.Fatal("tombstone missing", global, e)
	}
	var audits int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='skill:example' AND request_id IN('draft-1','publish-1','draft-2','publish-2','disable')`).Scan(&audits); e != nil || audits != 5 {
		t.Fatal("missing committed audit", audits, e)
	}
}
func TestSkillRegistryPostgresYAMLDriftReversionAndTeamLifecycle(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	owner, e := s.CreateTeam(ctx, "Owner", "owner")
	if e != nil {
		t.Fatal(e)
	}
	audience, e := s.CreateTeam(ctx, "Audience", "audience")
	if e != nil {
		t.Fatal(e)
	}
	u, e := s.CreateConsoleUser(ctx, "Reader", "team_viewer", []string{audience.ID}, []byte(strings.Repeat("z", 32)), "bootstrap_admin", "reader")
	if e != nil {
		t.Fatal(e)
	}
	rctx := WithAuditActor(ctx, u.ID)
	base := storeSkillFixture(owner.ID, audience.ID)
	base.Published = true
	bases := []config.SkillDefinition{base}
	fp, _ := config.SkillFingerprint(base)
	d, e := s.SkillDetail(rctx, bases, []string{audience.ID}, base.ID, -1, nil)
	if e != nil || d.Entry.CurrentRevision != 0 || d.Entry.CurrentBaseFingerprint != fp || d.DeclaredBase != nil {
		t.Fatal(d, e)
	}
	draft := config.CloneSkills(bases)[0]
	draft.Published = false
	draft.Files[0].Content = "override"
	state, e := s.SaveSkill(ctx, bases, draft, 0, fp, "override")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(rctx, bases, []string{audience.ID}, base.ID, -1, nil); !errors.Is(e, ErrSkillNotFound) {
		t.Fatal("unpublished override resurrected YAML", e)
	}
	state, e = s.PublishSkill(ctx, bases, base.ID, state.Version, fp, 1, "publish")
	if e != nil {
		t.Fatal(e)
	}
	changed := config.CloneSkills(bases)
	changed[0].Files[0].Content = "new YAML"
	newfp, _ := config.SkillFingerprint(changed[0])
	if _, e = s.SkillDetail(rctx, changed, []string{audience.ID}, base.ID, -1, nil); !errors.Is(e, ErrSkillNotFound) {
		t.Fatal("changed base did not fail closed", e)
	}
	d, e = s.SkillDetail(ctx, changed, nil, base.ID, -1, nil)
	if e != nil || !d.Entry.BaseChanged || d.Entry.CurrentBaseFingerprint != newfp || d.DeclaredBase == nil || d.DeclaredBase.Files[0].Content != "new YAML" {
		t.Fatal("operator cannot reconcile", d, e)
	}
	state, e = s.RemoveSkill(ctx, changed, base.ID, state.Version, newfp, "revert", "revert")
	if e != nil || state.Source != "yaml" || state.BaseChanged || state.PublishedRevision == nil {
		t.Fatal(state, e)
	}
	d, e = s.SkillDetail(rctx, changed, []string{audience.ID}, base.ID, -1, nil)
	if e != nil || d.Skill.Files[0].Content != "new YAML" {
		t.Fatal("reversion not functional", d, e)
	}
	if e = s.DeleteTeam(ctx, owner.ID, "delete-owner"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(rctx, changed, []string{audience.ID}, base.ID, -1, nil); !errors.Is(e, ErrSkillNotFound) {
		t.Fatal("inactive owner did not deny", e)
	}
	d, e = s.SkillDetail(ctx, changed, nil, base.ID, -1, nil)
	if e != nil || d.Entry.OwnerActive || d.Entry.ReferencesActive {
		t.Fatal("global owner status wrong", d, e)
	}
}

func TestSkillRegistryYAMLEmptyGrantArrayMaterializesCanonicallyPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	owner, e := s.CreateTeam(ctx, "Owner", "owner")
	if e != nil {
		t.Fatal(e)
	}
	base := storeSkillFixture(owner.ID, owner.ID)
	base.AllowedTeams = nil
	base.Published = true
	bases := []config.SkillDefinition{base}
	fp, _ := config.SkillFingerprint(base)
	detail, e := s.SkillDetail(ctx, bases, nil, base.ID, -1, nil)
	if e != nil || detail.Skill.AllowedTeams == nil || detail.DeclaredBase == nil || detail.DeclaredBase.AllowedTeams == nil {
		t.Fatal("bare YAML arrays not canonical", detail, e)
	}
	state, e := s.PublishSkill(ctx, bases, base.ID, 0, fp, 0, "materialize")
	if e != nil {
		t.Fatal(e)
	}
	detail, e = s.SkillDetail(ctx, bases, nil, base.ID, -1, nil)
	if e != nil || detail.Skill.AllowedTeams == nil {
		t.Fatal("materialized no-grant bundle invalid", detail, e)
	}
	state, e = s.RemoveSkill(ctx, bases, base.ID, state.Version, fp, "revert", "revert")
	if e != nil {
		t.Fatal(e)
	}
	detail, e = s.SkillDetail(ctx, bases, nil, base.ID, -1, nil)
	if e != nil || detail.Skill.AllowedTeams == nil || state.PublishedRevision == nil {
		t.Fatal("reverted no-grant bundle invalid", detail, e)
	}
	history, e := s.SkillVersions(ctx, bases, nil, base.ID, nil)
	if e != nil || len(history.Items) != 2 {
		t.Fatal(history, e)
	}
}
