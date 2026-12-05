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

func TestSkillRegistryReviewFiveReadsRecheckSessionAndFeaturePostgres(t *testing.T) {
	f := newRotationFixture(t)
	c := f.server.config.Load()
	c.Features["skill_registry"], c.Features["skill_management"] = true, true
	ctx := context.Background()
	foreign, e := f.db.CreateTeam(ctx, "Foreign skill owner", "review-skill-foreign")
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range []config.SkillDefinition{
		{ID: "review-owned", Team: "platform", Name: "Independent owned", AllowedTeams: []string{"platform"}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "AUTHORIZED_SYNTHETIC_FILE"}}},
		{ID: "review-foreign", Team: foreign.ID, Name: "FOREIGN_SKILL_METADATA", AllowedTeams: []string{foreign.ID}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "FOREIGN_SKILL_CONTENT"}}},
	} {
		state, err := f.db.SaveSkill(ctx, nil, v, 0, "", "review-skill-save")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.db.PublishSkill(ctx, nil, v.ID, state.Version, "", state.CurrentRevision, "review-skill-publish"); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{"/skills?limit=1", "/skills/review-owned", "/skills/review-owned/versions", "/skills/review-owned/versions/1", "/skills/review-owned/bundle"}
	assertReads := func(cookie string, expected int) {
		t.Helper()
		for _, path := range paths {
			got := adminGet(f.server, "/api/v1/admin"+path, cookie)
			if got.Code != expected || !strings.Contains(got.Header().Get("Cache-Control"), "no-store") || strings.Contains(got.Body.String(), "FOREIGN_SKILL") {
				t.Fatalf("read %s: %d want%d %s", path, got.Code, expected, got.Body.String())
			}
		}
	}
	for _, role := range []string{"user", "team_viewer", "team_admin"} {
		u, cookie := inventoryReviewReader(t, f, role, "platform")
		assertReads(cookie, 200)
		for _, suffix := range []string{"", "/versions", "/versions/1", "/bundle"} {
			if got := adminGet(f.server, "/api/v1/admin/skills/review-foreign"+suffix, cookie); got.Code != 404 || strings.Contains(got.Body.String(), "FOREIGN_SKILL") {
				t.Fatal("foreign skill route granted", suffix, got.Code)
			}
		}
		// Management flag never grants read or mutation to a scoped user.
		if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/skills/review-owned", cookie, "inventory-review-csrf", `{"version":2,"base_fingerprint":"","mode":"disable"}`); got.Code != 403 {
			t.Fatal("scoped read became management", got.Code)
		}
		c.Features["skill_management"] = false
		assertReads(cookie, 200)
		c.Features["skill_registry"] = false
		assertReads(cookie, 404)
		c.Features["skill_registry"], c.Features["skill_management"] = true, true
		u, e = f.db.UpdateConsoleUser(ctx, u.ID, u.Name, role, []string{foreign.ID}, u.Version, "test", "review-skill-membership-move")
		if e != nil {
			t.Fatal(e)
		}
		for _, path := range paths[1:] {
			if got := adminGet(f.server, "/api/v1/admin"+path, cookie); got.Code != 404 {
				t.Fatal("stale membership retained detail", path, got.Code)
			}
		}
		u, e = f.db.UpdateConsoleUser(ctx, u.ID, u.Name, "operator", nil, u.Version, "test", "review-skill-downgrade")
		if e != nil {
			t.Fatal(e)
		}
		assertReads(cookie, 403)
		if e = f.db.DisableConsoleUser(ctx, u.ID, "test", "review-skill-disable-session"); e != nil {
			t.Fatal(e)
		}
		assertReads(cookie, 401)
	}
	_, viewer := inventoryReviewReader(t, f, "viewer")
	if got := adminGet(f.server, "/api/v1/admin/skills?search=review", viewer); got.Code != 200 {
		t.Fatal("global viewer read denied", got.Code)
	} else {
		var page store.SkillPage
		if json.Unmarshal(got.Body.Bytes(), &page) != nil || page.Total != 2 {
			t.Fatal("global viewer lost global inventory")
		}
	}
	f.db.Close()
	if got := adminGet(f.server, "/api/v1/admin/skills/review-owned/bundle", f.cookie); got.Code != 503 || strings.Contains(got.Body.String(), "AUTHORIZED_SYNTHETIC_FILE") {
		t.Fatal("storage outage disclosed bundle", got.Code)
	}
}

func TestSkillRegistryReviewWriteRejectsMissingAndNullTypedFieldsPostgres(t *testing.T) {
	f := newRotationFixture(t)
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["skill_registry"] = true })
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["skill_management"] = true })
	definition := func(id string) map[string]any {
		return map[string]any{"id": id, "team": "platform", "name": "Independent synthetic", "description": "", "disabled": false, "published": false, "allowed_teams": []string{"platform"}, "files": []map[string]any{{"path": "SKILL.md", "content": "# Synthetic only\n"}}}
	}
	positive, _ := json.Marshal(map[string]any{"version": 0, "base_fingerprint": "", "skill": definition("review-positive")})
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/skills/review-positive", f.cookie, f.csrf, string(positive)); got.Code != 200 {
		t.Fatal("positive", got.Code, got.Body.String())
	}
	for i, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"null disabled", func(v map[string]any) { v["disabled"] = nil }},
		{"missing disabled", func(v map[string]any) { delete(v, "disabled") }},
		{"null published", func(v map[string]any) { v["published"] = nil }},
		{"missing published", func(v map[string]any) { delete(v, "published") }},
		{"null grants", func(v map[string]any) { v["allowed_teams"] = nil }},
		{"missing grants", func(v map[string]any) { delete(v, "allowed_teams") }},
		{"null optional description", func(v map[string]any) { v["description"] = nil }},
		{"null file content", func(v map[string]any) { v["files"].([]map[string]any)[0]["content"] = nil }},
		{"missing file content", func(v map[string]any) { delete(v["files"].([]map[string]any)[0], "content") }},
		{"unknown field", func(v map[string]any) { v["unknown"] = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := fmt.Sprintf("review-invalid-%d", i)
			v := definition(id)
			tc.mutate(v)
			body, _ := json.Marshal(map[string]any{"version": 0, "base_fingerprint": "", "skill": v})
			got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/skills/"+id, f.cookie, f.csrf, string(body))
			if got.Code != 400 && got.Code != 422 {
				t.Fatalf("typed JSON shape accepted: %d %s", got.Code, got.Body.String())
			}
			if got = adminGet(f.server, "/api/v1/admin/skills/"+id, f.cookie); got.Code != 404 {
				t.Fatal("rejected body persisted", got.Code)
			}
		})
	}
	for _, body := range []string{strings.Replace(string(positive), `"version":0`, `"version":0,"version":0`, 1), strings.Replace(string(positive), "Independent synthetic", string([]byte{0xff}), 1)} {
		if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/skills/review-positive", f.cookie, f.csrf, body); got.Code != 400 {
			t.Fatal("original JSON duplicate/UTF-8 accepted", got.Code)
		}
	}
	// Private skill bases survive clone but never become a configuration payload.
	source := f.server.config.Load()
	source.Skills = []config.SkillDefinition{{ID: "private-base", Team: "platform", Name: "Private base", Files: []config.SkillFile{{Path: "SKILL.md", Content: "PRIVATE_CLONED_BUNDLE"}}}}
	clone, err := cloneConfig(source)
	if err != nil || len(clone.Skills) != 1 {
		t.Fatal("private base lost during clone", err)
	}
	clone.Skills[0].Files[0].Content = "changed"
	if source.Skills[0].Files[0].Content != "PRIVATE_CLONED_BUNDLE" {
		t.Fatal("clone aliases source skill files")
	}
}
