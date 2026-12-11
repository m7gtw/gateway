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

// A boot grant with argument conditions lets a call through only when the
// named argument is inside the list; the refusal is its own code, names the
// argument and never the value, and nothing reaches the server.
func TestMCPArgumentConditionsOnABootGrant(t *testing.T) {
	s, calls, logs := mcpExecutionFixture(t)
	c := s.config.Load()
	c.Features["mcp_argument_conditions"] = true
	grant := &c.MCPExecution.Servers[0].Tools[0]
	grant.Arguments = []config.MCPArgumentCondition{{Name: "city", AllowedValues: []string{"Lisbon", "Porto"}}}
	if err := c.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	call := func(arguments string) *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":`+arguments+`}`)
	}
	if got := call(`{"city":"Lisbon"}`); got.Code != 200 || !strings.Contains(got.Body.String(), "synthetic-private-tool-result") {
		t.Fatal(got.Code, got.Body.String())
	}
	before := calls.Load()
	for _, arguments := range []string{`{"city":"private-denied-city"}`, `{}`, `{"city":["Lisbon"]}`, `{"city":"Lisbon","city":"private-denied-city"}`, `{"city":"private-denied-city","city":"Lisbon"}`} {
		got := call(arguments)
		var p struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		json.Unmarshal(got.Body.Bytes(), &p)
		if got.Code != 403 || p.Error.Code != "mcp_argument_denied" || !strings.Contains(p.Error.Message, `"city"`) || strings.Contains(got.Body.String(), "private-denied-city") {
			t.Fatalf("%s: %d %s", arguments, got.Code, got.Body.String())
		}
	}
	if calls.Load() != before {
		t.Fatal("a refused call reached the server", calls.Load()-before)
	}
	if strings.Contains(logs.String(), "private-denied-city") {
		t.Fatal("the refused value was logged")
	}
	// Listing is not a call: the tool stays listed.
	if got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"name":"lookup"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	// A numeric ceiling on another grant of the same shape.
	grant.Arguments = []config.MCPArgumentCondition{{Name: "city", AllowedValues: []string{"Lisbon"}}, {Name: "days", Max: new(float64)}}
	*grant.Arguments[1].Max = 7
	if got := call(`{"city":"Lisbon","days":8}`); got.Code != 403 || !strings.Contains(got.Body.String(), `\"days\"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	// With the flag off a configuration that carries conditions does not
	// load, so a condition is never silently ignored.
	c.Features["mcp_argument_conditions"] = false
	if err := c.ValidateMCPExecution(); err == nil || !strings.Contains(err.Error(), "mcp_argument_conditions") {
		t.Fatal("conditions accepted with the flag off", err)
	}
	// Through the MCP ingress the refusal is a refusal before sending,
	// with the code in the error data.
	capture := newMCPCapture()
	capture.status = 403
	capture.body.WriteString(`{"error":{"code":"mcp_argument_denied","message":"refused"}}`)
	if got := mcpInnerError(capture, true); got.Code != rpcRefused || got.Data["code"] != "mcp_argument_denied" {
		t.Fatalf("%+v", got)
	}
}

// A console approval stores the conditions with the grant; they are
// enforced, listed with the server and kept in the grant revision; they
// are refused, not dropped, while the flag is off, and turning the flag off
// afterwards lifts none.
func TestMCPArgumentConditionsOnAManagedGrantPostgres(t *testing.T) {
	var variant atomic.Int32
	mcp := fakeMutableMCP(t, &variant)
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_connect", "mcp_discovery_history"} {
		c.Features[flag] = true
	}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true}
	var team store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Weather"}`).Body.Bytes(), &team)
	var key struct{ Secret string }
	json.Unmarshal(write("POST", "/api/admin/keys", `{"alias":"kc","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"]}`).Body.Bytes(), &key)
	if got := write("POST", "/api/v1/admin/mcp/managed-servers", `{"id":"weather","name":"Weather","endpoint_url":"`+mcp.URL+`","auth":"none"}`); got.Code != 201 {
		t.Fatal(got.Code, got.Body)
	}
	var tested struct {
		SnapshotID int64 `json:"snapshot_id"`
	}
	json.Unmarshal(write("POST", "/api/v1/admin/mcp/managed-servers/weather/test", "").Body.Bytes(), &tested)
	server := func() store.MCPManagedServer {
		var m struct {
			Data []store.MCPManagedServer `json:"data"`
		}
		json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/managed-servers", admin).Body.Bytes(), &m)
		return m.Data[0]
	}
	approve := func(arguments string) *httptest.ResponseRecorder {
		m := server()
		base := ""
		if m.ApprovedSnapshot != nil {
			base = `,"base_snapshot_id":` + jsonInt(*m.ApprovedSnapshot)
		}
		return write("POST", "/api/v1/admin/mcp/managed-servers/weather/approve", `{"snapshot_id":`+jsonInt(tested.SnapshotID)+`,"version":`+jsonInt(m.Version)+base+`,"tools":[{"name":"lookup","allowed_team_ids":["`+team.ID+`"]`+arguments+`}]}`)
	}
	conditions := `,"arguments":[{"name":"city","allowed_values":["Lisbon"]}]`
	if got := approve(conditions); got.Code != 404 || !strings.Contains(got.Body.String(), "mcp_argument_conditions") {
		t.Fatal("conditions accepted with the flag off", got.Code, got.Body)
	}
	if server().Status == "active" {
		t.Fatal("the refused approval approved the server")
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["mcp_argument_conditions"] = true })
	for _, bad := range []string{
		`,"arguments":[{"name":"city"}]`,
		`,"arguments":[{"name":"city","allowed_values":["a"],"max":1}]`,
		`,"arguments":[{"name":"city","allowed_values":["a"]},{"name":"city","max":1}]`,
	} {
		if got := approve(bad); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_mcp_argument_condition") {
			t.Fatal(bad, got.Code, got.Body)
		}
	}
	if got := approve(conditions); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	m := server()
	if len(m.Approvals) != 1 || len(m.Approvals[0].Arguments) != 1 || m.Approvals[0].Arguments[0].Name != "city" || m.Approvals[0].Arguments[0].AllowedValues[0] != "Lisbon" {
		t.Fatalf("%+v", m.Approvals)
	}
	call := func(city string) *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "POST", "/v1/mcp/servers/weather/tools/call", key.Secret, `{"name":"lookup","arguments":{"city":"`+city+`"}}`)
	}
	if got := call("Lisbon"); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	if got := call("Madrid"); got.Code != 403 || !strings.Contains(got.Body.String(), "mcp_argument_denied") {
		t.Fatal(got.Code, got.Body)
	}
	// The grant revision keeps the conditions the reviewer approved.
	var revisions struct {
		Data []store.MCPGrantRevision `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/managed-servers/weather/grant-revisions", admin).Body.Bytes(), &revisions)
	if len(revisions.Data) != 1 || len(revisions.Data[0].Approvals) != 1 || len(revisions.Data[0].Approvals[0].Arguments) != 1 {
		t.Fatalf("%+v", revisions.Data)
	}
	// Turning the flag off stops new conditions and lifts none.
	editLiveConfig(s, func(c *config.Config) { c.Features["mcp_argument_conditions"] = false })
	if got := call("Madrid"); got.Code != 403 {
		t.Fatal("turning the flag off lifted a condition", got.Code, got.Body)
	}
	if got := call("Lisbon"); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	// An approval without conditions is the reviewer's explicit choice.
	if got := approve(""); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	if got := call("Madrid"); got.Code != 200 {
		t.Fatal("an approval without conditions still refused", got.Code, got.Body)
	}
}
