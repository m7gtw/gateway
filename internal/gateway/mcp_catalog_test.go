package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/mcpclient"
)

// The catalog reads the official registry live, keeps the latest
// active versions, offers only HTTPS remotes and survives a registry outage.
func TestMCPCatalogFromTheOfficialRegistry(t *testing.T) {
	var calls atomic.Int32
	var down atomic.Bool
	var lastQuery atomic.Value
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		lastQuery.Store(r.URL.RawQuery)
		if down.Load() {
			w.WriteHeader(502)
			return
		}
		_, _ = w.Write([]byte(`{"servers":[
{"server":{"name":"io.github.acme/tickets","description":"Tickets","version":"2.0.0","repository":{"url":"https://github.com/acme/tickets"},
  "remotes":[{"type":"streamable-http","url":"https://mcp.acme.dev/mcp","headers":[{"name":"Authorization","description":"Bearer token","isRequired":true,"isSecret":true}]},
             {"type":"sse","url":"http://insecure.example/sse"}]},
 "_meta":{"io.modelcontextprotocol.registry/official":{"status":"active","updatedAt":"2026-10-01T00:00:00Z","isLatest":true}}},
{"server":{"name":"io.github.acme/tickets","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://old.acme.dev/mcp"}]},
 "_meta":{"io.modelcontextprotocol.registry/official":{"status":"active","isLatest":false}}},
{"server":{"name":"io.github.acme/files","title":"Acme Files","version":"0.1.0","packages":[{"registryType":"npm","identifier":"@acme/files-mcp"}]},
 "_meta":{"io.modelcontextprotocol.registry/official":{"status":"active","isLatest":true}}},
{"server":{"name":"io.github.acme/gone","version":"9.9.9","remotes":[{"type":"streamable-http","url":"https://gone.acme.dev/mcp"}]},
 "_meta":{"io.modelcontextprotocol.registry/official":{"status":"deleted","isLatest":true}}}
],"metadata":{"nextCursor":"io.github.acme/files:0.1.0","count":4}}`))
	}))
	t.Cleanup(registry.Close)
	saved := mcpRegistryURL
	mcpRegistryURL = registry.URL + "/v0/servers"
	t.Cleanup(func() { mcpRegistryURL = saved })
	mcpCatalogs.mu.Lock()
	mcpCatalogs.pages = map[string]mcpCatalogPage{}
	mcpCatalogs.mu.Unlock()

	s, _, admin := ownershipFixture(t, "http://127.0.0.1:9/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_catalog"] = true })
	got := adminGet(s, "/api/v1/admin/mcp/catalog?search=acme&limit=20", admin)
	var page mcpCatalogPage
	_ = json.Unmarshal(got.Body.Bytes(), &page)
	if got.Code != 200 || len(page.Servers) != 2 || page.NextCursor != "io.github.acme/files:0.1.0" {
		t.Fatalf("%d %s", got.Code, got.Body.String())
	}
	if q, _ := lastQuery.Load().(string); !strings.Contains(q, "search=acme") || !strings.Contains(q, "limit=20") {
		t.Fatal("query not forwarded", q)
	}
	tickets, files := page.Servers[0], page.Servers[1]
	if tickets.Version != "2.0.0" || tickets.Title != "tickets" || len(tickets.Remotes) != 1 || tickets.Remotes[0].Transport != "streamable_http" || !tickets.Remotes[0].Headers[0].Secret || tickets.LocalOnly {
		t.Fatalf("tickets %+v", tickets)
	}
	if files.Title != "Acme Files" || !files.LocalOnly || files.Packages[0] != "npm:@acme/files-mcp" {
		t.Fatalf("files %+v", files)
	}
	// Cached: the same query does not reach the registry again.
	adminGet(s, "/api/v1/admin/mcp/catalog?search=acme&limit=20", admin)
	if calls.Load() != 1 {
		t.Fatal("catalog not cached", calls.Load())
	}
	// An outage with nothing cached is explicit.
	down.Store(true)
	if g := adminGet(s, "/api/v1/admin/mcp/catalog?search=other", admin); g.Code != 503 {
		t.Fatal("outage", g.Code)
	}
	// An expired page is still served during an outage, marked stale.
	mcpCatalogs.mu.Lock()
	for k, p := range mcpCatalogs.pages {
		p.FetchedAt = p.FetchedAt.Add(-time.Hour)
		mcpCatalogs.pages[k] = p
	}
	mcpCatalogs.mu.Unlock()
	if g := adminGet(s, "/api/v1/admin/mcp/catalog?search=acme&limit=20", admin); g.Code != 200 || !strings.Contains(g.Header().Get("Warning"), "stale") || !strings.Contains(g.Body.String(), "io.github.acme/tickets") {
		t.Fatal("stale page", g.Code, g.Header())
	}
	down.Store(false)
	if g := adminGet(s, "/api/v1/admin/mcp/catalog?search=acme&limit=20", admin); g.Code != 200 || g.Header().Get("Warning") != "" || calls.Load() < 2 {
		t.Fatal("expired page not refreshed", g.Code, calls.Load())
	}
	if g := adminGet(s, "/api/v1/admin/mcp/catalog?search="+strings.Repeat("x", 101), admin); g.Code != 400 {
		t.Fatal("long search", g.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_catalog"] = false })
	if g := adminGet(s, "/api/v1/admin/mcp/catalog", admin); g.Code != 404 {
		t.Fatal("flag off", g.Code)
	}
}

// Each class of upstream failure gets its own code and status.
func TestMCPUpstreamProblemNamesTheFailure(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{mcpclient.ErrTimeout, 504, "mcp_upstream_timeout"},
		{mcpclient.ErrUnauthorized, 502, "mcp_upstream_unauthorized"},
		{mcpclient.ErrUnreachable, 502, "mcp_upstream_unreachable"},
		{mcpclient.ErrUpstream, 502, "mcp_upstream_failed"},
		{mcpclient.ErrProtocol, 502, "mcp_upstream_failed"},
	}
	s := &Server{log: discardLogger()}
	r := httptest.NewRequest("POST", "/v1/mcp/servers/x/tools/call", nil)
	for _, tc := range cases {
		w := httptest.NewRecorder()
		if got := s.mcpUpstreamProblem(w, r, tc.err, "fallback"); got != tc.status || w.Code != tc.status || !strings.Contains(w.Body.String(), `"`+tc.code+`"`) {
			t.Fatalf("%v: status %d/%d body %s", tc.err, got, w.Code, w.Body.String())
		}
	}
}
