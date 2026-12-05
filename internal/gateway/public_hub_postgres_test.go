package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

func TestPublicHubPublicationLifecycleWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	for _, flag := range []string{"public_model_hub", "ui", "skill_registry", "skill_management", "public_hub_skills", "a2a_agents", "public_hub_agents", "mcp_registry"} {
		s.base.Features[flag] = true
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	// The fixture already refreshed; the base applies on every later refresh.
	agents := []config.Agent{{ID: "helper", Name: "Helper", URL: "https://internal.example/a2a", Teams: []string{"platform"}}}
	s.base.Agents, s.config.Load().Agents = agents, agents
	mcp := []config.MCPServer{{ID: "registry-only", Name: "Registry only", Transport: "streamable_http", URL: "https://internal.example/ro"}}
	s.base.MCP, s.config.Load().MCP = mcp, mcp
	ctx := context.Background()
	for _, v := range []config.SkillDefinition{
		{ID: "hub-published", Team: "platform", Name: "Published skill", Description: "Released text", AllowedTeams: []string{"platform"}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "SYNTHETIC_PUBLISHED_CONTENT"}}},
		{ID: "hub-ungranted", Team: "platform", Name: "Ungranted skill", Files: []config.SkillFile{{Path: "SKILL.md", Content: "SYNTHETIC_UNGRANTED"}}},
		{ID: "hub-draft", Team: "platform", Name: "Draft skill", AllowedTeams: []string{"platform"}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "SYNTHETIC_DRAFT_CONTENT"}}},
	} {
		state, err := f.db.SaveSkill(ctx, nil, v, 0, "", "hub-save")
		if err != nil {
			t.Fatal(err)
		}
		if v.ID == "hub-ungranted" {
			// Published with no team grant: nobody can receive it, so it is not listed.
			if _, err = f.db.PublishSkill(ctx, nil, v.ID, state.Version, "", state.CurrentRevision, "hub-publish"); err != nil {
				t.Fatal(err)
			}
		}
		if v.ID == "hub-published" {
			state, err = f.db.PublishSkill(ctx, nil, v.ID, state.Version, "", state.CurrentRevision, "hub-publish")
			if err != nil {
				t.Fatal(err)
			}
			// A later draft revision must not leak through the public listing.
			v.Name, v.Description = "DRAFT_NAME_LEAK", "DRAFT_DESCRIPTION_LEAK"
			v.Files = []config.SkillFile{{Path: "SKILL.md", Content: "SYNTHETIC_NEXT_DRAFT"}, {Path: "notes.md", Content: "x"}}
			if _, err = f.db.SaveSkill(ctx, nil, v, state.Version, "", "hub-draft"); err != nil {
				t.Fatal(err)
			}
		}
	}
	listings := `{"mcp_servers":[],"agents":[{"id":"helper","published":true,"tags":["qa"]}],"skills":[{"id":"hub-published","published":true,"title":"Public skill"},{"id":"hub-draft","published":true},{"id":"hub-ungranted","published":true},{"id":"absent","published":true}]}`
	body := func(version int64, payload string) string {
		return fmt.Sprintf(`{"version":%d,"listings":%s}`, version, payload)
	}
	put := func(cookie, csrf, raw string) int {
		return adminProviderRequest(s, "PUT", "/api/v1/admin/hub/listings", cookie, csrf, raw).Code
	}
	version := s.version.Load()
	if put("", "", body(version, listings)) != 401 || put(f.cookie, "wrong", body(version, listings)) != 403 {
		t.Fatal("publication writer accepted without session or CSRF")
	}
	for _, bad := range []string{
		body(version, strings.Replace(listings, `"published":true`, `"Published":true`, 1)),
		strings.Replace(body(version, listings), `"listings"`, `"Listings"`, 1),
		body(version, strings.Replace(listings, `"mcp_servers":[],`, ``, 1)),
		`{"version":` + fmt.Sprint(version) + `,"listings":null}`,
		// Duplicate top-level members must not let the last one win.
		fmt.Sprintf(`{"version":%d,"listings":%s,"listings":{"mcp_servers":[],"agents":[],"skills":[]}}`, version, listings),
		fmt.Sprintf(`{"version":%d,"version":%d,"listings":%s}`, version+5, version, listings),
	} {
		if code := put(f.cookie, f.csrf, bad); code != 400 {
			t.Fatal("non-canonical publication accepted", code, bad)
		}
	}
	// Scoped console roles cannot read or change the hub.
	_, scoped := inventoryReviewReader(t, f, "team_admin", "platform")
	if got := adminGet(s, "/api/v1/admin/hub/listings", scoped); got.Code != 403 {
		t.Fatal("scoped role read hub management", got.Code)
	}
	if code := put(scoped, "inventory-review-csrf", body(version, listings)); code != 403 {
		t.Fatal("scoped role published", code)
	}
	write := adminProviderRequest(s, "PUT", "/api/v1/admin/hub/listings", f.cookie, f.csrf, body(version, listings))
	if write.Code != 200 || s.version.Load() != version+1 {
		t.Fatal("publish", write.Code, write.Body.String())
	}
	if put(f.cookie, f.csrf, body(version, listings)) != 409 {
		t.Fatal("stale version accepted")
	}
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='public_hub.set' AND target_id='public_hub' AND version=$1 AND request_id=$2`, version+1, write.Header().Get("X-Request-Id")).Scan(&count); err != nil || count != 1 {
		t.Fatal("publication audit", count, err)
	}
	// Only the published registry revision is listed, with its own metadata.
	skills := publicHubData(t, s, "/v1/hub/skills")
	if len(skills) != 1 || hubKeys(skills[0]) != "bundle_path,description,files,files_sha256,id,revision,tags,title" || string(skills[0]["id"]) != `"hub-published"` || string(skills[0]["title"]) != `"Public skill"` || string(skills[0]["description"]) != `"Released text"` || string(skills[0]["revision"]) != `1` || string(skills[0]["files"]) != `["SKILL.md"]` {
		t.Fatal("skill projection", skills)
	}
	raw := adminGet(s, "/v1/hub/skills", "").Body.String()
	for _, leak := range []string{"DRAFT_", "SYNTHETIC_", "platform", "allowed_teams"} {
		if strings.Contains(raw, leak) {
			t.Fatal("skill listing leaked", leak, raw)
		}
	}
	if agents := publicHubData(t, s, "/v1/hub/agents"); len(agents) != 1 || string(agents[0]["tags"]) != `["qa"]` {
		t.Fatal("console agent listing", agents)
	}
	// The console view reports source, candidates and the exact public preview.
	view := adminGet(s, "/api/v1/admin/hub/listings", f.cookie)
	var got struct {
		Source     string                            `json:"source"`
		Candidates map[string][]publicHubCandidate   `json:"candidates"`
		Preview    map[string][]json.RawMessage      `json:"preview"`
		Features   map[string]bool                   `json:"features"`
		Notes      map[string]publicHubCandidateNote `json:"candidate_notes"`
	}
	if view.Code != 200 || json.Unmarshal(view.Body.Bytes(), &got) != nil || got.Source != "console" || len(got.Preview["skills"]) != 1 || len(got.Candidates["skills"]) != 3 || !got.Features["skills"] || got.Features["mcp_servers"] {
		t.Fatal("console hub view", view.Code, view.Body.String())
	}
	// The console names why a registry-only server is not listed.
	if len(got.Candidates["mcp_servers"]) != 1 || got.Candidates["mcp_servers"][0].Status != "not_executable" {
		t.Fatal("MCP candidate reason", got.Candidates)
	}
	if n := got.Notes["skills"]; n.Reason != "" || n.Truncated || n.Total != 3 {
		t.Fatal("skill candidate note", got.Notes)
	}
	// A cap reports truncation and the total.
	publicHubCandidateLimit = 2
	view = adminGet(s, "/api/v1/admin/hub/listings", f.cookie)
	publicHubCandidateLimit = 100
	if json.Unmarshal(view.Body.Bytes(), &got) != nil || len(got.Candidates["skills"]) != 2 || !got.Notes["skills"].Truncated || got.Notes["skills"].Total != 3 {
		t.Fatal("skill candidate truncation", view.Body.String())
	}
	// A role the skill registry refuses gets an explicit reason.
	_, operator := inventoryReviewReader(t, f, "operator")
	view = adminGet(s, "/api/v1/admin/hub/listings", operator)
	got.Notes = nil
	if json.Unmarshal(view.Body.Bytes(), &got) != nil || view.Code != 200 || len(got.Candidates["skills"]) != 0 || got.Notes["skills"].Reason != "skills_unreadable_for_role" {
		t.Fatal("operator skill candidates", view.Code, view.Body.String())
	}
	// Anonymous reads are served from a bounded cache; a change
	// made behind the gateway's back is not visible before the TTL.
	if _, err = conn.Exec(ctx, `UPDATE gateway_skill_states SET disabled=true WHERE id='hub-published'`); err != nil {
		t.Fatal(err)
	}
	if len(publicHubData(t, s, "/v1/hub/skills")) != 1 {
		t.Fatal("anonymous skill listing not cached")
	}
	// Trial/control refresh may republish the same semantic snapshot at a
	// different address. That must not turn every poll into a database read.
	cloned := *s.config.Load()
	s.config.Store(&cloned)
	if len(publicHubData(t, s, "/v1/hub/skills")) != 1 {
		t.Fatal("equivalent snapshot pointer invalidated the cache")
	}
	if _, err = conn.Exec(ctx, `UPDATE gateway_skill_states SET disabled=false WHERE id='hub-published'`); err != nil {
		t.Fatal(err)
	}
	// A registry mutation through the gateway invalidates it at once.
	var skillVersion int64
	if err = conn.QueryRow(ctx, `SELECT version FROM gateway_skill_states WHERE id='hub-published'`).Scan(&skillVersion); err != nil {
		t.Fatal(err)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/skills/hub-published", f.cookie, f.csrf, fmt.Sprintf(`{"version":%d,"base_fingerprint":"","mode":"disable"}`, skillVersion)); got.Code != 200 {
		t.Fatal("disable skill", got.Code, got.Body.String())
	}
	if len(publicHubData(t, s, "/v1/hub/skills")) != 0 {
		t.Fatal("disabled skill listed")
	}
	// Revert restores the YAML declaration, audited; a second revert has nothing to remove.
	revert := adminProviderRequest(s, "DELETE", "/api/v1/admin/hub/listings", f.cookie, f.csrf, fmt.Sprintf(`{"version":%d}`, s.version.Load()))
	if revert.Code != 200 || s.config.Load().PublicHubSource != "" || len(s.config.Load().PublicHub.Agents) != 0 {
		t.Fatal("revert", revert.Code, revert.Body.String())
	}
	if again := adminProviderRequest(s, "DELETE", "/api/v1/admin/hub/listings", f.cookie, f.csrf, fmt.Sprintf(`{"version":%d}`, s.version.Load())); again.Code != 404 {
		t.Fatal("second revert", again.Code)
	}
	if len(publicHubData(t, s, "/v1/hub/agents")) != 0 {
		t.Fatal("reverted listing still public")
	}
}
