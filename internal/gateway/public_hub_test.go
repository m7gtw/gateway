package gateway

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Private markers that must never reach an anonymous hub response.
var publicHubPrivateMarkers = []string{"SECRETMARK", "internal.example", "secret-team", "SECRET_ENV", "X-Private-Auth", "key-private", "route:secret"}

func publicHubFixture(t *testing.T) (*Server, *config.Config) {
	t.Helper()
	s, _ := adminFixture(t)
	c := s.config.Load()
	for _, flag := range []string{"public_model_hub", "ui", "mcp_registry", "mcp_execution", "a2a_agents", "skill_registry", "chat_completions", "public_hub_mcp_servers", "public_hub_agents", "public_hub_skills"} {
		c.Features[flag] = true
	}
	c.MCP = []config.MCPServer{
		{ID: "docs", Name: "Docs search", Transport: "streamable_http", URL: "https://internal.example/mcp?token=SECRETMARK", Scopes: []string{"route:secret"}},
		{ID: "private", Name: "Private", Transport: "streamable_http", URL: "https://internal.example/private"},
		{ID: "off", Name: "Off", Transport: "streamable_http", URL: "https://internal.example/off", Disabled: true},
		{ID: "registry-only", Name: "Registry only", Transport: "streamable_http", URL: "https://internal.example/ro"},
	}
	c.MCPExecution.Servers = []config.MCPExecutionServer{{ID: "docs", EndpointURL: "https://internal.example/mcp", CredentialEnv: "SECRET_ENV", Tools: []config.MCPToolGrant{{Name: "search", AllowedTeamIDs: []string{"secret-team"}, AllowedKeyIDs: []string{"key-private"}}, {Name: "fetch", AllowedTeamIDs: []string{"secret-team"}}}}}
	c.Agents = []config.Agent{
		{ID: "helper", Name: "Helper", Description: "Answers questions", URL: "https://internal.example/a2a?SECRETMARK", CardURL: "https://internal.example/card", AuthHeader: "X-Private-Auth", SecretEnv: "SECRET_ENV", Teams: []string{"secret-team"}},
		{ID: "hidden", Name: "Hidden", URL: "https://internal.example/hidden"},
		{ID: "killed", Name: "Killed", URL: "https://internal.example/killed", Disabled: true},
		// The hub lists A2A agents only: an AG-UI agent has no card.
		{ID: "chat-ui", Name: "Chat UI", Protocol: "ag_ui", URL: "https://internal.example/run", Teams: []string{"secret-team"}},
	}
	c.PublicHub = config.PublicHubListings{
		MCPServers: []config.HubListing{{ID: "docs", Published: true, Tags: []string{"docs-tag"}}, {ID: "private", Published: false, Title: "Draft title"}, {ID: "off", Published: true}, {ID: "absent", Published: true}, {ID: "registry-only", Published: true}},
		Agents:     []config.HubListing{{ID: "helper", Published: true, Title: "Public helper"}, {ID: "hidden", Published: true}, {ID: "killed", Published: true}, {ID: "absent", Published: true}, {ID: "chat-ui", Published: true}},
		Skills:     []config.HubListing{},
	}
	return s, c
}

func publicHubData(t *testing.T, s *Server, path string) []map[string]json.RawMessage {
	t.Helper()
	got := adminGet(s, path, "")
	var out struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out.Data == nil {
		t.Fatal("public hub listing", path, got.Code, got.Body.String())
	}
	if got.Header().Get("Cache-Control") != "no-store" || got.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("public hub headers", path, got.Header())
	}
	for _, marker := range publicHubPrivateMarkers {
		if strings.Contains(got.Body.String(), marker) {
			t.Fatal("private field leaked", path, marker, got.Body.String())
		}
	}
	return out.Data
}

func hubKeys(row map[string]json.RawMessage) string {
	keys := []string{}
	for k := range row {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

func TestPublicHubListsOnlyFlaggedPublishedActiveItemsWithAllowlistedFields(t *testing.T) {
	s, c := publicHubFixture(t)
	mcp := publicHubData(t, s, "/v1/hub/mcp-servers")
	if len(mcp) != 1 || hubKeys(mcp[0]) != "call_path,description,id,tags,title,tools_path,transport" || string(mcp[0]["title"]) != `"Docs search"` || string(mcp[0]["call_path"]) != `"/v1/mcp/servers/docs/tools/call"` {
		t.Fatal("MCP projection", mcp)
	}
	agents := publicHubData(t, s, "/v1/hub/agents")
	if len(agents) != 1 || hubKeys(agents[0]) != "card_path,description,endpoint,id,tags,title" || string(agents[0]["title"]) != `"Public helper"` || string(agents[0]["description"]) != `"Answers questions"` || string(agents[0]["endpoint"]) != `"/a2a/helper"` {
		t.Fatal("agent projection", agents)
	}
	// No listed skill needs no storage and lists nothing.
	if skills := publicHubData(t, s, "/v1/hub/skills"); len(skills) != 0 {
		t.Fatal("unlisted skills", skills)
	}
	// Listing is discovery only: it grants no MCP or A2A access.
	for _, path := range []string{"/v1/mcp/servers", "/v1/agents"} {
		if r := adminGet(s, path, ""); r.Code != 401 {
			t.Fatal("hub listing granted access", path, r.Code)
		}
	}
	// A registry server without execution trust has no usable
	// paths, so it is not listed; without mcp_execution nothing is.
	c.Features["mcp_execution"] = false
	if len(publicHubData(t, s, "/v1/hub/mcp-servers")) != 0 {
		t.Fatal("MCP server listed without execution trust")
	}
	c.Features["mcp_execution"] = true
	// Tool names are visible only to granted callers, never on the hub.
	if raw := adminGet(s, "/v1/hub/mcp-servers", "").Body.String(); strings.Contains(raw, `"search"`) || strings.Contains(raw, "fetch") {
		t.Fatal("tool names leaked", raw)
	}
	c.Features["mcp_registry"], c.Features["a2a_agents"] = false, false
	if len(publicHubData(t, s, "/v1/hub/mcp-servers")) != 0 || len(publicHubData(t, s, "/v1/hub/agents")) != 0 {
		t.Fatal("kind listed without its registry")
	}
	c.Features["mcp_registry"], c.Features["a2a_agents"] = true, true
	// Each kind flag, the page flag and the console dependency are required.
	for _, flag := range []string{"public_hub_mcp_servers", "public_hub_agents", "public_hub_skills", "public_model_hub", "ui"} {
		c.Features[flag] = false
		for kind, path := range map[string]string{"public_hub_mcp_servers": "/v1/hub/mcp-servers", "public_hub_agents": "/v1/hub/agents", "public_hub_skills": "/v1/hub/skills"} {
			r := adminGet(s, path, "")
			if (flag == kind || flag == "public_model_hub" || flag == "ui") && (r.Code != 404 || r.Header().Get("Cache-Control") != "no-store") {
				t.Fatal("flag off exposed listing", flag, path, r.Code)
			}
		}
		c.Features[flag] = true
	}
	// Unpublishing is immediate.
	c.PublicHub.MCPServers[0].Published = false
	if len(publicHubData(t, s, "/v1/hub/mcp-servers")) != 0 {
		t.Fatal("unpublished server still listed")
	}
	// A listed skill without storage fails closed, never lists YAML guesses.
	c.PublicHub.Skills = []config.HubListing{{ID: "anything", Published: true}}
	if r := adminGet(s, "/v1/hub/skills", ""); r.Code != 503 {
		t.Fatal("skill listing without storage", r.Code)
	}
}

func TestPublicHubModelsResponseIsByteCompatible(t *testing.T) {
	s, c := publicHubFixture(t)
	c.Models = []config.Model{{ID: "visible", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "p", Model: "m"}}, Hub: &config.ModelHubPublication{Published: true, Tags: []string{"tag"}}}}
	got := adminGet(s, "/v1/hub/models", "")
	if got.Code != 200 || got.Body.String() != "{\"data\":[{\"id\":\"visible\",\"title\":\"visible\",\"description\":\"\",\"tags\":[\"tag\"],\"capabilities\":[\"chat\"]}]}\n" {
		t.Fatal("model hub bytes changed", got.Code, got.Body.String())
	}
	// The new kinds and their flags never change the model listing.
	c.Features["public_hub_mcp_servers"], c.Features["public_hub_agents"], c.Features["public_hub_skills"] = false, false, false
	if again := adminGet(s, "/v1/hub/models", ""); again.Body.String() != got.Body.String() {
		t.Fatal("kind flags changed model hub")
	}
}

func TestPublicHubAdminRequiresSessionAndStorage(t *testing.T) {
	s, _ := publicHubFixture(t)
	if r := adminGet(s, "/api/v1/admin/hub/listings", ""); r.Code != 401 {
		t.Fatal("anonymous admin listing", r.Code)
	}
	if r := adminProviderRequest(s, "PUT", "/api/v1/admin/hub/listings", "", "", `{"version":0,"listings":{"mcp_servers":[],"agents":[],"skills":[]}}`); r.Code != 401 {
		t.Fatal("anonymous publish", r.Code)
	}
}
