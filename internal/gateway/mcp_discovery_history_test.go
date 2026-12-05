package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestMCPDiscoveryHistoryReviewBeforeGrantChangePostgres(t *testing.T) {
	var variant atomic.Int32
	mcp := fakeMutableMCP(t, &variant)
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_connect"} {
		c.Features[flag] = true
	}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true}
	var team store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Weather"}`).Body.Bytes(), &team)
	k := write("POST", "/api/admin/keys", `{"alias":"kh","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"]}`)
	var key struct{ Secret string }
	json.Unmarshal(k.Body.Bytes(), &key)
	if got := write("POST", "/api/v1/admin/mcp/managed-servers", `{"id":"weather","name":"Weather","endpoint_url":"`+mcp.URL+`","auth":"none"}`); got.Code != 201 {
		t.Fatal(got.Code, got.Body)
	}
	if got := adminGet(s, "/api/v1/admin/mcp/managed-servers/weather/snapshots", admin); got.Code != 404 {
		t.Fatal("history with the flag off", got.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["mcp_discovery_history"] = true })
	var first struct {
		SnapshotID int64 `json:"snapshot_id"`
	}
	json.Unmarshal(write("POST", "/api/v1/admin/mcp/managed-servers/weather/test", "").Body.Bytes(), &first)
	server := func() store.MCPManagedServer {
		var m struct {
			Data []store.MCPManagedServer `json:"data"`
		}
		json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/managed-servers", admin).Body.Bytes(), &m)
		return m.Data[0]
	}
	approve := func(snapshot int64, base string) *httptest.ResponseRecorder {
		m := server()
		return write("POST", "/api/v1/admin/mcp/managed-servers/weather/approve", `{"snapshot_id":`+jsonInt(snapshot)+`,"version":`+jsonInt(m.Version)+base+`,"tools":[{"name":"lookup","allowed_team_ids":["`+team.ID+`"]}]}`)
	}
	// A first approval has nothing to compare against.
	if got := approve(first.SnapshotID, ""); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	// Drift records a child snapshot and quarantines the tool.
	variant.Store(1)
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/weather/tools/call", key.Secret, `{"name":"lookup","arguments":{"city":"x"}}`); got.Code != 409 {
		t.Fatal(got.Code, got.Body)
	}
	var history struct {
		Data []store.MCPSnapshotSummary `json:"data"`
	}
	hist := adminGet(s, "/api/v1/admin/mcp/managed-servers/weather/snapshots", admin)
	json.Unmarshal(hist.Body.Bytes(), &history)
	if len(history.Data) != 2 || history.Data[0].Source != "drift" || history.Data[0].ParentID == nil || *history.Data[0].ParentID != first.SnapshotID || history.Data[1].Source != "test" || !history.Data[1].Approved || history.Data[1].RequestID == "" || history.Data[0].Tools != 2 || history.Data[0].Unsupported != 1 {
		t.Fatalf("%+v", history.Data)
	}
	drifted := history.Data[0].ID
	var diff struct {
		From     int64                     `json:"from"`
		To       int64                     `json:"to"`
		Changes  []store.MCPSnapshotChange `json:"changes"`
		Affected []string                  `json:"affected_approvals"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/managed-servers/weather/snapshots/diff", admin).Body.Bytes(), &diff)
	if diff.From != first.SnapshotID || diff.To != drifted || len(diff.Changes) != 1 || diff.Changes[0].Name != "lookup" || diff.Changes[0].Change != "schema_changed" || len(diff.Affected) != 1 {
		t.Fatalf("%+v", diff)
	}
	if got := adminGet(s, "/api/v1/admin/mcp/managed-servers/weather/snapshots/diff?from=999999", admin); got.Code != 404 {
		t.Fatal("foreign snapshot diffed", got.Code)
	}
	for _, q := range []string{"from=0", "to=abc", "from=-1"} {
		if got := adminGet(s, "/api/v1/admin/mcp/managed-servers/weather/snapshots/diff?"+q, admin); got.Code != 400 {
			t.Fatal(q, got.Code)
		}
	}
	// A grant change needs the explicit review of that diff.
	if got := approve(drifted, ""); got.Code != 409 || !strings.Contains(got.Body.String(), "mcp_review_required") {
		t.Fatal("re-approval without review", got.Code, got.Body)
	}
	if got := approve(drifted, `,"base_snapshot_id":`+jsonInt(drifted)); got.Code != 409 {
		t.Fatal("wrong base accepted", got.Code)
	}
	if got := approve(drifted, `,"base_snapshot_id":`+jsonInt(first.SnapshotID)); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/weather/tools/call", key.Secret, `{"name":"lookup","arguments":{"city":"x"}}`); got.Code != 200 {
		t.Fatal("re-approved tool", got.Code)
	}
	var revisions struct {
		Data []store.MCPGrantRevision `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/managed-servers/weather/grant-revisions", admin).Body.Bytes(), &revisions)
	r := revisions.Data
	if len(r) != 2 || r[0].Revision != 2 || r[0].BaseSnapshotID == nil || *r[0].BaseSnapshotID != first.SnapshotID || r[0].SnapshotID == nil || *r[0].SnapshotID != drifted || r[0].Reason != "approve" || r[0].ServerCreatedAt == nil || len(r[0].Previous) != 1 || r[0].Previous[0].SchemaSHA256 == r[0].Approvals[0].SchemaSHA256 || r[1].Revision != 1 || len(r[1].Previous) != 0 || r[0].Actor == "" {
		t.Fatalf("%+v", r)
	}
	// History outlives the server.
	m := server()
	write("POST", "/api/v1/admin/mcp/managed-servers/weather/disable", `{"version":`+jsonInt(m.Version)+`}`)
	m = server()
	if got := write("DELETE", "/api/v1/admin/mcp/managed-servers/weather", `{"version":`+jsonInt(m.Version)+`}`); got.Code != 204 {
		t.Fatal(got.Code)
	}
	// The deletion closes the history with a tombstone of the dropped grants.
	if got := adminGet(s, "/api/v1/admin/mcp/managed-servers/weather/grant-revisions", admin); got.Code != 200 || !strings.Contains(got.Body.String(), `"revision":3,"reason":"delete"`) || !strings.Contains(got.Body.String(), `"revision":2`) {
		t.Fatal("grant history lost", got.Code, got.Body.String())
	}
	// With the flag off a base is ignored, as before the feature.
	editLiveConfig(s, func(c *config.Config) { c.Features["mcp_discovery_history"] = false })
	if got := write("POST", "/api/v1/admin/mcp/managed-servers", `{"id":"weather","name":"Weather","endpoint_url":"`+mcp.URL+`","auth":"none"}`); got.Code != 201 {
		t.Fatal(got.Code)
	}
	var again struct {
		SnapshotID int64 `json:"snapshot_id"`
	}
	json.Unmarshal(write("POST", "/api/v1/admin/mcp/managed-servers/weather/test", "").Body.Bytes(), &again)
	if got := approve(again.SnapshotID, `,"base_snapshot_id":12345`); got.Code != 200 {
		t.Fatal("flag off honored a base", got.Code, got.Body)
	}
	for _, route := range []string{"GET /api/admin/mcp/managed-servers/{id}/snapshots", "GET /api/admin/mcp/managed-servers/{id}/snapshots/diff", "GET /api/admin/mcp/managed-servers/{id}/grant-revisions"} {
		if controlRoutePermissions[route] != "mcp_connect:read" {
			t.Fatal(route)
		}
	}
	if consolePermissions("team_admin")["mcp_connect:read"] {
		t.Fatal("team admin reads the review queue")
	}
}

func TestMCPSnapshotDiffClassifiesChanges(t *testing.T) {
	before := []store.MCPSnapshotTool{{Name: "a", SchemaSHA256: "1"}, {Name: "b", SchemaSHA256: "2"}, {Name: "c", SchemaSHA256: "3", Description: "x"}, {Name: "d", SchemaSHA256: "4"}, {Name: "e", SchemaSHA256: "5"}}
	after := []store.MCPSnapshotTool{{Name: "a", SchemaSHA256: "1"}, {Name: "b", SchemaSHA256: "9"}, {Name: "c", SchemaSHA256: "3", Description: "y"}, {Name: "d", SchemaSHA256: "4", Unsupported: true}, {Name: "f", SchemaSHA256: "6"}}
	changes, unchanged := store.DiffMCPSnapshots(before, after)
	got := map[string]string{}
	for _, c := range changes {
		got[c.Name] = c.Change
	}
	want := map[string]string{"b": "schema_changed", "c": "description_changed", "d": "support_changed", "e": "removed", "f": "added"}
	if unchanged != 1 || len(got) != len(want) {
		t.Fatal(got, unchanged)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatal(k, got[k])
		}
	}
}
