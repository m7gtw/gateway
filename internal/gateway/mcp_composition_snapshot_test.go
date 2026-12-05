package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A composed tool of a console-managed server names the reviewed
// snapshot its approval pins; boot servers and the flag off carry no field.
func TestMCPCompositionSnapshotMetaPostgres(t *testing.T) {
	var variant atomic.Int32
	mcp := fakeMutableMCP(t, &variant)
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_connect", "mcp_ingress", "mcp_composition"} {
		c.Features[flag] = true
	}
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true, Composition: config.MCPCompositionConfig{Servers: []string{"weather"}, DiscoveryTimeoutSeconds: 5, PageSize: 10}}
	s.base.MCPExecution = c.MCPExecution
	var team store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Weather"}`).Body.Bytes(), &team)
	w := write("POST", "/api/admin/keys", `{"alias":"kweather","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"]}`)
	var k struct{ Secret string }
	json.Unmarshal(w.Body.Bytes(), &k)
	if got := write("POST", "/api/v1/admin/mcp/managed-servers", `{"id":"weather","name":"Weather","endpoint_url":"`+mcp.URL+`","auth":"none"}`); got.Code != 201 {
		t.Fatal(got.Code, got.Body)
	}
	var snap struct {
		SnapshotID int64 `json:"snapshot_id"`
	}
	json.Unmarshal(write("POST", "/api/v1/admin/mcp/managed-servers/weather/test", "").Body.Bytes(), &snap)
	if got := write("POST", "/api/v1/admin/mcp/managed-servers/weather/approve", `{"snapshot_id":`+jsonInt(snap.SnapshotID)+`,"version":0,"tools":[{"name":"lookup","allowed_team_ids":["`+team.ID+`"]}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	ctx := context.Background()
	list := func() map[string]any {
		t.Helper()
		init := rpcCall(s, ctx, "POST", "/v1/mcp", k.Secret, "", composedInit)
		session := init.Header().Get("Mcp-Session-Id")
		if init.Code != 200 || session == "" {
			t.Fatal(init.Code, init.Body.String())
		}
		reply := decodeRPC(t, rpcCall(s, ctx, "POST", "/v1/mcp", k.Secret, session, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`))
		if reply.Error != nil {
			t.Fatal(reply.Error)
		}
		var result struct {
			Tools []struct {
				Name string         `json:"name"`
				Meta map[string]any `json:"_meta"`
			} `json:"tools"`
		}
		json.Unmarshal(reply.Result, &result)
		for _, tool := range result.Tools {
			if tool.Name == "weather__lookup" {
				return tool.Meta
			}
		}
		t.Fatalf("composed tool missing: %s", reply.Result)
		return nil
	}
	if meta := list(); meta["m7gtw/snapshot_id"] != nil {
		t.Fatal("snapshot named with the flag off", meta)
	}
	for _, cfg := range []*config.Config{s.base, s.config.Load()} {
		cfg.Features["mcp_composition_snapshot"] = true
	}
	meta := list()
	if got, _ := meta["m7gtw/snapshot_id"].(float64); int64(got) != snap.SnapshotID || meta["m7gtw/server"] != "weather" {
		t.Fatalf("snapshot meta %v, want %d", meta, snap.SnapshotID)
	}
}
