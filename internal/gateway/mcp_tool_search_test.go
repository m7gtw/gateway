package gateway

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

type toolSearchReply struct {
	Data []struct {
		ServerID   string  `json:"server_id"`
		Tool       string  `json:"tool"`
		Source     string  `json:"source"`
		SnapshotID int64   `json:"approved_snapshot_id"`
		Score      float64 `json:"score"`
		Embedded   bool    `json:"embedded"`
	} `json:"data"`
	Ranking toolSearchRanking `json:"ranking"`
}

func searchTools(t *testing.T, s *Server, token, body string) (*httptest.ResponseRecorder, toolSearchReply) {
	t.Helper()
	got := mcpExecutionCall(s, "POST", "/v1/mcp/tools/search", token, body)
	var reply toolSearchReply
	if got.Code == 200 {
		if err := json.Unmarshal(got.Body.Bytes(), &reply); err != nil {
			t.Fatal(err, got.Body.String())
		}
	}
	return got, reply
}

// toolSearchFixture declares three boot-trusted servers: two tools the test
// key may run, one granted to another team on a server it may reach, and a
// whole server behind another team's scope. Any upstream request fails the
// test: search never contacts an MCP server.
func toolSearchFixture(t *testing.T, embeddings http.Handler) (*Server, *bytes.Buffer) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/embeddings" && embeddings != nil {
			embeddings.ServeHTTP(w, r)
			return
		}
		t.Errorf("search reached an upstream: %s", r.URL.Path)
		w.WriteHeader(500)
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	for _, flag := range []string{"mcp_execution", "mcp_tool_search"} {
		c.Features[flag] = true
	}
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute", "route:embeddings"}
	c.Keys[0].Team = "platform"
	c.Keys[0].AllowedModels = []string{"public", "embed"}
	c.Models = append(c.Models, config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "embedder"}}})
	addTestTextPrices(c, "a", "embedder")
	weather, hr, finance := upstream.URL+"/weather", upstream.URL+"/hr", upstream.URL+"/finance"
	c.MCP = []config.MCPServer{
		{ID: "weather", Name: "Weather", URL: weather, Transport: "streamable_http", Scopes: []string{"team:platform"}},
		{ID: "hr", Name: "People", URL: hr, Transport: "streamable_http"},
		{ID: "finance", Name: "Finance", URL: finance, Transport: "streamable_http", Scopes: []string{"team:finance"}},
	}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{upstream.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{
		{ID: "weather", EndpointURL: weather, Tools: []config.MCPToolGrant{
			{Name: "forecast", Description: "Weather forecast for a city", AllowedTeamIDs: []string{"platform"}},
			{Name: "rain_alerts", Description: "Rain and storm alerts", AllowedTeamIDs: []string{"platform"}},
		}},
		{ID: "hr", EndpointURL: hr, Tools: []config.MCPToolGrant{
			{Name: "salary_lookup", Description: "Confidential salary weather report", AllowedTeamIDs: []string{"people"}},
		}},
		{ID: "finance", EndpointURL: finance, Tools: []config.MCPToolGrant{
			{Name: "payroll_forecast", Description: "Payroll forecast weather", AllowedTeamIDs: []string{"platform"}},
		}},
	}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	return s, &logs
}

func TestMCPToolSearchFiltersGrantsBeforeRanking(t *testing.T) {
	s, logs := toolSearchFixture(t, nil)
	got, reply := searchTools(t, s, testToken, `{"query":"weather forecast"}`)
	if got.Code != 200 || len(reply.Data) != 1 || reply.Data[0].Tool != "forecast" || reply.Data[0].Source != "boot" {
		t.Fatal(got.Code, got.Body.String())
	}
	// Only the two runnable tools are candidates: the other team's grant and
	// the out-of-scope server are neither ranked nor counted.
	if reply.Ranking.Candidates != 2 || reply.Ranking.Method != "lexical" || reply.Ranking.EmbeddedInputs != 0 {
		t.Fatalf("%+v", reply.Ranking)
	}
	for _, hidden := range []string{"salary_lookup", "payroll_forecast", "Confidential", "finance", `"hr"`} {
		if strings.Contains(got.Body.String(), hidden) {
			t.Fatal("inaccessible tool leaked:", hidden)
		}
	}
	if _, empty := searchTools(t, s, testToken, `{"query":"payroll salary"}`); len(empty.Data) != 0 {
		t.Fatal("inaccessible tool matched", empty.Data)
	}
	if !strings.Contains(got.Header().Get("Cache-Control"), "no-store") || !strings.Contains(logs.String(), `"msg":"mcp_tool_search"`) || strings.Contains(logs.String(), "weather forecast") {
		t.Fatal("cache contract or query text logged", logs.String())
	}
	// camelCase and snake_case share tokens; the name outranks the text.
	if _, r := searchTools(t, s, testToken, `{"query":"rainAlerts"}`); len(r.Data) != 1 || r.Data[0].Tool != "rain_alerts" {
		t.Fatal(r.Data)
	}

	// Revocation is live: removing the grant removes the result.
	c := s.config.Load()
	c.MCPExecution.Servers[0].Tools[0].AllowedTeamIDs = []string{"elsewhere"}
	if _, r := searchTools(t, s, testToken, `{"query":"weather forecast"}`); len(r.Data) != 0 || r.Ranking.Candidates != 1 {
		t.Fatal("revoked grant still searchable", r)
	}
	c.MCPExecution.Servers[0].Tools[0].AllowedTeamIDs = []string{"platform"}

	// An access-group toolset narrows search exactly as it narrows calls.
	c.AccessGroups = []config.AccessGroup{{ID: "wx", MCPServers: []string{"weather"}, MCPTools: []string{"weather/rain_alerts"}}}
	c.MCP[0].Scopes = []string{"group:wx"}
	c.Keys[0].GroupRefs = map[string]bool{"wx": true}
	if _, r := searchTools(t, s, testToken, `{"query":"weather forecast rain"}`); len(r.Data) != 1 || r.Data[0].Tool != "rain_alerts" {
		t.Fatal("toolset not applied before ranking", r)
	}
	c.MCP[0].Scopes = []string{"team:platform"}
	c.AccessGroups, c.Keys[0].GroupRefs = nil, nil

	for body, code := range map[string]int{
		`{"query":""}`:                                 400,
		`{"query":"x","limit":51}`:                     400,
		`{"query":"x","limit":-1}`:                     400,
		`{"query":"x","unknown":true}`:                 400,
		`{"query":"` + strings.Repeat("a", 513) + `"}`: 400,
	} {
		if got, _ := searchTools(t, s, testToken, body); got.Code != code {
			t.Fatal(body[:min(len(body), 40)], got.Code)
		}
	}
	if got, r := searchTools(t, s, testToken, `{"query":"weather rain storm forecast","limit":1}`); got.Code != 200 || len(r.Data) != 1 {
		t.Fatal("limit", got.Code, r.Data)
	}
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/tools/search", "", `{"query":"x"}`); got.Code != 401 {
		t.Fatal("anonymous search", got.Code)
	}
	c.Keys[0].Scopes = []string{"mcp:read"}
	if got, _ := searchTools(t, s, testToken, `{"query":"weather"}`); got.Code != 403 {
		t.Fatal("search without mcp:execute", got.Code)
	}
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	r := httptest.NewRequest("POST", "/v1/mcp/tools/search", strings.NewReader(`{"query":"weather"}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Origin", "https://attacker.example")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin search", w.Code)
	}
	c.Features["mcp_tool_search"] = false
	if got, _ := searchTools(t, s, testToken, `{"query":"weather"}`); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
}

func TestMCPToolSearchEmbeddingsAreAuthorizedBoundedAndCharged(t *testing.T) {
	var mu sync.Mutex
	var inputs []string
	var refuse atomic.Bool
	embeddings := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&body)
		if refuse.Load() {
			w.WriteHeader(500)
			return
		}
		mu.Lock()
		inputs = append(inputs, body.Input...)
		mu.Unlock()
		data := []map[string]any{}
		for i, text := range body.Input {
			data = append(data, map[string]any{"index": i, "embedding": keywordVector(text)})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]int{"prompt_tokens": 3, "total_tokens": 3}})
	})
	s, _ := toolSearchFixture(t, embeddings)
	c := s.config.Load()
	c.MCPExecution.ToolSearch = config.MCPToolSearchConfig{Mode: "embedding", EmbeddingModel: "embed"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got, reply := searchTools(t, s, testToken, `{"query":"will it rain"}`)
	if got.Code != 200 || len(reply.Data) != 2 || !reply.Data[0].Embedded || !reply.Data[1].Embedded {
		t.Fatal(got.Code, got.Body.String())
	}
	if reply.Ranking.EmbeddedInputs != 3 || reply.Ranking.CachedVectors != 0 || reply.Ranking.UnembeddedCandidate != 0 {
		t.Fatalf("%+v", reply.Ranking)
	}
	// Inaccessible tools never reach the embeddings input.
	for _, text := range inputs {
		if strings.Contains(text, "salary") || strings.Contains(text, "Payroll") {
			t.Fatal("inaccessible tool text embedded:", text)
		}
	}
	// Tool vectors are cached for the team: a new query embeds only itself.
	inputs = nil
	if _, again := searchTools(t, s, testToken, `{"query":"weather forecast"}`); again.Ranking.EmbeddedInputs != 1 || again.Ranking.CachedVectors != 2 || len(inputs) != 1 {
		t.Fatalf("cache not used: %+v %v", again.Ranking, inputs)
	}
	// The embedding budget bounds a cold search; the rest is reported, not sent.
	s.toolSearchVectors = toolVectorCache{}
	c.MCPExecution.ToolSearch.MaxEmbeddingInputs = 2
	inputs = nil
	if _, partial := searchTools(t, s, testToken, `{"query":"rain"}`); partial.Ranking.EmbeddedInputs != 2 || partial.Ranking.UnembeddedCandidate != 1 || len(inputs) != 2 {
		t.Fatalf("budget not enforced: %+v %v", partial.Ranking, inputs)
	}
	// A key that cannot use the embeddings alias is refused, not degraded,
	// even when every tool vector is cached: the query is always embedded
	// as the caller.
	c.MCPExecution.ToolSearch.MaxEmbeddingInputs = 0
	searchTools(t, s, testToken, `{"query":"rain"}`)
	if _, warm := searchTools(t, s, testToken, `{"query":"rain"}`); warm.Ranking.CachedVectors != 2 || warm.Ranking.EmbeddedInputs != 1 {
		t.Fatalf("cache not warm: %+v", warm.Ranking)
	}
	c.Keys[0].AllowedModels = []string{"public"}
	if got, _ := searchTools(t, s, testToken, `{"query":"rain"}`); got.Code != 403 || !strings.Contains(got.Body.String(), "tool_search_embedding_forbidden") {
		t.Fatal(got.Code, got.Body.String())
	}
	c.Keys[0].AllowedModels = []string{"public", "embed"}
	refuse.Store(true)
	if got, _ := searchTools(t, s, testToken, `{"query":"storms"}`); got.Code != 503 || !strings.Contains(got.Body.String(), "tool_search_embedding_unavailable") {
		t.Fatal(got.Code, got.Body.String())
	}
	// No candidates: nothing is embedded at all.
	refuse.Store(false)
	inputs = nil
	c.MCPExecution.Servers[0].Tools = nil
	if got, r := searchTools(t, s, testToken, `{"query":"rain"}`); got.Code != 200 || len(r.Data) != 0 || len(inputs) != 0 {
		t.Fatal("empty corpus embedded", got.Code, inputs)
	}
}

func TestMCPToolSearchManagedApprovalsPostgres(t *testing.T) {
	var variant atomic.Int32
	mcp := fakeMutableMCP(t, &variant)
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_connect", "mcp_tool_search"} {
		c.Features[flag] = true
	}
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true}
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Weather"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Elsewhere"}`).Body.Bytes(), &other)
	key := func(teamID string) string {
		w := write("POST", "/api/admin/keys", `{"alias":"k`+teamID[len(teamID)-6:]+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"]}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		return k.Secret
	}
	weatherKey, otherKey := key(team.ID), key(other.ID)
	if got := write("POST", "/api/v1/admin/mcp/managed-servers", `{"id":"weather","name":"Weather","endpoint_url":"`+mcp.URL+`","auth":"none"}`); got.Code != 201 {
		t.Fatal(got.Code, got.Body)
	}
	var snap struct {
		SnapshotID int64 `json:"snapshot_id"`
	}
	json.Unmarshal(write("POST", "/api/v1/admin/mcp/managed-servers/weather/test", "").Body.Bytes(), &snap)
	// A draft server's snapshot is not searchable: review comes first.
	if _, r := searchTools(t, s, weatherKey, `{"query":"lookup"}`); len(r.Data) != 0 || r.Ranking.Candidates != 0 {
		t.Fatal("draft tool searchable", r)
	}
	if got := write("POST", "/api/v1/admin/mcp/managed-servers/weather/approve", `{"snapshot_id":`+jsonInt(snap.SnapshotID)+`,"version":0,"tools":[{"name":"lookup","allowed_team_ids":["`+team.ID+`"]}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	got, reply := searchTools(t, s, weatherKey, `{"query":"lookup"}`)
	if got.Code != 200 || len(reply.Data) != 1 || reply.Data[0].Source != "managed" || reply.Data[0].SnapshotID != snap.SnapshotID || reply.Ranking.Candidates != 1 {
		t.Fatal(got.Code, got.Body.String())
	}
	if strings.Contains(got.Body.String(), "admin_reset") {
		t.Fatal("unapproved tool searchable")
	}
	// A registry entry sharing the ID gates the console server for search
	// exactly as for execution.
	c = s.config.Load()
	c.MCP = append(c.MCP, config.MCPServer{ID: "weather", Name: "Weather", URL: mcp.URL, Transport: "streamable_http", Scopes: []string{"team:nobody"}})
	if got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/weather/tools", weatherKey, ""); got.Code != 404 {
		t.Fatal("execution baseline", got.Code)
	}
	if _, r := searchTools(t, s, weatherKey, `{"query":"lookup"}`); len(r.Data) != 0 || r.Ranking.Candidates != 0 {
		t.Fatal("registry scope bypassed by search", r)
	}
	c.MCP = c.MCP[:len(c.MCP)-1]
	// Drift quarantines the tool for calls, and search drops it with it.
	variant.Store(1)
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/weather/tools/call", weatherKey, `{"name":"lookup","arguments":{"city":"Lisbon"}}`); got.Code != 409 {
		t.Fatal("drift baseline", got.Code, got.Body.String())
	}
	if _, r := searchTools(t, s, weatherKey, `{"query":"lookup"}`); len(r.Data) != 0 || r.Ranking.Candidates != 0 {
		t.Fatal("quarantined tool searchable", r)
	}
	variant.Store(0)
	if _, r := searchTools(t, s, otherKey, `{"query":"lookup"}`); len(r.Data) != 0 || r.Ranking.Candidates != 0 {
		t.Fatal("other team found the tool", r)
	}
	var list struct {
		Data []store.MCPManagedServer `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/managed-servers", admin).Body.Bytes(), &list)
	if got := write("POST", "/api/v1/admin/mcp/managed-servers/weather/disable", `{"version":`+jsonInt(list.Data[0].Version)+`}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	if _, r := searchTools(t, s, weatherKey, `{"query":"lookup"}`); len(r.Data) != 0 {
		t.Fatal("disabled server still searchable", r)
	}
}
