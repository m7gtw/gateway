package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestSkillCanonicalHTTPReviewMixedCaseRemovalCannotMutateOrAuditPostgres(t *testing.T) {
	f := newRotationFixture(t)
	c := f.server.config.Load()
	c.Features["skill_registry"], c.Features["skill_management"] = true, true
	base := config.SkillDefinition{ID: "review-case-http", Team: "platform", Name: "Declarative base", Published: true, AllowedTeams: []string{"platform"}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "Synthetic declarative text"}}}
	c.Skills = []config.SkillDefinition{base}
	fp, e := config.SkillFingerprint(base)
	if e != nil {
		t.Fatal(e)
	}
	draft := config.CloneSkills(c.Skills)[0]
	draft.Name = "Reviewed draft"
	draft.Published = false
	body, _ := json.Marshal(map[string]any{"version": 0, "base_fingerprint": fp, "skill": draft})
	positive := adminProviderRequest(f.server, "PUT", "/api/v1/admin/skills/"+base.ID, f.cookie, f.csrf, string(body))
	if positive.Code != 200 {
		t.Fatal("canonical positive rejected", positive.Code)
	}
	var state store.SkillState
	if e = json.Unmarshal(positive.Body.Bytes(), &state); e != nil {
		t.Fatal(e)
	}
	conn, e := pgx.Connect(context.Background(), f.url)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close(context.Background())
	count := func() int {
		t.Helper()
		var n int
		if e := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE target_id=$1`, "skill:"+base.ID).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	before := count()
	// Last-wins case folding could silently turn the reviewed disable action
	// into a YAML revert, restoring its previously published read grants.
	mixed := fmt.Sprintf(`{"version":%d,"base_fingerprint":%q,"mode":"disable","Mode":"revert"}`, state.Version, fp)
	denied := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/skills/"+base.ID, f.cookie, f.csrf, mixed)
	if denied.Code != 400 {
		t.Fatal("noncanonical removal accepted", denied.Code)
	}
	if count() != before {
		t.Fatal("rejected mixed-case removal left an audit mutation")
	}
	after, e := f.db.SkillDetail(context.Background(), c.Skills, nil, base.ID, -1, nil)
	if e != nil || after.Entry.Version != state.Version || after.Entry.Deleted || after.Entry.PublishedRevision != nil || after.Skill.Name != "Reviewed draft" {
		t.Fatal("rejected removal changed state/publication", e)
	}
}
