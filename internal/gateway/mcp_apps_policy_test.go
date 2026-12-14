package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The content policy is one pure step: these are its decisions on a
// document, whatever produced it.
func TestAdmitAppDocument(t *testing.T) {
	text := func(v string) *string { return &v }
	policy := config.MCPAppsConfig{MaxResourceBytes: 64, AllowedDomains: []string{"https://cdn.example.com"}}.Effective()
	const mime = "text/html;profile=mcp-app"
	for name, tc := range map[string]struct {
		doc     appDocument
		room    int
		refusal string
		ui      string
	}{
		"served":             {doc: appDocument{MIMEType: mime, Text: text("<p>ok</p>")}, room: 64},
		"at the bound":       {doc: appDocument{MIMEType: mime, Text: text("0123456789")}, room: 10},
		"over the bound":     {doc: appDocument{MIMEType: mime, Text: text("0123456789a")}, room: 10, refusal: appTooLarge},
		"no room left":       {doc: appDocument{MIMEType: mime, Text: text("x")}, room: 0, refusal: appTooLarge},
		"empty":              {doc: appDocument{MIMEType: mime, Text: text("")}, room: 64, refusal: appContentInvalid},
		"plain html":         {doc: appDocument{MIMEType: "text/html", Text: text("<p>ok</p>")}, room: 64, refusal: appMIMERefused},
		"upper case profile": {doc: appDocument{MIMEType: "TEXT/HTML; profile=MCP-APP", Text: text("<p>ok</p>")}, room: 64},
		"allowed domain":     {doc: appDocument{MIMEType: mime, Text: text("<p>ok</p>"), UI: json.RawMessage(`{"csp":{"resourceDomains":["https://cdn.example.com"]},"permissions":{"camera":{}}}`)}, room: 64, ui: `{"csp":{"resourceDomains":["https://cdn.example.com"]}}`},
		"other domain":       {doc: appDocument{MIMEType: mime, Text: text("<p>ok</p>"), UI: json.RawMessage(`{"csp":{"frameDomains":["https://other.example.com"]}}`)}, room: 64, refusal: appDomainRefused},
		"unreadable ui":      {doc: appDocument{MIMEType: mime, Text: text("<p>ok</p>"), UI: json.RawMessage(`[1]`)}, room: 64, refusal: appDomainRefused},
		"only permissions":   {doc: appDocument{MIMEType: mime, Text: text("<p>ok</p>"), UI: json.RawMessage(`{"permissions":{"camera":{}}}`)}, room: 64},
	} {
		got, refusal := admitAppDocument(policy, tc.doc, tc.room)
		if refusal != tc.refusal {
			t.Errorf("%s: refusal %q, want %q", name, refusal, tc.refusal)
			continue
		}
		if refusal == "" && (got.Text == nil || got.Blob != nil || string(got.UI) != tc.ui) {
			t.Errorf("%s: served %+v with ui %s, want ui %s", name, got, got.UI, tc.ui)
		}
	}
}

func TestComposedAppURI(t *testing.T) {
	for upstream, want := range map[string]string{
		"ui://widget/app.html":     "ui://srv/widget/app.html",
		"ui://widget/app.html?v=2": "ui://srv/widget/app.html?v=2",
		"UI://x":                   "ui://srv/x",
		"https://example.com/a":    "",
		"ui://":                    "",
	} {
		got := composedAppURI("srv", upstream)
		if got != want {
			t.Errorf("composedAppURI(%q) = %q, want %q", upstream, got, want)
		}
		if want == "" {
			continue
		}
		server, back, ok := splitComposedAppURI(got)
		if !ok || server != "srv" || back != "ui://"+upstream[len("ui://"):] {
			t.Errorf("splitComposedAppURI(%q) = %q %q %v", got, server, back, ok)
		}
	}
	for _, bad := range []string{"ui://srv", "ui://srv/", "ui:///x", "file:///x", "ui://a b/x"} {
		if _, _, ok := splitComposedAppURI(bad); ok {
			t.Errorf("splitComposedAppURI(%q) resolved", bad)
		}
	}
	if id, ok := composedAppServer([]string{"Alpha", "alpha", "beta"}, "ALPHA"); ok {
		t.Errorf("two servers that differ only by case resolved to %q", id)
	}
	if id, ok := composedAppServer([]string{"Alpha", "alpha"}, "alpha"); !ok || id != "alpha" {
		t.Errorf("an exact match lost to a folded one: %q %v", id, ok)
	}
	// The exact match wins wherever it stands in the list.
	if id, ok := composedAppServer([]string{"Docs", "DOCS", "docs"}, "docs"); !ok || id != "docs" {
		t.Errorf("[Docs DOCS docs] for docs: %q %v", id, ok)
	}
	// A server's address may be as long as AppResourceURI allows; with the
	// server segment the composed one is longer, and still splits.
	longest := "ui://" + strings.Repeat("a", 1024-len("ui://"))
	server := strings.Repeat("s", 64)
	composed := composedAppURI(server, longest)
	if got, back, ok := splitComposedAppURI(composed); !ok || got != server || back != longest {
		t.Errorf("the longest composed address (%d bytes) did not split back", len(composed))
	}
	if _, _, ok := splitComposedAppURI(composed + "a"); ok {
		t.Error("an address past the longest a server may use resolved")
	}
}

// A resource operation is a request log row of its own name, and like every
// MCP execution it is not valued: it calls no model.
func TestAppResourceRequestLogOperations(t *testing.T) {
	for kind, want := range map[mcpOpKind]string{mcpListTools: "mcp_tools_list", mcpCallTool: "mcp_tools_call", mcpListAppResources: "mcp_resources_list", mcpReadAppResource: "mcp_resources_read"} {
		if got := mcpOperation(mcpOp{kind: kind}); got != want || !unvaluedOperation(got) || !nonModelOperations[got] {
			t.Errorf("operation %q, want %q, unvalued and not a model call", got, want)
		}
	}
}
