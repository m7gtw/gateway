package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestRoutingHelperGapRefusesCeilingsWithoutHelperAliases(t *testing.T) {
	s, _ := classifierFixture(t)
	c := s.config.Load()
	c.Models = append(c.Models,
		config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "embed-upstream"}}},
		config.Model{ID: "semantic", AutoRoute: &config.AutoRoute{EmbeddingModel: "embed", Default: "public", Routes: []config.AutoRouteRoute{{Name: "code", Target: "big", Utterances: []string{"write a function"}}}}},
	)
	team := "platform"
	tiers := []string{"auto", "public", "mid", "big", "deep"}
	cases := []struct {
		name    string
		models  []string
		scopes  []string
		problem string
	}{
		{"classifier alias left out", tiers, []string{"route:chat"}, `classifier alias "judge"`},
		{"classifier alias allowed", append(tiers, "judge"), []string{"route:chat"}, ""},
		{"no chat scope, so the alias is unreachable", tiers, []string{"route:models"}, ""},
		{"embedding alias left out", []string{"semantic", "public", "big"}, []string{"route:chat", "route:embeddings"}, `embedding alias "embed"`},
		{"embedding scope left out", []string{"semantic", "public", "big", "embed"}, []string{"route:chat"}, "route:embeddings scope"},
		{"semantic helpers allowed", []string{"semantic", "public", "big", "embed"}, []string{"route:chat", "route:embeddings"}, ""},
	}
	for _, tc := range cases {
		c.TeamPolicies = []config.TeamPolicy{{Team: team, AllowedModels: tc.models, Scopes: tc.scopes}}
		err := c.Validate()
		if tc.problem == "" && err != nil || tc.problem != "" && (err == nil || !strings.Contains(err.Error(), tc.problem)) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	// A wildcard ceiling covers the helpers like any other alias.
	if err := c.RoutingHelperGap([]string{"*"}, []string{"route:chat", "route:embeddings"}); err != nil {
		t.Fatal("wildcard ceiling", err)
	}
	// An organization ceiling has no scopes, only models.
	aliases := map[string]bool{}
	for _, m := range c.Models {
		aliases[m.ID] = true
	}
	if err := c.ValidateOrganizationModels(tiers, aliases); err == nil || !strings.Contains(err.Error(), `classifier alias "judge"`) {
		t.Fatal("organization ceiling without the classifier alias", err)
	}
	if err := c.ValidateOrganizationModels(append(tiers, "judge"), aliases); err != nil {
		t.Fatal(err)
	}
}

func TestRoutingHelperGapChecksStoredCeilingsWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, adminCookie := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	t.Setenv("TEST_ROUTING_DATABASE_URL", url)
	c.Storage.DatabaseURLEnv = "TEST_ROUTING_DATABASE_URL"
	for _, flag := range []string{"team_management", "identity_management", "console_users", "team_policy_enforcement", "team_policy_management", "admin_model_editor", "auto_routing"} {
		c.Features[flag] = true
	}
	c.Models = append(c.Models, config.Model{ID: "judge", Targets: c.Models[0].Targets}, config.Model{ID: "other", Targets: c.Models[0].Targets})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(adminCookie, ".")[1]
	teamResponse := adminProviderRequest(s, "POST", "/api/admin/teams", adminCookie, csrf, `{"name":"Routing team"}`)
	if teamResponse.Code != 201 {
		t.Fatalf("create team: %d %s", teamResponse.Code, teamResponse.Body.String())
	}
	var team struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(teamResponse.Body.Bytes(), &team); err != nil {
		t.Fatal(err)
	}
	smart := func(classifier string) string {
		extra := ""
		if classifier != "" {
			extra = `,"classifier":{"mode":"model","model":"` + classifier + `"}`
		}
		return `{"version":%d,"model":{"id":"smart","auto_route":{"strategy":"complexity","default":"public","tiers":{"simple":"public"}` + extra + `}}}`
	}
	put := func(path, body string) (int, string) {
		got := adminProviderRequest(s, "PUT", path, adminCookie, csrf, body)
		return got.Code, got.Body.String()
	}
	if code, body := put("/api/admin/models/smart", strings.Replace(smart("judge"), "%d", "0", 1)); code != 200 {
		t.Fatalf("create router: %d %s", code, body)
	}
	policy := "/api/admin/teams/" + team.ID + "/policy"
	if code, body := put(policy, `{"version":0,"allowed_models":["smart","public"],"scopes":["route:chat"]}`); code != 400 || !strings.Contains(body, `classifier alias \"judge\"`) {
		t.Fatalf("policy without the classifier alias: %d %s", code, body)
	}
	if code, body := put(policy, `{"version":0,"allowed_models":["smart","public","judge"],"scopes":["route:chat"]}`); code != 200 {
		t.Fatalf("policy with the classifier alias: %d %s", code, body)
	}
	// The stored policy allows judge but not other: pointing the router's
	// classifier at other must be refused, naming the team.
	if code, body := put("/api/admin/models/smart", strings.Replace(smart("other"), "%d", "1", 1)); code != 422 || !strings.Contains(body, team.ID) {
		t.Fatalf("router edit against a stored policy: %d %s", code, body)
	}
}
