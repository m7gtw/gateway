package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

type assetReply struct {
	Data []struct {
		Kind, ID, Name, Owner, Source, Version, Lifecycle, Ref string
	} `json:"data"`
	Total      int            `json:"total"`
	Counts     map[string]int `json:"counts"`
	NextCursor string         `json:"next_cursor"`
}

func listAssets(t *testing.T, s *Server, token, query string) (*httptest.ResponseRecorder, assetReply) {
	t.Helper()
	got := call(s, "GET", "/v1/assets"+query, token, "")
	var reply assetReply
	if got.Code == 200 {
		if err := json.Unmarshal(got.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
	}
	return got, reply
}

func TestAssetDiscoveryFiltersBeforeSearchCountsAndPagesPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	ctx := context.Background()
	c := s.config.Load()
	tokenFor := func(token string) string { sum := sha256.Sum256([]byte(token)); return hex.EncodeToString(sum[:]) }
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = []string{"route:models", "mcp:read", "mcp:execute", "skills:install"}
	const otherToken, modelsToken = "other-team-asset-token-01", "models-only-asset-token-1"
	c.Keys = append(c.Keys,
		config.Key{ID: "other", Principal: "other", Kind: "service_account", Team: "other", SHA256: tokenFor(otherToken), AllowedModels: []string{"public"}, Scopes: []string{"route:models", "mcp:read", "mcp:execute", "skills:install"}},
		config.Key{ID: "models-only", Principal: "m", Kind: "service_account", Team: "platform", SHA256: tokenFor(modelsToken), AllowedModels: []string{"public"}, Scopes: []string{"route:models"}},
	)
	if e := db.EnsureDeclaredTeams(ctx, c.Keys); e != nil {
		t.Fatal(e)
	}
	c.Models = append(c.Models, config.Model{ID: "secret-model", Targets: c.Models[0].Targets})
	for _, flag := range []string{"mcp_execution", "skill_registry", "skill_management", "skill_marketplace"} {
		c.Features[flag] = true
	}
	c.MCP = append(c.MCP, config.MCPServer{ID: "weather", Name: "Weather", URL: "https://weather.example.org/mcp", Transport: "streamable_http", Scopes: []string{"team:platform"}})
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{"https://weather.example.org"}, Servers: []config.MCPExecutionServer{{ID: "weather", EndpointURL: "https://weather.example.org/mcp", Tools: []config.MCPToolGrant{{Name: "forecast", Description: "Weather forecast for a city", AllowedTeamIDs: []string{"platform"}}}}}}
	csrf := strings.Split(cookie, ".")[1]
	published, draft, odd := gatewaySkillFixture(), gatewaySkillFixture(), gatewaySkillFixture()
	published.ID, draft.ID, odd.ID = "forecast-skill", "draft-skill", "Odd_Name"
	published.Description = "Explains a forecast"
	for _, skill := range []config.SkillDefinition{published, draft, odd} {
		payload, _ := json.Marshal(map[string]any{"version": 0, "base_fingerprint": "", "skill": skill})
		if got := adminProviderRequest(s, "PUT", "/api/v1/admin/skills/"+skill.ID, cookie, csrf, string(payload)); got.Code != 200 {
			t.Fatal("save", got.Code, got.Body.String())
		}
	}
	for _, id := range []string{published.ID, odd.ID} {
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/skills/"+id+"/publish", cookie, csrf, `{"version":1,"base_fingerprint":"","revision":1}`); got.Code != 200 {
			t.Fatal("publish", got.Code, got.Body.String())
		}
	}
	c = s.config.Load()
	if got, _ := listAssets(t, s, testToken, ""); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	c.Features["asset_discovery"] = true

	got, all := listAssets(t, s, testToken, "")
	if got.Code != 200 || !strings.Contains(got.Header().Get("Cache-Control"), "no-store") {
		t.Fatal(got.Code, got.Body.String())
	}
	ids := map[string]string{}
	for _, it := range all.Data {
		ids[it.Kind+":"+it.ID] = it.Ref
	}
	for _, want := range []string{"model:public", "mcp_server:weather", "mcp_server:open", "tool:weather/forecast", "skill:forecast-skill"} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("missing %s in %v", want, ids)
		}
	}
	// A skill the feed cannot deliver (plugin-name rule) is not listed.
	for _, hidden := range []string{"secret-model", "private", "draft-skill", "Odd_Name"} {
		if strings.Contains(got.Body.String(), hidden) {
			t.Fatal("inaccessible asset listed:", hidden)
		}
	}
	if all.Total != len(all.Data) || all.Counts["tool"] != 1 || all.Counts["skill"] != 1 || all.Counts["model"] != 1 {
		t.Fatalf("counts %+v total %d", all.Counts, all.Total)
	}
	// Another team sees neither the team-scoped server, its tool nor the skill.
	_, other := listAssets(t, s, otherToken, "")
	if other.Counts["tool"] != 0 || other.Counts["skill"] != 0 || other.Counts["mcp_server"] != 1 {
		t.Fatalf("other team %+v", other.Counts)
	}
	// Each kind needs the scope of its own route.
	_, modelsOnly := listAssets(t, s, modelsToken, "")
	if modelsOnly.Total != 1 || modelsOnly.Data[0].Kind != "model" {
		t.Fatalf("models-only key %+v", modelsOnly)
	}
	// Search ranks only the authorized set; counts follow the query.
	_, found := listAssets(t, s, testToken, "?q=forecast")
	if found.Total != 2 || found.Counts["tool"] != 1 || found.Counts["skill"] != 1 {
		t.Fatalf("search %+v", found)
	}
	if _, r := listAssets(t, s, otherToken, "?q=forecast"); r.Total != 0 {
		t.Fatal("other team search leaked", r)
	}
	if _, r := listAssets(t, s, testToken, "?kind=tool,skill"); r.Total != 2 || r.Counts["model"] != 0 {
		t.Fatalf("kind filter %+v", r)
	}
	// Pages are bound to the key, query and kinds.
	_, first := listAssets(t, s, testToken, "?limit=2")
	if len(first.Data) != 2 || first.NextCursor == "" || first.Total != all.Total {
		t.Fatalf("first page %+v", first)
	}
	_, second := listAssets(t, s, testToken, "?limit=2&cursor="+url.QueryEscape(first.NextCursor))
	if len(second.Data) == 0 || second.Data[0].ID == first.Data[0].ID {
		t.Fatalf("second page %+v", second)
	}
	for _, query := range []string{"?limit=2&q=forecast&cursor=" + url.QueryEscape(first.NextCursor), "?cursor=garbage"} {
		if got, _ := listAssets(t, s, testToken, query); got.Code != 400 {
			t.Fatal("foreign cursor accepted", query, got.Code)
		}
	}
	if got, _ := listAssets(t, s, otherToken, "?limit=2&cursor="+url.QueryEscape(first.NextCursor)); got.Code != 400 {
		t.Fatal("cursor replayed by another key", got.Code)
	}
	for _, query := range []string{"?kind=agent", "?kind=tool,tool", "?limit=0", "?limit=101", "?q=a&q=b", "?extra=1", "?q=" + strings.Repeat("a", 257)} {
		if got, _ := listAssets(t, s, testToken, query); got.Code != 400 {
			t.Fatal("invalid query accepted", query, got.Code)
		}
	}
	if got, _ := listAssets(t, s, testToken, "?q=%zz"); got.Code != 400 {
		t.Fatal("malformed query accepted", got.Code)
	}
	// Without the skills feed there is no key route for skills: none listed.
	c.Features["skill_marketplace"] = false
	if _, r := listAssets(t, s, testToken, "?kind=skill"); r.Total != 0 {
		t.Fatal("skill listed without its route", r)
	}
	c.Features["skill_marketplace"] = true
	if got, _ := listAssets(t, s, "", ""); got.Code != 401 {
		t.Fatal("anonymous", got.Code)
	}
	// Revocation is live: removing the grant removes the tool and its count.
	c.MCPExecution.Servers[0].Tools[0].AllowedTeamIDs = []string{"elsewhere"}
	if _, r := listAssets(t, s, testToken, "?kind=tool"); r.Total != 0 {
		t.Fatal("revoked tool listed", r)
	}
	// Discovery grants nothing: the referenced route still decides.
	if strings.Contains(ids["tool:weather/forecast"], "/v1/mcp/servers/weather/tools/call") == false {
		t.Fatal("tool reference", ids)
	}
}
