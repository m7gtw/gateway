package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// appsUpstream answers as a server with one app tool and its document; sse
// sends the read over an event stream. It records the capabilities the
// client declared.
func appsUpstream(t *testing.T, document string, sse bool, apps bool) (*Client, *[]string) {
	t.Helper()
	var mu sync.Mutex
	declared := []string{}
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Capabilities json.RawMessage `json:"capabilities"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		w.Header().Set("Mcp-Session-Id", "s1")
		switch q.Method {
		case "initialize":
			mu.Lock()
			declared = append(declared, string(q.Params.Capabilities))
			mu.Unlock()
			rpcResponse(w, q.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}}}, false)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			schema := map[string]any{"type": "object"}
			rpcResponse(w, q.ID, map[string]any{"tools": []any{
				map[string]any{"name": "show", "inputSchema": schema, "_meta": map[string]any{"ui": map[string]any{"resourceUri": "ui://w/app.html", "visibility": []string{"model", "app", "other"}, "future": 1}, "vendor/x": "y"}},
				map[string]any{"name": "tick", "inputSchema": schema, "_meta": map[string]any{"ui": map[string]any{"visibility": []string{"app"}}}},
				map[string]any{"name": "none", "inputSchema": schema, "_meta": map[string]any{"ui": map[string]any{"visibility": []string{}}}},
				map[string]any{"name": "old", "inputSchema": schema, "_meta": map[string]any{"ui/resourceUri": "ui://w/old.html"}},
				map[string]any{"name": "web", "inputSchema": schema, "_meta": map[string]any{"ui": map[string]any{"resourceUri": "https://example.com/app.html"}}},
				map[string]any{"name": "plain", "inputSchema": schema},
			}}, false)
		case "resources/list":
			rpcResponse(w, q.ID, map[string]any{"resources": []any{
				map[string]any{"uri": "ui://w/app.html", "name": "App", "mimeType": AppMIME, "_meta": map[string]any{"ui": map[string]any{"prefersBorder": true}, "vendor/x": "y"}},
				map[string]any{"uri": "file:///etc/hosts", "name": "Hosts"},
				map[string]any{"uri": "ui://w/app.html", "name": "Duplicate"},
			}}, false)
		case "resources/read":
			rpcResponse(w, q.ID, map[string]any{"contents": []any{map[string]any{"uri": "ui://w/app.html", "mimeType": AppMIME, "text": document, "_meta": map[string]any{"ui": map[string]any{"csp": map[string]any{}}, "vendor/x": "y"}}}}, sse)
		}
	})
	c.SetApps(apps)
	if e := c.Initialize(context.Background()); e != nil {
		t.Fatal(e)
	}
	return c, &declared
}

// A session with SetApps declares the extension and keeps the app members
// of each tool, and nothing else of _meta; a session without it declares
// nothing and keeps nothing.
func TestAppsToolMetadataIsOptIn(t *testing.T) {
	ctx := context.Background()
	plain, declared := appsUpstream(t, "<p>x</p>", false, false)
	tools, e := plain.Tools(ctx)
	if e != nil || len(tools) != 6 {
		t.Fatal(len(tools), e)
	}
	for _, tool := range tools {
		// Visibility is still read: an app-only tool is known as one.
		if len(tool.Meta) != 0 || tool.AppResource() != "" || tool.AppOnly() != (tool.Name == "tick" || tool.Name == "none") {
			t.Fatalf("%s kept app metadata without SetApps: %s, app-only %v", tool.Name, tool.Meta, tool.AppOnly())
		}
	}
	if (*declared)[0] != `{}` {
		t.Fatalf("declared %s without SetApps", (*declared)[0])
	}
	apps, declared := appsUpstream(t, "<p>x</p>", false, true)
	if want := `{"extensions":{"io.modelcontextprotocol/ui":{"mimeTypes":["text/html;profile=mcp-app"]}}}`; (*declared)[0] != want {
		t.Fatalf("declared %s, want %s", (*declared)[0], want)
	}
	tools, e = apps.Tools(ctx)
	if e != nil {
		t.Fatal(e)
	}
	got := map[string]Tool{}
	for _, tool := range tools {
		got[tool.Name] = tool
	}
	if raw, _ := json.Marshal(got["show"].Meta); string(raw) != `{"ui":{"resourceUri":"ui://w/app.html","visibility":["model","app"]}}` {
		t.Fatalf("show kept %s", raw)
	}
	for name, want := range map[string]struct {
		resource string
		appOnly  bool
	}{"show": {"ui://w/app.html", false}, "tick": {"", true}, "none": {"", true}, "old": {"ui://w/old.html", false}, "web": {"", false}, "plain": {"", false}} {
		if tool := got[name]; tool.AppResource() != want.resource || tool.AppOnly() != want.appOnly {
			t.Errorf("%s: resource %q app-only %v, want %q %v", name, tool.AppResource(), tool.AppOnly(), want.resource, want.appOnly)
		}
	}
	if got["web"].Meta != nil || got["plain"].Meta != nil {
		t.Fatalf("a tool without an app kept metadata: %v %v", got["web"].Meta, got["plain"].Meta)
	}
}

// Only ui:// resources are listed, once each, with _meta reduced to ui.
func TestAppsResourcesListAndRead(t *testing.T) {
	ctx := context.Background()
	for _, sse := range []bool{false, true} {
		// Larger than one ordinary answer and than one ordinary event.
		document := "<!doctype html>" + strings.Repeat("a", maxResponse+200<<10)
		c, _ := appsUpstream(t, document, sse, true)
		listed, e := c.AppResources(ctx)
		if e != nil || len(listed) != 1 || listed[0].URI != "ui://w/app.html" || listed[0].Name != "App" {
			t.Fatalf("listed %+v %v", listed, e)
		}
		if raw, _ := json.Marshal(listed[0].Meta); string(raw) != `{"ui":{"prefersBorder":true}}` {
			t.Fatalf("listed _meta %s", raw)
		}
		if _, e := c.ReadAppResource(ctx, "ui://w/app.html", maxResponse); !errors.Is(e, ErrLimit) {
			t.Fatalf("sse %v: a document over the bound: %v", sse, e)
		}
		c, _ = appsUpstream(t, document, sse, true)
		contents, e := c.ReadAppResource(ctx, "ui://w/app.html", 2*len(document))
		if e != nil || len(contents) != 1 || contents[0].Text == nil || *contents[0].Text != document || contents[0].MIMEType != AppMIME {
			t.Fatalf("sse %v: read failed: %v", sse, e)
		}
		if raw, _ := json.Marshal(contents[0].Meta); string(raw) != `{"ui":{"csp":{}}}` {
			t.Fatalf("read _meta %s", raw)
		}
		// The larger read did not loosen the bound of what follows.
		if _, e := c.Tools(ctx); e != nil {
			t.Fatalf("sse %v: a listing after the read: %v", sse, e)
		}
		if _, e := c.ReadAppResource(ctx, "file:///etc/hosts", maxResponse); !errors.Is(e, ErrResource) {
			t.Fatalf("a resource outside ui://: %v", e)
		}
	}
}

func TestAppResourceURI(t *testing.T) {
	for uri, want := range map[string]bool{"ui://a": true, "UI://a/b?c=1": true, "ui://": false, "ui:/a": false, "https://a": false, "ui://a b": false, "ui://a\nb": false, "ui://" + strings.Repeat("a", 1024): false} {
		if AppResourceURI(uri) != want {
			t.Errorf("AppResourceURI(%q) = %v", uri, !want)
		}
	}
}

// On 2026-07-28 a resources/read carries the Mcp-Name header with the URI
// (SEP-2243 requires it on tools/call, prompts/get and resources/read), and
// a server that checks it, as the official SDK 2.x does, refuses a read
// without it with -32020. Found against @modelcontextprotocol/server 2.5.0:
// every app read through an upstream on 2026-07-28 failed.
func TestModernAppReadMirrorsTheURIInMcpName(t *testing.T) {
	// Not plain ASCII, so the header carries the base64 form.
	const uri = "ui://w/app.html?city=São"
	var mu sync.Mutex
	names := []string{}
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		switch q.Method {
		case "server/discover":
			rpcResponse(w, q.ID, map[string]any{"resultType": "complete", "supportedVersions": []string{ProtocolModern}, "capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}}}, false)
		case "resources/read":
			mu.Lock()
			names = append(names, strings.Join(r.Header.Values("Mcp-Name"), "|"))
			mu.Unlock()
			if r.Header.Get("Mcp-Name") != EncodeHeaderValue(q.Params["uri"].(string)) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(400)
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "error": map[string]any{"code": CodeHeaderMismatch, "message": "the required Mcp-Name header is absent"}})
				return
			}
			rpcResponse(w, q.ID, map[string]any{"resultType": "complete", "contents": []any{map[string]any{"uri": uri, "mimeType": AppMIME, "text": "<p>x</p>"}}}, false)
		default:
			w.WriteHeader(404)
		}
	})
	c.SetMode(ModeModern)
	c.SetApps(true)
	ctx := context.Background()
	if e := c.Initialize(ctx); e != nil {
		t.Fatal(e)
	}
	contents, e := c.ReadAppResource(ctx, uri, maxResponse)
	if e != nil || len(contents) != 1 || contents[0].Text == nil || *contents[0].Text != "<p>x</p>" {
		t.Fatalf("read: %+v %v", contents, e)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(names) != 1 || names[0] != EncodeHeaderValue(uri) {
		t.Fatalf("Mcp-Name sent %q, want one %q", names, EncodeHeaderValue(uri))
	}
}

// metaUpstream lists tools carrying the given _meta values as written, and
// answers every call.
func metaUpstream(t *testing.T, metas map[string]string, apps bool) *Client {
	t.Helper()
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		w.Header().Set("Mcp-Session-Id", "s1")
		switch q.Method {
		case "initialize":
			rpcResponse(w, q.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}}, false)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			tools := []json.RawMessage{json.RawMessage(`{"name":"plain","inputSchema":{"type":"object"}}`)}
			for name, meta := range metas {
				tools = append(tools, json.RawMessage(`{"name":"`+name+`","inputSchema":{"type":"object"},"_meta":`+meta+`}`))
			}
			rpcResponse(w, q.ID, map[string]any{"tools": tools}, false)
		case "tools/call":
			rpcResponse(w, q.ID, map[string]any{"content": []any{map[string]any{"type": "text", "text": "ran"}}}, false)
		}
	})
	c.SetApps(apps)
	if e := c.Initialize(context.Background()); e != nil {
		t.Fatal(e)
	}
	return c
}

// A _meta.ui the gateway cannot read (not an object, a member of the wrong
// type, a visibility that is not a list of strings, past its bound), and a
// _meta that is not an object, make the tool app-only with MCP Apps on or
// off: the gateway cannot tell whether the server meant to keep the tool
// from models, so it never offers it to one. The tool is classified the
// same way whatever the session declared, so the drift of a reviewed server
// never depends on who called; with SetApps it carries that visibility, so
// a host keeps it from its model as well. A deprecated flat key that cannot
// be read names no app and changes nothing else.
func TestUnreadableToolUIIsAppOnly(t *testing.T) {
	ctx := context.Background()
	metas := map[string]string{
		"good":     `{"ui":{"resourceUri":"ui://w/app.html"}}`,
		"vendor":   `{"vendor/x":"y"}`,
		"nullui":   `{"ui":null}`,
		"badflat":  `{"ui/resourceUri":5}`,
		"text":     `"x"`,
		"list":     `[]`,
		"badui":    `{"ui":"x"}`,
		"badvis":   `{"ui":{"visibility":"app"}}`,
		"badentry": `{"ui":{"visibility":["app",5]}}`,
		"baduri":   `{"ui":{"resourceUri":5}}`,
		"escaped":  `{"\u0075i":"x"}`,
		"huge":     `{"ui":{"resourceUri":"ui://w/app.html","pad":"` + strings.Repeat("a", appMetaLimit) + `"}}`,
	}
	unreadable := map[string]bool{"text": true, "list": true, "badui": true, "badvis": true, "badentry": true, "baduri": true, "escaped": true, "huge": true}
	for _, apps := range []bool{false, true} {
		c := metaUpstream(t, metas, apps)
		tools, e := c.Tools(ctx)
		if e != nil || len(c.Unsupported()) != 0 || len(tools) != len(metas)+1 {
			t.Fatalf("apps %v: %d tools, %d unsupported, %v", apps, len(tools), len(c.Unsupported()), e)
		}
		for _, tool := range tools {
			if tool.AppOnly() != unreadable[tool.Name] {
				t.Errorf("apps %v: %s app-only %v", apps, tool.Name, tool.AppOnly())
			}
			switch {
			case !apps && len(tool.Meta) != 0:
				t.Errorf("%s kept metadata without SetApps: %s", tool.Name, tool.Meta)
			case apps && unreadable[tool.Name] && string(tool.Meta) != `{"ui":{"visibility":["app"]}}`:
				t.Errorf("%s is app-only and was offered as %s", tool.Name, tool.Meta)
			case apps && (tool.Name == "badflat" || tool.Name == "vendor" || tool.Name == "nullui") && len(tool.Meta) != 0:
				t.Errorf("%s gained app metadata: %s", tool.Name, tool.Meta)
			}
			if out, e := c.Call(ctx, tool, json.RawMessage(`{}`)); e != nil || !strings.Contains(string(out), "ran") {
				t.Fatalf("calling %s: %s %v", tool.Name, out, e)
			}
		}
	}
}

// Whether a tool is app-only does not depend on the session declaring the
// extension: a session without it still knows which tools must never reach
// a model, so turning MCP Apps off never widens what a model sees.
func TestAppOnlyIsKnownWithoutApps(t *testing.T) {
	c := metaUpstream(t, map[string]string{"tick": `{"ui":{"visibility":["app"]}}`, "both": `{"ui":{"visibility":["model","app"],"resourceUri":"ui://w/a.html"}}`}, false)
	tools, e := c.Tools(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	for _, tool := range tools {
		if tool.AppOnly() != (tool.Name == "tick") || len(tool.Meta) != 0 {
			t.Fatalf("%s: app-only %v, metadata %s", tool.Name, tool.AppOnly(), tool.Meta)
		}
	}
}

// Reading the _meta of a tool that has none costs nothing, with MCP Apps on
// or off: the listing of a server without apps pays nothing for them.
func TestToolWithoutMetaAllocatesNothing(t *testing.T) {
	for _, apps := range []bool{false, true} {
		c := &Client{apps: apps}
		tool := Tool{Name: "plain"}
		if n := testing.AllocsPerRun(100, func() { c.reduceToolMeta(&tool) }); n != 0 {
			t.Fatalf("apps %v: %v allocations for a tool without _meta", apps, n)
		}
	}
}

// A _meta that names no ui member costs nothing to read either: a server
// whose tools carry other metadata pays nothing for MCP Apps, on or off.
func TestToolMetaWithoutUIAllocatesNothing(t *testing.T) {
	raw := json.RawMessage(`{"vendor/x":"y","progress":{"total":3}}`)
	for _, apps := range []bool{false, true} {
		c := &Client{apps: apps}
		tool := Tool{Name: "plain"}
		if n := testing.AllocsPerRun(100, func() { tool.Meta = raw; c.reduceToolMeta(&tool) }); n != 0 || tool.AppOnly() || tool.Meta != nil {
			t.Fatalf("apps %v: %v allocations, app-only %v, kept %s", apps, n, tool.AppOnly(), tool.Meta)
		}
	}
}

// BenchmarkToolsListWithMeta lists a server of 50 tools that each carry a
// _meta with no app in it, as servers send vendor hints.
func BenchmarkToolsListWithMeta(b *testing.B) {
	tools := make([]json.RawMessage, 0, 50)
	for i := 0; i < 50; i++ {
		tools = append(tools, json.RawMessage(`{"name":"tool_`+strconv.Itoa(i)+`","description":"a tool","inputSchema":{"type":"object","properties":{"city":{"type":"string"}}},"_meta":{"vendor/hint":"cached","vendor/cost":{"units":3}}}`))
	}
	// The listing is always request 2 of the session: the benchmark sets
	// the client's next ID before each one.
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "result": map[string]any{"tools": tools}})
	for _, apps := range []bool{false, true} {
		b.Run("apps="+strconv.FormatBool(apps), func(b *testing.B) {
			c, _ := testMCPClient(b, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					w.WriteHeader(204)
					return
				}
				var q struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				_ = json.NewDecoder(r.Body).Decode(&q)
				w.Header().Set("Mcp-Session-Id", "s1")
				switch q.Method {
				case "initialize":
					rpcResponse(w, q.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}}, false)
				case "notifications/initialized":
					w.WriteHeader(202)
				default:
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(body)
				}
			})
			c.SetApps(apps)
			ctx := context.Background()
			if e := c.Initialize(ctx); e != nil {
				b.Fatal(e)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// The session's byte bound is for one operation, not for a
				// benchmark's thousands of listings.
				c.bytes, c.next = 0, 2
				if listed, e := c.Tools(ctx); e != nil || len(listed) != 50 {
					b.Fatal(len(listed), e)
				}
			}
		})
	}
}

// A server that pages its resources, most of them not ui://, still has its
// app resources listed: the pages of other resources do not use up the
// bound.
func TestAppResourcesPastManyOtherPages(t *testing.T) {
	const pages = 12
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Cursor string `json:"cursor"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		w.Header().Set("Mcp-Session-Id", "s1")
		switch q.Method {
		case "initialize":
			rpcResponse(w, q.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}}}, false)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "resources/list":
			page := 0
			if q.Params.Cursor != "" {
				page, _ = strconv.Atoi(q.Params.Cursor)
			}
			items := []any{}
			for i := 0; i < 20; i++ {
				items = append(items, map[string]any{"uri": "file:///docs/" + strconv.Itoa(page) + "/" + strconv.Itoa(i), "name": "doc"})
			}
			result := map[string]any{}
			if page == pages-1 {
				items = append(items, map[string]any{"uri": "ui://w/app.html", "name": "App", "mimeType": AppMIME})
			} else {
				result["nextCursor"] = strconv.Itoa(page + 1)
			}
			result["resources"] = items
			rpcResponse(w, q.ID, result, false)
		}
	})
	c.SetApps(true)
	ctx := context.Background()
	if e := c.Initialize(ctx); e != nil {
		t.Fatal(e)
	}
	listed, e := c.AppResources(ctx)
	if e != nil || len(listed) != 1 || listed[0].URI != "ui://w/app.html" {
		t.Fatalf("listed %+v after %d pages: %v", listed, pages, e)
	}
}

// rawUpstream answers tools/list, resources/list and resources/read with
// the raw JSON objects given, as a server wrote them.
func rawUpstream(t *testing.T, tools, resources, contents []string) *Client {
	t.Helper()
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		w.Header().Set("Mcp-Session-Id", "s1")
		raw := func(items []string) []json.RawMessage {
			out := []json.RawMessage{}
			for _, item := range items {
				out = append(out, json.RawMessage(item))
			}
			return out
		}
		switch q.Method {
		case "initialize":
			rpcResponse(w, q.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}}}, false)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			rpcResponse(w, q.ID, map[string]any{"tools": raw(tools)}, false)
		case "resources/list":
			rpcResponse(w, q.ID, map[string]any{"resources": raw(resources)}, false)
		case "resources/read":
			rpcResponse(w, q.ID, map[string]any{"contents": raw(contents)}, false)
		}
	})
	c.SetApps(true)
	if e := c.Initialize(context.Background()); e != nil {
		t.Fatal(e)
	}
	return c
}

// The specification names _meta, ui, resourceUri and visibility exactly;
// encoding/json would match "_Meta" or "Visibility" without regard to case.
// A member spelled another way is a member the specification does not
// define: it is ignored, never read as the one it resembles, and never
// makes a tool unreadable. A key written with an escape is the key it
// decodes to.
func TestAppMetadataKeysAreExactCase(t *testing.T) {
	ctx := context.Background()
	tool := func(name, members string) string {
		return `{"name":"` + name + `","inputSchema":{"type":"object","properties":{"_Meta":{"type":"string"}}},` + members + `}`
	}
	c := rawUpstream(t, []string{
		tool("upper_meta", `"_Meta":{"ui":{"visibility":["app"]}}`),
		tool("both_meta", `"_meta":{"ui":{"resourceUri":"ui://w/a.html"}},"_META":{"ui":{"visibility":["app"]}}`),
		tool("upper_vis", `"_meta":{"ui":{"Visibility":["app"]}}`),
		tool("upper_vis_bad", `"_meta":{"ui":{"Visibility":5,"resourceUri":"ui://w/b.html"}}`),
		tool("upper_uri", `"_meta":{"ui":{"ResourceUri":"ui://w/a.html"}}`),
		tool("upper_ui", `"_meta":{"UI":{"visibility":["app"]}}`),
		tool("escaped_meta", `"_meta":{"ui":{"visibility":["app"]}}`),
		tool("escaped_vis", `"_meta":{"ui":{"visibility":["app"],"resourceUri":"ui://w/c.html"}}`),
		tool("both_vis", `"_meta":{"ui":{"visibility":["model"],"VISIBILITY":["app"]}}`),
	}, []string{
		`{"uri":"ui://w/a.html","name":"A","_Meta":{"ui":{"prefersBorder":true}}}`,
		`{"uri":"ui://w/b.html","name":"B","_meta":{"ui":{"prefersBorder":true}},"_META":{"ui":{"prefersBorder":false}}}`,
	}, []string{
		`{"uri":"ui://w/a.html","mimeType":"` + AppMIME + `","text":"<p>a</p>","_Meta":{"ui":{"csp":{}}}}`,
	})
	tools, e := c.Tools(ctx)
	if e != nil || len(tools) != 9 {
		t.Fatal(len(tools), e)
	}
	want := map[string]struct {
		resource string
		appOnly  bool
		meta     string
	}{
		"upper_meta":    {"", false, ""},
		"both_meta":     {"ui://w/a.html", false, `{"ui":{"resourceUri":"ui://w/a.html"}}`},
		"upper_vis":     {"", false, ""},
		"upper_vis_bad": {"ui://w/b.html", false, `{"ui":{"resourceUri":"ui://w/b.html"}}`},
		"upper_uri":     {"", false, ""},
		"upper_ui":      {"", false, ""},
		"escaped_meta":  {"", true, `{"ui":{"visibility":["app"]}}`},
		"escaped_vis":   {"ui://w/c.html", true, `{"ui":{"resourceUri":"ui://w/c.html","visibility":["app"]}}`},
		"both_vis":      {"", false, `{"ui":{"visibility":["model"]}}`},
	}
	for _, tool := range tools {
		w := want[tool.Name]
		if tool.AppResource() != w.resource || tool.AppOnly() != w.appOnly || string(tool.Meta) != w.meta {
			t.Errorf("%s: resource %q app-only %v meta %s, want %q %v %s", tool.Name, tool.AppResource(), tool.AppOnly(), tool.Meta, w.resource, w.appOnly, w.meta)
		}
	}
	listed, e := c.AppResources(ctx)
	if e != nil || len(listed) != 2 {
		t.Fatal(listed, e)
	}
	if listed[0].Meta != nil {
		t.Errorf("a resource's _Meta was read as _meta: %s", listed[0].Meta["ui"])
	}
	if raw, _ := json.Marshal(listed[1].Meta); string(raw) != `{"ui":{"prefersBorder":true}}` {
		t.Errorf("a resource's _META replaced its _meta: %s", raw)
	}
	contents, e := c.ReadAppResource(ctx, "ui://w/a.html", maxResponse)
	if e != nil || len(contents) != 1 || contents[0].Meta != nil {
		t.Fatalf("a document's _Meta was read as _meta: %+v %v", contents, e)
	}
}

// Finding a member by its exact name reads the object in place: nothing is
// allocated for keys written without escapes.
func TestExactMemberAllocatesNothing(t *testing.T) {
	obj := []byte(`{"name":"x","inputSchema":{"type":"object","properties":{"a":{"type":"string"}}},"_Meta":[1,"}",{"q":"\""}],"n":-1.5e3,"t":true,"_meta":{"ui":{}} }`)
	var value []byte
	var found, variant bool
	if n := testing.AllocsPerRun(100, func() { value, found, variant = exactMember(obj, "_meta") }); n != 0 {
		t.Fatalf("%v allocations", n)
	}
	if string(value) != `{"ui":{}}` || !found || !variant {
		t.Fatalf("value %s found %v variant %v", value, found, variant)
	}
	if value, found, variant = exactMember([]byte(`{"a":1,"b":"x"}`), "b"); string(value) != `"x"` || !found || variant {
		t.Fatalf("a scalar member: %s %v %v", value, found, variant)
	}
}

// perToolDecoded is how a tool was read before a page was decoded in one
// pass: each tool decoded again, on its own, and its _meta fixed there.
type perToolDecoded Tool

func (t *perToolDecoded) UnmarshalJSON(b []byte) error {
	type wire Tool
	if e := json.Unmarshal(b, (*wire)(t)); e != nil {
		return e
	}
	if t.Meta == nil {
		return nil
	}
	if meta, found, variant := exactMember(b, "_meta"); variant {
		t.Meta = nil
		if found {
			t.Meta = append(json.RawMessage(nil), meta...)
		}
	}
	return nil
}

// Reading a page in one pass gives every tool the name, schema and _meta
// that decoding each tool again gave it, on pages a seeded generator writes
// with _meta spelled every way (escaped too), repeated, in any order and
// spacing, inside schemas, and with the tools member itself repeated or
// spelled another way.
func TestToolsPageMatchesPerToolDecoding(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	pick := func(items ...string) string { return items[r.IntN(len(items))] }
	space := func() string { return pick("", "", " ", "\n\t ") }
	object := func(members []string) string {
		r.Shuffle(len(members), func(i, j int) { members[i], members[j] = members[j], members[i] })
		out := "{" + space()
		for i, m := range members {
			if i > 0 {
				out += space() + "," + space()
			}
			out += m
		}
		return out + space() + "}"
	}
	metaKeys := []string{`"_meta"`, `"_meta"`, `"_Meta"`, `"_META"`, `"_meta"`, `"_meta"`, `"_Meta"`, `"_meta "`}
	metaValues := []string{`{"ui":{"visibility":["app"]}}`, `null`, `{"a":"}\"{,"}`, `[1,{"_meta":2}]`, `"s"`, `5`, `{"ui":{"resourceUri":"ui://w/a.html","Visibility":["app"]}}`, `{}`}
	tool := func(i int) string {
		members := []string{`"name"` + space() + ":" + space() + `"tool_` + strconv.Itoa(i) + `"`}
		members = append(members, `"inputSchema":`+pick(`{"type":"object"}`, `{"type":"object","properties":{"_Meta":{"type":"string"},"_meta":{"type":"object"}}}`))
		if r.IntN(2) == 0 {
			members = append(members, `"description":`+pick(`"a tool"`, `"_meta \"quoted\""`))
		}
		for n := r.IntN(4); n > 0; n-- {
			members = append(members, pick(metaKeys...)+space()+":"+space()+pick(metaValues...))
		}
		return object(members)
	}
	array := func(first int) string {
		items := []string{}
		for i := r.IntN(4) + 1; i > 0; i-- {
			items = append(items, tool(first+i))
		}
		return "[" + space() + strings.Join(items, space()+","+space()) + space() + "]"
	}
	for run := 0; run < 5000; run++ {
		members := []string{`"tools":` + space() + array(0)}
		switch r.IntN(10) {
		case 0:
			members = append(members, `"tools":`+array(10))
		case 1:
			members = append(members, pick(`"Tools"`, `"TOOLS"`, `"tools"`)+":"+array(20))
		case 2:
			members = []string{`"Tools":` + array(30)}
		}
		if r.IntN(2) == 0 {
			members = append(members, `"nextCursor":"c"`)
		}
		page := object(members)
		var got toolsPage
		var want struct {
			Tools      []perToolDecoded `json:"tools"`
			NextCursor string           `json:"nextCursor"`
		}
		e, wantErr := decodeToolsPage([]byte(page), &got), json.Unmarshal([]byte(page), &want)
		if (e == nil) != (wantErr == nil) || len(got.Tools) != len(want.Tools) || got.NextCursor != want.NextCursor {
			t.Fatalf("page %s: %v %v, %d tools want %d", page, e, wantErr, len(got.Tools), len(want.Tools))
		}
		for i, tool := range got.Tools {
			w := want.Tools[i]
			if tool.Name != w.Name || tool.Description != w.Description || string(tool.InputSchema) != string(w.InputSchema) || string(tool.Meta) != string(w.Meta) || (tool.Meta == nil) != (w.Meta == nil) {
				t.Fatalf("page %s, tool %d: %q %s meta %q, want %q %s meta %q", page, i, tool.Name, tool.InputSchema, tool.Meta, w.Name, w.InputSchema, w.Meta)
			}
		}
	}
}

// BenchmarkToolDecode reads a tools/list page of one tool, without a _meta
// and with one: the cost each listed tool adds.
func BenchmarkToolDecode(b *testing.B) {
	const schema = `"inputSchema":{"type":"object","properties":{"city":{"type":"string"}}}`
	for _, c := range []struct{ name, page string }{
		{"no_meta", `{"tools":[{"name":"lookup","description":"a tool",` + schema + `}]}`},
		{"with_meta", `{"tools":[{"name":"lookup","description":"a tool",` + schema + `,"_meta":{"ui":{"resourceUri":"ui://w/a.html","visibility":["model","app"]}}}]}`},
	} {
		b.Run(c.name, func(b *testing.B) {
			value := []byte(c.page)
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var page toolsPage
				if e := decodeToolsPage(value, &page); e != nil || len(page.Tools) != 1 {
					b.Fatal(e)
				}
			}
		})
	}
}
