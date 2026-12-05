package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

func TestAccessGroupExpansionRules(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}, AccessGroups: []config.AccessGroup{{ID: "chat", Name: "Chat", Models: []string{"a", "b"}}, {ID: "off", Name: "Off", Models: []string{"c"}, Disabled: true}}}
	if got := c.ExpandModels([]string{"x", "group:chat"}); strings.Join(got, ",") != "x" {
		t.Fatal("flag off must drop group references", got)
	}
	c.Features["access_groups"] = true
	if got := c.ExpandModels([]string{"a", "group:chat", "group:off", "group:missing"}); strings.Join(got, ",") != "a,b" {
		t.Fatal("expansion", got)
	}
	models := map[string]bool{"a": true, "b": true}
	for name, g := range map[string]config.AccessGroup{
		"wildcard": {ID: "w", Name: "Wild", Models: []string{"*"}},
		"nested":   {ID: "n", Name: "Nested", Models: []string{"group:chat"}},
		"unknown":  {ID: "u", Name: "Unknown", Models: []string{"zzz"}},
		"empty":    {ID: "e", Name: "Empty"},
		"bad id":   {ID: "Bad", Name: "Bad", Models: []string{"a"}},
	} {
		d := &config.Config{Features: map[string]bool{}, AccessGroups: []config.AccessGroup{g}}
		if d.ValidateAccessGroups(models) == nil {
			t.Fatal("invalid group accepted:", name)
		}
	}
	if (&config.Config{}).ValidateAccessGroups(map[string]bool{"group:x": true}) == nil {
		t.Fatal("model alias with reserved prefix accepted")
	}
}

func TestAccessGroupsLiveInferenceAndManagementPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	// Management refreshes from the base snapshot, which must validate on its own.
	s.base.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c := s.config.Load()
	c.Models = append(c.Models, config.Model{ID: "second", Targets: c.Models[0].Targets})
	s.base.Models = c.Models
	teamResp := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Group team"}`)
	var team struct{ ID string }
	json.Unmarshal(teamResp.Body.Bytes(), &team)
	path := "/api/v1/admin/access-groups/chatters"
	put := func(models string, disabled bool) int {
		d := "false"
		if disabled {
			d = "true"
		}
		body := `{"version":` + corekit.Itoa(int(s.version.Load())) + `,"group":{"id":"chatters","name":"Chatters","models":` + models + `,"disabled":` + d + `}}`
		return adminProviderRequest(s, "PUT", path, admin, csrf, body).Code
	}
	if code := put(`["public"]`, false); code != 404 {
		t.Fatal("flag off", code)
	}
	c.Features["access_groups"], c.Features["access_group_management"] = true, true
	if code := put(`["public","nope"]`, false); code != 422 {
		t.Fatal("unknown model in group", code)
	}
	if code := put(`["public"]`, false); code != 200 {
		t.Fatal("create group", code)
	}
	if got := adminProviderRequest(s, "PUT", path, admin, csrf, `{"version":0,"group":{"id":"chatters","Name":"x","models":["public"]}}`); got.Code != 400 {
		t.Fatal("alias field accepted", got.Code)
	}
	keyResp := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"grouped","kind":"virtual","principal":"app","team":"`+team.ID+`","allowed_models":["group:chatters"],"scopes":["route:chat"]}`)
	if keyResp.Code != 201 {
		t.Fatal(keyResp.Code, keyResp.Body.String())
	}
	var key struct {
		Secret string `json:"secret"`
	}
	json.Unmarshal(keyResp.Body.Bytes(), &key)
	chat := func(model string) int {
		return call(s, "POST", "/v1/chat/completions", key.Secret, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`).Code
	}
	if chat("public") != 200 || chat("second") != 403 {
		t.Fatal("group grants exactly its models")
	}
	// Editing the group changes access on the next request, without touching the key.
	if put(`["second"]`, false) != 200 || chat("public") != 403 || chat("second") != 200 {
		t.Fatal("group edit not applied to referencing key")
	}
	// Disabled group and flag off grant nothing.
	if put(`["second"]`, true) != 200 || chat("second") != 403 {
		t.Fatal("disabled group still grants")
	}
	put(`["second"]`, false)
	c = s.config.Load()
	c.Features["access_groups"] = false
	if chat("second") != 403 {
		t.Fatal("flag off still grants")
	}
	c.Features["access_groups"] = true
	// The team ceiling still intersects the expanded group.
	c.Features["team_policy_enforcement"] = true
	c.TeamPolicies = []config.TeamPolicy{{Team: team.ID, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}}
	if chat("second") != 403 {
		t.Fatal("group bypassed team policy")
	}
	c.Features["team_policy_enforcement"] = false
	c.TeamPolicies = nil
	list := adminGet(s, "/api/v1/admin/access-groups", admin)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"managed_key_references":1`) {
		t.Fatal("references", list.Code, list.Body.String())
	}
	del := adminProviderRequest(s, "DELETE", path, admin, csrf, `{"version":`+corekit.Itoa(int(s.version.Load()))+`}`)
	if del.Code != 409 {
		t.Fatal("deleted group still referenced by an active key", del.Code, del.Body.String())
	}
	for role, want := range map[string][2]bool{"admin": {true, true}, "viewer": {true, false}, "operator": {false, false}, "team_admin": {false, false}} {
		p := consolePermissions(role)
		if p["access_groups:read"] != want[0] || p["access_groups:manage"] != want[1] {
			t.Fatal("permission matrix", role)
		}
	}
}

func TestAccessGroupsGrantMCPServers(t *testing.T) {
	s, _, _ := mcpExecutionFixture(t)
	c := s.config.Load()
	c.AccessGroups = []config.AccessGroup{{ID: "tools", Name: "Tools", MCPServers: []string{"internal"}}}
	c.MCP[0].Scopes = []string{"group:tools"}
	c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "group:tools")
	if err := c.ValidateAccessGroups(map[string]bool{"public": true}); err != nil {
		t.Fatal("model-less group with MCP servers must be valid:", err)
	}
	listed := func() bool {
		got := mcpExecutionCall(s, "GET", "/v1/mcp/servers", testToken, "")
		return got.Code == 200 && strings.Contains(got.Body.String(), `"id":"internal"`)
	}
	if listed() {
		t.Fatal("group granted MCP with access_groups off")
	}
	if got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, ""); got.Code != 404 {
		t.Fatal("execution through group with flag off", got.Code)
	}
	c.Features["access_groups"] = true
	if !listed() {
		t.Fatal("group did not grant the server")
	}
	if got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, ""); got.Code != 200 {
		t.Fatal("execution through group", got.Code, got.Body.String())
	}
	c.AccessGroups[0].Disabled = true
	if listed() {
		t.Fatal("disabled group still grants")
	}
	c.AccessGroups[0].Disabled = false
	// The server must also require the group: listing it in the group alone
	// grants nothing beyond the server's own scopes.
	c.MCP[0].Scopes = []string{"team:other"}
	if listed() {
		t.Fatal("group bypassed a team scope")
	}
	c.MCP[0].Scopes = []string{"group:tools"}
	c.AccessGroups[0].MCPServers = nil
	if listed() {
		t.Fatal("group without the server granted it")
	}
	bad := &config.Config{Features: map[string]bool{}, MCP: c.MCP, AccessGroups: []config.AccessGroup{{ID: "tools", Name: "Tools", MCPServers: []string{"ghost"}}}}
	if bad.ValidateAccessGroups(map[string]bool{}) == nil {
		t.Fatal("unknown MCP server in group accepted")
	}
}

func TestAccessGroupToolsetsOnlyNarrowMCP(t *testing.T) {
	s, _, _ := mcpExecutionFixture(t)
	c := s.config.Load()
	c.Features["access_groups"] = true
	c.AccessGroups = []config.AccessGroup{{ID: "tools", Name: "Tools", MCPServers: []string{"internal"}, MCPTools: []string{"internal/lookup"}}}
	c.MCP[0].Scopes = []string{"group:tools"}
	c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "group:tools")
	list := func() string {
		got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, "")
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		return got.Body.String()
	}
	if body := list(); !strings.Contains(body, `"name":"lookup"`) {
		t.Fatal("toolset member hidden", body)
	}
	c.AccessGroups[0].MCPTools = []string{"internal/other"}
	if body := list(); strings.Contains(body, `"name":"lookup"`) {
		t.Fatal("toolset did not narrow", body)
	}
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"x"}}`); got.Code != 404 {
		t.Fatal("call outside toolset", got.Code)
	}
	// A toolset never widens boot grants: "forbidden" is offered but not granted.
	c.AccessGroups[0].MCPTools = []string{"internal/forbidden", "internal/lookup"}
	if body := list(); strings.Contains(body, `"name":"forbidden"`) {
		t.Fatal("toolset widened grants", body)
	}
	bad := &config.Config{Features: map[string]bool{}, MCP: c.MCP, AccessGroups: []config.AccessGroup{{ID: "tools", Name: "Tools", MCPServers: []string{"internal"}, MCPTools: []string{"elsewhere/lookup"}}}}
	if bad.ValidateAccessGroups(map[string]bool{}) == nil {
		t.Fatal("toolset for an unlisted server accepted")
	}
}
