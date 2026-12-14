package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
)

// Replay of MCP operations (mcp_request_replay), with two organizations.
// A read replays; a tool call replays only for a tool its server declares
// read-only and not destructive, when it was called and now, and anything
// else is refused before the server sees a call. The upstream's call
// counter is the oracle: one more call for a replayed read-only tool, none
// for a refused one.

const replayAppDocument = "<!doctype html><p>WEATHER-APP-DOCUMENT</p>"

func replayTool(name string, annotations map[string]any) map[string]any {
	tool := appTool(name, nil)
	if annotations != nil {
		tool["annotations"] = annotations
	}
	return tool
}

// setAnnotations changes what the server declares for a tool from now on.
func (a *appServer) setAnnotations(name string, annotations map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, tool := range a.tools {
		if tool["name"] == name {
			tool["annotations"] = annotations
		}
	}
}

type mcpReplayLab struct {
	*ladderLab
	up *appServer
	// calls counts the tool calls the server ran, all tools together.
	calls func() int
}

func newMCPReplayLab(t *testing.T) *mcpReplayLab {
	t.Helper()
	view := map[string]any{"ui": map[string]any{"resourceUri": "ui://weather/view.html"}}
	forecast := replayTool("forecast", map[string]any{"readOnlyHint": true, "title": "Forecast"})
	forecast["_meta"] = view
	up := &appServer{
		tools: []map[string]any{
			forecast,
			replayTool("visit", nil),
			replayTool("note", map[string]any{"readOnlyHint": false, "destructiveHint": false}),
			replayTool("wipe", map[string]any{"readOnlyHint": true, "destructiveHint": true}),
			replayTool("flip", map[string]any{"readOnlyHint": true}),
		},
		resources: []map[string]any{{"uri": "ui://weather/view.html", "name": "View", "mimeType": appMIME}},
		documents: map[string]map[string]any{"ui://weather/view.html": {"mimeType": appMIME, "text": replayAppDocument}},
	}
	l := newMCPReplayLabWith(t, up.serve(t).URL, func() int { return int(up.calls.Load()) }, "forecast", "visit", "note", "wipe", "flip")
	l.up = up
	return l
}

// newMCPReplayLabWith grants the tools of the server at url to acme's team.
func newMCPReplayLabWith(t *testing.T, url string, calls func() int, tools ...string) *mcpReplayLab {
	t.Helper()
	l := &mcpReplayLab{ladderLab: newLadderLab(t, false), calls: calls}
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{evaltypes.EvaluationTracingFlag, "request_replay", "mcp_registry", "mcp_execution", "mcp_execution_audit", "mcp_ingress", "mcp_apps"} {
			c.Features[f] = true
		}
		c.Keys[0].Scopes = append(c.Keys[0].Scopes, "mcp:read", "mcp:execute")
		grants := []config.MCPToolGrant{}
		for _, name := range tools {
			grants = append(grants, config.MCPToolGrant{Name: name, AllowedTeamIDs: []string{l.acmeTeam}})
		}
		c.MCP = []config.MCPServer{{ID: "weather", Name: "Weather", URL: url, Transport: "streamable_http"}}
		c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true, AllowedOrigins: []string{originOf(url)}, Servers: []config.MCPExecutionServer{{ID: "weather", EndpointURL: url, Tools: grants}}}
	})
	for _, team := range []string{l.acmeTeam, l.globTeam} {
		if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":4096}`); got.Code != 200 {
			t.Fatal("policy", got.Code, got.Body.String())
		}
	}
	return l
}

func (l *mcpReplayLab) replayFlag(on bool) {
	editLiveConfig(l.s, func(c *config.Config) { c.Features["mcp_request_replay"] = on })
}

// mcp sends one MCP REST operation of the acme key under a request ID.
func (l *mcpReplayLab) mcp(method, path, requestID, body string) *httptest.ResponseRecorder {
	l.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", requestID)
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
	l.s.awaitAfterResponse(l.t.Context())
	if w.Code != 200 {
		l.t.Fatal(requestID, w.Code, w.Body.String())
	}
	return w
}

func (l *mcpReplayLab) call(requestID, tool string) {
	l.mcp("POST", "/v1/mcp/servers/weather/tools/call", requestID, `{"name":"`+tool+`","arguments":{"city":"Lisbon"}}`)
}

type mcpReplayAnswer struct {
	RequestID string `json:"request_id"`
	TraceID   string `json:"trace_id"`
	Status    int    `json:"status"`
	Origin    string `json:"origin"`
	Output    string `json:"output"`
	Error     struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (l *mcpReplayLab) replay(cookie, csrf, requestID, idempotencyKey string) (int, mcpReplayAnswer, string) {
	l.t.Helper()
	r := httptest.NewRequest("POST", "/api/v1/admin/requests/"+requestID+"/replay", strings.NewReader(`{"team_id":"`+l.acmeTeam+`"}`))
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-CSRF-Token", csrf)
	r.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		r.Header.Set("Idempotency-Key", idempotencyKey)
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	l.s.awaitAfterResponse(l.t.Context())
	var out mcpReplayAnswer
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.String()
}

// refused asserts a replay refused with content_not_replayable, its reason
// naming want, and that the server saw no call.
func (l *mcpReplayLab) refused(requestID, want string) {
	l.t.Helper()
	before := l.calls()
	code, _, raw := l.replay(l.acmeUser, l.acmeUserCSRF, requestID, "")
	if code != 409 || !strings.Contains(raw, "content_not_replayable") || !strings.Contains(raw, want) {
		l.t.Fatal("replay of "+requestID, code, raw)
	}
	if n := l.calls() - before; n != 0 {
		l.t.Fatal("a refused replay reached the server", requestID, n)
	}
}

func TestMCPReplayPostgres(t *testing.T) {
	l := newMCPReplayLab(t)
	// With the flag off an MCP operation is not captured, and a replay of
	// it says so: nothing is invented.
	l.call("mcp-off", "forecast")
	l.waitFor("the request log row of mcp-off", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='mcp-off'`) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE operation LIKE 'mcp_%'`); n != 0 {
		t.Fatal("an MCP operation was captured with the flag off", n)
	}
	if code, _, raw := l.replay(l.acmeUser, l.acmeUserCSRF, "mcp-off", ""); code != 409 || !strings.Contains(raw, "content_not_captured") {
		t.Fatal("replay of an uncaptured MCP operation", code, raw)
	}

	l.replayFlag(true)
	l.call("mcp-read", "forecast")
	l.call("mcp-visit", "visit")
	l.call("mcp-note", "note")
	l.call("mcp-wipe", "wipe")
	l.call("mcp-flip", "flip")
	l.mcp("GET", "/v1/mcp/servers/weather/tools", "mcp-list", "")
	for _, id := range []string{"mcp-read", "mcp-visit", "mcp-note", "mcp-wipe", "mcp-flip", "mcp-list"} {
		l.captureID(l.acmeTeam, id)
	}
	// The record keeps the operation as it was sent, with the tool's
	// annotations, and no answer.
	code, rec, raw := l.reveal(l.acmeUser, l.captureID(l.acmeTeam, "mcp-read"))
	if code != 200 || rec.RequestSent == nil || rec.Response != nil || rec.RequestSent.Dialect != "mcp" ||
		rec.RequestSent.Body != `{"server":"weather","method":"tools/call","name":"forecast","arguments":{"city":"Lisbon"},"annotations":{"readOnlyHint":true}}` {
		t.Fatal("the record of a tool call", code, raw)
	}
	if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id='mcp-read' AND operation='mcp_tools_call' AND captured='request' AND request_view='sent' AND purposes='{audit}'`); n != 1 {
		t.Fatal("the record's metadata", n)
	}

	// A read-only tool replays: one more call on the server, a new request
	// of the operator with origin replay, linked to the original.
	before := l.calls()
	code, done, raw := l.replay(l.acmeUser, l.acmeUserCSRF, "mcp-read", "")
	if code != 200 || done.Status != 200 || done.Origin != "replay" || done.RequestID == "" || done.RequestID == "mcp-read" || !strings.Contains(done.Output, "ran forecast") {
		t.Fatal("replay of a read-only tool", code, raw)
	}
	if n := l.calls() - before; n != 1 {
		t.Fatal("the server saw", n, "calls for one replay")
	}
	l.waitFor("the replay's usage event", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND team=$2 AND origin='replay' AND parent_request_id='mcp-read' AND key_id LIKE 'replay:%' AND operation='mcp_tools_call'`, done.RequestID, l.acmeTeam) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_request_replays WHERE replay_request_id=$1 AND original_request_id='mcp-read' AND status=200`, done.RequestID); n != 1 {
		t.Fatal("the replay's link", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_mcp_executions WHERE request_id=$1 AND operation='tools/call' AND tool_name='forecast'`, done.RequestID); n != 1 {
		t.Fatal("the replay's execution record", n)
	}

	// Tools that are not declared read-only, or are declared destructive,
	// are refused with the reason, and the server sees no call.
	l.refused("mcp-visit", "not declared read-only (readOnlyHint) when it was called")
	l.refused("mcp-note", "not declared read-only (readOnlyHint) when it was called")
	l.refused("mcp-wipe", "declared destructive (destructiveHint) when it was called")
	// A tool that stopped being read-only after the call is refused, and so
	// is one whose annotations changed in any way.
	l.up.setAnnotations("flip", map[string]any{"readOnlyHint": false})
	l.refused("mcp-flip", "not declared read-only (readOnlyHint) by its server now")
	// A refusal by the tool as it is now is a request of its own, recorded
	// and linked to the original so its trace shows the attempt; one the
	// record alone refuses sends nothing and records nothing.
	if n := l.count(`SELECT count(*) FROM gateway_request_replays WHERE original_request_id='mcp-flip' AND status=409`); n != 1 {
		t.Fatal("the refused replay's link", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_request_replays WHERE original_request_id IN ('mcp-visit','mcp-note','mcp-wipe')`); n != 0 {
		t.Fatal("a replay refused by its record was recorded", n)
	}
	l.up.setAnnotations("flip", map[string]any{"readOnlyHint": true, "destructiveHint": false})
	l.refused("mcp-flip", "annotations changed since it was called")
	// A tool that became read-only after the call is still refused: the
	// call it replays was not read-only.
	l.up.setAnnotations("visit", map[string]any{"readOnlyHint": true})
	l.refused("mcp-visit", "when it was called")

	// A listing replays.
	before = l.calls()
	if code, done, raw := l.replay(l.acmeUser, l.acmeUserCSRF, "mcp-list", ""); code != 200 || done.Status != 200 || !strings.Contains(done.Output, "forecast") || l.calls() != before {
		t.Fatal("replay of a listing", code, raw)
	}

	// A read of an app resource replays; neither the record nor the
	// replay's answer holds the document.
	session, _ := appSession(t, l.s, "/v1/mcp/servers/weather/mcp", testToken, true)
	if reply := appRPC(t, l.s, "/v1/mcp/servers/weather/mcp", session, "resources/read", `{"uri":"ui://weather/view.html"}`); reply.Error != nil || !strings.Contains(string(reply.Result), "WEATHER-APP-DOCUMENT") {
		t.Fatal("the read", string(reply.Result), reply.Error)
	}
	var readID string
	l.waitFor("the record of the read", func() bool {
		return l.sql.QueryRow(t.Context(), `SELECT request_id FROM gateway_content_captures WHERE team_id=$1 AND operation='mcp_resources_read'`, l.acmeTeam).Scan(&readID) == nil
	})
	if code, rec, raw := l.reveal(l.acmeUser, l.captureID(l.acmeTeam, readID)); code != 200 || strings.Contains(raw, "WEATHER-APP-DOCUMENT") || rec.RequestSent == nil || !strings.Contains(rec.RequestSent.Body, `"uri":"ui://weather/view.html"`) {
		t.Fatal("the record of a read", code, raw)
	}
	readsBefore := l.up.reads.Load()
	if code, done, raw := l.replay(l.acmeUser, l.acmeUserCSRF, readID, ""); code != 200 || done.Status != 200 || strings.Contains(raw, "WEATHER-APP-DOCUMENT") || !strings.Contains(done.Output, "app document") || l.up.reads.Load() != readsBefore+1 {
		t.Fatal("replay of a read", code, raw)
	}

	// The same Idempotency-Key never replays twice.
	before = l.calls()
	if code, _, raw := l.replay(l.acmeUser, l.acmeUserCSRF, "mcp-read", "click-1"); code != 200 {
		t.Fatal("replay with a key", code, raw)
	}
	if code, _, raw := l.replay(l.acmeUser, l.acmeUserCSRF, "mcp-read", "click-1"); code != 409 || !strings.Contains(raw, "replay_already_attempted") {
		t.Fatal("the same key replayed again", code, raw)
	}
	if n := l.calls() - before; n != 1 {
		t.Fatal("two replays under one key reached the server", n)
	}

	// Another organization cannot replay acme's operation.
	if code, _, raw := l.replay(l.globexUser, l.globexUserCSRF, "mcp-read", ""); code != 409 && code != 403 {
		t.Fatal("globex replayed acme's MCP operation", code, raw)
	}

	// Access is decided today: with the grant gone, the replay runs and is
	// refused like a call of the team would be, and the server sees nothing.
	editLiveConfig(l.s, func(c *config.Config) {
		c.MCPExecution.Servers[0].Tools = c.MCPExecution.Servers[0].Tools[1:]
	})
	before = l.calls()
	if code, done, raw := l.replay(l.acmeUser, l.acmeUserCSRF, "mcp-read", ""); code != 200 || done.Status != 404 || l.calls() != before {
		t.Fatal("replay of a tool the team lost", code, raw)
	}

	// With the flag off again the route refuses MCP operations, and the
	// records stay.
	l.replayFlag(false)
	if code, _, raw := l.replay(l.acmeUser, l.acmeUserCSRF, "mcp-list", ""); code != 404 || !strings.Contains(raw, "feature_disabled") {
		t.Fatal("replay with the flag off", code, raw)
	}
}

// With stored_content_redaction, the record of a call whose arguments the
// redaction rewrote holds markers, not what was sent: its replay is refused
// with the reason and the server sees no call, while a call the redaction
// left alone replays.
func TestMCPReplayRedactedArgumentsPostgres(t *testing.T) {
	l := newMCPReplayLab(t)
	l.replayFlag(true)
	editLiveConfig(l.s, func(c *config.Config) { c.Features["stored_content_redaction"] = true })
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+l.acmeTeam, `{"purposes":["audit","evaluation"],"max_bytes":4096,"redaction":{"level":"essential"}}`); got.Code != 200 {
		t.Fatal("policy", got.Code, got.Body.String())
	}
	// The lab's input guardrail masks e-mail addresses before the call, so
	// the record keeps what was sent; a CPF reaches the server and only the
	// stored content redaction rewrites it.
	l.mcp("POST", "/v1/mcp/servers/weather/tools/call", "mcp-pii", `{"name":"forecast","arguments":{"city":"CPF 529.982.247-25"}}`)
	l.call("mcp-clean", "forecast")
	if code, rec, raw := l.reveal(l.acmeUser, l.captureID(l.acmeTeam, "mcp-pii")); code != 200 || rec.RequestSent == nil || strings.Contains(raw, "529.982.247-25") || !strings.Contains(rec.RequestSent.Body, "[BR_CPF_1]") {
		t.Fatal("the record of a call with a CPF", code, raw)
	}
	l.refused("mcp-pii", "arguments were redacted at capture")
	before := l.calls()
	if code, done, raw := l.replay(l.acmeUser, l.acmeUserCSRF, "mcp-clean", ""); code != 200 || done.Status != 200 || l.calls() != before+1 {
		t.Fatal("replay of a call the redaction left alone", code, raw)
	}
}

// A code mode run's steps share the run's request ID and are not
// operations a replay resends: none is recorded, where each step wrote a
// record of its own under that one request ID.
func TestMCPReplayCodeModeStepsNotCapturedPostgres(t *testing.T) {
	l := newMCPReplayLab(t)
	l.replayFlag(true)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"extensions", "extension_javascript", "mcp_code_mode"} {
			c.Features[f] = true
		}
	})
	before := l.calls()
	l.mcp("POST", "/v1/mcp/code/execute", "mcp-code", `{"program":"tools.call(\"weather\", \"forecast\", {city: \"Lisbon\"}); return tools.call(\"weather\", \"forecast\", {city: \"Porto\"}).content[0].text;"}`)
	if n := l.calls() - before; n != 2 {
		t.Fatal("the run's steps reached the server", n)
	}
	// A direct call of the same key is recorded: the policy keeps MCP
	// operations.
	l.call("mcp-direct", "forecast")
	l.captureID(l.acmeTeam, "mcp-direct")
	if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id='mcp-code'`); n != 0 {
		t.Fatal("a code mode run's steps were recorded", n)
	}
}

// A console-managed server's review pins the annotations of the snapshot
// it approves: a replayed call is checked against them, a review made
// without them refuses it, and a change since the review is drift.
func TestMCPReplayReviewedServerPostgres(t *testing.T) {
	l := newMCPReplayLab(t)
	url := l.s.base.MCPExecution.Servers[0].EndpointURL
	editLiveConfig(l.s, func(c *config.Config) { c.Features["mcp_connect"] = true })
	if got := l.asAdmin("POST", "/api/v1/admin/mcp/managed-servers", `{"id":"reviewed","name":"Reviewed","endpoint_url":"`+url+`","auth":"none"}`); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	review := func(version int64) {
		t.Helper()
		var snap struct {
			SnapshotID int64                   `json:"snapshot_id"`
			Tools      []store.MCPSnapshotTool `json:"tools"`
		}
		tested := l.asAdmin("POST", "/api/v1/admin/mcp/managed-servers/reviewed/test", "")
		if json.Unmarshal(tested.Body.Bytes(), &snap) != nil || tested.Code != 200 {
			t.Fatal(tested.Code, tested.Body.String())
		}
		if got := l.asAdmin("POST", "/api/v1/admin/mcp/managed-servers/reviewed/approve", `{"snapshot_id":`+jsonInt(snap.SnapshotID)+`,"version":`+jsonInt(version)+`,"tools":[{"name":"forecast","allowed_team_ids":["`+l.acmeTeam+`"]}]}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	call := func(id string) {
		l.mcp("POST", "/v1/mcp/servers/reviewed/tools/call", id, `{"name":"forecast","arguments":{"city":"Porto"}}`)
		l.captureID(l.acmeTeam, id)
	}
	// Reviewed with the flag off, the snapshot pins no annotations.
	review(0)
	l.replayFlag(true)
	call("rev-1")
	l.refused("rev-1", "in the snapshot its review approved")
	// Reviewed again with the flag on, the snapshot pins them.
	review(1)
	call("rev-2")
	before := l.calls()
	if code, done, raw := l.replay(l.acmeUser, l.acmeUserCSRF, "rev-2", ""); code != 200 || done.Status != 200 || l.calls() != before+1 {
		t.Fatal("replay on a reviewed server", code, raw)
	}
	// The server declares the tool otherwise after the review: drift. The
	// listing still matches the approved schema, so the tool itself runs.
	l.up.setAnnotations("forecast", map[string]any{"readOnlyHint": true, "destructiveHint": false})
	l.refused("rev-2", "annotations changed since it was called")
	call("rev-3")
	l.refused("rev-3", "changed since its review approved them")
}

// The gateway's own server (management_mcp) replays like any other. Its
// read tools declare readOnlyHint true, so a recorded call of one replays,
// as the replaying operator: that operator's console user, through the
// same session and route checks, with no mcp:management scope. A proposal
// tool declares readOnlyHint false, so its call is refused and no proposal
// is stored; a replay from a sign-in that names no console user is refused.
func TestMCPReplayGatewayToolsPostgres(t *testing.T) {
	l := newMCPReplayLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"management_mcp", "identity_ownership", "identity_management"} {
			c.Features[f] = true
		}
		c.ManagementMCP.Writes = config.ManagementMCPWritesPropose
	})
	l.replayFlag(true)
	adminID, secret := l.user(`{"name":"Replay admin","role":"admin"}`)
	adminCookie, adminCSRF := l.login(secret)
	managerID, secret := l.user(`{"name":"Acme manager","role":"team_admin","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	managerCookie, managerCSRF := l.login(secret)
	keys := 0
	key := func(owner, scopes string) (string, string) {
		t.Helper()
		keys++
		body := `{"alias":"replay-` + strconv.Itoa(keys) + `","kind":"service_account","principal":"agent","team":"` + l.acmeTeam + `","allowed_models":["public"],"scopes":` + scopes
		if owner != "" {
			body += `,"owner":{"kind":"user","id":"` + owner + `"}`
		}
		got := l.asAdmin("POST", "/api/admin/keys", body+`}`)
		var k struct {
			Key    struct{ ID string } `json:"key"`
			Secret string              `json:"secret"`
		}
		if json.Unmarshal(got.Body.Bytes(), &k) != nil || k.Secret == "" {
			t.Fatal("key", got.Code, got.Body.String())
		}
		return k.Key.ID, k.Secret
	}
	const management = `["mcp:read","mcp:execute","mcp:management"]`
	_, adminKey := key(adminID, management)
	_, managerKey := key(managerID, management)
	target, _ := key("", `["mcp:read"]`)
	call := func(token, requestID, tool, args string) string {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/mcp/servers/m7gtw/tools/call", strings.NewReader(`{"name":"`+tool+`","arguments":`+args+`}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", requestID)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
		l.s.awaitAfterResponse(t.Context())
		if w.Code != 200 || strings.Contains(w.Body.String(), `"isError":true`) {
			t.Fatal(requestID, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	// The admin's key lists both organizations' teams; the manager's only
	// its own.
	if got := call(adminKey, "m7-teams", "list_teams", `{}`); !strings.Contains(got, l.acmeTeam) || !strings.Contains(got, l.globTeam) {
		t.Fatal("the admin's teams", got)
	}
	call(managerKey, "m7-propose", "propose_revoke_key", `{"key_id":"`+target+`"}`)
	proposals := l.count(`SELECT count(*) FROM gateway_ask_ai_proposals`)
	if proposals != 1 {
		t.Fatal("proposals stored", proposals)
	}
	// The record keeps the annotations the gateway declares for its tool.
	for id, want := range map[string]string{
		"m7-teams":   `"annotations":{"readOnlyHint":true,"destructiveHint":false}`,
		"m7-propose": `"annotations":{"readOnlyHint":false,"destructiveHint":true}`,
	} {
		if code, rec, raw := l.reveal(adminCookie, l.captureID(l.acmeTeam, id)); code != 200 || rec.RequestSent == nil || !strings.Contains(rec.RequestSent.Body, `"server":"m7gtw"`) || !strings.Contains(rec.RequestSent.Body, want) {
			t.Fatal("the record of "+id, code, raw)
		}
	}

	// A read tool replays as the operator: the manager's replay of the
	// admin's call lists the manager's team alone, as the manager's own
	// call would, and is a request of the manager with origin replay.
	code, done, raw := l.replay(managerCookie, managerCSRF, "m7-teams", "")
	if code != 200 || done.Status != 200 || done.Origin != "replay" || !strings.Contains(done.Output, l.acmeTeam) || strings.Contains(done.Output, l.globTeam) {
		t.Fatal("the manager's replay of a read tool", code, raw)
	}
	if n := l.count(`SELECT count(*) FROM gateway_mcp_executions WHERE request_id=$1 AND server_kind='gateway' AND operation='tools/call' AND tool_name='list_teams'`, done.RequestID); n != 1 {
		t.Fatal("the replay's execution record", n)
	}
	l.waitFor("the replay's usage event", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND origin='replay' AND parent_request_id='m7-teams' AND key_id LIKE 'replay:%'`, done.RequestID) == 1
	})
	if code, done, raw := l.replay(adminCookie, adminCSRF, "m7-teams", ""); code != 200 || done.Status != 200 || !strings.Contains(done.Output, l.globTeam) {
		t.Fatal("the admin's replay of a read tool", code, raw)
	}

	// A tool the operator's role does not pass is not offered to the
	// replay either: the session checks are the operator's own.
	listing := httptest.NewRequest("GET", "/v1/mcp/servers/m7gtw/tools", nil)
	listing.Header.Set("Authorization", "Bearer "+adminKey)
	listed := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(mcpExecutionRecorder{listed}, listing)
	denied := ""
	for _, name := range []string{"list_feature_flags", "list_providers", "list_models", "provider_health", "list_guardrails", "list_keys", "search_request_logs", "usage_report"} {
		if strings.Contains(listed.Body.String(), `"name":"`+name+`"`) && adminProviderRequest(l.s, "GET", managementRoutes[name], managerCookie, "", "").Code == 403 {
			denied = name
			break
		}
	}
	if denied == "" {
		t.Fatal("no read tool a team administrator's role refuses", listed.Body.String())
	}
	call(adminKey, "m7-denied", denied, `{}`)
	if code, done, raw := l.replay(managerCookie, managerCSRF, "m7-denied", ""); code != 200 || done.Status != 404 {
		t.Fatal("the manager's replay of "+denied, code, raw)
	}
	if code, done, raw := l.replay(adminCookie, adminCSRF, "m7-denied", ""); code != 200 || done.Status != 200 {
		t.Fatal("the admin's replay of "+denied, code, raw)
	}

	// A proposal tool is never replayed, and stores nothing.
	if code, _, raw := l.replay(managerCookie, managerCSRF, "m7-propose", ""); code != 409 || !strings.Contains(raw, "content_not_replayable") || !strings.Contains(raw, "not declared read-only (readOnlyHint) when it was called") {
		t.Fatal("replay of a proposal", code, raw)
	}
	if n := l.count(`SELECT count(*) FROM gateway_ask_ai_proposals`); n != proposals {
		t.Fatal("a replay stored a proposal", n)
	}

	// A record that claimed the proposal tool read-only is still refused,
	// by the tool as the gateway declares it now, and stores nothing.
	claimed := mcpclient.Hints{ReadOnly: mcpclient.HintTrue, Destructive: mcpclient.HintFalse}
	forged := httptest.NewRequest("POST", "/api/v1/admin/requests/m7-propose/replay", nil)
	forged.Header.Set("Cookie", managerCookie)
	out, err := l.s.mcpReplayDispatch(t.Context(), forged, l.acmeTeam, "m7-propose", eehooks.MCPReplayOperation{Server: "m7gtw", Method: "tools/call", Tool: "propose_revoke_key", Arguments: json.RawMessage(`{"key_id":"` + target + `"}`), Annotations: &claimed})
	if err != nil || out.Code != 409 || !strings.Contains(out.Body.String(), "mcp_replay_refused") || !strings.Contains(out.Body.String(), "by its server now") {
		t.Fatal("a proposal replayed against a record claiming it read-only", err, out.Code, out.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_ask_ai_proposals`); n != proposals {
		t.Fatal("a replay stored a proposal", n)
	}

	// The shared console token names no console user to run as.
	if code, _, raw := l.replay(l.admin, l.csrf, "m7-teams", ""); code != 409 || !strings.Contains(raw, "content_not_replayable") || !strings.Contains(raw, "named console user") {
		t.Fatal("replay from the shared token", code, raw)
	}
}

// Every read tool of the gateway's own server declares itself read-only
// and not destructive, so its calls replay; every proposal tool declares
// itself not read-only, so a replayed call of one is refused by the tool as
// it is now, even against a record that would say otherwise.
func TestMCPReplayGatewayToolHints(t *testing.T) {
	readOnly := mcpclient.Hints{ReadOnly: mcpclient.HintTrue, Destructive: mcpclient.HintFalse}
	tools := (&Server{}).managementTools(&config.Config{Features: map[string]bool{}})
	if len(tools) != len(config.ManagementMCPToolNames()) {
		t.Fatal("tools", len(tools))
	}
	for _, tool := range tools {
		hints := tool.hints()
		listed, _ := json.Marshal(tool.listed(false)["annotations"])
		if !strings.Contains(string(listed), `"readOnlyHint":`+strconv.FormatBool(hints.ReadOnly == mcpclient.HintTrue)) {
			t.Fatalf("%s lists %s, declares %+v", tool.name, listed, hints)
		}
		refusal := eehooks.MCPReplayRefusal(eehooks.MCPReplayCheck{Captured: readOnly, Live: hints})
		switch config.ManagementMCPToolGroup(tool.name) {
		case config.ManagementMCPGroupRead:
			if hints != readOnly || refusal != "" {
				t.Fatalf("%s: %+v, %q", tool.name, hints, refusal)
			}
		default:
			if hints.ReadOnly == mcpclient.HintTrue || refusal == "" {
				t.Fatalf("%s replays: %+v", tool.name, hints)
			}
		}
	}
}

// The artifact tools of the gateway's own server (artifacts) declare their
// annotations and replay by them. artifact_list and artifact_find are
// read-only: a replay runs them as the replaying operator, who sees only
// the pages that operator may open. artifact_publish, artifact_share and
// artifact_delete are not: a replay of one is refused by its record and,
// against a record forged to say read-only, by the tool as the gateway
// declares it now, and no page changes either way.
func TestMCPReplayArtifactToolsPostgres(t *testing.T) {
	l := newMCPReplayLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"artifacts", "identity_ownership", "identity_management", "organizations", "organization_management", "granular_rbac"} {
			c.Features[f] = true
		}
	})
	l.replayFlag(true)
	ownerID, secret := l.user(`{"name":"Page owner","role":"user","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	_, secret = l.user(`{"name":"Capture reader","role":"admin"}`)
	adminCookie, _ := l.login(secret)
	operatorID, secret := l.user(`{"name":"Replay operator","role":"team_admin","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	operatorCookie, operatorCSRF := l.login(secret)
	keys := 0
	key := func(owner string) string {
		t.Helper()
		keys++
		body := `{"alias":"art-replay-` + strconv.Itoa(keys) + `","kind":"service_account","principal":"agent","team":"` + l.acmeTeam + `","allowed_models":["public"],"scopes":["mcp:read","mcp:execute","mcp:artifacts"],"owner":{"kind":"user","id":"` + owner + `"}}`
		got := l.asAdmin("POST", "/api/admin/keys", body)
		var k struct {
			Secret string `json:"secret"`
		}
		if json.Unmarshal(got.Body.Bytes(), &k) != nil || k.Secret == "" {
			t.Fatal("key", got.Code, got.Body.String())
		}
		return k.Secret
	}
	ownerKey, operatorKey := key(ownerID), key(operatorID)
	call := func(token, requestID, tool, args string) map[string]any {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/mcp/servers/m7gtw/tools/call", strings.NewReader(`{"name":"`+tool+`","arguments":`+args+`}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", requestID)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
		l.s.awaitAfterResponse(t.Context())
		var out struct {
			Result struct {
				IsError    bool           `json:"isError"`
				Structured map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Result.IsError {
			t.Fatal(requestID, w.Code, w.Body.String())
		}
		return out.Result.Structured
	}
	publish := func(token, requestID, title, visibility string) string {
		t.Helper()
		got := call(token, requestID, "artifact_publish", `{"title":"`+title+`","format":"markdown","content":"# `+title+`","visibility":"`+visibility+`"}`)
		id, _ := got["id"].(string)
		if id == "" {
			t.Fatal("publish", requestID, got)
		}
		return id
	}
	private := publish(ownerKey, "art-publish", "Owner private plan", "private")
	shared := publish(ownerKey, "art-publish-2", "Owner team plan", "private")
	doomed := publish(ownerKey, "art-publish-3", "Owner draft", "private")
	publish(operatorKey, "art-publish-4", "Operator plan", "private")
	call(ownerKey, "art-share", "artifact_share", `{"artifact_id":"`+shared+`","visibility":"team"}`)
	call(ownerKey, "art-delete", "artifact_delete", `{"artifact_id":"`+doomed+`"}`)
	call(ownerKey, "art-list", "artifact_list", `{}`)
	call(ownerKey, "art-find", "artifact_find", `{"query":"plan"}`)
	pages := func() string {
		var state string
		if err := l.sql.QueryRow(t.Context(), `SELECT coalesce(string_agg(id||':'||visibility||':'||version, ',' ORDER BY id), '') FROM gateway_artifacts`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before, audits := pages(), l.count(`SELECT count(*) FROM gateway_control_audit WHERE action LIKE 'artifacts.%'`)

	// The record keeps the annotations the gateway declares for each tool.
	for id, want := range map[string]string{
		"art-list":    `"annotations":{"readOnlyHint":true,"destructiveHint":false}`,
		"art-find":    `"annotations":{"readOnlyHint":true,"destructiveHint":false}`,
		"art-publish": `"annotations":{"readOnlyHint":false,"destructiveHint":true}`,
		"art-share":   `"annotations":{"readOnlyHint":false,"destructiveHint":true}`,
		"art-delete":  `"annotations":{"readOnlyHint":false,"destructiveHint":true}`,
	} {
		if code, rec, raw := l.reveal(adminCookie, l.captureID(l.acmeTeam, id)); code != 200 || rec.RequestSent == nil || !strings.Contains(rec.RequestSent.Body, `"server":"m7gtw"`) || !strings.Contains(rec.RequestSent.Body, want) {
			t.Fatal("the record of "+id, code, raw)
		}
	}

	// A published page stays out of the record, which keeps its size only:
	// the record's readers are not the page's audience.
	if code, rec, raw := l.reveal(adminCookie, l.captureID(l.acmeTeam, "art-publish")); code != 200 || rec.RequestSent == nil || strings.Contains(rec.RequestSent.Body, `"content":"`) || strings.Contains(raw, "# Owner private plan") || !strings.Contains(rec.RequestSent.Body, `"omitted_bytes":{"content":20}`) || !strings.Contains(rec.RequestSent.Body, `"title":"Owner private plan"`) {
		t.Fatal("the record of a publish holds the page", code, raw)
	}

	// Through the MCP endpoint the ingress hands the facade the call it
	// decoded, and a page past 72 KiB is read on past the first bound: the
	// record keeps the page's size on that path too, never the page, and
	// is never replayed.
	session := rpcCall(l.s, t.Context(), "POST", mgmtPath, ownerKey, "", initializeBody).Header().Get("Mcp-Session-Id")
	if session == "" {
		t.Fatal("initialize")
	}
	for requestID, size := range map[string]int{"art-publish-ingress": 20, "art-publish-large": 100 << 10} {
		content := strings.Repeat("q", size)
		r := httptest.NewRequest("POST", mgmtPath, strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"artifact_publish","arguments":{"title":"Ingress page","format":"markdown","content":"`+content+`","visibility":"private"}}}`))
		for k, v := range map[string]string{"Authorization": "Bearer " + ownerKey, "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Mcp-Session-Id": session, "MCP-Protocol-Version": "2025-11-25", "X-Request-Id": requestID} {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(t.Context())
		if reply := decodeRPC(t, w); w.Code != 200 || reply.Error != nil || strings.Contains(string(reply.Result), `"isError":true`) {
			t.Fatal(requestID, w.Code, w.Body.String())
		}
		code, rec, raw := l.reveal(adminCookie, l.captureID(l.acmeTeam, requestID))
		if code != 200 || rec.RequestSent == nil || strings.Contains(raw, content) || strings.Contains(rec.RequestSent.Body, `"content":"`) || !strings.Contains(rec.RequestSent.Body, `"omitted_bytes":{"content":`+strconv.Itoa(size)+`}`) || !strings.Contains(rec.RequestSent.Body, `"title":"Ingress page"`) {
			t.Fatal("the record of a publish through the MCP endpoint holds the page", requestID, code, raw)
		}
		state := pages()
		if code, _, raw := l.replay(operatorCookie, operatorCSRF, requestID, ""); code != 409 || !strings.Contains(raw, "content_not_replayable") {
			t.Fatal("replay of "+requestID, code, raw)
		}
		if pages() != state {
			t.Fatal("a refused replay of " + requestID + " changed the pages")
		}
	}
	before, audits = pages(), l.count(`SELECT count(*) FROM gateway_control_audit WHERE action LIKE 'artifacts.%'`)

	// A read replays as the operator, who holds no mcp:artifacts key of
	// the owner: the operator's own pages and the page shared with the
	// team, never the owner's private ones.
	for _, id := range []string{"art-list", "art-find"} {
		code, done, raw := l.replay(operatorCookie, operatorCSRF, id, "")
		if code != 200 || done.Status != 200 || done.Origin != "replay" {
			t.Fatal("the operator's replay of "+id, code, raw)
		}
		if strings.Contains(done.Output, private) || strings.Contains(done.Output, "Owner private plan") || strings.Contains(done.Output, doomed) {
			t.Fatal("a replay showed the operator a page it may not open", id, done.Output)
		}
		if id == "art-find" && (!strings.Contains(done.Output, "Operator plan") || !strings.Contains(done.Output, shared)) {
			t.Fatal("the operator's replay of find", done.Output)
		}
		if id == "art-list" && !strings.Contains(done.Output, "Operator plan") {
			t.Fatal("the operator's replay of list", done.Output)
		}
		if n := l.count(`SELECT count(*) FROM gateway_mcp_executions WHERE request_id=$1 AND server_kind='gateway' AND operation='tools/call'`, done.RequestID); n != 1 {
			t.Fatal("the replay's execution record", id, n)
		}
	}

	// A write is refused by its record, and by the tool as it is now
	// against a record that claims it read-only.
	claimed := mcpclient.Hints{ReadOnly: mcpclient.HintTrue, Destructive: mcpclient.HintFalse}
	for id, sent := range map[string]eehooks.MCPReplayOperation{
		"art-publish": {Tool: "artifact_publish", Arguments: json.RawMessage(`{"title":"Replayed","format":"markdown","content":"x","artifact_id":"` + private + `"}`)},
		"art-share":   {Tool: "artifact_share", Arguments: json.RawMessage(`{"artifact_id":"` + shared + `","visibility":"private"}`)},
		"art-delete":  {Tool: "artifact_delete", Arguments: json.RawMessage(`{"artifact_id":"` + shared + `"}`)},
	} {
		if code, _, raw := l.replay(operatorCookie, operatorCSRF, id, ""); code != 409 || !strings.Contains(raw, "content_not_replayable") || !strings.Contains(raw, "not declared read-only (readOnlyHint) when it was called") {
			t.Fatal("replay of "+id, code, raw)
		}
		sent.Server, sent.Method, sent.Annotations = "m7gtw", "tools/call", &claimed
		forged := httptest.NewRequest("POST", "/api/v1/admin/requests/"+id+"/replay", nil)
		forged.Header.Set("Cookie", operatorCookie)
		out, err := l.s.mcpReplayDispatch(t.Context(), forged, l.acmeTeam, id, sent)
		if err != nil || out.Code != 409 || !strings.Contains(out.Body.String(), "mcp_replay_refused") || !strings.Contains(out.Body.String(), "by its server now") {
			t.Fatal(id+" replayed against a record claiming it read-only", err, out.Code, out.Body.String())
		}
	}
	if after := pages(); after != before {
		t.Fatalf("a refused replay changed the pages:\n%s\n%s", before, after)
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action LIKE 'artifacts.%'`); n != audits {
		t.Fatal("a refused replay wrote an audit row", n, audits)
	}
}

// Every artifact tool declares the annotations its effect has: list and
// find read-only, publish, share and delete not read-only and destructive
// (publish replaces a page in place, share can narrow who opens it), so
// only the reads replay.
func TestMCPReplayArtifactToolHints(t *testing.T) {
	if eehooks.ArtifactTools == nil {
		t.Fatal("the artifacts module is not linked into the tests")
	}
	c := &config.Config{Features: map[string]bool{"artifacts": true}}
	all := eehooks.ArtifactActor{UserID: "u", Publish: true, Share: true, Manage: true, ManageAll: true}
	readOnly := mcpclient.Hints{ReadOnly: mcpclient.HintTrue, Destructive: mcpclient.HintFalse}
	want := map[string]mcpclient.Hints{
		"artifact_list":    readOnly,
		"artifact_find":    readOnly,
		"artifact_publish": {ReadOnly: mcpclient.HintFalse, Destructive: mcpclient.HintTrue},
		"artifact_share":   {ReadOnly: mcpclient.HintFalse, Destructive: mcpclient.HintTrue},
		"artifact_delete":  {ReadOnly: mcpclient.HintFalse, Destructive: mcpclient.HintTrue},
	}
	tools := (&Server{}).artifactTools(c, all)
	if len(tools) != len(want) {
		t.Fatal("tools", len(tools))
	}
	for _, tool := range tools {
		hints, ok := want[tool.name]
		if !ok || tool.hints() != hints {
			t.Fatalf("%s declares %+v, want %+v", tool.name, tool.hints(), hints)
		}
		listed, _ := json.Marshal(tool.listed(false)["annotations"])
		if !strings.Contains(string(listed), `"readOnlyHint":`+strconv.FormatBool(hints.ReadOnly == mcpclient.HintTrue)) || !strings.Contains(string(listed), `"destructiveHint":`+strconv.FormatBool(hints.Destructive == mcpclient.HintTrue)) {
			t.Fatalf("%s lists %s", tool.name, listed)
		}
		refusal := eehooks.MCPReplayRefusal(eehooks.MCPReplayCheck{Captured: readOnly, Live: hints})
		if (refusal == "") != (hints == readOnly) {
			t.Fatalf("%s: replay refusal %q", tool.name, refusal)
		}
	}
}

// The same contract against an upstream built with the official server SDK
// (@modelcontextprotocol/server 2.5.0, testdata/mcp-apps-sdk), on both
// protocol revisions: a read-only tool replays and the server runs exactly
// one more call; a tool without the hint, with readOnlyHint false or with
// destructiveHint true is refused and its counter does not move; an
// annotation changed between the call and the replay is refused. Opt in
// with GATEWAY_MCP_APPS_SDK_MODULES, as TestMCPAppsOfficialSDK.
func TestMCPReplayOfficialSDK(t *testing.T) {
	modules := os.Getenv("GATEWAY_MCP_APPS_SDK_MODULES")
	if modules == "" {
		t.Skip("set GATEWAY_MCP_APPS_SDK_MODULES to node_modules installed from testdata/mcp-apps-sdk/package-lock.json")
	}
	node := os.Getenv("GATEWAY_MCP_APPS_SDK_NODE")
	if node == "" {
		node = "node"
	}
	dir := t.TempDir()
	for _, name := range []string{"replay-server.mjs", "package.json"} {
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
	ctx, cancel := context.WithCancel(context.Background())
	server := exec.CommandContext(ctx, node, filepath.Join(dir, "replay-server.mjs"))
	server.Cancel = func() error { return server.Process.Signal(os.Interrupt) }
	server.WaitDelay = 10 * time.Second
	stdout, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = server.Wait() })
	listening := make(chan string, 1)
	go func() {
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			if port, ok := strings.CutPrefix(lines.Text(), "listening "); ok {
				listening <- port
			}
		}
	}()
	var base string
	select {
	case port := <-listening:
		base = "http://127.0.0.1:" + port
	case <-time.After(60 * time.Second):
		t.Fatal("the SDK server did not start")
	}
	counts := func() map[string]int {
		t.Helper()
		resp, err := http.Get(base + "/control/calls")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := map[string]int{}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	declare := func(tool, annotations string) {
		t.Helper()
		resp, err := http.Post(base+"/control/annotations", "application/json", strings.NewReader(`{"tool":"`+tool+`","annotations":`+annotations+`}`))
		if err != nil || resp.StatusCode != 204 {
			t.Fatal("annotations", resp, err)
		}
		_ = resp.Body.Close()
	}
	total := func() int {
		n := 0
		for _, v := range counts() {
			n += v
		}
		return n
	}
	tools := []string{"forecast", "log_visit", "save_note", "delete_city", "flip"}
	l := newMCPReplayLabWith(t, base+"/mcp", total, tools...)
	l.replayFlag(true)
	for _, policy := range []string{"2025-11-25", "2026-07-28"} {
		editLiveConfig(l.s, func(c *config.Config) {
			c.Features["mcp_protocol_2026_07_28"] = policy != "2025-11-25"
			c.MCPExecution.ProtocolVersion = policy
		})
		declare("flip", `{"readOnlyHint":true}`)
		for _, tool := range tools {
			l.call(policy+"-"+tool, tool)
			l.captureID(l.acmeTeam, policy+"-"+tool)
		}
		before := counts()
		code, done, raw := l.replay(l.acmeUser, l.acmeUserCSRF, policy+"-forecast", "")
		after := counts()
		if code != 200 || done.Status != 200 || !strings.Contains(done.Output, "forecast ran for Lisbon") || after["forecast"] != before["forecast"]+1 || total() != sumOf(before)+1 {
			t.Fatal(policy, "replay of the read-only tool", code, raw, before, after)
		}
		l.refused(policy+"-log_visit", "not declared read-only (readOnlyHint) when it was called")
		l.refused(policy+"-save_note", "not declared read-only (readOnlyHint) when it was called")
		l.refused(policy+"-delete_city", "not declared read-only (readOnlyHint) when it was called")
		declare("flip", `{"readOnlyHint":false}`)
		l.refused(policy+"-flip", "by its server now")
		declare("flip", `{"readOnlyHint":true,"destructiveHint":true}`)
		l.refused(policy+"-flip", "declared destructive (destructiveHint) by its server now")
		t.Logf("%s: the SDK server ran %v", policy, counts())
	}
}

func sumOf(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}
