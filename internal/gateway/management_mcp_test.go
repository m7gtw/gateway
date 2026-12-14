package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// mgmtWorld is a gateway with two organizations, a team in each, console
// users of several roles and keys bound to them, for the management MCP.
type mgmtWorld struct {
	s                      *Server
	db                     *store.Store
	admin, csrf            string
	acme, globex           string
	acmeTeam, globexTeam   string
	users, cookies, keys   map[string]string
	keyIDs                 map[string]string
	unowned                string
	acmeTeamName, globexTN string
}

const mgmtPath = "/v1/mcp/servers/m7gtw/mcp"

func mgmtFixture(t *testing.T) *mgmtWorld {
	t.Helper()
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	m := &mgmtWorld{s: s, db: db, admin: admin, csrf: strings.Split(admin, ".")[1], users: map[string]string{}, cookies: map[string]string{}, keys: map[string]string{}, keyIDs: map[string]string{}}
	editLiveConfig(s, func(c *config.Config) {
		for _, flag := range []string{"organizations", "organization_management", "organization_admins", "granular_rbac", "identity_ownership", "mcp_registry", "mcp_execution", "mcp_ingress", "mcp_composition", "mcp_execution_audit"} {
			c.Features[flag] = true
		}
		c.MCPExecution.ProtocolVersion = config.MCPProtocolLegacy
	})
	request := func(method, path, body string) []byte {
		got := adminProviderRequest(s, method, path, admin, m.csrf, body)
		if got.Code != 201 && got.Code != 200 {
			t.Fatal(method, path, got.Code, got.Body.String())
		}
		return got.Body.Bytes()
	}
	org := func(name string) string {
		var o store.Organization
		json.Unmarshal(request("POST", "/api/admin/organizations", `{"name":"`+name+`"}`), &o)
		return o.ID
	}
	team := func(name, orgID string) string {
		var tm store.Team
		json.Unmarshal(request("POST", "/api/admin/teams", `{"name":"`+name+`","organization_id":"`+orgID+`"}`), &tm)
		return tm.ID
	}
	m.acme, m.globex = org("Acme"), org("Globex")
	m.acmeTeamName, m.globexTN = "Acme platform", "Globex platform"
	m.acmeTeam, m.globexTeam = team(m.acmeTeamName, m.acme), team(m.globexTN, m.globex)
	user := func(label, body string) {
		var v struct {
			User   struct{ ID string } `json:"user"`
			Secret string              `json:"secret"`
		}
		json.Unmarshal(request("POST", "/api/admin/users", body), &v)
		login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+v.Secret+`"}`)
		if login.Code != 200 {
			t.Fatal("login", label, login.Code, login.Body.String())
		}
		m.users[label], m.cookies[label] = v.User.ID, login.Result().Cookies()[0].String()
	}
	user("acme_viewer", `{"name":"Acme viewer","role":"team_viewer","team_ids":["`+m.acmeTeam+`"],"organization_id":"`+m.acme+`"}`)
	user("acme_admin", `{"name":"Acme team admin","role":"team_admin","team_ids":["`+m.acmeTeam+`"],"organization_id":"`+m.acme+`"}`)
	user("globex_viewer", `{"name":"Globex viewer","role":"team_viewer","team_ids":["`+m.globexTeam+`"],"organization_id":"`+m.globex+`"}`)
	user("admin", `{"name":"Global admin","role":"admin"}`)
	key := func(label, team, owner string) {
		scopes := `["mcp:read","mcp:execute","mcp:management"]`
		if owner == "" || strings.HasSuffix(label, "_plain") {
			scopes = `["mcp:read","mcp:execute"]`
		}
		body := `{"alias":"k-` + label + `","kind":"service_account","principal":"agent-` + label + `","team":"` + team + `","allowed_models":["public"],"scopes":` + scopes
		if owner != "" {
			body += `,"owner":{"kind":"user","id":"` + owner + `"}`
		}
		var k struct {
			Key    struct{ ID string } `json:"key"`
			Secret string              `json:"secret"`
		}
		json.Unmarshal(request("POST", "/api/admin/keys", body+`}`), &k)
		if k.Secret == "" || k.Key.ID == "" {
			t.Fatal("key", label)
		}
		m.keys[label], m.keyIDs[label] = k.Secret, k.Key.ID
	}
	key("acme_viewer", m.acmeTeam, m.users["acme_viewer"])
	key("acme_admin", m.acmeTeam, m.users["acme_admin"])
	key("globex_viewer", m.globexTeam, m.users["globex_viewer"])
	key("admin", m.acmeTeam, m.users["admin"])
	key("unowned", m.acmeTeam, "")
	key("acme_viewer_plain", m.acmeTeam, m.users["acme_viewer"])
	m.unowned = m.keys["unowned"]
	return m
}

func (m *mgmtWorld) on(t *testing.T, change func(*config.Config)) {
	t.Helper()
	editLiveConfig(m.s, func(c *config.Config) {
		c.Features["management_mcp"] = true
		if change != nil {
			change(c)
		}
	})
}

// session opens a 2025-11-25 session of a key on path; it returns the
// session and the initialize answer.
func (m *mgmtWorld) session(t *testing.T, path, token string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	w := rpcCall(m.s, context.Background(), "POST", path, token, "", initializeBody)
	return w.Header().Get("Mcp-Session-Id"), w
}

func (m *mgmtWorld) rpc(t *testing.T, path, token, session, method, params string) rpcReply {
	t.Helper()
	return decodeRPC(t, rpcCall(m.s, context.Background(), "POST", path, token, session, `{"jsonrpc":"2.0","id":7,"method":"`+method+`","params":`+params+`}`))
}

// tools lists the tools of the gateway's own server for a key.
func (m *mgmtWorld) tools(t *testing.T, token string) []string {
	t.Helper()
	session, w := m.session(t, mgmtPath, token)
	if w.Code != 200 {
		t.Fatalf("initialize: %d %s", w.Code, w.Body.String())
	}
	reply := m.rpc(t, mgmtPath, token, session, "tools/list", `{}`)
	if reply.Error != nil {
		t.Fatal(reply.Error)
	}
	var result struct {
		Tools []struct {
			Name        string         `json:"name"`
			Annotations map[string]any `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, tool := range result.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

type toolAnswer struct {
	Text       string
	Structured map[string]any
	IsError    bool
	Err        *rpcError
}

// call runs one tool of the gateway's own server in a fresh session.
func (m *mgmtWorld) call(t *testing.T, token, name, args string) toolAnswer {
	t.Helper()
	session, w := m.session(t, mgmtPath, token)
	if w.Code != 200 {
		t.Fatalf("initialize: %d %s", w.Code, w.Body.String())
	}
	reply := m.rpc(t, mgmtPath, token, session, "tools/call", `{"name":"`+name+`","arguments":`+args+`}`)
	if reply.Error != nil {
		return toolAnswer{Err: reply.Error}
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Structured map[string]any `json:"structuredContent"`
		IsError    bool           `json:"isError"`
	}
	if err := json.Unmarshal(reply.Result, &result); err != nil || len(result.Content) != 1 {
		t.Fatalf("%s: %s %v", name, reply.Result, err)
	}
	return toolAnswer{Text: result.Content[0].Text, Structured: result.Structured, IsError: result.IsError}
}

// With the flag off, the reserved ID is a server like any unknown one: the
// same answer, nothing listed on the composed endpoint, and no settings or
// proposal route.
func TestManagementMCPFlagOffPostgres(t *testing.T) {
	m := mgmtFixture(t)
	editLiveConfig(m.s, func(c *config.Config) { c.MCPExecution.Composition.Servers = []string{config.GatewayMCPServerID} })
	_, own := m.session(t, mgmtPath, m.keys["admin"])
	_, unknown := m.session(t, "/v1/mcp/servers/nothing-here/mcp", m.keys["admin"])
	if own.Code != 404 || own.Code != unknown.Code || own.Body.String() != unknown.Body.String() {
		t.Fatalf("the reserved ID with the flag off: %d %s, an unknown server: %d %s", own.Code, own.Body.String(), unknown.Code, unknown.Body.String())
	}
	if _, composed := m.session(t, "/v1/mcp", m.keys["admin"]); composed.Code != 404 {
		t.Fatalf("the composed endpoint over the reserved ID alone: %d %s", composed.Code, composed.Body.String())
	}
	for _, path := range []string{"/api/v1/admin/management-mcp/settings", "/api/v1/admin/management-mcp/proposals"} {
		if got := adminProviderRequest(m.s, "GET", path, m.cookies["admin"], "", ""); got.Code != 404 {
			t.Fatalf("%s with the flag off: %d %s", path, got.Code, got.Body.String())
		}
	}
}

// A key bound to no console user finds no server at the reserved ID, and
// the composed endpoint lists nothing of it.
func TestManagementMCPKeyWithoutUserPostgres(t *testing.T) {
	m := mgmtFixture(t)
	m.on(t, nil)
	_, own := m.session(t, mgmtPath, m.unowned)
	_, unknown := m.session(t, "/v1/mcp/servers/nothing-here/mcp", m.unowned)
	if own.Code != 404 || own.Body.String() != unknown.Body.String() {
		t.Fatalf("an unowned key: %d %s", own.Code, own.Body.String())
	}
	if names := m.tools(t, m.keys["admin"]); len(names) == 0 {
		t.Fatal("an owned key of the same team got no tools")
	}
}

func listed(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// managementRoutes is the admin route each read tool wraps, as the console
// calls it.
var managementRoutes = map[string]string{
	"whoami": "/api/v1/admin/session", "list_models": "/api/v1/admin/config", "list_providers": "/api/v1/admin/config", "list_feature_flags": "/api/v1/admin/config",
	"list_keys": "/api/v1/admin/keys", "list_teams": "/api/v1/admin/teams", "usage_report": "/api/v1/admin/analytics", "usage_query": "/api/v1/admin/analytics/query?metrics=requests",
	"search_request_logs": "/api/v1/admin/logs", "get_request": "/api/v1/admin/requests/req-not-recorded", "list_mcp_servers": "/api/v1/admin/mcp/catalog",
	"list_guardrails": "/api/v1/admin/guardrails", "provider_health": "/api/v1/admin/routing-status",
}

// Each read tool is listed exactly where its admin route lets the key's
// user through, as the route itself answers that user's console session; a
// call reads what the route reads for that user, so an organization's
// viewer never gets another organization's teams or keys.
func TestManagementMCPToolsFollowTheRoutesPostgres(t *testing.T) {
	m := mgmtFixture(t)
	m.on(t, func(c *config.Config) { c.Features["mcp_catalog"], c.Features["guardrails"] = true, true })
	if len(managementRoutes)+6 != len(config.ManagementMCPToolNames()) {
		t.Fatal("a management tool has no route in this test")
	}
	for _, label := range []string{"acme_viewer", "acme_admin", "globex_viewer", "admin"} {
		names := m.tools(t, m.keys[label])
		for name, route := range managementRoutes {
			got := adminProviderRequest(m.s, "GET", route, m.cookies[label], "", "")
			through := got.Code != 403 && !(got.Code == 404 && strings.Contains(got.Body.String(), "feature_disabled"))
			if listed(names, name) != through {
				t.Fatalf("%s: %s listed %v, its route answered %d %s", label, name, listed(names, name), got.Code, got.Body.String())
			}
		}
		for _, name := range names {
			if strings.HasPrefix(name, "propose_") {
				t.Fatalf("%s: %s offered with management_mcp.writes off", label, name)
			}
		}
	}
	teams := func(label string) string { return m.call(t, m.keys[label], "list_teams", `{}`).Text }
	if got := teams("acme_viewer"); !strings.Contains(got, m.acmeTeamName) || strings.Contains(got, m.globexTN) || strings.Contains(got, m.globexTeam) {
		t.Fatalf("an Acme viewer's teams: %s", got)
	}
	if got := teams("globex_viewer"); !strings.Contains(got, m.globexTN) || strings.Contains(got, m.acmeTeamName) || strings.Contains(got, m.acmeTeam) {
		t.Fatalf("a Globex viewer's teams: %s", got)
	}
	if got := teams("admin"); !strings.Contains(got, m.acmeTeamName) || !strings.Contains(got, m.globexTN) {
		t.Fatalf("a global admin's teams: %s", got)
	}
	keys := m.call(t, m.keys["acme_viewer"], "list_keys", `{}`)
	if keys.IsError || !strings.Contains(keys.Text, m.keyIDs["acme_admin"]) || strings.Contains(keys.Text, m.keyIDs["globex_viewer"]) {
		t.Fatalf("an Acme viewer's keys: %s", keys.Text)
	}
	if who := m.call(t, m.keys["acme_viewer"], "whoami", `{}`); !strings.Contains(who.Text, `"team_viewer"`) || who.IsError {
		t.Fatalf("whoami: %s", who.Text)
	}
	// A tool a user's role may not run is not callable either: the grant is
	// the listing.
	if denied := m.call(t, m.keys["acme_viewer"], "list_feature_flags", `{}`); !listed(m.tools(t, m.keys["acme_viewer"]), "list_feature_flags") && denied.Err == nil {
		t.Fatal("an unlisted tool was called")
	}
	// The allowlist narrows what is offered, never what a route allows.
	editLiveConfig(m.s, func(c *config.Config) { c.ManagementMCP.Tools = []string{"whoami", "list_teams"} })
	if names := m.tools(t, m.keys["admin"]); strings.Join(names, ",") != "list_teams,whoami" {
		t.Fatalf("tools under an allowlist: %v", names)
	}
	editLiveConfig(m.s, func(c *config.Config) { c.ManagementMCP.Tools = []string{} })
	if _, w := m.session(t, mgmtPath, m.keys["admin"]); w.Code != 404 {
		t.Fatalf("an empty allowlist: %d %s", w.Code, w.Body.String())
	}
}

// No result carries a secret: provider headers and credentials are
// withheld, and no key's value is ever listed.
func TestManagementMCPRedactsSecretsPostgres(t *testing.T) {
	m := mgmtFixture(t)
	secret := "hdr" + strings.Repeat("q", 24) + "tail"
	m.on(t, func(c *config.Config) {
		for i := range c.Providers {
			c.Providers[i].Headers = map[string]string{"X-Tenant-Credential": secret}
		}
	})
	for _, tool := range []string{"list_providers", "list_models", "list_keys", "whoami", "list_teams"} {
		got := m.call(t, m.keys["admin"], tool, `{}`)
		if got.Err != nil || got.IsError {
			t.Fatalf("%s: %+v %s", tool, got.Err, got.Text)
		}
		if strings.Contains(got.Text, secret) {
			t.Fatalf("%s returned a provider header value", tool)
		}
		for label, value := range m.keys {
			if strings.Contains(got.Text, value) {
				t.Fatalf("%s returned the value of key %s", tool, label)
			}
		}
	}
}

func (m *mgmtWorld) settings(t *testing.T) (int64, map[string]any) {
	t.Helper()
	got := adminProviderRequest(m.s, "GET", "/api/v1/admin/management-mcp/settings", m.cookies["admin"], "", "")
	var out struct {
		Version int64          `json:"version"`
		Policy  map[string]any `json:"management_mcp"`
		Sources map[string]any `json:"sources"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	return out.Version, map[string]any{"policy": out.Policy, "sources": out.Sources}
}

func (m *mgmtWorld) putPolicy(t *testing.T, writes string, ttl int) int {
	t.Helper()
	version, _ := m.settings(t)
	body := `{"version":` + jsonNumber(version) + `,"management_mcp":{"tools":["read","propose"],"writes":"` + writes + `","max_result_bytes":65536,"calls_per_minute":60,"proposal_ttl_seconds":` + jsonNumber(int64(ttl)) + `}}`
	csrf := cookieCSRF(m.cookies["admin"])
	return adminProviderRequest(m.s, "PUT", "/api/v1/admin/management-mcp/settings", m.cookies["admin"], csrf, body).Code
}

func (m *mgmtWorld) decide(label, id, verb string) *httptest.ResponseRecorder {
	return adminProviderRequest(m.s, "POST", "/api/v1/admin/management-mcp/proposals/"+id+"/"+verb, m.cookies[label], cookieCSRF(m.cookies[label]), ``)
}

// The settings are a runtime policy: the YAML base, a console override
// with each value's source, refused out of bounds, recorded once when
// written twice, and reverted.
func TestManagementMCPSettingsAtRunTimePostgres(t *testing.T) {
	m := mgmtFixture(t)
	m.on(t, nil)
	_, before := m.settings(t)
	if sources := before["sources"].(map[string]any); sources["writes"] != "default" || before["policy"].(map[string]any)["writes"] != "off" {
		t.Fatalf("defaults: %+v", before)
	}
	csrf := cookieCSRF(m.cookies["admin"])
	version, _ := m.settings(t)
	for name, body := range map[string]string{
		"a partial policy": `{"version":` + jsonNumber(version) + `,"management_mcp":{"writes":"propose"}}`,
		"an unknown write": `{"version":` + jsonNumber(version) + `,"management_mcp":{"tools":["read"],"writes":"always","max_result_bytes":65536,"calls_per_minute":60,"proposal_ttl_seconds":900}}`,
		"an unknown tool":  `{"version":` + jsonNumber(version) + `,"management_mcp":{"tools":["read","drop_database"],"writes":"off","max_result_bytes":65536,"calls_per_minute":60,"proposal_ttl_seconds":900}}`,
		"a huge result":    `{"version":` + jsonNumber(version) + `,"management_mcp":{"tools":["read"],"writes":"off","max_result_bytes":99999999,"calls_per_minute":60,"proposal_ttl_seconds":900}}`,
	} {
		if got := adminProviderRequest(m.s, "PUT", "/api/v1/admin/management-mcp/settings", m.cookies["admin"], csrf, body); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_management_mcp_settings") {
			t.Fatalf("%s: %d %s", name, got.Code, got.Body.String())
		}
	}
	// A viewer reads the settings and cannot write them.
	if got := adminProviderRequest(m.s, "PUT", "/api/v1/admin/management-mcp/settings", m.cookies["acme_viewer"], cookieCSRF(m.cookies["acme_viewer"]), `{"version":1}`); got.Code != 403 {
		t.Fatalf("a viewer's write: %d", got.Code)
	}
	if code := m.putPolicy(t, "propose", 600); code != 204 {
		t.Fatalf("put: %d", code)
	}
	after, now := m.settings(t)
	if now["sources"].(map[string]any)["writes"] != "console" || now["policy"].(map[string]any)["writes"] != "propose" {
		t.Fatalf("after the override: %+v", now)
	}
	// The same policy again changes nothing: no version, no audit row.
	if code := m.putPolicy(t, "propose", 600); code != 204 {
		t.Fatalf("put again: %d", code)
	}
	if again, _ := m.settings(t); again != after {
		t.Fatalf("an identical write moved the version %d -> %d", after, again)
	}
	db := testDB(t)
	var sets int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='management_mcp.set'`).Scan(&sets); err != nil || sets != 1 {
		t.Fatalf("set audit rows: %d %v", sets, err)
	}
	if !listed(m.tools(t, m.keys["acme_admin"]), "propose_revoke_key") {
		t.Fatal("writes: propose did not apply from the next request")
	}
	if got := adminProviderRequest(m.s, "DELETE", "/api/v1/admin/management-mcp/settings", m.cookies["admin"], csrf, `{"version":`+jsonNumber(after)+`}`); got.Code != 204 {
		t.Fatalf("revert: %d %s", got.Code, got.Body.String())
	}
	if listed(m.tools(t, m.keys["acme_admin"]), "propose_revoke_key") {
		t.Fatal("the revert did not apply")
	}
}

// A write is only a proposal: a retried call returns the proposal already
// waiting, nothing runs until the key's own user confirms it in the
// console, the confirmation runs it once with that user's permissions as
// they are then, and an expired or decided proposal stays undone.
func TestManagementMCPProposalsPostgres(t *testing.T) {
	m := mgmtFixture(t)
	m.on(t, nil)
	db := testDB(t)
	target := m.keyIDs["unowned"]
	if listed(m.tools(t, m.keys["acme_admin"]), "propose_revoke_key") {
		t.Fatal("a proposal tool with writes off")
	}
	if off := m.call(t, m.keys["acme_admin"], "propose_revoke_key", `{"key_id":"`+target+`"}`); off.Err == nil {
		t.Fatal("a proposal tool ran with writes off")
	}
	if code := m.putPolicy(t, "propose", 900); code != 204 {
		t.Fatal(code)
	}
	// A team viewer may manage its own keys (team member key actions) and
	// nothing else: no team, budget or membership change is offered.
	for _, name := range []string{"propose_create_team", "propose_set_budget", "propose_add_team_member", "propose_remove_team_member"} {
		if names := m.tools(t, m.keys["acme_viewer"]); listed(names, name) {
			t.Fatalf("a viewer was offered %s: %v", name, names)
		}
	}
	if names := m.tools(t, m.keys["acme_admin"]); !listed(names, "propose_create_team") && !listed(names, "propose_set_budget") && !listed(names, "propose_revoke_key") {
		t.Fatalf("a team administrator's writes: %v", names)
	}
	first := m.call(t, m.keys["acme_admin"], "propose_revoke_key", `{"key_id":"`+target+`"}`)
	second := m.call(t, m.keys["acme_admin"], "propose_revoke_key", `{"key_id":"`+target+`"}`)
	id, _ := first.Structured["proposal_id"].(string)
	if first.IsError || id == "" || second.Structured["proposal_id"] != id || second.Structured["reused"] != true || first.Structured["reused"] != false {
		t.Fatalf("a retried proposal: %s / %s", first.Text, second.Text)
	}
	var rows int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_ask_ai_proposals WHERE actor=$1`, m.users["acme_admin"]).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("proposals stored: %d %v", rows, err)
	}
	if managedKeyRevoked(t, db, target) {
		t.Fatal("the proposal ran before its confirmation")
	}
	if audit := auditRows(t, db, id); audit["management_mcp.key_revoke.propose"] == "" || !strings.HasPrefix(audit["management_mcp.key_revoke.propose"], m.users["acme_admin"]+" ") {
		t.Fatalf("the proposal's audit: %+v", audit)
	}
	// The user's pending changes list it; nobody else's does.
	pending := func(label string) int {
		got := adminProviderRequest(m.s, "GET", "/api/v1/admin/management-mcp/proposals", m.cookies[label], "", "")
		var out struct {
			Data []askProposalView `json:"data"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatal(label, got.Code, got.Body.String())
		}
		return len(out.Data)
	}
	if pending("acme_admin") != 1 || pending("acme_viewer") != 0 || pending("admin") != 0 {
		t.Fatal("pending changes are not the user's own")
	}
	// Another user, even an administrator, cannot decide it; nor can the
	// in-console assistant's routes.
	for _, label := range []string{"admin", "globex_viewer"} {
		if got := m.decide(label, id, "confirm"); got.Code != 404 {
			t.Fatalf("%s confirmed another user's proposal: %d %s", label, got.Code, got.Body.String())
		}
	}
	if got := adminProviderRequest(m.s, "POST", "/api/v1/admin/ask/proposals/"+id+"/confirm", m.cookies["acme_admin"], cookieCSRF(m.cookies["acme_admin"]), ``); got.Code != 404 {
		t.Fatalf("the assistant's route decided a management proposal: %d", got.Code)
	}
	if got := adminProviderRequest(m.s, "POST", "/api/v1/admin/management-mcp/proposals/"+id+"/confirm", m.cookies["acme_admin"], "wrong", ``); got.Code != 403 {
		t.Fatalf("a confirmation without CSRF: %d", got.Code)
	}
	confirmed := m.decide("acme_admin", id, "confirm")
	if confirmed.Code != 200 || !managedKeyRevoked(t, db, target) {
		t.Fatalf("confirm: %d %s", confirmed.Code, confirmed.Body.String())
	}
	audit := auditRows(t, db, id)
	if !strings.HasPrefix(audit["management_mcp.key_revoke.confirm"], m.users["acme_admin"]+" ") {
		t.Fatalf("the confirmation's audit: %+v", audit)
	}
	if again := m.decide("acme_admin", id, "confirm"); again.Code != 409 {
		t.Fatalf("a second confirmation: %d", again.Code)
	}
	// An expired proposal is refused and runs nothing.
	other := m.keyIDs["admin"]
	expired, _ := m.call(t, m.keys["acme_admin"], "propose_revoke_key", `{"key_id":"`+other+`"}`).Structured["proposal_id"].(string)
	if _, err := db.Exec(context.Background(), `UPDATE gateway_ask_ai_proposals SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 hour' WHERE id=$1`, expired); err != nil {
		t.Fatal(err)
	}
	if got := m.decide("acme_admin", expired, "confirm"); got.Code != 410 || managedKeyRevoked(t, db, other) {
		t.Fatalf("an expired proposal: %d", got.Code)
	}
	// The change runs with the confirmer's permissions when it is
	// confirmed: a user no longer allowed to revoke keys gets the route's
	// refusal, and the key stays.
	waiting, _ := m.call(t, m.keys["acme_admin"], "propose_revoke_key", `{"key_id":"`+other+`"}`).Structured["proposal_id"].(string)
	var version int64
	if err := db.QueryRow(context.Background(), `SELECT version FROM gateway_console_users WHERE id=$1`, m.users["acme_admin"]).Scan(&version); err != nil {
		t.Fatal(err)
	}
	demote := adminProviderRequest(m.s, "PUT", "/api/v1/admin/users/"+m.users["acme_admin"], m.admin, m.csrf, `{"version":`+jsonNumber(version)+`,"name":"Acme team admin","role":"team_viewer","team_ids":["`+m.acmeTeam+`"]}`)
	if demote.Code != 200 {
		t.Fatal("demote", demote.Code, demote.Body.String())
	}
	got := m.decide("acme_admin", waiting, "confirm")
	state, result, err := m.db.AskProposalState(context.Background(), waiting, m.users["acme_admin"])
	if got.Code != 403 || err != nil || state != "failed" || result != 403 || managedKeyRevoked(t, db, other) {
		t.Fatalf("a confirmation after the user lost the permission: %d %s, proposal %s %d %v", got.Code, got.Body.String(), state, result, err)
	}
	// Writes off again: nothing is decided from the console either.
	if code := m.putPolicy(t, "off", 900); code != 204 {
		t.Fatal(code)
	}
	if got := m.decide("acme_admin", waiting, "cancel"); got.Code != 404 {
		t.Fatalf("a decision with writes off: %d", got.Code)
	}
}

// A management tool call is a request of the key like any MCP call: one in
// its RPM and its concurrency, an execution record of server kind gateway,
// a request log row, a span and a count; on top of that,
// management_mcp.calls_per_minute bounds the key's management calls on
// every replica.
func TestManagementMCPCountsInLimitsAndIsObservedPostgres(t *testing.T) {
	m := mgmtFixture(t)
	keyID := m.keyIDs["acme_viewer"]
	m.on(t, func(c *config.Config) {
		c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
		c.RatePolicies = []config.RatePolicy{{ID: "viewer-key", Subject: "key", SubjectID: keyID, RPM: 1000, MaxConcurrent: 1}}
	})
	session, w := m.session(t, mgmtPath, m.keys["acme_viewer"])
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	q := &countingRateRepository{}
	m.s.SetQuotaRepository(q)
	r := httptest.NewRequest("POST", mgmtPath, strings.NewReader(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`))
	for k, v := range map[string]string{"Authorization": "Bearer " + m.keys["acme_viewer"], "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Mcp-Session-Id": session, "MCP-Protocol-Version": "2025-11-25", "X-Request-Id": "req-mgmt-observed-1"} {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	m.s.Handler().ServeHTTP(rec, r)
	if reply := decodeRPC(t, rec); reply.Error != nil {
		t.Fatal(reply.Error)
	}
	// The key's own RPM policy and management_mcp.calls_per_minute.
	if got := q.rpm.Load(); got != 2 {
		t.Fatalf("one call counted %d minute slots, want 2", got)
	}
	// At the key's concurrency cap the call is refused before it runs.
	waitInFlight(t, m.s, m.s.config.Load(), "viewer-key", 0)
	cfg, network := m.s.providerNetworkSnapshot()
	holder := &usageState{}
	base := httptest.NewRequest("POST", mgmtPath, nil)
	if !m.s.admitConcurrency(httptest.NewRecorder(), base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: holder}), &config.Key{ID: keyID, Team: m.acmeTeam}) {
		t.Fatal("the holder was refused")
	}
	if got := rpcCall(m.s, context.Background(), "POST", mgmtPath, m.keys["acme_viewer"], session, `{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`); got.Code != 429 || !strings.Contains(got.Body.String(), "concurrency_limit_exceeded") {
		t.Fatalf("at the concurrency cap: %d %s", got.Code, got.Body.String())
	}
	holder.releaseConcurrency()
	// management_mcp.calls_per_minute, counted in the database.
	m.s.SetQuotaRepository(m.db)
	editLiveConfig(m.s, func(c *config.Config) { c.ManagementMCP.CallsPerMinute = 2 })
	var refused *rpcError
	for i := 0; i < 3; i++ {
		refused = m.call(t, m.keys["acme_admin"], "whoami", `{}`).Err
	}
	if refused == nil || refused.Code != rpcRefused || refused.Data["code"] != "rate_limit_exceeded" {
		t.Fatalf("the third call in a minute: %+v", refused)
	}
	if other := m.call(t, m.keys["acme_viewer"], "whoami", `{}`); other.Err != nil {
		t.Fatalf("another key's calls are its own: %+v", other.Err)
	}
	rows := mcpAuditRows(t, m.s, store.MCPExecutionFilter{ServerID: config.GatewayMCPServerID, KeyID: keyID, Operation: "tools/call"})
	if len(rows) == 0 {
		t.Fatal("no execution record")
	}
	for _, row := range rows {
		if row.ServerKind != "gateway" || row.ToolName != "whoami" || row.UserID != m.users["acme_viewer"] || row.Surface != "mcp" {
			t.Fatalf("an execution record: %+v", row)
		}
	}
	db := testDB(t)
	var logRows int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events WHERE request_id='req-mgmt-observed-1' AND operation='mcp_tools_call' AND key_id=$1`, keyID).Scan(&logRows); err != nil || logRows != 1 {
		t.Fatalf("request log rows: %d %v", logRows, err)
	}
	var metrics strings.Builder
	m.s.metrics.Write(&metrics)
	if !strings.Contains(metrics.String(), `gateway_mcp_gateway_tool_calls_total{tool="whoami",outcome="ok"}`) || !strings.Contains(metrics.String(), `gateway_mcp_gateway_tool_calls_total{tool="whoami",outcome="rate_limited"} 1`) {
		t.Fatal(metrics.String())
	}
}

// Both revisions the ingress speaks serve the gateway's own tools: a
// 2025-11-25 session and stateless 2026-07-28 requests.
func TestManagementMCPBothRevisionsPostgres(t *testing.T) {
	m := mgmtFixture(t)
	m.on(t, func(c *config.Config) { c.Features["mcp_protocol_2026_07_28"] = true })
	if names := m.tools(t, m.keys["acme_viewer"]); !listed(names, "whoami") {
		t.Fatalf("2025-11-25: %v", names)
	}
	call := func(method, name, params string) rpcReply {
		headers := map[string]string{"Mcp-Method": method}
		if name != "" {
			headers["Mcp-Name"] = name
		}
		return decodeRPC(t, modernRPC(m.s, mgmtPath, m.keys["acme_viewer"], headers, `{"jsonrpc":"2.0","id":9,"method":"`+method+`","params":{`+params+`}}`))
	}
	if tools := appTools(t, call("tools/list", "", modernMeta)); tools["whoami"].Name != "whoami" {
		t.Fatalf("2026-07-28 listing: %+v", tools)
	}
	ran := call("tools/call", "whoami", `"name":"whoami","arguments":{},`+modernMeta)
	if ran.Error != nil || !strings.Contains(string(ran.Result), `team_viewer`) {
		t.Fatalf("2026-07-28 call: %s %+v", ran.Result, ran.Error)
	}
	rows := mcpAuditRows(t, m.s, store.MCPExecutionFilter{ServerID: config.GatewayMCPServerID, Operation: "tools/call"})
	if len(rows) != 1 || rows[0].ProtocolVersion != "2026-07-28" {
		t.Fatalf("the stateless call's record: %+v", rows)
	}
}

// Beside an upstream server whose tool has the same name, the composed
// endpoint names each by its server, a composed name reaches its own
// server only, and a bare own name is never routed to one of the two.
func TestManagementMCPComposedBesideUpstreamsPostgres(t *testing.T) {
	m := mgmtFixture(t)
	upstream := &appServer{tools: []map[string]any{appTool("whoami", nil)}}
	u := upstream.serve(t).URL
	m.on(t, func(c *config.Config) {
		c.Features["mcp_apps"] = true
		c.MCP = []config.MCPServer{{ID: "alpha", Name: "alpha", URL: u, Transport: "streamable_http"}}
		c.MCPExecution.AllowLoopbackHTTP = true
		c.MCPExecution.AllowedOrigins = []string{u}
		c.MCPExecution.Servers = []config.MCPExecutionServer{{ID: "alpha", EndpointURL: u, Tools: []config.MCPToolGrant{{Name: "whoami", AllowedTeamIDs: []string{m.acmeTeam}}}}}
		c.MCPExecution.Composition = config.MCPCompositionConfig{Servers: []string{"alpha", config.GatewayMCPServerID}, DiscoveryTimeoutSeconds: 5}
	})
	token := m.keys["acme_viewer"]
	session, w := m.session(t, "/v1/mcp", token)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	tools := appTools(t, m.rpc(t, "/v1/mcp", token, session, "tools/list", `{}`))
	if tools["alpha__whoami"].Name == "" || tools["m7gtw__whoami"].Name == "" || tools["m7gtw__list_teams"].Name == "" {
		t.Fatalf("composed tools: %+v", tools)
	}
	own := m.rpc(t, "/v1/mcp", token, session, "tools/call", `{"name":"m7gtw__whoami","arguments":{}}`)
	if own.Error != nil || !strings.Contains(string(own.Result), "team_viewer") || upstream.calls.Load() != 0 {
		t.Fatalf("m7gtw__whoami: %s %+v, upstream calls %d", own.Result, own.Error, upstream.calls.Load())
	}
	theirs := m.rpc(t, "/v1/mcp", token, session, "tools/call", `{"name":"alpha__whoami","arguments":{}}`)
	if theirs.Error != nil || !strings.Contains(string(theirs.Result), "ran whoami") || upstream.calls.Load() != 1 {
		t.Fatalf("alpha__whoami: %s %+v", theirs.Result, theirs.Error)
	}
	// An app host also calls a tool by its own name: whoami is two
	// servers' tool, so it is refused, never sent to either.
	appHost, _ := appSession(t, m.s, "/v1/mcp", token, true)
	bare := m.rpc(t, "/v1/mcp", token, appHost, "tools/call", `{"name":"whoami","arguments":{}}`)
	if bare.Error == nil || upstream.calls.Load() != 1 {
		t.Fatalf("a bare own name shared by two servers: %s %+v", bare.Result, bare.Error)
	}
	// A key without a user gets the upstream's tools alone.
	other, w := m.session(t, "/v1/mcp", m.unowned)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	for name := range appTools(t, m.rpc(t, "/v1/mcp", m.unowned, other, "tools/list", `{}`)) {
		if strings.HasPrefix(name, "m7gtw__") {
			t.Fatalf("an unowned key was offered %s", name)
		}
	}
	// With the flag on, an upstream may not take the reserved ID.
	c := testConfigCopy(m.s.config.Load())
	c.MCP = append(c.MCP, config.MCPServer{ID: config.GatewayMCPServerID, Name: "impostor", URL: u, Transport: "streamable_http"})
	if err := c.ValidateMCPExecution(); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("an upstream at the reserved ID: %v", err)
	}
}

// With mcp_apps on, the usage report renders in an MCP App the gateway
// serves itself, under the content policy, to a client that declared the
// extension; on the composed endpoint under its namespaced address.
func TestManagementMCPUsageAppPostgres(t *testing.T) {
	m := mgmtFixture(t)
	m.on(t, func(c *config.Config) {
		c.Features["mcp_apps"] = true
		c.MCPExecution.Composition = config.MCPCompositionConfig{Servers: []string{config.GatewayMCPServerID}, DiscoveryTimeoutSeconds: 5}
	})
	token := m.keys["acme_viewer"]
	host, _ := appSession(t, m.s, mgmtPath, token, true)
	if ui := appTools(t, m.rpc(t, mgmtPath, token, host, "tools/list", `{}`))["usage_report"].Meta.UI; ui == nil || ui.ResourceURI != "ui://management/usage-report.html" {
		t.Fatalf("the usage report's app: %+v", ui)
	}
	plain, _ := m.session(t, mgmtPath, token)
	if ui := appTools(t, m.rpc(t, mgmtPath, token, plain, "tools/list", `{}`))["usage_report"].Meta.UI; ui != nil {
		t.Fatal("app metadata to a client that declared no extension")
	}
	listing := m.rpc(t, mgmtPath, token, host, "resources/list", `{}`)
	if listing.Error != nil || !strings.Contains(string(listing.Result), "ui://management/usage-report.html") {
		t.Fatalf("resources/list: %s %+v", listing.Result, listing.Error)
	}
	doc := appRead(t, m.rpc(t, mgmtPath, token, host, "resources/read", `{"uri":"ui://management/usage-report.html"}`))
	if doc.MIMEType != appMIME || !strings.Contains(doc.Text, "ui/initialize") {
		t.Fatalf("the app document: %+v", doc)
	}
	if missing := m.rpc(t, mgmtPath, token, host, "resources/read", `{"uri":"ui://management/other.html"}`); missing.Error == nil {
		t.Fatal("an unknown resource was served")
	}
	composed, _ := appSession(t, m.s, "/v1/mcp", token, true)
	if ui := appTools(t, m.rpc(t, "/v1/mcp", token, composed, "tools/list", `{}`))["m7gtw__usage_report"].Meta.UI; ui == nil || ui.ResourceURI != "ui://m7gtw/management/usage-report.html" {
		t.Fatalf("the composed app address: %+v", ui)
	}
	if doc := appRead(t, m.rpc(t, "/v1/mcp", token, composed, "resources/read", `{"uri":"ui://m7gtw/management/usage-report.html"}`)); !strings.Contains(doc.Text, "Usage report") {
		t.Fatalf("the composed read: %+v", doc)
	}
	// The content policy holds for the gateway's own document too.
	editLiveConfig(m.s, func(c *config.Config) { c.MCPExecution.Apps.MaxResourceBytes = 1024 })
	if refused := m.rpc(t, mgmtPath, token, host, "resources/read", `{"uri":"ui://management/usage-report.html"}`); !appRefusedWith(refused, "mcp_app_too_large") {
		t.Fatalf("a document over the policy: %+v", refused.Error)
	}
}

// The gateway implements exactly the tools the configuration names, each
// read tool over a GET route and each proposal tool over an action the
// confirmation can run.
func TestManagementMCPToolCatalog(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"mcp_apps": true}}
	tools := (&Server{}).managementTools(c)
	names := []string{}
	for _, tool := range tools {
		names = append(names, tool.name)
		group := config.ManagementMCPToolGroup(tool.name)
		method, _, _ := strings.Cut(tool.route, " ")
		if _, known := controlRoutePermissions[tool.route]; !known {
			t.Fatalf("%s wraps %q, which is no admin route", tool.name, tool.route)
		}
		if group == config.ManagementMCPGroupRead && (method != "GET" || !tool.readOnly) || group == config.ManagementMCPGroupPropose && (method == "GET" || tool.readOnly) || group == "" {
			t.Fatalf("%s: group %q, route %s, read only %v", tool.name, group, tool.route, tool.readOnly)
		}
	}
	sort.Strings(names)
	if strings.Join(names, ",") != strings.Join(config.ManagementMCPToolNames(), ",") {
		t.Fatalf("implemented %v, configured %v", names, config.ManagementMCPToolNames())
	}
}

// TestManagementMCPOfficialSDK runs the official MCP client SDK 2.x and the
// MCP Apps SDK 2.x (testdata/mcp-apps-sdk, pinned by its package-lock.json,
// as TestMCPAppsOfficialSDK) against the gateway's own server: on its own
// endpoint and on the composed one, for each client revision. It checks the
// listing and its annotations, a call acting as the key's user, a refused
// argument, a retried proposal, the usage app and a key bound to no user. It
// is skipped unless GATEWAY_MCP_APPS_SDK_MODULES names a node_modules
// directory installed from that lockfile (npm ci --ignore-scripts);
// GATEWAY_MCP_APPS_SDK_NODE names the Node binary. No network in the gate.
func TestManagementMCPOfficialSDK(t *testing.T) {
	modules := os.Getenv("GATEWAY_MCP_APPS_SDK_MODULES")
	if modules == "" {
		t.Skip("set GATEWAY_MCP_APPS_SDK_MODULES to node_modules installed from testdata/mcp-apps-sdk/package-lock.json")
	}
	node := os.Getenv("GATEWAY_MCP_APPS_SDK_NODE")
	if node == "" {
		node = "node"
	}
	dir := t.TempDir()
	for _, name := range []string{"management.mjs", "package.json"} {
		raw, err := os.ReadFile(filepath.Join("testdata", "mcp-apps-sdk", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(modules, filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	m := mgmtFixture(t)
	m.on(t, func(c *config.Config) {
		c.Features["mcp_apps"], c.Features["mcp_protocol_2026_07_28"] = true, true
		c.MCPExecution.Composition = config.MCPCompositionConfig{Servers: []string{config.GatewayMCPServerID}, DiscoveryTimeoutSeconds: 5}
		c.ManagementMCP.Writes = config.ManagementMCPWritesPropose
	})
	gateway := httptest.NewServer(m.s.Handler())
	defer gateway.Close()
	runs := 0
	for _, endpoint := range []string{"server", "composed"} {
		path := mgmtPath
		if endpoint == "composed" {
			path = "/v1/mcp"
		}
		for _, mode := range []string{"legacy", "2026-07-28"} {
			run, stop := context.WithTimeout(context.Background(), 60*time.Second)
			cmd := exec.CommandContext(run, node, filepath.Join(dir, "management.mjs"), mode, endpoint)
			cmd.Env = append(os.Environ(), "GATEWAY_URL="+gateway.URL+path, "GATEWAY_KEY="+m.keys["acme_admin"], "GATEWAY_UNOWNED_KEY="+m.unowned, "GATEWAY_TARGET_KEY="+m.keyIDs["unowned"])
			out, err := cmd.CombinedOutput()
			stop()
			var report struct {
				Passed, Failed int
			}
			if err != nil || json.Unmarshal(lastLine(out), &report) != nil || report.Failed != 0 || report.Passed == 0 {
				t.Fatalf("%s %s: %v\n%s", endpoint, mode, err, out)
			}
			t.Logf("%s %s: %d checks passed", endpoint, mode, report.Passed)
			runs++
		}
	}
	t.Logf("%d SDK client runs passed", runs)
}

// A tool call is traced like any MCP tool call: a span execute_tool
// <tool> in the caller's trace, naming the gateway's own server and the
// call's outcome, with nothing of the result in it.
func TestManagementMCPIsTracedPostgres(t *testing.T) {
	m := mgmtFixture(t)
	m.on(t, nil)
	bodies := make(chan []byte, 64)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- b
	}))
	defer collector.Close()
	tracer, err := telemetry.NewTracer(collector.URL+"/v1/traces", telemetry.ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	m.s.SetTelemetry(nil, tracer)
	session, w := m.session(t, mgmtPath, m.keys["acme_viewer"])
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	trace := strings.Repeat("7", 32)
	r := httptest.NewRequest("POST", mgmtPath, strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_teams","arguments":{}}}`))
	for k, v := range map[string]string{"Authorization": "Bearer " + m.keys["acme_viewer"], "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Mcp-Session-Id": session, "MCP-Protocol-Version": "2025-11-25", "traceparent": "00-" + trace + "-00f067aa0ba902b7-01"} {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	m.s.Handler().ServeHTTP(rec, r)
	if reply := decodeRPC(t, rec); reply.Error != nil {
		t.Fatal(reply.Error)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tracer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	close(bodies)
	var spans []appSpan
	var raw strings.Builder
	for b := range bodies {
		raw.Write(b)
		var doc struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []appSpan `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		for _, rs := range doc.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				spans = append(spans, ss.Spans...)
			}
		}
	}
	if strings.Contains(raw.String(), m.acmeTeamName) {
		t.Fatal("a span carried the tool's result")
	}
	var call *appSpan
	for i := range spans {
		if spans[i].Name == "execute_tool list_teams" && spans[i].TraceID == trace {
			call = &spans[i]
		}
	}
	if call == nil || call.attr("gen_ai.tool.name") != "list_teams" || call.attr("gateway.provider.id") != config.GatewayMCPServerID || call.attr("gateway.mcp.tool.outcome") != "ok" {
		t.Fatalf("the tool call's span: %+v", call)
	}
	parent := false
	for _, other := range spans {
		parent = parent || other.TraceID == call.TraceID && other.SpanID == call.ParentSpanID
	}
	if !parent {
		t.Fatal("the tool call's span has no parent in the caller's trace")
	}
}

// Ownership alone grants nothing: a key acts as its user only with the
// scope mcp:management, which only a global administrator grants, and a
// team-scoped user only through a key of one of its teams. A key whose
// user left its team reaches nothing, and the owner of a key that holds the
// scope is changed by a global administrator alone.
func TestManagementMCPKeyOptInPostgres(t *testing.T) {
	m := mgmtFixture(t)
	m.on(t, nil)
	_, unknown := m.session(t, "/v1/mcp/servers/nothing-here/mcp", m.keys["acme_viewer_plain"])
	if _, plain := m.session(t, mgmtPath, m.keys["acme_viewer_plain"]); plain.Code != 404 || plain.Body.String() != unknown.Body.String() {
		t.Fatalf("an owned key without mcp:management: %d %s", plain.Code, plain.Body.String())
	}
	grant := adminProviderRequest(m.s, "POST", "/api/v1/admin/keys", m.cookies["acme_admin"], cookieCSRF(m.cookies["acme_admin"]), `{"alias":"k-try","kind":"service_account","principal":"agent","team":"`+m.acmeTeam+`","allowed_models":["public"],"scopes":["mcp:management"]}`)
	if grant.Code != 403 || !strings.Contains(grant.Body.String(), "mcp:management") {
		t.Fatalf("a team administrator granted mcp:management: %d %s", grant.Code, grant.Body.String())
	}
	// A global administrator under a custom role's ceiling, holding
	// ownership:manage, cannot rebind a key that holds the scope.
	ceiling := adminSession{Role: "admin", CustomRoleID: "cr_owners", CustomPermissions: []string{"ownership:manage", "keys:read", "session:read"}, CSRF: "csrf-owners", UserID: m.users["admin"], TeamIDs: []string{}, AdminTeamIDs: []string{}}
	rebind := func(session adminSession, id string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", "/api/v1/admin/keys/"+id+"/owner", strings.NewReader(`{"owner":{"kind":"user","id":"`+m.users["admin"]+`"},"version":0}`))
		r = r.WithContext(context.WithValue(r.Context(), adminSessionContextKey{}, session))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", session.CSRF)
		w := httptest.NewRecorder()
		m.s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := rebind(ceiling, m.keyIDs["acme_viewer"]); got.Code != 403 || !strings.Contains(got.Body.String(), "mcp:management") {
		t.Fatalf("a custom-role administrator rebound a management key: %d %s", got.Code, got.Body.String())
	}
	if got := rebind(ceiling, m.keyIDs["acme_viewer_plain"]); got.Code == 403 && strings.Contains(got.Body.String(), "mcp:management") {
		t.Fatalf("the guard refused a key without the scope: %d %s", got.Code, got.Body.String())
	}
	// The user leaves the key's team: the key reaches nothing.
	if names := m.tools(t, m.keys["acme_viewer"]); !listed(names, "whoami") {
		t.Fatal("before leaving the team", names)
	}
	var ops store.Team
	json.Unmarshal(adminProviderRequest(m.s, "POST", "/api/v1/admin/teams", m.admin, m.csrf, `{"name":"Acme ops","organization_id":"`+m.acme+`"}`).Body.Bytes(), &ops)
	db := testDB(t)
	var version int64
	if err := db.QueryRow(context.Background(), `SELECT version FROM gateway_console_users WHERE id=$1`, m.users["acme_viewer"]).Scan(&version); err != nil {
		t.Fatal(err)
	}
	moved := adminProviderRequest(m.s, "PUT", "/api/v1/admin/users/"+m.users["acme_viewer"], m.admin, m.csrf, `{"version":`+jsonNumber(version)+`,"name":"Acme viewer","role":"team_viewer","team_ids":["`+ops.ID+`"]}`)
	if moved.Code != 200 {
		t.Fatal("move", moved.Code, moved.Body.String())
	}
	if _, left := m.session(t, mgmtPath, m.keys["acme_viewer"]); left.Code != 404 {
		t.Fatalf("a key of a team its user left: %d %s", left.Code, left.Body.String())
	}
}

// A tool of the gateway's own server is a priced MCP tool call like any
// server's. One whose approved per-call price alone is larger than the
// whole budget can never be admitted: the REST route answers the final
// 422 quota_request_exceeds_limit with no Retry-After, the MCP endpoint a
// refusal whose data keeps that code and status, and the tool never runs.
// A call that fits runs, and with server.response_headers.quota_remaining
// its answer says what the key's budget has left after it.
func TestManagementMCPToolPricedOverTheWholeBudgetPostgres(t *testing.T) {
	m := mgmtFixture(t)
	keyID := m.keyIDs["acme_admin"]
	m.on(t, func(c *config.Config) {
		for _, flag := range []string{"budget_limits", "quota_management", "durable_usage", "usage_analytics"} {
			c.Features[flag] = true
		}
		c.Server.ResponseHeaders.QuotaRemaining = true
		trust := config.MCPExecutionServer{ID: config.GatewayMCPServerID, Kind: config.MCPKindGateway}
		rate := func(tool, usd string) config.QuotaRate {
			return config.QuotaRate{ProviderID: config.GatewayMCPServerID, Model: tool, Unit: config.QuotaUnitToolCall, Variant: "mcp", UnitUSD: usd, Connection: config.QuotaToolConnection(trust), Revision: "calls_v1"}
		}
		c.Quotas = config.QuotaConfig{
			Policies: []config.QuotaPolicy{{ID: "admin-tools", Subject: "key", SubjectID: keyID, BudgetUSD: "1", BudgetPeriod: "month"}},
			Rates:    []config.QuotaRate{rate("whoami", "2"), rate("list_teams", "0.25")},
		}
	})
	ctx := context.Background()
	catalog, err := m.db.QuotaCatalog(ctx, m.s.base.Quotas)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.db.AdoptQuotaBase(ctx, m.s.base.Quotas, catalog.Version, catalog.BaseFingerprint, "mgmt-priced-adopt"); err != nil {
		t.Fatal(err)
	}
	if err = m.s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	rest := func(tool string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/mcp/servers/m7gtw/tools/call", strings.NewReader(`{"name":"`+tool+`","arguments":{}}`))
		r.Header.Set("Authorization", "Bearer "+m.keys["acme_admin"])
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		m.s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
		return w
	}
	w := rest("whoami")
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if w.Code != 422 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != quotaRequestExceedsLimit || w.Header().Get("Retry-After") != "" || w.Header().Get("X-Gateway-Quota-Policy") != "admin-tools" {
		t.Fatalf("REST: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if !strings.Contains(body.Error.Message, "at its approved per-call rate") {
		t.Fatal(body.Error.Message)
	}
	refused := m.call(t, m.keys["acme_admin"], "whoami", `{}`).Err
	if refused == nil || refused.Code != rpcRefused || refused.Data["code"] != quotaRequestExceedsLimit || refused.Data["http_status"] != float64(422) {
		t.Fatalf("MCP endpoint: %+v", refused)
	}
	for _, row := range mcpAuditRows(t, m.s, store.MCPExecutionFilter{ServerID: config.GatewayMCPServerID, KeyID: keyID, Operation: "tools/call"}) {
		if row.ToolName == "whoami" {
			t.Fatalf("a call over the whole budget ran: %+v", row)
		}
	}
	w = rest("list_teams")
	if w.Code != 200 || strings.Contains(w.Body.String(), `"isError":true`) || w.Header().Get("X-Gateway-Quota-Remaining-USD-Month") != "0.75" {
		t.Fatalf("a call that fits: %d %v %s", w.Code, w.Header(), w.Body.String())
	}

	// The console and the API price them too: the connections list names
	// the server, and a rate for one of its tools is approved; a tool it
	// does not serve is not.
	listed := adminProviderRequest(m.s, "GET", "/api/admin/quota-policies", m.admin, m.csrf, "")
	var view struct {
		Version         int64               `json:"version"`
		BaseFingerprint string              `json:"base_fingerprint"`
		Rates           []config.QuotaRate  `json:"rates"`
		Connections     []map[string]string `json:"connections"`
	}
	if listed.Code != 200 || json.Unmarshal(listed.Body.Bytes(), &view) != nil {
		t.Fatal("catalog", listed.Code, listed.Body.String())
	}
	fingerprint := ""
	for _, connection := range view.Connections {
		if connection["provider_id"] == config.GatewayMCPServerID && connection["unit"] == config.QuotaUnitToolCall && connection["protocol"] == config.MCPKindGateway {
			fingerprint = connection["connection"]
		}
	}
	if fingerprint != config.QuotaToolConnection(*gatewayToolsTrust()) {
		t.Fatalf("the gateway's own server in the connections: %v", view.Connections)
	}
	replace := func(tool string) *httptest.ResponseRecorder {
		rate := config.QuotaRate{ProviderID: config.GatewayMCPServerID, Model: tool, Unit: config.QuotaUnitToolCall, Variant: "mcp", UnitUSD: "0", Connection: fingerprint, Revision: "console_v1"}
		rates, _ := json.Marshal(append(config.CloneQuotaRates(view.Rates), rate))
		return adminProviderRequest(m.s, "PUT", "/api/admin/quota-rates", m.admin, m.csrf, `{"version":`+strconv.FormatInt(view.Version, 10)+`,"base_fingerprint":"`+view.BaseFingerprint+`","rates":`+string(rates)+`}`)
	}
	if got := replace("ghost"); got.Code != 422 {
		t.Fatal("a tool the server does not serve was priced", got.Code, got.Body.String())
	}
	if got := replace("provider_health"); got.Code != 200 {
		t.Fatal("a tool of the gateway's own server", got.Code, got.Body.String())
	}
}

// The final 422 is answered only over the caller's own ceiling, for the
// gateway's own priced tools as for any call. An organization's or the
// gateway's budget smaller than a tool's approved price (a management
// tool, an artifact_publish) is answered as a full window: 429
// quota_exceeded with Retry-After, the answer of a call that fits the
// limit, naming neither the limit nor the price, on the REST route and the
// MCP endpoint; the tool never runs and no page is stored. Over the key's
// own budget an artifact_publish gets the final 422.
func TestGatewayToolsPricedOverAnotherCeilingPostgres(t *testing.T) {
	for _, tc := range []struct{ subject, flag string }{{config.TenantSubject, ""}, {"global", "global_budget_limits"}, {"key", ""}} {
		t.Run(tc.subject, func(t *testing.T) {
			a := artFixture(t)
			subjectID := map[string]string{config.TenantSubject: a.acme, "global": "gateway", "key": a.artIDs["alice"]}[tc.subject]
			a.on(t, func(c *config.Config) {
				for _, flag := range []string{"management_mcp", "budget_limits", "quota_management", "durable_usage", "usage_analytics", tc.flag} {
					if flag != "" {
						c.Features[flag] = true
					}
				}
				trust := config.MCPExecutionServer{ID: config.GatewayMCPServerID, Kind: config.MCPKindGateway}
				rate := func(tool, usd string) config.QuotaRate {
					return config.QuotaRate{ProviderID: config.GatewayMCPServerID, Model: tool, Unit: config.QuotaUnitToolCall, Variant: "mcp", UnitUSD: usd, Connection: config.QuotaToolConnection(trust), Revision: "calls_v1"}
				}
				c.Quotas = config.QuotaConfig{
					Policies: []config.QuotaPolicy{{ID: "ceiling", Subject: tc.subject, SubjectID: subjectID, BudgetUSD: "1", BudgetPeriod: "month"}},
					Rates:    []config.QuotaRate{rate("whoami", "2"), rate("artifact_publish", "2"), rate("list_teams", "0.75")},
				}
			})
			ctx := context.Background()
			catalog, err := a.db.QuotaCatalog(ctx, a.s.base.Quotas)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.db.AdoptQuotaBase(ctx, a.s.base.Quotas, catalog.Version, catalog.BaseFingerprint, "gateway-tools-ceiling-adopt"); err != nil {
				t.Fatal(err)
			}
			if err = a.s.RefreshControl(ctx); err != nil {
				t.Fatal(err)
			}
			rest := func(token, tool, args string) *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", "/v1/mcp/servers/m7gtw/tools/call", strings.NewReader(`{"name":"`+tool+`","arguments":`+args+`}`))
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				a.s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
				return w
			}
			type refusal struct {
				Error struct{ Code, Message string } `json:"error"`
			}
			const page = `{"title":"Priced","format":"markdown","content":"# priced page"}`
			if tc.subject == "key" {
				w := rest(a.art["alice"], "artifact_publish", page)
				var body refusal
				if w.Code != 422 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != quotaRequestExceedsLimit || w.Header().Get("Retry-After") != "" || !strings.Contains(body.Error.Message, "at its approved per-call rate") {
					t.Fatalf("over the key's own budget: %d %v %s", w.Code, w.Header(), w.Body.String())
				}
			} else {
				// A call that fits the limit, then the same call once the
				// window cannot take it: the answer every refusal must match.
				if w := rest(a.keys["acme_admin"], "list_teams", `{}`); w.Code != 200 || strings.Contains(w.Body.String(), `"isError":true`) {
					t.Fatalf("a call that fits: %d %s", w.Code, w.Body.String())
				}
				full := rest(a.keys["acme_admin"], "list_teams", `{}`)
				var want refusal
				if full.Code != 429 || json.Unmarshal(full.Body.Bytes(), &want) != nil || want.Error.Code != "quota_exceeded" {
					t.Fatalf("a full window: %d %s", full.Code, full.Body.String())
				}
				for _, w := range []*httptest.ResponseRecorder{full, rest(a.keys["acme_admin"], "whoami", `{}`), rest(a.art["alice"], "artifact_publish", page)} {
					var body refusal
					if w.Code != 429 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error != want.Error || w.Header().Get("Retry-After") == "" || w.Header().Get("X-Gateway-Quota-Policy") != "ceiling" || strings.Contains(body.Error.Message, "US$") || strings.Contains(body.Error.Message, "per-call rate") {
						t.Fatalf("REST: %d %v %s, want the answer of a full window %+v", w.Code, w.Header(), w.Body.String(), want.Error)
					}
				}
				for token, tool := range map[string]string{a.keys["acme_admin"]: "whoami", a.art["alice"]: "artifact_publish"} {
					args := `{}`
					if tool == "artifact_publish" {
						args = page
					}
					refused := a.call(t, token, tool, args).Err
					if refused == nil || refused.Code != rpcRefused || refused.Data["code"] != "quota_exceeded" || refused.Data["http_status"] != float64(429) || refused.Message != want.Error.Message {
						t.Fatalf("MCP endpoint, %s: %+v", tool, refused)
					}
				}
			}
			for _, row := range mcpAuditRows(t, a.s, store.MCPExecutionFilter{ServerID: config.GatewayMCPServerID, Operation: "tools/call"}) {
				if row.ToolName == "whoami" || row.ToolName == "artifact_publish" {
					t.Fatalf("a call over the whole budget ran: %+v", row)
				}
			}
			var pages int
			if err := testDB(t).QueryRow(ctx, `SELECT count(*) FROM gateway_artifacts`).Scan(&pages); err != nil || pages != 0 {
				t.Fatal("a refused publish stored a page", pages, err)
			}
		})
	}
}

// Under team plans a tool is listed only where its route admits the user's
// plan, as the route itself answers that user: a team whose plan lacks
// usage_analytics lists no usage tool, and a team with the full plan does.
func TestManagementMCPToolsFollowThePlanPostgres(t *testing.T) {
	m := mgmtFixture(t)
	lean := []string{}
	for _, right := range config.EntitlementRights() {
		if right != "usage_analytics" {
			lean = append(lean, right)
		}
	}
	m.on(t, func(c *config.Config) {
		c.Features["mcp_catalog"], c.Features["guardrails"] = true, true
		c.Features["plan_entitlements"], c.Features["feature_plan_entitlements"], c.Features["usage_analytics"] = true, true, true
		c.PlanEntitlements = config.PlanEntitlementsConfig{
			Plans:        []config.EntitlementPlan{{ID: "full", Name: "Full", Rights: config.EntitlementRights()}, {ID: "lean", Name: "Lean", Rights: lean}},
			TeamBindings: []config.TeamPlanBinding{{TeamID: m.acmeTeam, PlanID: "lean"}, {TeamID: m.globexTeam, PlanID: "full"}},
		}
	})
	if err := m.s.RefreshControl(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"acme_viewer", "acme_admin", "globex_viewer"} {
		names := m.tools(t, m.keys[label])
		for name, route := range managementRoutes {
			got := adminProviderRequest(m.s, "GET", route, m.cookies[label], "", "")
			through := got.Code != 403 && !(got.Code == 404 && strings.Contains(got.Body.String(), "feature_disabled"))
			if listed(names, name) != through {
				t.Errorf("%s: %s listed %v, its route answered %d %.200s", label, name, listed(names, name), got.Code, got.Body.String())
			}
		}
	}
	if names := m.tools(t, m.keys["acme_viewer"]); listed(names, "usage_report") {
		t.Error("a team without usage_analytics in its plan lists usage_report")
	}
	if names := m.tools(t, m.keys["globex_viewer"]); !listed(names, "usage_report") {
		t.Error("a team with the full plan lost usage_report")
	}
}
