package gateway

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/testwait"
)

// appServer is an upstream MCP server with MCP Apps: tools that carry
// _meta.ui, ui:// resources, and a record of what the gateway declared.
type appServer struct {
	tools     []map[string]any
	resources []map[string]any
	mu        sync.Mutex
	documents map[string]map[string]any
	declared  []bool
	// traceparents records the traceparent of each request, by method.
	traceparents map[string][]string
	calls        atomic.Int32
	reads        atomic.Int32
	// down answers every request 503; unlisted fails tools/list alone.
	down, unlisted atomic.Bool
	// sessions counts the gateway's upstream sessions (initialize).
	sessions atomic.Int32
	// holdReads keeps each read until its client goes away; arrived closes
	// when the first held read has reached the server.
	holdReads   atomic.Bool
	arrived     chan struct{}
	arrivedOnce sync.Once
	// gate, when set, holds each read until it is closed, then serves it.
	gate chan struct{}
}

// holdUntil holds the reads that arrive from now on until release closes.
func (a *appServer) holdUntil(release chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gate = release
}

func (a *appServer) document(uri string, item map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.documents[uri] = item
}

// addTool adds a tool to the server's listing.
func (a *appServer) addTool(tool map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tools = append(a.tools, tool)
}

// grantApps grants tools of a fixture server to the platform team.
func grantApps(s *Server, server string, names ...string) {
	for i := range s.base.MCPExecution.Servers {
		if trust := &s.base.MCPExecution.Servers[i]; trust.ID == server {
			for _, name := range names {
				trust.Tools = append(trust.Tools, config.MCPToolGrant{Name: name, AllowedTeamIDs: []string{"platform"}})
			}
		}
	}
}

func (a *appServer) declarations() []bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]bool(nil), a.declared...)
}

func (a *appServer) serve(t *testing.T) *httptest.Server {
	a.arrived = make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		if a.down.Load() {
			w.WriteHeader(503)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name         string `json:"name"`
				URI          string `json:"uri"`
				Capabilities struct {
					Extensions map[string]struct {
						MIMETypes []string `json:"mimeTypes"`
					} `json:"extensions"`
				} `json:"capabilities"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		a.mu.Lock()
		if a.traceparents == nil {
			a.traceparents = map[string][]string{}
		}
		a.traceparents[q.Method] = append(a.traceparents[q.Method], r.Header.Get("traceparent"))
		a.mu.Unlock()
		var result any
		switch q.Method {
		case "notifications/initialized", "notifications/cancelled":
			w.WriteHeader(202)
			return
		case "initialize":
			a.sessions.Add(1)
			ui := q.Params.Capabilities.Extensions["io.modelcontextprotocol/ui"]
			a.mu.Lock()
			a.declared = append(a.declared, reflect.DeepEqual(ui.MIMETypes, []string{"text/html;profile=mcp-app"}))
			a.mu.Unlock()
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}}}
		case "tools/list":
			if a.unlisted.Load() {
				w.WriteHeader(500)
				return
			}
			a.mu.Lock()
			result = map[string]any{"tools": append([]map[string]any(nil), a.tools...)}
			a.mu.Unlock()
		case "resources/list":
			result = map[string]any{"resources": a.resources}
		case "resources/read":
			a.reads.Add(1)
			if a.holdReads.Load() {
				a.arrivedOnce.Do(func() { close(a.arrived) })
				testwait.Gone(t, r)
				return
			}
			a.mu.Lock()
			gate := a.gate
			a.mu.Unlock()
			if gate != nil {
				a.arrivedOnce.Do(func() { close(a.arrived) })
				testwait.Hold(t, r, gate, "the release of a held read")
			}
			a.mu.Lock()
			item, ok := a.documents[q.Params.URI]
			a.mu.Unlock()
			if !ok {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "error": map[string]any{"code": -32002, "message": "Resource not found"}})
				return
			}
			content := map[string]any{"uri": q.Params.URI}
			for k, v := range item {
				content[k] = v
			}
			result = map[string]any{"contents": []any{content}}
		case "tools/call":
			a.calls.Add(1)
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "ran " + q.Params.Name}}}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "upstream")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func appTool(name string, meta map[string]any) map[string]any {
	tool := map[string]any{"name": name, "description": "tool " + name, "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}}}
	if meta != nil {
		tool["_meta"] = meta
	}
	return tool
}

const (
	appMIME          = "text/html;profile=mcp-app"
	appOutsiderToken = "gw_outsider_apps_token_with_enough_entropy"
	alphaWidget      = "<!doctype html><html><body>alpha widget, private note</body></html>"
	betaWidget       = "<!doctype html><html><body>beta widget</body></html>"
)

// appsFixture composes three servers. alpha and beta both have a tool show
// that names ui://widget/app.html and an app-only tool refresh; alpha has a
// tool granted to another team that names ui://admin/panel.html; gamma is
// granted to another team entirely.
func appsFixture(t *testing.T) (*Server, map[string]*appServer) {
	t.Helper()
	db, databaseURL := isolatedPostgresStore(t)
	// The observability tests read the request log rows.
	t.Setenv("TEST_APPS_DATABASE_URL", databaseURL)
	ui := func(uri string) map[string]any { return map[string]any{"ui": map[string]any{"resourceUri": uri}} }
	appOnly := map[string]any{"ui": map[string]any{"visibility": []string{"app"}}}
	servers := map[string]*appServer{
		"alpha": {
			tools: []map[string]any{appTool("show", ui("ui://widget/app.html")), appTool("refresh", appOnly), appTool("admin", ui("ui://admin/panel.html")), appTool("plain", nil), appTool("old", map[string]any{"ui/resourceUri": "ui://widget/flat.html", "vendor/secret": "internal note"})},
			resources: []map[string]any{
				{"uri": "ui://widget/app.html", "name": "Widget", "mimeType": appMIME, "_meta": map[string]any{"ui": map[string]any{"prefersBorder": true, "permissions": map[string]any{"camera": map[string]any{}}}, "vendor/note": "dropped"}},
				{"uri": "ui://admin/panel.html", "name": "Admin", "mimeType": appMIME},
				{"uri": "file:///notes.txt", "name": "Notes", "mimeType": "text/plain"},
			},
			documents: map[string]map[string]any{
				"ui://widget/app.html":  {"mimeType": appMIME, "text": alphaWidget, "_meta": map[string]any{"ui": map[string]any{"prefersBorder": true, "permissions": map[string]any{"camera": map[string]any{}}}}},
				"ui://widget/flat.html": {"mimeType": appMIME, "text": "<!doctype html><p>flat</p>"},
				"ui://admin/panel.html": {"mimeType": appMIME, "text": "<!doctype html><p>admin</p>"},
				"file:///notes.txt":     {"mimeType": "text/plain", "text": "notes"},
			},
		},
		"beta": {
			tools:     []map[string]any{appTool("show", ui("ui://widget/app.html")), appTool("refresh", appOnly), appTool("ping_beta", appOnly)},
			resources: []map[string]any{{"uri": "ui://widget/app.html", "name": "Widget", "mimeType": appMIME}},
			documents: map[string]map[string]any{
				"ui://widget/app.html": {"mimeType": appMIME, "text": betaWidget, "_meta": map[string]any{"ui": map[string]any{"csp": map[string]any{"connectDomains": []string{"https://api.example.com"}}}}},
			},
		},
		"gamma": {
			tools:     []map[string]any{appTool("secret", ui("ui://secret/app.html"))},
			resources: []map[string]any{{"uri": "ui://secret/app.html", "name": "Secret", "mimeType": appMIME}},
			documents: map[string]map[string]any{"ui://secret/app.html": {"mimeType": appMIME, "text": "<!doctype html><p>secret</p>"}},
		},
	}
	s := fixture(t)
	c := s.config.Load()
	for _, f := range []string{"mcp_execution", "mcp_ingress", "mcp_composition", "mcp_execution_audit", "mcp_apps"} {
		c.Features[f] = true
	}
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	hash := sha256.Sum256([]byte(appOutsiderToken))
	c.Keys = append(c.Keys, config.Key{ID: "outsider", Principal: "outsider", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), Team: "outside", AllowedModels: []string{"public"}, Scopes: []string{"mcp:read", "mcp:execute"}})
	// The two keys belong to teams of two organizations.
	c.Organizations = []config.Organization{{ID: "org_a", Name: "A", Teams: []string{"platform", "elsewhere"}}, {ID: "org_b", Name: "B", Teams: []string{"outside"}}}
	c.MCP = nil
	platform := func(names ...string) []config.MCPToolGrant {
		out := []config.MCPToolGrant{}
		for _, name := range names {
			out = append(out, config.MCPToolGrant{Name: name, AllowedTeamIDs: []string{"platform"}})
		}
		return out
	}
	grants := map[string][]config.MCPToolGrant{
		"alpha": append(platform("show", "refresh", "plain", "old"), config.MCPToolGrant{Name: "admin", AllowedTeamIDs: []string{"elsewhere"}}),
		"beta":  platform("show", "refresh", "ping_beta"),
		"gamma": {{Name: "secret", AllowedTeamIDs: []string{"elsewhere"}}},
	}
	x := config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true}
	for _, id := range []string{"alpha", "beta", "gamma"} {
		u := servers[id].serve(t).URL
		c.MCP = append(c.MCP, config.MCPServer{ID: id, Name: id, URL: u, Transport: "streamable_http"})
		x.AllowedOrigins = append(x.AllowedOrigins, u)
		x.Servers = append(x.Servers, config.MCPExecutionServer{ID: id, EndpointURL: u, Tools: grants[id]})
	}
	x.Composition = config.MCPCompositionConfig{Servers: []string{"alpha", "beta", "gamma"}, DiscoveryTimeoutSeconds: 5}
	c.MCPExecution = x
	s.SetStore(db, 0)
	return s, servers
}

const appsCapabilities = `{"extensions":{"io.modelcontextprotocol/ui":{"mimeTypes":["text/html;profile=mcp-app"]}}}`

// appSession opens a 2025-11-25 session; an app client declares the
// extension.
func appSession(t *testing.T, s *Server, path, token string, appClient bool) (string, rpcReply) {
	t.Helper()
	capabilities := `{}`
	if appClient {
		capabilities = appsCapabilities
	}
	w := rpcCall(s, context.Background(), "POST", path, token, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":`+capabilities+`,"clientInfo":{"name":"host","version":"1"}}}`)
	reply := decodeRPC(t, w)
	if w.Code != 200 || reply.Error != nil || w.Header().Get("Mcp-Session-Id") == "" {
		t.Fatal(w.Code, w.Body.String())
	}
	return w.Header().Get("Mcp-Session-Id"), reply
}

func appRPC(t *testing.T, s *Server, path, session, method, params string) rpcReply {
	t.Helper()
	return decodeRPC(t, rpcCall(s, context.Background(), "POST", path, testToken, session, `{"jsonrpc":"2.0","id":7,"method":"`+method+`","params":`+params+`}`))
}

type listedTool struct {
	Name string `json:"name"`
	Meta struct {
		UI *struct {
			ResourceURI string   `json:"resourceUri"`
			Visibility  []string `json:"visibility"`
		} `json:"ui"`
		Flat   string `json:"ui/resourceUri"`
		Vendor string `json:"vendor/secret"`
	} `json:"_meta"`
}

func appTools(t *testing.T, reply rpcReply) map[string]listedTool {
	t.Helper()
	if reply.Error != nil {
		t.Fatal(reply.Error)
	}
	var result struct {
		Tools []listedTool `json:"tools"`
	}
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		t.Fatal(err)
	}
	out := map[string]listedTool{}
	for _, tool := range result.Tools {
		out[tool.Name] = tool
	}
	return out
}

type readDocument struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType"`
	Text     string `json:"text"`
	Meta     struct {
		UI map[string]json.RawMessage `json:"ui"`
	} `json:"_meta"`
}

func appRead(t *testing.T, reply rpcReply) readDocument {
	t.Helper()
	if reply.Error != nil {
		t.Fatal(reply.Error)
	}
	var result struct {
		Contents []readDocument `json:"contents"`
	}
	if err := json.Unmarshal(reply.Result, &result); err != nil || len(result.Contents) != 1 {
		t.Fatal(string(reply.Result), err)
	}
	return result.Contents[0]
}

func appRefusedWith(reply rpcReply, code string) bool {
	return reply.Error != nil && reply.Error.Code == rpcRefused && reply.Error.Data["code"] == code && len(reply.Result) == 0
}

// With mcp_apps off the ingress is what it was: tools only in the
// capabilities, no app metadata on the tools, the resource methods refused,
// and nothing declared upstream. App-only tools stay out of every
// model-facing surface: turning the flag off never widens what a model is
// offered.
func TestMCPAppsOffChangesNothingPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	s.config.Load().Features["mcp_apps"] = false
	session, init := appSession(t, s, "/v1/mcp", testToken, true)
	var answer struct {
		Capabilities map[string]json.RawMessage `json:"capabilities"`
	}
	_ = json.Unmarshal(init.Result, &answer)
	if len(answer.Capabilities) != 1 || string(answer.Capabilities["tools"]) != `{"listChanged":false}` {
		t.Fatalf("capabilities with the flag off: %s", init.Result)
	}
	tools := appTools(t, appRPC(t, s, "/v1/mcp", session, "tools/list", `{}`))
	if _, listed := tools["alpha__refresh"]; listed || tools["alpha__show"].Meta.UI != nil || tools["alpha__old"].Meta.Flat != "" {
		t.Fatalf("tools with the flag off: %+v", tools)
	}
	own, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)
	if _, listed := appTools(t, appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "tools/list", `{}`))["refresh"]; listed {
		t.Fatal("an app-only tool was listed on the per-server endpoint with the flag off")
	}
	if list := mcpExecutionCall(s, "GET", "/v1/mcp/servers/alpha/tools", testToken, ""); list.Code != 200 || strings.Contains(list.Body.String(), `"refresh"`) {
		t.Fatalf("the REST listing with the flag off: %d %s", list.Code, list.Body.String())
	}
	for _, method := range []string{"resources/list", "resources/templates/list", "resources/read"} {
		reply := appRPC(t, s, "/v1/mcp", session, method, `{"uri":"ui://alpha/widget/app.html"}`)
		if reply.Error == nil || reply.Error.Code != rpcMethodNotFound || reply.Error.Message != "Method not supported: this endpoint serves tools only" {
			t.Fatalf("%s with the flag off: %+v", method, reply.Error)
		}
	}
	for _, path := range []string{"/v1/mcp", "/v1/mcp/servers/alpha/mcp"} {
		name, id := "alpha__refresh", session
		if path != "/v1/mcp" {
			name, id = "refresh", own
		}
		if called := appRPC(t, s, path, id, "tools/call", `{"name":"`+name+`","arguments":{}}`); called.Error == nil || called.Error.Code != rpcInvalidParams {
			t.Fatalf("an app-only tool called on %s with the flag off: %s %+v", path, called.Result, called.Error)
		}
	}
	if call := mcpExecutionCall(s, "POST", "/v1/mcp/servers/alpha/tools/call", testToken, `{"name":"refresh","arguments":{}}`); call.Code != 404 {
		t.Fatalf("the REST call of an app-only tool with the flag off: %d %s", call.Code, call.Body.String())
	}
	if n := servers["alpha"].calls.Load(); n != 0 {
		t.Fatalf("%d app-only calls reached alpha with the flag off", n)
	}
	if bare := appRPC(t, s, "/v1/mcp", session, "tools/call", `{"name":"ping_beta","arguments":{}}`); bare.Error == nil || bare.Error.Message != "Unknown tool" {
		t.Fatalf("a bare name with the flag off: %+v", bare.Error)
	}
	for id, server := range servers {
		for _, declared := range server.declarations() {
			if declared {
				t.Fatalf("server %s was told of the extension with the flag off", id)
			}
		}
		if server.reads.Load() != 0 {
			t.Fatalf("server %s was asked for a resource with the flag off", id)
		}
	}
}

// The composed endpoint offers each server's app resources under
// ui://<server>/..., rewrites what the tools name to match, and reads
// translate back: two servers with the same ui:// path stay apart.
func TestMCPAppsComposedNamespacingPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	session, init := appSession(t, s, "/v1/mcp", testToken, true)
	var answer struct {
		Capabilities struct {
			Tools      json.RawMessage            `json:"tools"`
			Resources  json.RawMessage            `json:"resources"`
			Extensions map[string]json.RawMessage `json:"extensions"`
		} `json:"capabilities"`
	}
	_ = json.Unmarshal(init.Result, &answer)
	if answer.Capabilities.Resources == nil || answer.Capabilities.Extensions["io.modelcontextprotocol/ui"] == nil || answer.Capabilities.Tools == nil {
		t.Fatalf("capabilities: %s", init.Result)
	}
	tools := appTools(t, appRPC(t, s, "/v1/mcp", session, "tools/list", `{}`))
	if ui := tools["alpha__show"].Meta.UI; ui == nil || ui.ResourceURI != "ui://alpha/widget/app.html" {
		t.Fatalf("alpha__show: %+v", tools["alpha__show"])
	}
	if ui := tools["beta__show"].Meta.UI; ui == nil || ui.ResourceURI != "ui://beta/widget/app.html" {
		t.Fatalf("beta__show: %+v", tools["beta__show"])
	}
	if old := tools["alpha__old"]; old.Meta.Flat != "ui://alpha/widget/flat.html" || old.Meta.Vendor != "" {
		t.Fatalf("the deprecated flat key, and a vendor key that must not pass: %+v", old)
	}
	if tools["alpha__plain"].Meta.UI != nil {
		t.Fatalf("a tool without an app gained one: %+v", tools["alpha__plain"])
	}

	listed := appRPC(t, s, "/v1/mcp", session, "resources/list", `{}`)
	if listed.Error != nil {
		t.Fatal(listed.Error)
	}
	var resources struct {
		Resources []struct {
			URI      string `json:"uri"`
			MIMEType string `json:"mimeType"`
			Meta     struct {
				Server   string                     `json:"m7gtw/server"`
				Original string                     `json:"m7gtw/resource"`
				Note     string                     `json:"vendor/note"`
				UI       map[string]json.RawMessage `json:"ui"`
			} `json:"_meta"`
		} `json:"resources"`
	}
	_ = json.Unmarshal(listed.Result, &resources)
	uris := []string{}
	for _, res := range resources.Resources {
		uris = append(uris, res.URI)
		if res.URI == "ui://alpha/widget/app.html" && (res.Meta.Server != "alpha" || res.Meta.Original != "ui://widget/app.html" || res.Meta.Note != "" || res.Meta.UI["permissions"] != nil || string(res.Meta.UI["prefersBorder"]) != "true" || res.MIMEType != appMIME) {
			t.Fatalf("alpha's listed resource: %s", listed.Result)
		}
	}
	// Not the resource of a tool granted to another team, not another
	// team's server, and nothing outside ui://.
	if want := []string{"ui://alpha/widget/app.html", "ui://beta/widget/app.html"}; !reflect.DeepEqual(uris, want) {
		t.Fatalf("listed %v, want %v", uris, want)
	}
	if templates := appRPC(t, s, "/v1/mcp", session, "resources/templates/list", `{}`); templates.Error != nil || string(templates.Result) != `{"resourceTemplates":[]}` {
		t.Fatalf("templates: %s %+v", templates.Result, templates.Error)
	}

	alpha := appRead(t, appRPC(t, s, "/v1/mcp", session, "resources/read", `{"uri":"ui://alpha/widget/app.html"}`))
	if alpha.URI != "ui://alpha/widget/app.html" || alpha.Text != alphaWidget || alpha.MIMEType != appMIME {
		t.Fatalf("alpha's document: %+v", alpha)
	}
	// Permissions are stripped by default; what the policy does not govern
	// is kept.
	if alpha.Meta.UI["permissions"] != nil || string(alpha.Meta.UI["prefersBorder"]) != "true" {
		t.Fatalf("alpha's declarations: %v", alpha.Meta.UI)
	}
	// beta declares an external domain: refused until it is allowed.
	if refused := appRPC(t, s, "/v1/mcp", session, "resources/read", `{"uri":"ui://beta/widget/app.html"}`); !appRefusedWith(refused, "mcp_app_domain_refused") {
		t.Fatalf("beta with no allowed domain: %s %+v", refused.Result, refused.Error)
	}
	s.config.Load().MCPExecution.Apps.AllowedDomains = []string{"https://*.example.com"}
	beta := appRead(t, appRPC(t, s, "/v1/mcp", session, "resources/read", `{"uri":"ui://beta/widget/app.html"}`))
	if beta.URI != "ui://beta/widget/app.html" || beta.Text != betaWidget || !strings.Contains(string(beta.Meta.UI["csp"]), "https://api.example.com") {
		t.Fatalf("beta's document: %+v", beta)
	}
	// A resource the server does not list is still read when a granted tool
	// names it, and a query in the URI reaches the server as written.
	if flat := appRead(t, appRPC(t, s, "/v1/mcp", session, "resources/read", `{"uri":"ui://alpha/widget/flat.html"}`)); !strings.Contains(flat.Text, "flat") {
		t.Fatalf("the unlisted resource: %+v", flat)
	}
	// A parser that folds the case of the first segment still reaches the
	// one server it can mean.
	if folded := appRead(t, appRPC(t, s, "/v1/mcp", session, "resources/read", `{"uri":"ui://ALPHA/widget/app.html"}`)); folded.Text != alphaWidget || folded.URI != "ui://ALPHA/widget/app.html" {
		t.Fatalf("folded server segment: %+v", folded)
	}
	// The per-server endpoint keeps the server's own URIs.
	own, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)
	if ui := appTools(t, appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "tools/list", `{}`))["show"].Meta.UI; ui == nil || ui.ResourceURI != "ui://widget/app.html" {
		t.Fatalf("the per-server tool: %+v", ui)
	}
	if doc := appRead(t, appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "resources/read", `{"uri":"ui://widget/app.html"}`)); doc.URI != "ui://widget/app.html" || doc.Text != alphaWidget {
		t.Fatalf("the per-server document: %+v", doc)
	}
	for _, declared := range servers["alpha"].declarations() {
		if !declared {
			t.Fatal("alpha was not told of the extension with its MIME type")
		}
	}
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	for _, line := range []string{`gateway_mcp_app_resources_total{operation="read",outcome="served"} 5`, `gateway_mcp_app_resources_total{operation="read",outcome="domain_refused"} 1`, `gateway_mcp_app_resources_total{operation="list",outcome="served"} 2`} {
		if !strings.Contains(metrics.String(), line) {
			t.Fatalf("metrics lack %s:\n%s", line, metrics.String())
		}
	}
}

// A key reads a resource only when a tool it may run names it. Everything
// else answers with one error, whatever the reason, and never reaches the
// server: a resource of a tool granted to another team, another team's
// server, a server that does not exist, a resource that does not exist and
// a resource outside ui://. A key of another organization cannot open the
// endpoint at all.
func TestMCPAppsAuthorizationDoesNotLeakPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	session, _ := appSession(t, s, "/v1/mcp", testToken, true)
	var first *rpcError
	for _, uri := range []string{"ui://alpha/admin/panel.html", "ui://gamma/secret/app.html", "ui://nosuch/widget/app.html", "ui://alpha/nope.html", "file:///notes.txt", "ui://alpha", "widget/app.html"} {
		reply := appRPC(t, s, "/v1/mcp", session, "resources/read", `{"uri":"`+uri+`"}`)
		if reply.Error == nil || reply.Error.Code != rpcUnavailable || len(reply.Result) != 0 {
			t.Fatalf("%s: %s %+v", uri, reply.Result, reply.Error)
		}
		if first == nil {
			first = reply.Error
		} else if !reflect.DeepEqual(first, reply.Error) {
			t.Fatalf("%s answers %+v, another refusal %+v", uri, reply.Error, first)
		}
	}
	if n := servers["alpha"].reads.Load() + servers["gamma"].reads.Load(); n != 0 {
		t.Fatalf("%d refused reads reached a server", n)
	}
	// The per-server endpoint applies the same rule.
	own, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)
	for _, uri := range []string{"ui://admin/panel.html", "file:///notes.txt", "ui://nope.html"} {
		reply := appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "resources/read", `{"uri":"`+uri+`"}`)
		if !reflect.DeepEqual(first, reply.Error) {
			t.Fatalf("per-server %s answers %+v, want %+v", uri, reply.Error, first)
		}
	}
	if servers["alpha"].reads.Load() != 0 {
		t.Fatal("a refused per-server read reached the server")
	}
	// Another organization's key: no composed endpoint, no server.
	for _, path := range []string{"/v1/mcp", "/v1/mcp/servers/alpha/mcp", "/v1/mcp/servers/gamma/mcp"} {
		w := rpcCall(s, context.Background(), "POST", path, appOutsiderToken, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":`+appsCapabilities+`,"clientInfo":{"name":"host","version":"1"}}}`)
		if reply := decodeRPC(t, w); w.Code != 404 || reply.Error == nil || reply.Error.Message != "MCP server unavailable" {
			t.Fatalf("the outsider on %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	// And a session of the first key is not the outsider's to use.
	if w := rpcCall(s, context.Background(), "POST", "/v1/mcp", appOutsiderToken, session, `{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"ui://alpha/widget/app.html"}}`); w.Code != 404 || strings.Contains(w.Body.String(), "alpha widget") {
		t.Fatalf("the outsider with a borrowed session: %d %s", w.Code, w.Body.String())
	}
	if n := servers["alpha"].reads.Load(); n != 0 {
		t.Fatalf("the outsider reached alpha %d times", n)
	}
}

// An app-only tool is listed to and callable by a client that declared the
// extension, and by nothing else: not a client that did not, not the REST
// facade. Such a client may also call a tool by its server's own name, as
// the HTML of an app does, when exactly one server has it. On /v1/mcp that
// takes composed_app_only_tools: allow (TestMCPAppsComposedBoundaryPostgres
// has the default).
func TestMCPAppsVisibilityPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	s.config.Load().MCPExecution.Apps.ComposedAppOnlyTools = config.MCPAppsComposedAllow
	model, _ := appSession(t, s, "/v1/mcp", testToken, false)
	host, _ := appSession(t, s, "/v1/mcp", testToken, true)
	modelTools := appTools(t, appRPC(t, s, "/v1/mcp", model, "tools/list", `{}`))
	for _, hidden := range []string{"alpha__refresh", "beta__refresh", "beta__ping_beta"} {
		if _, listed := modelTools[hidden]; listed {
			t.Fatalf("%s is app-only and was listed to a client that does not render apps", hidden)
		}
	}
	if _, listed := modelTools["alpha__show"]; !listed {
		t.Fatal("a tool visible to the model is missing")
	}
	for _, name := range []string{"alpha__refresh", "ping_beta", "refresh"} {
		reply := appRPC(t, s, "/v1/mcp", model, "tools/call", `{"name":"`+name+`","arguments":{}}`)
		if reply.Error == nil || reply.Error.Code != rpcInvalidParams {
			t.Fatalf("%s from a client that does not render apps: %s %+v", name, reply.Result, reply.Error)
		}
	}
	if n := servers["alpha"].calls.Load() + servers["beta"].calls.Load(); n != 0 {
		t.Fatalf("%d app-only calls reached a server", n)
	}
	hostTools := appTools(t, appRPC(t, s, "/v1/mcp", host, "tools/list", `{}`))
	if ui := hostTools["alpha__refresh"].Meta.UI; ui == nil || !reflect.DeepEqual(ui.Visibility, []string{"app"}) {
		t.Fatalf("the host's view of an app-only tool: %+v", hostTools["alpha__refresh"])
	}
	if called := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"alpha__refresh","arguments":{}}`); called.Error != nil || !strings.Contains(string(called.Result), "ran refresh") || servers["alpha"].calls.Load() != 1 {
		t.Fatalf("the app's call: %s %+v", called.Result, called.Error)
	}
	// The server's own name: one owner resolves, two never do.
	if bare := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"ping_beta","arguments":{}}`); bare.Error != nil || !strings.Contains(string(bare.Result), "ran ping_beta") || servers["beta"].calls.Load() != 1 {
		t.Fatalf("a bare name with one owner: %s %+v", bare.Result, bare.Error)
	}
	before := servers["alpha"].calls.Load() + servers["beta"].calls.Load()
	ambiguous := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"refresh","arguments":{}}`)
	if ambiguous.Error == nil || ambiguous.Error.Code != rpcInvalidParams || ambiguous.Error.Data["code"] != "mcp_tool_ambiguous" || !reflect.DeepEqual(ambiguous.Error.Data["tools"], []any{"alpha__refresh", "beta__refresh"}) {
		t.Fatalf("a bare name with two owners: %+v", ambiguous.Error)
	}
	// A bare name never reaches a tool the key is not granted.
	if denied := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"admin","arguments":{}}`); denied.Error == nil || denied.Error.Message != "Unknown tool" {
		t.Fatalf("a bare name of an ungranted tool: %+v", denied.Error)
	}
	if after := servers["alpha"].calls.Load() + servers["beta"].calls.Load(); after != before {
		t.Fatalf("%d refused calls reached a server", after-before)
	}
	// The REST facade serves models and scripts: no app-only tool.
	list := mcpExecutionCall(s, "GET", "/v1/mcp/servers/alpha/tools", testToken, "")
	if list.Code != 200 || strings.Contains(list.Body.String(), `"refresh"`) || !strings.Contains(list.Body.String(), `"show"`) {
		t.Fatalf("the REST listing: %d %s", list.Code, list.Body.String())
	}
	if call := mcpExecutionCall(s, "POST", "/v1/mcp/servers/alpha/tools/call", testToken, `{"name":"refresh","arguments":{}}`); call.Code != 404 || servers["alpha"].calls.Load() != 1 {
		t.Fatalf("the REST call of an app-only tool: %d %s", call.Code, call.Body.String())
	}
}

// The content policy refuses a document that is too large, of another MIME
// type, not one HTML text or that declares a domain outside the allowlist,
// each with its own code, and relays permissions only when told to.
func TestMCPAppsContentPolicyPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	const path = "/v1/mcp/servers/alpha/mcp"
	session, _ := appSession(t, s, path, testToken, true)
	read := func() rpcReply {
		return appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`)
	}
	alpha := servers["alpha"]
	s.config.Load().MCPExecution.Apps.MaxResourceBytes = 1024
	alpha.document("ui://widget/app.html", map[string]any{"mimeType": appMIME, "text": "<!doctype html>" + strings.Repeat("x", 1024)})
	if got := read(); !appRefusedWith(got, "mcp_app_too_large") {
		t.Fatalf("a document over the bound: %s %+v", got.Result, got.Error)
	}
	alpha.document("ui://widget/app.html", map[string]any{"mimeType": appMIME, "text": "<!doctype html>" + strings.Repeat("x", 1024-15)})
	if got := appRead(t, read()); len(got.Text) != 1024 {
		t.Fatalf("a document at the bound: %d bytes", len(got.Text))
	}
	// Far past the bound the answer is refused on the wire, unread.
	alpha.document("ui://widget/app.html", map[string]any{"mimeType": appMIME, "text": strings.Repeat("x", 3<<20)})
	if got := read(); !appRefusedWith(got, "mcp_app_too_large") {
		t.Fatalf("a document far over the bound: %+v", got.Error)
	}
	for _, mime := range []string{"text/html", "text/html;profile=other", "application/javascript", ""} {
		alpha.document("ui://widget/app.html", map[string]any{"mimeType": mime, "text": alphaWidget})
		if got := read(); !appRefusedWith(got, "mcp_app_mime_refused") {
			t.Fatalf("MIME type %q: %s %+v", mime, got.Result, got.Error)
		}
	}
	// A base64 blob is the same document: served as text, measured decoded.
	alpha.document("ui://widget/app.html", map[string]any{"mimeType": "text/html; profile=mcp-app", "blob": base64.StdEncoding.EncodeToString([]byte(alphaWidget))})
	if got := appRead(t, read()); got.Text != alphaWidget || got.MIMEType != appMIME {
		t.Fatalf("a blob document: %+v", got)
	}
	for name, item := range map[string]map[string]any{
		"not base64":      {"mimeType": appMIME, "blob": "***"},
		"not UTF-8":       {"mimeType": appMIME, "blob": base64.StdEncoding.EncodeToString([]byte{0xff, 0xfe, 0xfd})},
		"text and a blob": {"mimeType": appMIME, "text": alphaWidget, "blob": "AAAA"},
		"neither":         {"mimeType": appMIME},
	} {
		alpha.document("ui://widget/app.html", item)
		if got := read(); !appRefusedWith(got, "mcp_app_content_invalid") {
			t.Fatalf("%s: %s %+v", name, got.Result, got.Error)
		}
	}
	declares := func(ui map[string]any) {
		alpha.document("ui://widget/app.html", map[string]any{"mimeType": appMIME, "text": alphaWidget, "_meta": map[string]any{"ui": ui}})
	}
	s.config.Load().MCPExecution.Apps.AllowedDomains = []string{"https://api.example.com", "wss://*.live.example.com"}
	for _, csp := range []map[string]any{
		{"connectDomains": []string{"https://api.example.com", "https://evil.example.net"}},
		{"resourceDomains": []string{"http://api.example.com"}},
		{"frameDomains": []string{"https://example.com"}},
		{"baseUriDomains": []string{"wss://live.example.com"}},
		{"connectDomains": []string{"*"}},
		{"connectDomains": "https://api.example.com"},
	} {
		declares(map[string]any{"csp": csp})
		if got := read(); !appRefusedWith(got, "mcp_app_domain_refused") {
			t.Fatalf("csp %v: %s %+v", csp, got.Result, got.Error)
		}
	}
	declares(map[string]any{"csp": map[string]any{"connectDomains": []string{"https://API.example.com/", "wss://a.live.example.com"}, "resourceDomains": []string{}}, "permissions": map[string]any{"microphone": map[string]any{}}, "domain": "sandbox.example"})
	kept := appRead(t, read())
	if kept.Meta.UI["permissions"] != nil || kept.Meta.UI["csp"] == nil || string(kept.Meta.UI["domain"]) != `"sandbox.example"` {
		t.Fatalf("declarations within the allowlist: %v", kept.Meta.UI)
	}
	s.config.Load().MCPExecution.Apps.Permissions = config.MCPAppsPermissionsPass
	if passed := appRead(t, read()); string(passed.Meta.UI["permissions"]) != `{"microphone":{}}` {
		t.Fatalf("permissions with pass: %v", passed.Meta.UI)
	}
	// A listed resource whose declarations would be refused is not offered.
	alpha.resources[0]["_meta"] = map[string]any{"ui": map[string]any{"csp": map[string]any{"connectDomains": []string{"https://evil.example.net"}}}}
	if listed := appRPC(t, s, path, session, "resources/list", `{}`); listed.Error != nil || string(listed.Result) != `{"resources":[]}` {
		t.Fatalf("a listing with a refused declaration: %s %+v", listed.Result, listed.Error)
	}
}

// Every resource operation is a record of the execution trail, a refusal
// with its code, and nothing of the document is kept.
func TestMCPAppsAuditPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	const path = "/v1/mcp/servers/alpha/mcp"
	session, _ := appSession(t, s, path, testToken, true)
	if listed := appRPC(t, s, path, session, "resources/list", `{}`); listed.Error != nil {
		t.Fatal(listed.Error)
	}
	appRead(t, appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`))
	servers["alpha"].document("ui://widget/app.html", map[string]any{"mimeType": "text/html", "text": alphaWidget})
	if refused := appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`); !appRefusedWith(refused, "mcp_app_mime_refused") {
		t.Fatal(refused.Error)
	}
	if missing := appRPC(t, s, path, session, "resources/read", `{"uri":"ui://admin/panel.html"}`); missing.Error == nil {
		t.Fatal("an ungranted resource was read")
	}
	lists := mcpAuditRows(t, s, store.MCPExecutionFilter{Operation: "resources/list"})
	if len(lists) != 1 || lists[0].State != "succeeded" || lists[0].ServerID != "alpha" || lists[0].Surface != "mcp" || lists[0].SessionID == "" || lists[0].KeyID != "test" || lists[0].TeamID != "platform" || lists[0].ToolName != "" {
		t.Fatalf("listing records: %+v", lists)
	}
	reads := mcpAuditRows(t, s, store.MCPExecutionFilter{Operation: "resources/read"})
	states := []string{}
	for _, row := range reads {
		states = append(states, row.State+":"+row.ErrorCode)
		if row.ServerID != "alpha" || row.Surface != "mcp" || row.SessionID != lists[0].SessionID || row.Sent || row.ArgumentsBytes != 0 {
			t.Fatalf("read record: %+v", row)
		}
		if row.State == "succeeded" && (row.ResultBytes == nil || *row.ResultBytes < len(alphaWidget)) {
			t.Fatalf("a served read records its size: %+v", row)
		}
	}
	sort.Strings(states)
	if want := []string{"failed:mcp_app_mime_refused", "failed:not_found", "succeeded:"}; !reflect.DeepEqual(states, want) {
		t.Fatalf("read records %v, want %v", states, want)
	}
}

// A resource read is one request of the key: one in its RPM, one slot of
// its concurrency, refused at either cap.
func TestMCPAppsCountInKeyLimitsPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	c := s.config.Load()
	const path = "/v1/mcp/servers/alpha/mcp"
	session, _ := appSession(t, s, path, testToken, true)
	c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
	c.RatePolicies = []config.RatePolicy{{ID: "key", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 100, MaxConcurrent: 1}}
	q := &countingRateRepository{}
	s.SetQuotaRepository(q)
	appRead(t, appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`))
	if got := q.rpm.Load(); got != 1 {
		t.Fatalf("one read counted %d requests", got)
	}
	if listed := appRPC(t, s, path, session, "resources/list", `{}`); listed.Error != nil || q.rpm.Load() != 2 {
		t.Fatalf("one listing: %+v, %d requests", listed.Error, q.rpm.Load())
	}
	waitInFlight(t, s, c, "key", 0)
	cfg, network := s.providerNetworkSnapshot()
	holder := &usageState{}
	base := httptest.NewRequest("POST", path, nil)
	if !s.admitConcurrency(httptest.NewRecorder(), base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: holder}), &c.Keys[0]) {
		t.Fatal("the holder was refused")
	}
	before := servers["alpha"].reads.Load()
	for _, body := range []string{`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"ui://widget/app.html"}}`, `{"jsonrpc":"2.0","id":4,"method":"resources/list"}`} {
		if got := rpcCall(s, context.Background(), "POST", path, testToken, session, body); got.Code != 429 || !strings.Contains(got.Body.String(), "concurrency_limit_exceeded") {
			t.Fatalf("at the concurrency cap: %d %s", got.Code, got.Body.String())
		}
	}
	holder.releaseConcurrency()
	s.SetQuotaRepository(&rateRefusalRepository{rpm: &quotarepo.RateLimitExceeded{PolicyID: "key", RetryAfter: 3, Limit: 100, Window: "1m"}})
	if got := rpcCall(s, context.Background(), "POST", path, testToken, session, `{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"ui://widget/app.html"}}`); got.Code != 429 || !strings.Contains(got.Body.String(), "rate_limit_exceeded") {
		t.Fatalf("over RPM: %d %s", got.Code, got.Body.String())
	}
	if servers["alpha"].reads.Load() != before {
		t.Fatal("a read refused by a limit reached the server")
	}
}

// The server's output guardrails read the HTML as they read a tool result:
// a mask rewrites it, a block withholds it.
func TestMCPAppsGuardrailsPostgres(t *testing.T) {
	s, _ := appsFixture(t)
	c := s.config.Load()
	c.Features["guardrails"] = true
	const path = "/v1/mcp/servers/alpha/mcp"
	session, _ := appSession(t, s, path, testToken, true)
	c.Guardrails = []config.Guardrail{{ID: "out-mask", Name: "Private out", Mode: "mask", Patterns: []config.GuardrailPattern{{Name: "secretword", Regex: "private"}}, Stages: []string{"output"}, Models: []string{"mcp:alpha"}}}
	masked := appRead(t, appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`))
	if masked.Text != strings.Replace(alphaWidget, "private", "[REDACTED:secretword]", 1) || masked.URI != "ui://widget/app.html" || masked.MIMEType != appMIME || string(masked.Meta.UI["prefersBorder"]) != "true" {
		t.Fatalf("a masked document: %+v", masked)
	}
	// A guardrail of another server leaves this one alone.
	c.Guardrails[0].Models = []string{"mcp:beta"}
	if plain := appRead(t, appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`)); plain.Text != alphaWidget {
		t.Fatalf("another server's guardrail applied: %+v", plain)
	}
	c.Guardrails = []config.Guardrail{{ID: "out-blk", Name: "Private out", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "secretword", Regex: "private"}}, Stages: []string{"output"}, Models: []string{"mcp:alpha"}}}
	held := appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`)
	if held.Error == nil || held.Error.Code != rpcSessionGuardrailBlocked || held.Error.Data["guardrail"] != "out-blk" || held.Error.Data["stage"] != "output" || len(held.Result) != 0 {
		t.Fatalf("a blocked document: %s %+v", held.Result, held.Error)
	}
	rows := mcpAuditRows(t, s, store.MCPExecutionFilter{Operation: "resources/read", State: "failed"})
	if len(rows) != 1 || rows[0].ErrorCode != "guardrail_blocked_output" {
		t.Fatalf("the blocked read's record: %+v", rows)
	}
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	if !strings.Contains(metrics.String(), `gateway_mcp_app_resources_total{operation="read",outcome="guardrail_blocked"} 1`) {
		t.Fatal(metrics.String())
	}
}

// The stateless revision serves the same resources: each request carries
// its client capabilities, which decide the app-only tools.
func TestMCPAppsModernTransportPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	s.config.Load().Features["mcp_protocol_2026_07_28"] = true
	s.config.Load().MCPExecution.Apps.ComposedAppOnlyTools = config.MCPAppsComposedAllow
	const hostMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":` + appsCapabilities + `}`
	call := func(method, name, params string) rpcReply {
		t.Helper()
		headers := map[string]string{"Mcp-Method": method}
		if name != "" {
			headers["Mcp-Name"] = name
		}
		return decodeRPC(t, modernRPC(s, "/v1/mcp", testToken, headers, `{"jsonrpc":"2.0","id":9,"method":"`+method+`","params":{`+params+`}}`))
	}
	discovered := call("server/discover", "", hostMeta)
	var answer struct {
		Capabilities struct {
			Resources  json.RawMessage            `json:"resources"`
			Extensions map[string]json.RawMessage `json:"extensions"`
		} `json:"capabilities"`
	}
	_ = json.Unmarshal(discovered.Result, &answer)
	if discovered.Error != nil || answer.Capabilities.Resources == nil || answer.Capabilities.Extensions["io.modelcontextprotocol/ui"] == nil {
		t.Fatalf("server/discover: %s %+v", discovered.Result, discovered.Error)
	}
	hostTools := appTools(t, call("tools/list", "", hostMeta))
	if ui := hostTools["alpha__show"].Meta.UI; ui == nil || ui.ResourceURI != "ui://alpha/widget/app.html" || hostTools["alpha__refresh"].Meta.UI == nil {
		t.Fatalf("the host's tools: %+v", hostTools)
	}
	if _, listed := appTools(t, call("tools/list", "", modernMeta))["alpha__refresh"]; listed {
		t.Fatal("an app-only tool was listed to a request that declared no extension")
	}
	listed := call("resources/list", "", hostMeta)
	if listed.Error != nil || !strings.Contains(string(listed.Result), `"ui://alpha/widget/app.html"`) || !strings.Contains(string(listed.Result), `"resultType":"complete"`) || !strings.Contains(string(listed.Result), `"cacheScope":"private"`) {
		t.Fatalf("resources/list: %s %+v", listed.Result, listed.Error)
	}
	// A read mirrors its URI in Mcp-Name (SEP-2243, as tools/call its name):
	// missing or different, it is refused before anything is read.
	readsBefore := servers["alpha"].reads.Load()
	for name, header := range map[string]string{"missing": "", "different": "ui://alpha/other.html"} {
		w := modernRPC(s, "/v1/mcp", testToken, map[string]string{"Mcp-Method": "resources/read", "Mcp-Name": header}, `{"jsonrpc":"2.0","id":9,"method":"resources/read","params":{"uri":"ui://alpha/widget/app.html",`+hostMeta+`}}`)
		if reply := decodeRPC(t, w); w.Code != 400 || reply.Error == nil || reply.Error.Code != mcpclient.CodeHeaderMismatch {
			t.Fatalf("Mcp-Name %s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if servers["alpha"].reads.Load() != readsBefore {
		t.Fatal("a read with a wrong Mcp-Name reached the upstream")
	}
	doc := appRead(t, call("resources/read", "ui://alpha/widget/app.html", `"uri":"ui://alpha/widget/app.html",`+hostMeta))
	if doc.Text != alphaWidget || doc.URI != "ui://alpha/widget/app.html" {
		t.Fatalf("resources/read: %+v", doc)
	}
	if missing := call("resources/read", "ui://gamma/secret/app.html", `"uri":"ui://gamma/secret/app.html",`+hostMeta); missing.Error == nil || missing.Error.Code != rpcInvalidParams || servers["gamma"].reads.Load() != 0 {
		t.Fatalf("an ungranted resource: %+v", missing.Error)
	}
	if refused := call("resources/read", "ui://beta/widget/app.html", `"uri":"ui://beta/widget/app.html",`+hostMeta); refused.Error == nil || refused.Error.Code != rpcModernRefused || refused.Error.Data["code"] != "mcp_app_domain_refused" {
		t.Fatalf("a refused document: %+v", refused.Error)
	}
	if ran := call("tools/call", "ping_beta", `"name":"ping_beta","arguments":{},`+hostMeta); ran.Error != nil || !strings.Contains(string(ran.Result), "ran ping_beta") {
		t.Fatalf("the app's call: %s %+v", ran.Result, ran.Error)
	}
	rows := mcpAuditRows(t, s, store.MCPExecutionFilter{Operation: "resources/read"})
	if len(rows) != 2 || rows[0].ProtocolVersion != "2026-07-28" {
		t.Fatalf("stateless read records: %+v", rows)
	}
	// With the flag off the stateless revision refuses the methods as before.
	s.config.Load().Features["mcp_apps"] = false
	off := modernRPC(s, "/v1/mcp", testToken, map[string]string{"Mcp-Method": "resources/read"}, `{"jsonrpc":"2.0","id":9,"method":"resources/read","params":{"uri":"ui://alpha/widget/app.html",`+hostMeta+`}}`)
	if reply := decodeRPC(t, off); off.Code != 404 || reply.Error == nil || reply.Error.Code != rpcMethodNotFound {
		t.Fatalf("flag off: %d %s", off.Code, off.Body.String())
	}
}

// appCalls is how many tool calls reached the fixture servers.
func appCalls(servers map[string]*appServer) int32 {
	n := int32(0)
	for _, server := range servers {
		n += server.calls.Load()
	}
	return n
}

// unresolvedNaming reports the refusal of a tool's own name that a composed
// server could not be asked about, naming those servers.
func unresolvedNaming(reply rpcReply, servers ...string) bool {
	if reply.Error == nil || reply.Error.Code != rpcUnavailable || reply.Error.Data["code"] != "mcp_tool_unresolved" || len(reply.Result) != 0 {
		return false
	}
	named, _ := reply.Error.Data["unavailable_servers"].([]any)
	want := make([]any, 0, len(servers))
	for _, id := range servers {
		want = append(want, id)
	}
	return reflect.DeepEqual(named, want)
}

// A tool's own name resolves only when every composed server the key can
// use answered: with one of them down, or the discovery budget spent, the
// gateway cannot know that the one owner it found is the only one, and it
// never picks among the servers that answered.
func TestMCPAppsOwnNameNeedsEveryServerPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	host, _ := appSession(t, s, "/v1/mcp", testToken, true)
	servers["beta"].down.Store(true)
	for _, name := range []string{"show", "plain"} {
		if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"`+name+`","arguments":{}}`); !unresolvedNaming(reply, "beta") {
			t.Fatalf("%s with beta down: %s %+v", name, reply.Result, reply.Error)
		}
	}
	servers["beta"].down.Store(false)
	servers["beta"].unlisted.Store(true)
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"show","arguments":{}}`); !unresolvedNaming(reply, "beta") {
		t.Fatalf("show with beta's listing failing: %s %+v", reply.Result, reply.Error)
	}
	servers["beta"].unlisted.Store(false)
	old := mcpComposedDiscoveryBudget
	t.Cleanup(func() { mcpComposedDiscoveryBudget = old })
	mcpComposedDiscoveryBudget = time.Nanosecond
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"plain","arguments":{}}`); !unresolvedNaming(reply, "alpha", "beta") {
		t.Fatalf("plain with the discovery budget spent: %s %+v", reply.Result, reply.Error)
	}
	if n := appCalls(servers); n != 0 {
		t.Fatalf("%d unresolved calls reached a server", n)
	}
	mcpComposedDiscoveryBudget = old
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"plain","arguments":{}}`); reply.Error != nil || !strings.Contains(string(reply.Result), "ran plain") {
		t.Fatalf("plain with every server up: %s %+v", reply.Result, reply.Error)
	}
}

// A name with the separator whose server part is a composed server the key
// can use is that server's tool, for every client: alpha's own tools
// beta__show and beta__solo cannot be called by those own names on
// /v1/mcp. They are still alpha's tools, listed and called by their
// composed names; the listing of a client that declared MCP Apps names them
// in _meta["m7gtw/shadowed_own_names"], so the host knows an app's call by
// the own name reaches beta. An own name whose prefix is no composed server
// keeps its own reading, and a client that did not declare the extension
// has no own-name reading at all. Nothing is left out, so the listing's
// _meta is as it was before MCP Apps.
func TestMCPAppsSeparatorNamesPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	alpha, beta := servers["alpha"], servers["beta"]
	alpha.addTool(appTool("beta__solo", nil))
	alpha.addTool(appTool("beta__show", nil))
	alpha.addTool(appTool("nobody__x", nil))
	grantApps(s, "alpha", "beta__solo", "beta__show", "nobody__x")
	host, _ := appSession(t, s, "/v1/mcp", testToken, true)
	model, _ := appSession(t, s, "/v1/mcp", testToken, false)
	type listingMeta struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	listed := appRPC(t, s, "/v1/mcp", host, "tools/list", `{}`)
	tools := appTools(t, listed)
	for _, name := range []string{"alpha__beta__show", "alpha__beta__solo", "alpha__nobody__x"} {
		if _, ok := tools[name]; !ok {
			t.Fatalf("%s was not listed: %s", name, listed.Result)
		}
	}
	var page listingMeta
	_ = json.Unmarshal(listed.Result, &page)
	if len(page.Meta) != 1 || string(page.Meta["m7gtw/shadowed_own_names"]) != `["alpha__beta__show","alpha__beta__solo"]` {
		t.Fatalf("the listing's _meta: %s", listed.Result)
	}
	// By its composed name the tool is alpha's.
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"alpha__beta__show","arguments":{}}`); reply.Error != nil || !strings.Contains(string(reply.Result), "ran beta__show") || alpha.calls.Load() != 1 || beta.calls.Load() != 0 {
		t.Fatalf("alpha__beta__show: %s %+v", reply.Result, reply.Error)
	}
	// beta__show is beta's tool; beta__solo is beta's too, and beta has none.
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"beta__show","arguments":{}}`); reply.Error != nil || !strings.Contains(string(reply.Result), "ran show") || beta.calls.Load() != 1 || alpha.calls.Load() != 1 {
		t.Fatalf("beta__show: %s %+v", reply.Result, reply.Error)
	}
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"beta__solo","arguments":{}}`); reply.Error == nil || reply.Error.Code != rpcInvalidParams || alpha.calls.Load() != 1 {
		t.Fatalf("beta__solo reached alpha's own tool: %s %+v", reply.Result, reply.Error)
	}
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"nobody__x","arguments":{}}`); reply.Error != nil || !strings.Contains(string(reply.Result), "ran nobody__x") {
		t.Fatalf("an own name with no composed reading: %s %+v", reply.Result, reply.Error)
	}
	// Every listed name can be called.
	for name := range tools {
		if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"`+name+`","arguments":{}}`); reply.Error != nil {
			t.Fatalf("listed %s cannot be called: %+v", name, reply.Error)
		}
	}
	// A client without the extension lists the tool under its composed name
	// and has no own-name reading, so nothing is shadowed for it.
	listed = appRPC(t, s, "/v1/mcp", model, "tools/list", `{}`)
	if _, ok := appTools(t, listed)["alpha__beta__show"]; !ok {
		t.Fatal("a client without the extension lost alpha__beta__show")
	}
	page = listingMeta{}
	if _ = json.Unmarshal(listed.Result, &page); page.Meta != nil {
		t.Fatalf("the listing of a client without the extension: %s", listed.Result)
	}
	if reply := appRPC(t, s, "/v1/mcp", model, "tools/call", `{"name":"nobody__x","arguments":{}}`); reply.Error == nil || reply.Error.Code != rpcInvalidParams {
		t.Fatalf("a client without the extension reached an own name: %s %+v", reply.Result, reply.Error)
	}
}

// A tool left out of a composed listing is named in m7gtw/omitted_tools,
// a sorted list, as in 0.1.6: there is no other member, whatever mcp_apps
// says, so a client of the composed endpoint sees no change in its _meta.
func TestComposedOmittedToolsAreAsBeforePostgres(t *testing.T) {
	s, servers := appsFixture(t)
	long := strings.Repeat("x", 124)
	servers["alpha"].addTool(appTool(long, nil))
	grantApps(s, "alpha", long)
	for _, flag := range []bool{true, false} {
		s.config.Load().Features["mcp_apps"] = flag
		for _, declares := range []bool{true, false} {
			session, _ := appSession(t, s, "/v1/mcp", testToken, declares)
			listed := appRPC(t, s, "/v1/mcp", session, "tools/list", `{}`)
			var page struct {
				Meta map[string]json.RawMessage `json:"_meta"`
			}
			_ = json.Unmarshal(listed.Result, &page)
			if len(page.Meta) != 1 || string(page.Meta["m7gtw/omitted_tools"]) != `["alpha__`+long+`"]` {
				t.Fatalf("flag %v, declares %v: %s", flag, declares, listed.Result)
			}
		}
	}
}

// The lookup of an own name considers only the tools the composed listing
// offers. A tool whose composed name would be too long is offered under no
// name, so it is never a second owner; an ambiguity names only tools that
// can be called by the names it gives.
func TestMCPAppsAmbiguityNamesCallableToolsPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	// alpha__ and beta__ are 7 and 6 bytes: the name fits under beta only.
	long := strings.Repeat("l", 128-len("beta__"))
	for _, id := range []string{"alpha", "beta"} {
		servers[id].addTool(appTool(long, nil))
		servers[id].addTool(appTool("twin", nil))
		grantApps(s, id, long, "twin")
	}
	host, _ := appSession(t, s, "/v1/mcp", testToken, true)
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"`+long+`","arguments":{}}`); reply.Error != nil || servers["beta"].calls.Load() != 1 || servers["alpha"].calls.Load() != 0 {
		t.Fatalf("an own name whose other owner is not offered: %s %+v", reply.Result, reply.Error)
	}
	listed := appRPC(t, s, "/v1/mcp", host, "tools/list", `{}`)
	tools := appTools(t, listed)
	if _, ok := tools["beta__"+long]; !ok || strings.Contains(string(listed.Result), `"name":"alpha__`+long) {
		t.Fatalf("the long name: %v", tools)
	}
	if !strings.Contains(string(listed.Result), `"m7gtw/omitted_tools":["alpha__`+long+`"]`) {
		t.Fatalf("the too-long name is not named: %s", listed.Result)
	}
	ambiguous := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"twin","arguments":{}}`)
	if ambiguous.Error == nil || ambiguous.Error.Data["code"] != "mcp_tool_ambiguous" || !reflect.DeepEqual(ambiguous.Error.Data["tools"], []any{"alpha__twin", "beta__twin"}) {
		t.Fatalf("two owners: %+v", ambiguous.Error)
	}
	for _, name := range ambiguous.Error.Data["tools"].([]any) {
		if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"`+name.(string)+`","arguments":{}}`); reply.Error != nil {
			t.Fatalf("the suggested %s cannot be called: %+v", name, reply.Error)
		}
	}
}

// A composed name that splits to a server the key can use goes to that
// server alone, for a client that declared MCP Apps exactly as for one that
// did not: it costs the same one upstream session and trail record, and a
// composed server that is down blocks only its own tools. The own-name
// lookup, which needs every server, is only for a name with no composed
// reading.
func TestMCPAppsComposedNameGoesStraightPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	host, _ := appSession(t, s, "/v1/mcp", testToken, true)
	model, _ := appSession(t, s, "/v1/mcp", testToken, false)
	sessions := func() int {
		n := 0
		for _, server := range servers {
			n += int(server.sessions.Load())
		}
		return n
	}
	records := func() int { return len(mcpAuditRows(t, s, store.MCPExecutionFilter{})) }
	cost := map[bool][2]int{}
	for _, declared := range []bool{false, true} {
		session := model
		if declared {
			session = host
		}
		opened, recorded := sessions(), records()
		if reply := appRPC(t, s, "/v1/mcp", session, "tools/call", `{"name":"alpha__show","arguments":{}}`); reply.Error != nil || !strings.Contains(string(reply.Result), "ran show") {
			t.Fatalf("declared %v: %s %+v", declared, reply.Result, reply.Error)
		}
		cost[declared] = [2]int{sessions() - opened, records() - recorded}
	}
	if cost[false] != [2]int{1, 1} || cost[true] != cost[false] {
		t.Fatalf("upstream sessions and records of one call: %v without the extension, %v with it", cost[false], cost[true])
	}
	servers["beta"].down.Store(true)
	for _, session := range []string{host, model} {
		if reply := appRPC(t, s, "/v1/mcp", session, "tools/call", `{"name":"alpha__show","arguments":{}}`); reply.Error != nil || !strings.Contains(string(reply.Result), "ran show") {
			t.Fatalf("alpha__show with beta down: %s %+v", reply.Result, reply.Error)
		}
	}
	hostDown := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"beta__show","arguments":{}}`)
	modelDown := appRPC(t, s, "/v1/mcp", model, "tools/call", `{"name":"beta__show","arguments":{}}`)
	if hostDown.Error == nil || modelDown.Error == nil || hostDown.Error.Code != modelDown.Error.Code || hostDown.Error.Data["code"] != modelDown.Error.Data["code"] || hostDown.Error.Data["code"] != "mcp_upstream_failed" {
		t.Fatalf("beta__show with beta down: %+v, without the extension %+v", hostDown.Error, modelDown.Error)
	}
	// An own name still needs every composed server.
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"plain","arguments":{}}`); !unresolvedNaming(reply, "beta") {
		t.Fatalf("an own name with beta down: %s %+v", reply.Result, reply.Error)
	}
}

// A per-user OAuth server the caller has not connected blocks only its own
// tools: the declaring client calls the other servers' tools by their
// composed names, and the unconnected server's tool answers
// mcp_auth_required with its connect_url, as it does for a client that did
// not declare the extension. An own name is still unresolved while that
// server cannot be listed.
func TestMCPAppsUnconnectedOAuthServerPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	c := s.config.Load()
	c.Features["mcp_user_oauth"] = true
	c.Keys[0].Owner = &config.KeyOwner{Kind: config.OwnerKindUser, ID: "usr_" + strings.Repeat("a", 32)}
	for i := range s.base.MCPExecution.Servers {
		if trust := &s.base.MCPExecution.Servers[i]; trust.ID == "beta" {
			trust.Auth = config.MCPAuthPerUserOAuth
		}
	}
	host, _ := appSession(t, s, "/v1/mcp", testToken, true)
	model, _ := appSession(t, s, "/v1/mcp", testToken, false)
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"alpha__show","arguments":{}}`); reply.Error != nil || !strings.Contains(string(reply.Result), "ran show") {
		t.Fatalf("another server's tool: %s %+v", reply.Result, reply.Error)
	}
	hostAuth := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"beta__show","arguments":{}}`)
	modelAuth := appRPC(t, s, "/v1/mcp", model, "tools/call", `{"name":"beta__show","arguments":{}}`)
	if hostAuth.Error == nil || hostAuth.Error.Code != rpcRefused || hostAuth.Error.Data["code"] != "mcp_auth_required" || hostAuth.Error.Data["connect_url"] != "/ui/#mcp-connect=beta" {
		t.Fatalf("the unconnected server's tool: %+v", hostAuth.Error)
	}
	if modelAuth.Error == nil || modelAuth.Error.Code != hostAuth.Error.Code || modelAuth.Error.Data["connect_url"] != hostAuth.Error.Data["connect_url"] {
		t.Fatalf("without the extension: %+v, with it %+v", modelAuth.Error, hostAuth.Error)
	}
	if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"show","arguments":{}}`); !unresolvedNaming(reply, "beta") {
		t.Fatalf("an own name while beta cannot be listed: %s %+v", reply.Result, reply.Error)
	}
	if n := servers["beta"].calls.Load(); n != 0 {
		t.Fatalf("%d calls reached the unconnected server", n)
	}
}

// The gateway declares MCP Apps to an upstream server whenever mcp_apps is
// on, on every surface: the REST facade, code mode, ingress clients that
// declared the extension and those that did not, and the resource methods.
// The server's variant then depends on the operator's configuration alone,
// so a reviewed server's tools and drift are the same whoever calls. With
// the flag off it is never declared. What a caller declared decides only
// what reaches it: no app metadata where nobody renders it.
func TestMCPAppsDeclaredUpstreamWheneverTheFlagIsOnPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	c := s.config.Load()
	for _, f := range []string{"extensions", "extension_javascript", "mcp_code_mode"} {
		c.Features[f] = true
	}
	c.Extensions = config.ExtensionsConfig{CodeMode: config.CodeModeConfig{MaxSteps: 4, TimeoutMS: 1500, TeamConcurrency: 1, SearchLimit: 5}}
	alpha := servers["alpha"]
	ok := func(reply rpcReply) {
		t.Helper()
		if reply.Error != nil {
			t.Fatal(reply.Error)
		}
	}
	status := func(w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	type step struct {
		name string
		run  func()
	}
	steps := func(model, host, ownModel, ownHost string) []step {
		return []step{
			{"the REST listing", func() { status(mcpExecutionCall(s, "GET", "/v1/mcp/servers/alpha/tools", testToken, "")) }},
			{"a REST call", func() {
				status(mcpExecutionCall(s, "POST", "/v1/mcp/servers/alpha/tools/call", testToken, `{"name":"show","arguments":{}}`))
			}},
			{"a code mode step", func() {
				status(mcpExecutionCall(s, "POST", "/v1/mcp/code/execute", testToken, `{"program":"return tools.call(\"alpha\", \"show\", {}).content[0].text;"}`))
			}},
			{"a composed listing without the extension", func() { ok(appRPC(t, s, "/v1/mcp", model, "tools/list", `{}`)) }},
			{"a composed call without the extension", func() {
				ok(appRPC(t, s, "/v1/mcp", model, "tools/call", `{"name":"alpha__show","arguments":{}}`))
			}},
			{"a per-server call without the extension", func() {
				ok(appRPC(t, s, "/v1/mcp/servers/alpha/mcp", ownModel, "tools/call", `{"name":"show","arguments":{}}`))
			}},
			{"a composed listing with the extension", func() { ok(appRPC(t, s, "/v1/mcp", host, "tools/list", `{}`)) }},
			{"a composed call with the extension", func() {
				ok(appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"alpha__show","arguments":{}}`))
			}},
			{"a per-server listing with the extension", func() { ok(appRPC(t, s, "/v1/mcp/servers/alpha/mcp", ownHost, "tools/list", `{}`)) }},
		}
	}
	check := func(flag bool, list []step) {
		t.Helper()
		for _, step := range list {
			before := len(alpha.declarations())
			step.run()
			got := alpha.declarations()[before:]
			if len(got) == 0 {
				t.Fatalf("%s opened no session on alpha", step.name)
			}
			for _, declared := range got {
				if declared != flag {
					t.Fatalf("flag %v: %s declared the extension %v", flag, step.name, declared)
				}
			}
		}
	}
	open := func() (string, string, string, string) {
		model, _ := appSession(t, s, "/v1/mcp", testToken, false)
		host, _ := appSession(t, s, "/v1/mcp", testToken, true)
		ownModel, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, false)
		ownHost, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)
		return model, host, ownModel, ownHost
	}
	model, host, ownModel, ownHost := open()
	check(true, append(steps(model, host, ownModel, ownHost), step{"a resource read without the extension", func() {
		ok(appRPC(t, s, "/v1/mcp/servers/alpha/mcp", ownModel, "resources/read", `{"uri":"ui://widget/app.html"}`))
	}}))
	// No app metadata where nobody renders it.
	if list := mcpExecutionCall(s, "GET", "/v1/mcp/servers/alpha/tools", testToken, ""); strings.Contains(list.Body.String(), "resourceUri") || !strings.Contains(list.Body.String(), `"name":"show"`) {
		t.Fatalf("the REST listing: %s", list.Body.String())
	}
	if tools := appTools(t, appRPC(t, s, "/v1/mcp", model, "tools/list", `{}`)); tools["alpha__show"].Meta.UI != nil || tools["alpha__old"].Meta.Flat != "" {
		t.Fatalf("a client without the extension got app metadata: %+v", tools)
	}
	if tools := appTools(t, appRPC(t, s, "/v1/mcp/servers/alpha/mcp", ownModel, "tools/list", `{}`)); tools["show"].Meta.UI != nil {
		t.Fatalf("a per-server client without the extension got app metadata: %+v", tools["show"])
	}
	c.Features["mcp_apps"] = false
	check(false, steps(open()))
}

// Under refuse, /v1/mcp neither lists nor reads a resource that only an
// app-only tool names: the app-only tools are not served there, and neither
// is what only they render. The per-server endpoint serves it, and allow
// serves it on /v1/mcp as well.
func TestMCPAppsComposedRefuseHidesAppOnlyResourcesPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	alpha := servers["alpha"]
	alpha.addTool(appTool("panel", map[string]any{"ui": map[string]any{"resourceUri": "ui://widget/panel.html", "visibility": []string{"app"}}}))
	grantApps(s, "alpha", "panel")
	alpha.resources = append(alpha.resources, map[string]any{"uri": "ui://widget/panel.html", "name": "Panel", "mimeType": appMIME})
	alpha.document("ui://widget/panel.html", map[string]any{"mimeType": appMIME, "text": "<!doctype html><p>panel</p>"})
	host, _ := appSession(t, s, "/v1/mcp", testToken, true)
	own, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)
	composed := func() (string, rpcReply) {
		listed := appRPC(t, s, "/v1/mcp", host, "resources/list", `{}`)
		if listed.Error != nil {
			t.Fatal(listed.Error)
		}
		return string(listed.Result), appRPC(t, s, "/v1/mcp", host, "resources/read", `{"uri":"ui://alpha/widget/panel.html"}`)
	}
	listed, read := composed()
	if strings.Contains(listed, "panel.html") || !strings.Contains(listed, "ui://alpha/widget/app.html") {
		t.Fatalf("the composed listing under refuse: %s", listed)
	}
	if read.Error == nil || read.Error.Code != rpcUnavailable || read.Error.Data["code"] != "not_found" || alpha.reads.Load() != 0 {
		t.Fatalf("the composed read under refuse: %s %+v", read.Result, read.Error)
	}
	if ownList := appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "resources/list", `{}`); ownList.Error != nil || !strings.Contains(string(ownList.Result), "ui://widget/panel.html") {
		t.Fatalf("the per-server listing: %s %+v", ownList.Result, ownList.Error)
	}
	if doc := appRead(t, appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "resources/read", `{"uri":"ui://widget/panel.html"}`)); !strings.Contains(doc.Text, "panel") {
		t.Fatalf("the per-server read: %+v", doc)
	}
	s.config.Load().MCPExecution.Apps.ComposedAppOnlyTools = config.MCPAppsComposedAllow
	listed, read = composed()
	if !strings.Contains(listed, "ui://alpha/widget/panel.html") || !strings.Contains(appRead(t, read).Text, "panel") {
		t.Fatalf("with allow: %s %+v", listed, read.Error)
	}
}

// appOutcomes is the count of gateway_mcp_app_resources_total for one
// operation and outcome.
func appOutcomes(s *Server, operation, outcome string) int {
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	prefix := `gateway_mcp_app_resources_total{operation="` + operation + `",outcome="` + outcome + `"} `
	for _, line := range strings.Split(metrics.String(), "\n") {
		if n, ok := strings.CutPrefix(line, prefix); ok {
			v, _ := strconv.Atoi(n)
			return v
		}
	}
	return 0
}

// A resource operation that ends before the server's resources is counted
// under a fixed outcome that says why: a request its client cancelled, a
// per-user server the caller has not connected and, on the 2026-07-28
// revision, a read whose Mcp-Name does not match its URI and a server the
// key cannot reach. refused is left to the gateway's own capacity and
// dependencies.
func TestMCPAppsResourceOutcomesPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	c := s.config.Load()
	c.Features["mcp_user_oauth"] = true
	c.Features["mcp_protocol_2026_07_28"] = true
	c.Keys[0].Owner = &config.KeyOwner{Kind: config.OwnerKindUser, ID: "usr_" + strings.Repeat("b", 32)}
	for i := range s.base.MCPExecution.Servers {
		if trust := &s.base.MCPExecution.Servers[i]; trust.ID == "beta" {
			trust.Auth = config.MCPAuthPerUserOAuth
		}
	}
	betaPath, alphaPath := "/v1/mcp/servers/beta/mcp", "/v1/mcp/servers/alpha/mcp"
	beta, _ := appSession(t, s, betaPath, testToken, true)
	read := appRPC(t, s, betaPath, beta, "resources/read", `{"uri":"ui://widget/app.html"}`)
	if read.Error == nil || read.Error.Data["code"] != "mcp_auth_required" || read.Error.Data["connect_url"] != "/ui/#mcp-connect=beta" {
		t.Fatalf("a read of an unconnected server: %+v", read.Error)
	}
	if listed := appRPC(t, s, betaPath, beta, "resources/list", `{}`); listed.Error == nil || listed.Error.Data["code"] != "mcp_auth_required" {
		t.Fatalf("a listing of an unconnected server: %+v", listed.Error)
	}
	if read, list := appOutcomes(s, "read", "auth_required"), appOutcomes(s, "list", "auth_required"); read != 1 || list != 1 {
		t.Errorf("auth_required counted: read %d, list %d", read, list)
	}

	alpha := servers["alpha"]
	session, _ := appSession(t, s, alphaPath, testToken, true)
	alpha.holdReads.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- rpcCall(s, ctx, "POST", alphaPath, testToken, session, `{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"ui://widget/app.html"}}`)
	}()
	select {
	case <-alpha.arrived:
	case <-time.After(testwait.Limit):
		t.Fatal("the held read never reached alpha")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(testwait.Limit):
		t.Fatal("the cancelled read never ended")
	}
	alpha.holdReads.Store(false)
	if cancelled, failed := appOutcomes(s, "read", "cancelled"), appOutcomes(s, "read", "upstream_failed"); cancelled != 1 || failed != 0 {
		t.Errorf("a cancelled read counted cancelled %d, upstream_failed %d", cancelled, failed)
	}

	const hostMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":` + appsCapabilities + `}`
	for _, header := range []string{"", "ui://other.html"} {
		w := modernRPC(s, alphaPath, testToken, map[string]string{"Mcp-Method": "resources/read", "Mcp-Name": header}, `{"jsonrpc":"2.0","id":9,"method":"resources/read","params":{"uri":"ui://widget/app.html",`+hostMeta+`}}`)
		if w.Code != 400 {
			t.Fatalf("Mcp-Name %q: %d %s", header, w.Code, w.Body.String())
		}
	}
	if n := appOutcomes(s, "read", "header_mismatch"); n != 2 {
		t.Errorf("Mcp-Name mismatches counted %d", n)
	}
	// gamma is granted to another team: unreachable for this key.
	for _, method := range []string{"resources/read", "resources/list"} {
		w := modernRPC(s, "/v1/mcp/servers/gamma/mcp", testToken, map[string]string{"Mcp-Method": method, "Mcp-Name": "ui://secret/app.html"}, `{"jsonrpc":"2.0","id":9,"method":"`+method+`","params":{"uri":"ui://secret/app.html",`+hostMeta+`}}`)
		if w.Code != 404 {
			t.Fatalf("%s on an unreachable server: %d %s", method, w.Code, w.Body.String())
		}
	}
	if read, list := appOutcomes(s, "read", "not_found"), appOutcomes(s, "list", "not_found"); read != 1 || list != 1 {
		t.Errorf("unreachable server counted: read %d, list %d", read, list)
	}
	if n := appOutcomes(s, "read", "refused") + appOutcomes(s, "list", "refused"); n != 0 {
		t.Errorf("%d operations counted as refused", n)
	}
	if servers["gamma"].reads.Load() != 0 || servers["beta"].reads.Load() != 0 {
		t.Fatal("a refused read reached a server")
	}
}

// gateway_mcp_app_resources_total counts as the documentation says: a read
// once, whatever ends it, a read without a uri included (not_found, on
// either revision and either endpoint); a composed resources/list once per
// server it reaches, a failed server as upstream_failed while the listing
// is still served.
func TestMCPAppsResourceCountingPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	s.config.Load().Features["mcp_protocol_2026_07_28"] = true
	own, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)
	composed, _ := appSession(t, s, "/v1/mcp", testToken, true)
	const hostMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":` + appsCapabilities + `}`
	for i, read := range []func() *rpcError{
		func() *rpcError { return appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "resources/read", `{}`).Error },
		func() *rpcError { return appRPC(t, s, "/v1/mcp", composed, "resources/read", `{"uri":""}`).Error },
		func() *rpcError {
			return decodeRPC(t, modernRPC(s, "/v1/mcp/servers/alpha/mcp", testToken, map[string]string{"Mcp-Method": "resources/read"}, `{"jsonrpc":"2.0","id":9,"method":"resources/read","params":{`+hostMeta+`}}`)).Error
		},
		func() *rpcError {
			return decodeRPC(t, modernRPC(s, "/v1/mcp", testToken, map[string]string{"Mcp-Method": "resources/read"}, `{"jsonrpc":"2.0","id":9,"method":"resources/read","params":{`+hostMeta+`}}`)).Error
		},
	} {
		if e := read(); e == nil || e.Code != rpcInvalidParams {
			t.Fatalf("read %d without a uri: %+v", i, e)
		}
		if n := appOutcomes(s, "read", "not_found"); n != i+1 {
			t.Fatalf("read %d without a uri: not_found counted %d times in all", i, n)
		}
	}
	if reply := appRPC(t, s, "/v1/mcp", composed, "resources/list", `{}`); reply.Error != nil || appOutcomes(s, "list", "served") != 2 {
		t.Fatalf("a composed listing over alpha and beta: %+v, served %d", reply.Error, appOutcomes(s, "list", "served"))
	}
	servers["beta"].down.Store(true)
	reply := appRPC(t, s, "/v1/mcp", composed, "resources/list", `{}`)
	if reply.Error != nil || !strings.Contains(string(reply.Result), `"m7gtw/unavailable_servers":["beta"]`) || appOutcomes(s, "list", "served") != 3 || appOutcomes(s, "list", "upstream_failed") != 1 {
		t.Fatalf("a composed listing with beta down: %s %+v, served %d, upstream_failed %d", reply.Result, reply.Error, appOutcomes(s, "list", "served"), appOutcomes(s, "list", "upstream_failed"))
	}
}

// The content policy (mcp_execution.apps) is edited at run time through the
// admin API: the settings name each value's source, a whole policy replaces
// the YAML block from the next request without a restart, a read already
// running keeps the policy it started with, a write repeated is recorded
// once, and a revert returns to the YAML.
func TestMCPAppsSettingsAtRunTimePostgres(t *testing.T) {
	document := "<!doctype html><p>" + strings.Repeat("a", 2000) + "</p>"
	alpha := &appServer{
		tools:     []map[string]any{appTool("show", map[string]any{"ui": map[string]any{"resourceUri": "ui://widget/app.html"}})},
		resources: []map[string]any{{"uri": "ui://widget/app.html", "name": "Widget", "mimeType": appMIME}},
		documents: map[string]map[string]any{"ui://widget/app.html": {"mimeType": appMIME, "text": document}},
	}
	upstream := alpha.serve(t).URL
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	x := config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true, AllowedOrigins: []string{upstream},
		Servers: []config.MCPExecutionServer{{ID: "alpha", EndpointURL: upstream, Tools: []config.MCPToolGrant{{Name: "show", AllowedTeamIDs: []string{"platform"}}}}},
		Apps:    config.MCPAppsConfig{MaxResourceBytes: 1 << 20}}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		for _, f := range []string{"mcp_registry", "mcp_execution", "mcp_ingress", "mcp_apps"} {
			c.Features[f] = true
		}
		c.Keys[0].Scopes, c.Keys[0].Team = []string{"mcp:read", "mcp:execute"}, "platform"
		c.MCP = []config.MCPServer{{ID: "alpha", Name: "alpha", URL: upstream, Transport: "streamable_http"}}
		c.MCPExecution = x
	}
	type settings struct {
		Version  int64                 `json:"version"`
		Apps     config.MCPAppsPolicy  `json:"apps"`
		Override *config.MCPAppsPolicy `json:"override"`
		YAML     config.MCPAppsPolicy  `json:"yaml"`
		Sources  map[string]string     `json:"sources"`
	}
	read := func() settings {
		t.Helper()
		w := adminGet(s, "/api/v1/admin/mcp/apps/settings", admin)
		var out settings
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal(w.Code, w.Body.String())
		}
		return out
	}
	write := func(method string, version int64, apps string) *httptest.ResponseRecorder {
		body := `{"version":` + strconv.FormatInt(version, 10)
		if apps != "" {
			body += `,"apps":` + apps
		}
		return adminProviderRequest(s, method, "/api/v1/admin/mcp/apps/settings", admin, csrf, body+`}`)
	}
	audits := func() int {
		t.Helper()
		conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		var n int
		if err = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE target_id='mcp_apps'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	session, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)
	readDoc := func() rpcReply {
		return appRPC(t, s, "/v1/mcp/servers/alpha/mcp", session, "resources/read", `{"uri":"ui://widget/app.html"}`)
	}
	start := read()
	if start.Override != nil || start.Apps.MaxResourceBytes != 1<<20 || start.YAML.MaxResourceBytes != 1<<20 || start.Sources["max_resource_bytes"] != "yaml" || start.Sources["permissions"] != "default" {
		t.Fatalf("the settings before any change: %+v", start)
	}
	if doc := appRead(t, readDoc()); doc.Text != document {
		t.Fatal("the document under the YAML policy")
	}
	const small = `{"max_resource_bytes":1024,"allowed_domains":[],"permissions":"strip","composed_app_only_tools":"refuse"}`
	for name, bad := range map[string]string{
		"partial":      `{"max_resource_bytes":1024}`,
		"out of bound": `{"max_resource_bytes":512,"allowed_domains":[],"permissions":"strip","composed_app_only_tools":"refuse"}`,
		"bad domain":   `{"max_resource_bytes":1024,"allowed_domains":["example.com"],"permissions":"strip","composed_app_only_tools":"refuse"}`,
	} {
		if w := write("PUT", start.Version, bad); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_mcp_apps_settings") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	// The same policy twice, the second time at the version read before
	// the first: one change, one audit row.
	for i := 0; i < 2; i++ {
		if w := write("PUT", start.Version, small); w.Code != 204 {
			t.Fatal(i, w.Code, w.Body.String())
		}
	}
	set := read()
	if set.Version != start.Version+1 || set.Override == nil || set.Apps.MaxResourceBytes != 1024 || set.Sources["max_resource_bytes"] != "console" || set.YAML.MaxResourceBytes != 1<<20 || audits() != 1 {
		t.Fatalf("after two identical writes: %+v, %d audit rows", set, audits())
	}
	if w := write("PUT", start.Version, strings.Replace(small, "strip", "pass", 1)); w.Code != 409 {
		t.Fatalf("another policy at a stale version: %d %s", w.Code, w.Body.String())
	}
	// The next request reads the new policy, with no restart.
	if reply := readDoc(); !appRefusedWith(reply, "mcp_app_too_large") {
		t.Fatalf("a read after the change: %s %+v", reply.Result, reply.Error)
	}
	var view struct {
		MCPExecution struct {
			Apps config.MCPAppsPolicy `json:"apps"`
		} `json:"mcp_execution"`
	}
	if w := adminGet(s, "/api/v1/admin/config", admin); json.Unmarshal(w.Body.Bytes(), &view) != nil || view.MCPExecution.Apps.MaxResourceBytes != 1024 {
		t.Fatalf("the configuration view: %s", w.Body.String())
	}
	// A revert, twice: the YAML again, one more audit row.
	for i := 0; i < 2; i++ {
		if w := write("DELETE", set.Version, ""); w.Code != 204 {
			t.Fatal(i, w.Code, w.Body.String())
		}
	}
	reverted := read()
	if reverted.Override != nil || reverted.Version != set.Version+1 || reverted.Sources["max_resource_bytes"] != "yaml" || audits() != 2 {
		t.Fatalf("after the revert: %+v, %d audit rows", reverted, audits())
	}
	// A read that started under the YAML policy keeps it while the policy
	// changes under it.
	release := make(chan struct{})
	alpha.holdUntil(release)
	done := make(chan rpcReply, 1)
	go func() { done <- readDoc() }()
	select {
	case <-alpha.arrived:
	case <-time.After(testwait.Limit):
		t.Fatal("the held read never reached alpha")
	}
	if w := write("PUT", reverted.Version, small); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	close(release)
	select {
	case reply := <-done:
		if doc := appRead(t, reply); doc.Text != document {
			t.Fatal("the read in flight was checked against the new policy")
		}
	case <-time.After(testwait.Limit):
		t.Fatal("the held read never ended")
	}
	alpha.holdUntil(nil)
	if reply := readDoc(); !appRefusedWith(reply, "mcp_app_too_large") {
		t.Fatalf("the next read: %s %+v", reply.Result, reply.Error)
	}
	// The settings exist with the flag.
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features["mcp_apps"] = false
	}
	if w := adminGet(s, "/api/v1/admin/mcp/apps/settings", admin); w.Code != 404 {
		t.Fatalf("with the flag off: %d", w.Code)
	}
}

// appSpan is a span as the OTLP collector receives it.
type appSpan struct {
	TraceID      string `json:"traceId"`
	SpanID       string `json:"spanId"`
	ParentSpanID string `json:"parentSpanId"`
	Name         string `json:"name"`
	Attributes   []struct {
		Key   string `json:"key"`
		Value struct {
			StringValue string `json:"stringValue"`
			IntValue    string `json:"intValue"`
		} `json:"value"`
	} `json:"attributes"`
}

func (s appSpan) attr(key string) string {
	for _, a := range s.Attributes {
		if a.Key == key {
			return a.Value.StringValue + a.Value.IntValue
		}
	}
	return ""
}

// The resource operations are traced end to end, on both revisions: the
// caller's traceparent reaches the server under the gateway's span of the
// operation, that span names the server, the outcome and the size served
// (as a tool call's span names its tool), and each read is one request log
// row, mcp_resources_read, with nothing of the document in it.
func TestMCPAppsResourceOperationsAreTracedPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	// The request log is written with usage analytics on.
	for _, f := range []string{"mcp_protocol_2026_07_28", "usage_analytics"} {
		s.config.Load().Features[f] = true
	}
	alpha := servers["alpha"]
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
	s.SetTelemetry(nil, tracer)
	session, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)
	const hostMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":` + appsCapabilities + `}`
	type step struct {
		name, method, requestID, trace string
		run                            func(traceparent, requestID string) rpcReply
	}
	legacy := func(method, params string) func(string, string) rpcReply {
		return func(traceparent, requestID string) rpcReply {
			r := httptest.NewRequest("POST", "/v1/mcp/servers/alpha/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":5,"method":"`+method+`","params":`+params+`}`))
			for k, v := range map[string]string{"Authorization": "Bearer " + testToken, "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Mcp-Session-Id": session, "MCP-Protocol-Version": "2025-11-25", "traceparent": traceparent, "X-Request-Id": requestID} {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			return decodeRPC(t, w)
		}
	}
	modern := func(method, params string) func(string, string) rpcReply {
		return func(traceparent, requestID string) rpcReply {
			headers := map[string]string{"Mcp-Method": method, "traceparent": traceparent, "X-Request-Id": requestID}
			if method == "resources/read" {
				headers["Mcp-Name"] = "ui://widget/app.html"
			}
			return decodeRPC(t, modernRPC(s, "/v1/mcp/servers/alpha/mcp", testToken, headers, `{"jsonrpc":"2.0","id":9,"method":"`+method+`","params":{`+params+hostMeta+`}}`))
		}
	}
	steps := []step{
		{name: "a 2025-11-25 listing", method: "resources/list", run: legacy("resources/list", `{}`)},
		{name: "a 2025-11-25 read", method: "resources/read", run: legacy("resources/read", `{"uri":"ui://widget/app.html"}`)},
		{name: "a 2026-07-28 listing", method: "resources/list", run: modern("resources/list", ``)},
		{name: "a 2026-07-28 read", method: "resources/read", run: modern("resources/read", `"uri":"ui://widget/app.html",`)},
	}
	for i := range steps {
		st := &steps[i]
		st.trace = strings.Repeat(strconv.Itoa(i+1), 32)
		st.requestID = "req-apps-trace-" + strconv.Itoa(i)
		alpha.mu.Lock()
		before := len(alpha.traceparents[st.method])
		alpha.mu.Unlock()
		if reply := st.run("00-"+st.trace+"-00f067aa0ba902b7-01", st.requestID); reply.Error != nil {
			t.Fatalf("%s: %+v", st.name, reply.Error)
		}
		alpha.mu.Lock()
		sent := alpha.traceparents[st.method][before:]
		alpha.mu.Unlock()
		if len(sent) != 1 || !strings.HasPrefix(sent[0], "00-"+st.trace+"-") {
			t.Fatalf("%s: the server got traceparent %v, want trace %s", st.name, sent, st.trace)
		}
		st.trace = sent[0]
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
	if strings.Contains(raw.String(), "alpha widget") || strings.Contains(raw.String(), "ui://widget/app.html") {
		t.Fatal("a span carried the document or its address")
	}
	for _, st := range steps {
		parts := strings.Split(st.trace, "-")
		var op *appSpan
		for i := range spans {
			if spans[i].TraceID == parts[1] && spans[i].SpanID == parts[2] {
				op = &spans[i]
			}
		}
		if op == nil {
			t.Fatalf("%s: no gateway span %s is the parent of the server's request", st.name, parts[2])
		}
		size, sizeWant := "gateway.mcp.resource.count", "1"
		if st.method == "resources/read" {
			size, sizeWant = "gateway.mcp.resource.bytes", strconv.Itoa(len(alphaWidget))
		}
		operation := "mcp_resources_list"
		if st.method == "resources/read" {
			operation = "mcp_resources_read"
		}
		if op.Name != st.method || op.attr("gen_ai.operation.name") != operation || op.attr("gateway.provider.id") != "alpha" || op.attr("gateway.mcp.server") != "alpha" || op.attr("gateway.mcp.outcome") != "served" || op.attr(size) != sizeWant || op.attr("mcp.method.name") != st.method {
			t.Fatalf("%s: the operation's span %+v", st.name, op)
		}
		// Its parent is the gateway's span of the request, in the caller's
		// trace.
		parent := false
		for _, other := range spans {
			parent = parent || other.TraceID == op.TraceID && other.SpanID == op.ParentSpanID
		}
		if !parent {
			t.Fatalf("%s: the operation's span has no parent in the trace", st.name)
		}
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_APPS_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for _, st := range steps {
		var rows, leaks int
		operation := map[string]string{"resources/list": "mcp_resources_list", "resources/read": "mcp_resources_read"}[st.method]
		if err := conn.QueryRow(context.Background(), `SELECT count(*), count(*) FILTER (WHERE row_to_json(e)::text LIKE '%alpha widget%' OR row_to_json(e)::text LIKE '%ui://%') FROM gateway_usage_events e WHERE request_id=$1 AND operation=$2`, st.requestID, operation).Scan(&rows, &leaks); err != nil || rows != 1 || leaks != 0 {
			t.Fatalf("%s: %d request log rows %s, %d with the document (%v)", st.name, rows, operation, leaks, err)
		}
	}
}

// managedAppUpstream is a console-managed server that answers as a server
// with MCP Apps does. tools gives its listing for an initialize that
// declared the extension or not; declared records each initialize.
func managedAppUpstream(t *testing.T, tools func(declared bool) []any) (*httptest.Server, func() []bool) {
	var mu sync.Mutex
	declarations := []bool{}
	var current atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name         string `json:"name"`
				Capabilities struct {
					Extensions map[string]json.RawMessage `json:"extensions"`
				} `json:"capabilities"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Method == "notifications/initialized" {
			w.WriteHeader(202)
			return
		}
		var result any
		switch q.Method {
		case "initialize":
			declared := q.Params.Capabilities.Extensions[mcpclient.UIExtension] != nil
			current.Store(declared)
			mu.Lock()
			declarations = append(declarations, declared)
			mu.Unlock()
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": tools(current.Load())}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "ran " + q.Params.Name}}}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "managed")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv, func() []bool {
		mu.Lock()
		defer mu.Unlock()
		return append([]bool(nil), declarations...)
	}
}

var managedSchema = map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}}

// managedApps is a console-managed server weather with MCP Apps on, and
// two keys: appsKey of a team whose plan includes mcp_apps, plainKey of a
// team whose plan leaves it out.
type managedApps struct {
	s                   *Server
	admin               string
	appsKey, plainKey   string
	appsTeam, plainTeam string
	write               func(method, path, body string) *httptest.ResponseRecorder
}

func managedAppsFixture(t *testing.T, endpoint string) managedApps {
	t.Helper()
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	m := managedApps{s: s, admin: admin}
	m.write = func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_connect", "mcp_ingress", "mcp_apps"} {
		c.Features[flag] = true
	}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true}
	var apps, plain store.Team
	_ = json.Unmarshal(m.write("POST", "/api/admin/teams", `{"name":"Apps"}`).Body.Bytes(), &apps)
	_ = json.Unmarshal(m.write("POST", "/api/admin/teams", `{"name":"Plain"}`).Body.Bytes(), &plain)
	m.appsTeam, m.plainTeam = apps.ID, plain.ID
	// The plans are configuration: the key writes below publish them.
	rights := []string{}
	for _, right := range config.EntitlementRights() {
		if right != "mcp_apps" {
			rights = append(rights, right)
		}
	}
	c.Features["plan_entitlements"], c.Features["feature_plan_entitlements"] = true, true
	c.PlanEntitlements = config.PlanEntitlementsConfig{
		Plans:        []config.EntitlementPlan{{ID: "all", Name: "All", Rights: config.EntitlementRights()}, {ID: "no-apps", Name: "No apps", Rights: rights}},
		TeamBindings: []config.TeamPlanBinding{{TeamID: apps.ID, PlanID: "all"}, {TeamID: plain.ID, PlanID: "no-apps"}},
	}
	key := func(teamID string) string {
		w := m.write("POST", "/api/admin/keys", `{"alias":"k`+teamID[len(teamID)-6:]+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"]}`)
		var k struct{ Secret string }
		_ = json.Unmarshal(w.Body.Bytes(), &k)
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
		return k.Secret
	}
	m.appsKey, m.plainKey = key(apps.ID), key(plain.ID)
	if got := m.write("POST", "/api/v1/admin/mcp/managed-servers", `{"id":"weather","name":"Weather","endpoint_url":"`+endpoint+`","auth":"none"}`); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	return m
}

// test records a snapshot of weather and returns its ID and listing.
func (m managedApps) test(t *testing.T) (int64, string) {
	t.Helper()
	var snap struct {
		SnapshotID int64 `json:"snapshot_id"`
	}
	tested := m.write("POST", "/api/v1/admin/mcp/managed-servers/weather/test", "")
	_ = json.Unmarshal(tested.Body.Bytes(), &snap)
	if tested.Code != 200 || strings.Contains(tested.Body.String(), `"unsupported":true`) {
		t.Fatal(tested.Code, tested.Body.String())
	}
	return snap.SnapshotID, tested.Body.String()
}

// approve approves the tools of a snapshot for both teams.
func (m managedApps) approve(t *testing.T, snapshot int64, version int, tools ...string) {
	t.Helper()
	grant := `"allowed_team_ids":["` + m.appsTeam + `","` + m.plainTeam + `"]`
	items := []string{}
	for _, tool := range tools {
		items = append(items, `{"name":"`+tool+`",`+grant+`}`)
	}
	if got := m.write("POST", "/api/v1/admin/mcp/managed-servers/weather/approve", `{"snapshot_id":`+jsonInt(snapshot)+`,"version":`+strconv.Itoa(version)+`,"tools":[`+strings.Join(items, ",")+`]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
}

func (m managedApps) drift(t *testing.T) bool {
	t.Helper()
	var list struct {
		Data []store.MCPManagedServer `json:"data"`
	}
	_ = json.Unmarshal(adminGet(m.s, "/api/v1/admin/mcp/managed-servers", m.admin).Body.Bytes(), &list)
	for _, x := range list.Data {
		if x.ID == "weather" {
			return x.DriftPending
		}
	}
	t.Fatal("the managed server is gone")
	return false
}

// session opens a 2025-11-25 session on weather's endpoint.
func (m managedApps) session(t *testing.T, token string, declares bool) string {
	t.Helper()
	capabilities := `{}`
	if declares {
		capabilities = appsCapabilities
	}
	w := rpcCall(m.s, context.Background(), "POST", "/v1/mcp/servers/weather/mcp", token, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":`+capabilities+`,"clientInfo":{"name":"host","version":"1"}}}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	return w.Header().Get("Mcp-Session-Id")
}

func (m managedApps) rpc(t *testing.T, token, session, method, params string) rpcReply {
	t.Helper()
	return decodeRPC(t, rpcCall(m.s, context.Background(), "POST", "/v1/mcp/servers/weather/mcp", token, session, `{"jsonrpc":"2.0","id":2,"method":"`+method+`","params":`+params+`}`))
}

// An approved tool of a console-managed server whose _meta.ui cannot be read
// is the same tool whoever calls it: a key whose plan includes MCP Apps,
// from a client that declared the extension, and a key whose plan leaves it
// out. Neither call quarantines it or records drift. The tool is app-only,
// so only the client that renders apps runs it.
func TestMCPAppsManagedDriftDoesNotDependOnTheCallerPostgres(t *testing.T) {
	upstream, _ := managedAppUpstream(t, func(bool) []any {
		return []any{map[string]any{"name": "lookup", "inputSchema": managedSchema, "_meta": map[string]any{"ui": "broken"}}, map[string]any{"name": "weather", "inputSchema": managedSchema}}
	})
	m := managedAppsFixture(t, upstream.URL)
	snapshot, _ := m.test(t)
	m.approve(t, snapshot, 0, "lookup", "weather")
	call := func(token, tool string) rpcReply {
		t.Helper()
		return m.rpc(t, token, m.session(t, token, true), "tools/call", `{"name":"`+tool+`","arguments":{"city":"Lisbon"}}`)
	}
	if reply := call(m.appsKey, "lookup"); reply.Error != nil || !strings.Contains(string(reply.Result), "ran lookup") || m.drift(t) {
		t.Fatalf("the app host of a key with MCP Apps: %s %+v, drift %v", reply.Result, reply.Error, m.drift(t))
	}
	if reply := call(m.plainKey, "weather"); reply.Error != nil || m.drift(t) {
		t.Fatalf("a key without MCP Apps: %+v, drift %v", reply.Error, m.drift(t))
	}
	if reply := call(m.plainKey, "lookup"); reply.Error == nil || reply.Error.Data["code"] == "mcp_tool_quarantined" || m.drift(t) {
		t.Fatalf("the app-only tool from a key without MCP Apps: %s %+v, drift %v", reply.Result, reply.Error, m.drift(t))
	}
}

// The extension lets a server list other tools to a host that declares it:
// this one offers chart, with an app, to such a host and chart_text to any
// other. The variant the gateway gets depends only on mcp_apps, never on
// the caller: with the flag on every operation declares the extension, the
// review's test discovery included, so chart is what the operator reviews
// and approves, and no caller (a host that declared it, a client that did
// not, the REST facade, code mode, a key whose plan leaves mcp_apps out)
// makes the server drift. What the caller declared decides only what the
// gateway passes on: a client that does not render apps gets chart, which
// is offered to models, without its _meta.ui.
func TestMCPAppsManagedVariantFollowsTheFlagPostgres(t *testing.T) {
	upstream, declarations := managedAppUpstream(t, func(declared bool) []any {
		if declared {
			return []any{map[string]any{"name": "lookup", "inputSchema": managedSchema}, map[string]any{"name": "chart", "inputSchema": managedSchema, "_meta": map[string]any{"ui": map[string]any{"resourceUri": "ui://chart/app.html", "visibility": []string{"model", "app"}}}}}
		}
		return []any{map[string]any{"name": "lookup", "inputSchema": managedSchema}, map[string]any{"name": "chart_text", "inputSchema": managedSchema}}
	})
	m := managedAppsFixture(t, upstream.URL)
	c := m.s.config.Load()
	for _, f := range []string{"extensions", "extension_javascript", "mcp_code_mode"} {
		c.Features[f] = true
	}
	c.Extensions = config.ExtensionsConfig{CodeMode: config.CodeModeConfig{MaxSteps: 4, TimeoutMS: 1500, TeamConcurrency: 1, SearchLimit: 5}}
	snapshot, listing := m.test(t)
	if !strings.Contains(listing, `"name":"chart"`) || strings.Contains(listing, "chart_text") || !strings.Contains(listing, `"mcp_apps_declared":true`) {
		t.Fatalf("the review's test discovery: %s", listing)
	}
	m.approve(t, snapshot, 0, "lookup", "chart")
	listed := func(reply rpcReply) map[string]listedTool {
		t.Helper()
		return appTools(t, reply)
	}
	for _, token := range []string{m.appsKey, m.plainKey} {
		host := m.session(t, token, true)
		tools := listed(m.rpc(t, token, host, "tools/list", `{}`))
		wantUI := token == m.appsKey
		if _, ok := tools["chart"]; !ok || (tools["chart"].Meta.UI != nil) != wantUI {
			t.Fatalf("a host that declared the extension (plan with mcp_apps %v): %+v", wantUI, tools)
		}
		if reply := m.rpc(t, token, host, "tools/call", `{"name":"chart","arguments":{}}`); reply.Error != nil || m.drift(t) {
			t.Fatalf("chart from a host: %+v, drift %v", reply.Error, m.drift(t))
		}
		model := m.session(t, token, false)
		tools = listed(m.rpc(t, token, model, "tools/list", `{}`))
		if _, ok := tools["chart"]; !ok || tools["chart"].Meta.UI != nil {
			t.Fatalf("a client that did not declare the extension: %+v", tools)
		}
		if reply := m.rpc(t, token, model, "tools/call", `{"name":"chart","arguments":{}}`); reply.Error != nil || !strings.Contains(string(reply.Result), "ran chart") || m.drift(t) {
			t.Fatalf("chart from a client without the extension: %s %+v, drift %v", reply.Result, reply.Error, m.drift(t))
		}
		if list := mcpExecutionCall(m.s, "GET", "/v1/mcp/servers/weather/tools", token, ""); list.Code != 200 || !strings.Contains(list.Body.String(), `"name":"chart"`) || strings.Contains(list.Body.String(), "resourceUri") || m.drift(t) {
			t.Fatalf("the REST listing: %d %s, drift %v", list.Code, list.Body.String(), m.drift(t))
		}
		if call := mcpExecutionCall(m.s, "POST", "/v1/mcp/servers/weather/tools/call", token, `{"name":"chart","arguments":{}}`); call.Code != 200 || m.drift(t) {
			t.Fatalf("a REST call: %d %s, drift %v", call.Code, call.Body.String(), m.drift(t))
		}
		if run := mcpExecutionCall(m.s, "POST", "/v1/mcp/code/execute", token, `{"program":"return tools.call(\"weather\", \"chart\", {}).content[0].text;"}`); run.Code != 200 || !strings.Contains(run.Body.String(), "ran chart") || m.drift(t) {
			t.Fatalf("a code mode step: %d %s, drift %v", run.Code, run.Body.String(), m.drift(t))
		}
	}
	for i, declared := range declarations() {
		if !declared {
			t.Fatalf("initialize %d did not declare the extension with mcp_apps on", i)
		}
	}
	// With the flag off the gateway declares nothing: the server's variant
	// changes, which an operator sees as drift, and a new test records the
	// text-only variant.
	c.Features["mcp_apps"] = false
	before := len(declarations())
	if call := mcpExecutionCall(m.s, "POST", "/v1/mcp/servers/weather/tools/call", m.appsKey, `{"name":"lookup","arguments":{}}`); call.Code != 200 || !m.drift(t) {
		t.Fatalf("a call with the flag off: %d %s, drift %v", call.Code, call.Body.String(), m.drift(t))
	}
	if _, listing = m.test(t); !strings.Contains(listing, "chart_text") || !strings.Contains(listing, `"mcp_apps_declared":false`) {
		t.Fatalf("the test discovery with the flag off: %s", listing)
	}
	for _, declared := range declarations()[before:] {
		if declared {
			t.Fatal("the extension was declared with mcp_apps off")
		}
	}
}

// A health check lists the variant calls get: with mcp_apps on it declares
// the extension, as every call does, and with the flag off it declares
// nothing. So the manual check of a boot server and one scheduled tick
// over a boot and a console-managed server find exactly the tools the
// operator approved for that variant (the boot grants, the managed
// server's approved snapshot): none missing, added, removed or changed.
func TestMCPAppsHealthChecksDeclareWithTheFlagPostgres(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(map[bool]string{true: "flag on", false: "flag off"}[on], func(t *testing.T) {
			upstream, declarations := managedAppUpstream(t, func(declared bool) []any {
				if declared {
					return []any{map[string]any{"name": "lookup", "inputSchema": managedSchema}, map[string]any{"name": "chart", "inputSchema": managedSchema, "_meta": map[string]any{"ui": map[string]any{"resourceUri": "ui://chart/app.html"}}}}
				}
				return []any{map[string]any{"name": "lookup", "inputSchema": managedSchema}, map[string]any{"name": "chart_text", "inputSchema": managedSchema}}
			})
			variant := []string{"lookup", "chart_text"}
			if on {
				variant = []string{"lookup", "chart"}
			}
			m := managedAppsFixture(t, upstream.URL)
			scheduled := true
			editLiveConfig(m.s, func(c *config.Config) {
				c.Features["mcp_apps"] = on
				c.Features["mcp_health_checks"], c.Features["mcp_scheduled_health"] = true, true
				grants := []config.MCPToolGrant{}
				for _, name := range variant {
					grants = append(grants, config.MCPToolGrant{Name: name, AllowedTeamIDs: []string{m.appsTeam}})
				}
				c.MCP = append(c.MCP, config.MCPServer{ID: "internal", Name: "Internal", URL: upstream.URL, Transport: "streamable_http", Scopes: []string{"team:" + m.appsTeam}})
				c.MCPExecution.AllowedOrigins = []string{originOf(upstream.URL)}
				c.MCPExecution.ScheduledHealthDefaults.DefaultEnabled = true
				c.MCPExecution.Servers = append(c.MCPExecution.Servers, config.MCPExecutionServer{ID: "internal", EndpointURL: upstream.URL, ScheduledHealth: &scheduled, Tools: grants})
			})
			snapshot, _ := m.test(t)
			m.approve(t, snapshot, 0, variant...)
			before := len(declarations())

			check := m.write("POST", "/api/admin/mcp/servers/internal/health", "")
			var manual mcpHealthResult
			if check.Code != 200 || json.Unmarshal(check.Body.Bytes(), &manual) != nil || !manual.Reachable || manual.GrantedTools != len(variant) || len(manual.MissingTools)+len(manual.AddedTools)+len(manual.RemovedTools)+len(manual.ChangedTools) != 0 {
				t.Fatalf("the manual check: %d %s", check.Code, check.Body.String())
			}
			m.s.runMCPScheduledHealth(context.Background())
			list := adminGet(m.s, "/api/admin/mcp/scheduled-health", m.admin)
			var view struct {
				Items []struct {
					ServerID string              `json:"server_id"`
					Result   *mcpScheduledResult `json:"result"`
				} `json:"items"`
			}
			if list.Code != 200 || json.Unmarshal(list.Body.Bytes(), &view) != nil || len(view.Items) != 2 {
				t.Fatalf("the scheduled results: %d %s", list.Code, list.Body.String())
			}
			for _, item := range view.Items {
				r := item.Result
				if r == nil || !r.Reachable || r.ToolCount != len(variant) || len(r.MissingTools)+len(r.AddedTools)+len(r.RemovedTools)+len(r.ChangedTools) != 0 {
					t.Fatalf("the scheduled check of %s: %s", item.ServerID, list.Body.String())
				}
			}
			if m.drift(t) {
				t.Fatal("a health check raised the managed server's drift review")
			}
			// The manual check and the two scheduled ones, each declaring
			// the extension exactly when the flag is on.
			probes := declarations()[before:]
			if len(probes) != 3 {
				t.Fatalf("%d health check initializes, want 3", len(probes))
			}
			for i, declared := range probes {
				if declared != on {
					t.Fatalf("health check initialize %d declared the extension %v with mcp_apps %v", i, declared, on)
				}
			}
		})
	}
}

// MCP Apps needs the flag and the caller's plan both: a team whose plan
// leaves out mcp_apps gets the ingress exactly as with the flag off, on
// both revisions, and the resource methods answer as unknown methods in
// JSON-RPC, never as an HTTP problem.
func TestMCPAppsNeedTheEntitlementPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	c := s.config.Load()
	c.Features["mcp_protocol_2026_07_28"] = true
	c.Features["plan_entitlements"], c.Features["feature_plan_entitlements"] = true, true
	rights := []string{}
	for _, right := range config.EntitlementRights() {
		if right != "mcp_apps" {
			rights = append(rights, right)
		}
	}
	c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "no-apps", Name: "No apps", Rights: rights}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "no-apps"}}}
	if err := s.store.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	host, init := appSession(t, s, "/v1/mcp", testToken, true)
	var answer struct {
		Capabilities map[string]json.RawMessage `json:"capabilities"`
	}
	_ = json.Unmarshal(init.Result, &answer)
	if len(answer.Capabilities) != 1 || answer.Capabilities["tools"] == nil {
		t.Fatalf("capabilities without the entitlement: %s", init.Result)
	}
	tools := appTools(t, appRPC(t, s, "/v1/mcp", host, "tools/list", `{}`))
	if _, listed := tools["alpha__refresh"]; listed || tools["alpha__show"].Meta.UI != nil {
		t.Fatalf("tools without the entitlement: %+v", tools)
	}
	for _, method := range []string{"resources/list", "resources/templates/list", "resources/read"} {
		w := rpcCall(s, context.Background(), "POST", "/v1/mcp", testToken, host, `{"jsonrpc":"2.0","id":7,"method":"`+method+`","params":{"uri":"ui://alpha/widget/app.html"}}`)
		if reply := decodeRPC(t, w); w.Code != 200 || reply.Error == nil || reply.Error.Code != rpcMethodNotFound {
			t.Fatalf("%s without the entitlement: %d %s", method, w.Code, w.Body.String())
		}
	}
	if bare := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"plain","arguments":{}}`); bare.Error == nil || bare.Error.Message != "Unknown tool" {
		t.Fatalf("an own name without the entitlement: %+v", bare.Error)
	}
	const hostMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":` + appsCapabilities + `}`
	discovered := decodeRPC(t, modernRPC(s, "/v1/mcp", testToken, map[string]string{"Mcp-Method": "server/discover"}, `{"jsonrpc":"2.0","id":9,"method":"server/discover","params":{`+hostMeta+`}}`))
	if strings.Contains(string(discovered.Result), "resources") || strings.Contains(string(discovered.Result), "io.modelcontextprotocol/ui") {
		t.Fatalf("server/discover without the entitlement: %s", discovered.Result)
	}
	w := modernRPC(s, "/v1/mcp", testToken, map[string]string{"Mcp-Method": "resources/read", "Mcp-Name": "ui://alpha/widget/app.html"}, `{"jsonrpc":"2.0","id":9,"method":"resources/read","params":{"uri":"ui://alpha/widget/app.html",`+hostMeta+`}}`)
	if reply := decodeRPC(t, w); w.Code != 404 || reply.Error == nil || reply.Error.Code != rpcMethodNotFound {
		t.Fatalf("a stateless read without the entitlement: %d %s", w.Code, w.Body.String())
	}
	for id, server := range servers {
		// The flag is on: the server's variant is the operator's, whatever
		// the caller's plan says (TestMCPAppsDeclaredUpstreamWheneverTheFlagIsOnPostgres).
		for _, declared := range server.declarations() {
			if !declared {
				t.Fatalf("server %s was not told of the extension with the flag on", id)
			}
		}
		if server.reads.Load() != 0 {
			t.Fatalf("server %s was read without the entitlement", id)
		}
	}
}

// The composed endpoint is one connection to several servers, and the
// extension scopes two things to one server: the sandbox origin an app
// asks for in _meta.ui.domain, and the app-only tools, which an app may
// call on its own server only. On /v1/mcp the domain is removed and the
// app-only tools are neither listed nor callable; the per-server endpoint
// serves both as the server wrote them.
func TestMCPAppsComposedBoundaryPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	alpha := servers["alpha"]
	alpha.resources[0]["_meta"] = map[string]any{"ui": map[string]any{"domain": "alpha.sandbox.example", "prefersBorder": true}}
	alpha.document("ui://widget/app.html", map[string]any{"mimeType": appMIME, "text": alphaWidget, "_meta": map[string]any{"ui": map[string]any{"domain": "alpha.sandbox.example", "prefersBorder": true}}})
	host, _ := appSession(t, s, "/v1/mcp", testToken, true)
	own, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)

	composedList := appRPC(t, s, "/v1/mcp", host, "resources/list", `{}`)
	if composedList.Error != nil || strings.Contains(string(composedList.Result), "sandbox.example") || !strings.Contains(string(composedList.Result), "prefersBorder") {
		t.Fatalf("the composed listing: %s %+v", composedList.Result, composedList.Error)
	}
	if doc := appRead(t, appRPC(t, s, "/v1/mcp", host, "resources/read", `{"uri":"ui://alpha/widget/app.html"}`)); doc.Meta.UI["domain"] != nil || string(doc.Meta.UI["prefersBorder"]) != "true" {
		t.Fatalf("the composed document's declarations: %v", doc.Meta.UI)
	}
	if ownList := appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "resources/list", `{}`); ownList.Error != nil || !strings.Contains(string(ownList.Result), `"domain":"alpha.sandbox.example"`) {
		t.Fatalf("the per-server listing: %s %+v", ownList.Result, ownList.Error)
	}
	if doc := appRead(t, appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "resources/read", `{"uri":"ui://widget/app.html"}`)); string(doc.Meta.UI["domain"]) != `"alpha.sandbox.example"` {
		t.Fatalf("the per-server document's declarations: %v", doc.Meta.UI)
	}

	tools := appTools(t, appRPC(t, s, "/v1/mcp", host, "tools/list", `{}`))
	for _, hidden := range []string{"alpha__refresh", "beta__refresh", "beta__ping_beta"} {
		if _, listed := tools[hidden]; listed {
			t.Fatalf("%s is app-only and was listed on the composed endpoint", hidden)
		}
	}
	if ui := tools["alpha__show"].Meta.UI; ui == nil || ui.ResourceURI != "ui://alpha/widget/app.html" {
		t.Fatalf("a model-visible app tool lost its app: %+v", tools["alpha__show"])
	}
	for _, name := range []string{"alpha__refresh", "ping_beta", "refresh"} {
		if reply := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"`+name+`","arguments":{}}`); reply.Error == nil {
			t.Fatalf("%s was callable on the composed endpoint: %s", name, reply.Result)
		}
	}
	if n := appCalls(servers); n != 0 {
		t.Fatalf("%d app-only calls reached a server through the composed endpoint", n)
	}
	if ui := appTools(t, appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "tools/list", `{}`))["refresh"].Meta.UI; ui == nil || !reflect.DeepEqual(ui.Visibility, []string{"app"}) {
		t.Fatalf("the per-server listing of an app-only tool: %+v", ui)
	}
	if called := appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "tools/call", `{"name":"refresh","arguments":{}}`); called.Error != nil || alpha.calls.Load() != 1 {
		t.Fatalf("the per-server call of an app-only tool: %s %+v", called.Result, called.Error)
	}
	// allow serves them on /v1/mcp too; the domain stays removed.
	s.config.Load().MCPExecution.Apps.ComposedAppOnlyTools = config.MCPAppsComposedAllow
	if _, listed := appTools(t, appRPC(t, s, "/v1/mcp", host, "tools/list", `{}`))["alpha__refresh"]; !listed {
		t.Fatal("an app-only tool with composed_app_only_tools: allow was not listed")
	}
	if called := appRPC(t, s, "/v1/mcp", host, "tools/call", `{"name":"alpha__refresh","arguments":{}}`); called.Error != nil || alpha.calls.Load() != 2 {
		t.Fatalf("an app-only call with composed_app_only_tools: allow: %s %+v", called.Result, called.Error)
	}
	if doc := appRead(t, appRPC(t, s, "/v1/mcp", host, "resources/read", `{"uri":"ui://alpha/widget/app.html"}`)); doc.Meta.UI["domain"] != nil {
		t.Fatalf("the domain with composed_app_only_tools: allow: %v", doc.Meta.UI)
	}
}

// A resource address keeps working whatever the case of its scheme, which
// a URI parser may fold, and up to the longest address a server may use
// once the composed endpoint adds its server segment.
func TestMCPAppsSchemeCaseAndLengthPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	alpha := servers["alpha"]
	long := "ui://w/" + strings.Repeat("a", 1024-len("ui://w/"))
	alpha.addTool(appTool("upper", map[string]any{"ui": map[string]any{"resourceUri": "UI://widget/upper.html"}}))
	alpha.addTool(appTool("long", map[string]any{"ui": map[string]any{"resourceUri": long}}))
	grantApps(s, "alpha", "upper", "long")
	alpha.document("UI://widget/upper.html", map[string]any{"mimeType": appMIME, "text": "<p>upper</p>"})
	alpha.document(long, map[string]any{"mimeType": appMIME, "text": "<p>long</p>"})
	host, _ := appSession(t, s, "/v1/mcp", testToken, true)
	own, _ := appSession(t, s, "/v1/mcp/servers/alpha/mcp", testToken, true)
	tools := appTools(t, appRPC(t, s, "/v1/mcp", host, "tools/list", `{}`))
	composedLong := tools["alpha__long"].Meta.UI
	if composedLong == nil || composedLong.ResourceURI != "ui://alpha/"+long[len("ui://"):] {
		t.Fatalf("the long tool: %+v", tools["alpha__long"])
	}
	upper := tools["alpha__upper"].Meta.UI
	if upper == nil {
		t.Fatalf("the upper-case tool: %+v", tools["alpha__upper"])
	}
	for _, uri := range []string{upper.ResourceURI, "UI://alpha/widget/upper.html", "ui://alpha/widget/upper.html"} {
		if doc := appRead(t, appRPC(t, s, "/v1/mcp", host, "resources/read", `{"uri":"`+uri+`"}`)); doc.Text != "<p>upper</p>" || doc.URI != uri {
			t.Fatalf("composed %s: %+v", uri, doc)
		}
	}
	for _, uri := range []string{"UI://widget/upper.html", "ui://widget/upper.html"} {
		if doc := appRead(t, appRPC(t, s, "/v1/mcp/servers/alpha/mcp", own, "resources/read", `{"uri":"`+uri+`"}`)); doc.Text != "<p>upper</p>" || doc.URI != uri {
			t.Fatalf("per-server %s: %+v", uri, doc)
		}
	}
	if doc := appRead(t, appRPC(t, s, "/v1/mcp", host, "resources/read", `{"uri":"`+composedLong.ResourceURI+`"}`)); doc.Text != "<p>long</p>" {
		t.Fatalf("the longest composed address: %+v", doc)
	}
}

// The wire bound of a read leaves room for the JSON escapes of HTML: a
// document under the size limit is served even when most of its bytes are
// markup a server's encoder writes as six-byte escapes.
func TestMCPAppsEscapedDocumentPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	const path = "/v1/mcp/servers/alpha/mcp"
	session, _ := appSession(t, s, path, testToken, true)
	// Half of it < and >, written < and > by the fixture's
	// encoder: about 3.5 times its size on the wire.
	document := strings.Repeat("<a>b", (1<<20-64)/4)
	servers["alpha"].document("ui://widget/app.html", map[string]any{"mimeType": appMIME, "text": document})
	if got := appRead(t, appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`)); got.Text != document {
		t.Fatalf("an escaped document under the bound: %d bytes served", len(got.Text))
	}
}

// Every resource operation is counted once, also when it fails before the
// server answers a resource method: the upstream unreachable at
// initialize, its tool discovery failing, or the gateway out of MCP slots.
func TestMCPAppsEarlyFailuresAreCountedPostgres(t *testing.T) {
	s, servers := appsFixture(t)
	const path = "/v1/mcp/servers/alpha/mcp"
	session, _ := appSession(t, s, path, testToken, true)
	count := func(operation, outcome string) int { return appOutcomes(s, operation, outcome) }
	servers["alpha"].down.Store(true)
	if reply := appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`); reply.Error == nil {
		t.Fatal("a read of a server that is down")
	}
	if reply := appRPC(t, s, path, session, "resources/list", `{}`); reply.Error == nil {
		t.Fatal("a listing of a server that is down")
	}
	servers["alpha"].down.Store(false)
	servers["alpha"].unlisted.Store(true)
	if reply := appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`); reply.Error == nil {
		t.Fatal("a read of a server whose discovery fails")
	}
	servers["alpha"].unlisted.Store(false)
	if read, list := count("read", "upstream_failed"), count("list", "upstream_failed"); read != 2 || list != 1 {
		t.Fatalf("upstream failures counted: read %d, list %d", read, list)
	}
	shortAdmissionWait(t)
	for i := 0; i < cap(s.heavyLimit); i++ {
		s.heavyLimit <- struct{}{}
	}
	busy := appRPC(t, s, path, session, "resources/read", `{"uri":"ui://widget/app.html"}`)
	for i := 0; i < cap(s.heavyLimit); i++ {
		<-s.heavyLimit
	}
	if busy.Error == nil || busy.Error.Data["code"] != "mcp_busy" {
		t.Fatalf("a read with no MCP slot: %+v", busy.Error)
	}
	if n := count("read", "refused"); n != 1 {
		t.Fatalf("a read refused for capacity counted %d times", n)
	}
}

// TestMCPAppsOfficialSDK runs the official MCP SDK 2.x and the MCP Apps SDK
// 2.x (testdata/mcp-apps-sdk, pinned by its package-lock.json) against the
// ingress: an upstream built with McpServer and the ext-apps server helpers,
// and a host built with Client, AppBridge and App, on the per-server and the
// composed endpoint, for each upstream protocol policy, each client
// revision and each allowed_domains policy. It is skipped unless
// GATEWAY_MCP_APPS_SDK_MODULES names a node_modules directory installed
// from that lockfile (npm ci --ignore-scripts); GATEWAY_MCP_APPS_SDK_NODE
// names the Node binary, node on the PATH by default. No network in the
// gate.
func TestMCPAppsOfficialSDK(t *testing.T) {
	modules := os.Getenv("GATEWAY_MCP_APPS_SDK_MODULES")
	if modules == "" {
		t.Skip("set GATEWAY_MCP_APPS_SDK_MODULES to node_modules installed from testdata/mcp-apps-sdk/package-lock.json")
	}
	node := os.Getenv("GATEWAY_MCP_APPS_SDK_NODE")
	if node == "" {
		node = "node"
	}
	// The scripts run from a directory of their own, beside the installed
	// modules, so nothing is written into the tree.
	dir := t.TempDir()
	for _, name := range []string{"server.mjs", "client.mjs", "view.mjs", "package.json"} {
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
	server := exec.CommandContext(ctx, node, filepath.Join(dir, "server.mjs"))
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
	var upstream string
	select {
	case port := <-listening:
		upstream = "http://127.0.0.1:" + port + "/mcp"
	case <-time.After(60 * time.Second):
		t.Fatal("the SDK server did not start")
	}

	s, _ := appsFixture(t)
	c := s.config.Load()
	c.Features["mcp_protocol_2026_07_28"] = true
	c.MCP = []config.MCPServer{{ID: "weather", Name: "Weather", URL: upstream, Transport: "streamable_http"}}
	grants := []config.MCPToolGrant{{Name: "show_weather", AllowedTeamIDs: []string{"platform"}}, {Name: "refresh_weather", AllowedTeamIDs: []string{"platform"}}}
	c.MCPExecution.Servers = []config.MCPExecutionServer{{ID: "weather", EndpointURL: upstream, Tools: grants}}
	c.MCPExecution.AllowedOrigins = []string{originOf(upstream)}
	c.MCPExecution.Composition.Servers = []string{"weather"}
	s.base.MCP = c.MCP
	s.base.MCPExecution = c.MCPExecution
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()

	runs := 0
	for _, policy := range []string{"2025-11-25", "2026-07-28", "auto"} {
		for _, domains := range []string{"refuse", "allow"} {
			s.base.MCPExecution.ProtocolVersion = policy
			s.config.Load().MCPExecution.Apps.AllowedDomains = nil
			if domains == "allow" {
				s.config.Load().MCPExecution.Apps.AllowedDomains = []string{"https://api.example.com"}
			}
			endpoints := [][2]string{{"server", "refuse"}, {"composed", "refuse"}}
			if policy == "auto" {
				endpoints = append(endpoints, [2]string{"composed", "allow"})
			}
			for _, endpoint := range endpoints {
				s.config.Load().MCPExecution.Apps.ComposedAppOnlyTools = endpoint[1]
				path := "/v1/mcp/servers/weather/mcp"
				if endpoint[0] == "composed" {
					path = "/v1/mcp"
				}
				for _, mode := range []string{"legacy", "2026-07-28"} {
					run, stop := context.WithTimeout(context.Background(), 60*time.Second)
					cmd := exec.CommandContext(run, node, filepath.Join(dir, "client.mjs"), mode, domains, endpoint[0], endpoint[1])
					cmd.Env = append(os.Environ(), "GATEWAY_URL="+gateway.URL+path, "GATEWAY_KEY="+testToken)
					out, err := cmd.CombinedOutput()
					stop()
					var report struct {
						Passed, Failed int
					}
					if err != nil || json.Unmarshal(lastLine(out), &report) != nil || report.Failed != 0 || report.Passed == 0 {
						t.Fatalf("upstream %s, client %s, domains %s, %v: %v\n%s", policy, mode, domains, endpoint, err, out)
					}
					runs++
				}
			}
		}
	}
	t.Logf("%d SDK client runs passed", runs)
}

// A held problem is relayed as JSON with its status, body and code, even
// when the step that wrote it left its type unset: the relay never lets a
// browser sniff the bytes as HTML.
func TestRelayMCPCaptureNamesJSON(t *testing.T) {
	held := newMCPCapture()
	held.Header().Set("Retry-After", "1")
	held.WriteHeader(http.StatusServiceUnavailable)
	_, _ = held.Write([]byte(`{"error":{"code":"unavailable","message":"<b>x</b>"}}`))
	w := httptest.NewRecorder()
	if code := relayMCPCapture(w, held); code != "unavailable" {
		t.Fatalf("relayed code %q", code)
	}
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Retry-After") != "1" ||
		w.Body.String() != `{"error":{"code":"unavailable","message":"<b>x</b>"}}` {
		t.Fatalf("relayed answer: %d %v %s", w.Code, w.Header(), w.Body)
	}
}
