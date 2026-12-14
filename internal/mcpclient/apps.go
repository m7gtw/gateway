package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// MCP Apps (extension io.modelcontextprotocol/ui): a tool's _meta.ui names a
// ui:// HTML resource a host renders in a sandboxed frame, and says who may
// see the tool. The client declares the extension to the server, keeps the
// app members of each tool's _meta, and lists and reads ui:// resources.
// Nothing here runs unless the session asked for it with SetApps.

const (
	// UIExtension is the identifier both sides negotiate.
	UIExtension = "io.modelcontextprotocol/ui"
	// AppMIME is the one content type of an app document.
	AppMIME = "text/html;profile=mcp-app"
	// AppScheme starts every app resource URI.
	AppScheme = "ui://"
)

// ErrResource is a resource the server cannot serve: it advertised no
// resources capability, or answered without one document.
var ErrResource = errors.New("MCP resource is unavailable in the supported profile")

// appMetaLimit bounds the _meta.ui a tool or a resource may carry: a few
// domains and switches, never a document.
const appMetaLimit = 8 << 10

// SetApps declares the MCP Apps extension to the server before Initialize
// and keeps what its tools say about their apps. A server may hide its app
// tools from a client that does not declare it.
func (c *Client) SetApps(on bool) { c.apps = on }

// capabilities are the client capabilities sent on initialize and, in the
// stateless revision, with every request.
func (c *Client) capabilities() map[string]any {
	if !c.apps {
		return map[string]any{}
	}
	return map[string]any{"extensions": map[string]any{UIExtension: map[string]any{"mimeTypes": []string{AppMIME}}}}
}

// AppResourceURI reports whether uri can name an app resource: the ui://
// scheme, something after it, bounded and without whitespace or controls.
func AppResourceURI(uri string) bool {
	if len(uri) <= len(AppScheme) || len(uri) > 1024 || !strings.EqualFold(uri[:len(AppScheme)], AppScheme) {
		return false
	}
	for _, r := range uri {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

type toolUI struct {
	ResourceURI string    `json:"resourceUri,omitempty"`
	Visibility  *[]string `json:"visibility,omitempty"`
}

// appOnlyVisibility reports a visibility that leaves the model out. Omitted
// means both the model and the app.
func appOnlyVisibility(visibility *[]string) bool {
	return visibility != nil && !slices.Contains(*visibility, "model")
}

// appOnlyMeta is what a session with SetApps keeps of a tool whose app
// metadata it could not read: the visibility the gateway gives it.
var appOnlyMeta = json.RawMessage(`{"ui":{"visibility":["app"]}}`)

// reduceToolMeta reads what a tool's _meta says about its app and, for a
// session with SetApps, keeps in Meta only what a client may see.
//
// The classification is the same with SetApps or without, so that what a
// tool is never depends on who listed it (the drift of a reviewed server
// is computed from it): a tool whose _meta.ui cannot be read (not an object,
// a member of the wrong type, past its bound), or whose _meta is not an
// object, is app-only. The gateway cannot read whether the server meant to
// keep it from models, so it never offers it to one; turning MCP Apps off
// never widens what a model sees.
//
// Without SetApps nothing of _meta is kept. With SetApps, Meta keeps
// ui.resourceUri and ui.visibility, and the deprecated flat ui/resourceUri
// where the server still sends it (one that cannot be read names no app).
// It is a closed list, so nothing else a server puts in _meta reaches a
// client through the gateway; an app-only tool whose metadata could not be
// read carries visibility ["app"], so a host keeps it from its model too.
func (c *Client) reduceToolMeta(tool *Tool) {
	raw := tool.Meta
	tool.Meta, tool.appURI, tool.appOnly = nil, "", false
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return
	}
	unreadable := func() {
		tool.appOnly = true
		if c.apps {
			tool.Meta = append(json.RawMessage(nil), appOnlyMeta...)
		}
	}
	// raw is one JSON value the listing already decoded: an object starts
	// with a brace.
	if raw[0] != '{' {
		unreadable()
		return
	}
	// A key spelled ui appears as "ui" unless the server escaped it, and
	// every escape has a backslash: a _meta with neither names no app, and
	// costs nothing to read. A session with SetApps also reads the flat
	// "ui/resourceUri".
	key := []byte(`"ui"`)
	if c.apps {
		key = key[:3]
	}
	if !bytes.Contains(raw, key) && bytes.IndexByte(raw, '\\') < 0 {
		return
	}
	var meta map[string]json.RawMessage
	if json.Unmarshal(raw, &meta) != nil {
		unreadable()
		return
	}
	var ui toolUI
	if member, ok := meta["ui"]; ok && (len(member) > appMetaLimit || readToolUI(member, &ui) != nil) {
		unreadable()
		return
	}
	if ui.Visibility != nil {
		kept := []string{}
		for _, v := range *ui.Visibility {
			if v == "model" || v == "app" {
				kept = append(kept, v)
			}
		}
		ui.Visibility = &kept
	}
	tool.appOnly = appOnlyVisibility(ui.Visibility)
	if !c.apps {
		return
	}
	var flat string
	if member, ok := meta["ui/resourceUri"]; !ok || len(member) > appMetaLimit || json.Unmarshal(member, &flat) != nil || !AppResourceURI(flat) {
		flat = ""
	}
	// A URI outside ui:// names no app: the tool stays, without it.
	if !AppResourceURI(ui.ResourceURI) {
		ui.ResourceURI = ""
	}
	tool.appURI = ui.ResourceURI
	if tool.appURI == "" {
		tool.appURI = flat
	}
	out := map[string]json.RawMessage{}
	if ui.ResourceURI != "" || ui.Visibility != nil {
		out["ui"], _ = json.Marshal(ui)
	}
	if flat != "" {
		out["ui/resourceUri"], _ = json.Marshal(flat)
	}
	if len(out) > 0 {
		tool.Meta, _ = json.Marshal(out)
	}
}

// AppResource is the ui:// resource the tool renders its results in, empty
// when it has none or the session did not declare MCP Apps.
func (t Tool) AppResource() string { return t.appURI }

// AppOnly reports a tool whose visibility leaves the model out: an app
// calls it, and it never belongs in a model's tool list.
func (t Tool) AppOnly() bool { return t.appOnly }

// Resource is one listed app resource.
type Resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
	// Meta keeps only the ui member.
	Meta map[string]json.RawMessage `json:"_meta,omitempty"`
}

// ResourceContent is one document of a read.
type ResourceContent struct {
	URI      string  `json:"uri"`
	MIMEType string  `json:"mimeType,omitempty"`
	Text     *string `json:"text,omitempty"`
	Blob     *string `json:"blob,omitempty"`
	// Meta keeps only the ui member.
	Meta map[string]json.RawMessage `json:"_meta,omitempty"`
}

func uiMeta(meta map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	ui, ok := meta["ui"]
	if !ok {
		return nil, true
	}
	if len(ui) > appMetaLimit {
		return nil, false
	}
	return map[string]json.RawMessage{"ui": ui}, true
}

// appResourcePages bounds the pages of one resources/list. A server lists
// every resource it has, and the app resources may come after many pages
// of others (files, records), so the bound is well past the eight pages of
// a tool listing; the session's byte bound still applies to all of them.
const appResourcePages = 64

// AppResources lists the server's ui:// resources; every other resource is
// left out. A server without the resources capability lists none: its app
// resources are then reachable only through its tools' metadata.
func (c *Client) AppResources(ctx context.Context) ([]Resource, error) {
	out := []Resource{}
	if !c.resources {
		return out, nil
	}
	seen := map[string]bool{}
	cursors := map[string]bool{}
	cursor := ""
	for page := 0; page < appResourcePages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var result struct {
			Resources  []Resource `json:"resources"`
			NextCursor string     `json:"nextCursor"`
		}
		if e := c.rpc(ctx, "resources/list", params, &result); e != nil {
			return nil, e
		}
		for _, res := range result.Resources {
			if !AppResourceURI(res.URI) || seen[res.URI] {
				continue
			}
			var ok bool
			if res.Meta, ok = uiMeta(res.Meta); !ok || len(res.Name) > 256 || len(res.Title) > 256 || len(res.Description) > 8192 || len(res.MIMEType) > 128 {
				return nil, ErrProtocol
			}
			seen[res.URI] = true
			if len(out) == 256 {
				return nil, ErrLimit
			}
			out = append(out, res)
		}
		cursor = result.NextCursor
		if cursor == "" {
			return out, nil
		}
		if len(cursor) > 1024 || cursors[cursor] {
			return nil, ErrProtocol
		}
		cursors[cursor] = true
	}
	return nil, ErrLimit
}

// ReadAppResource reads one ui:// resource. limit bounds the answer on the
// wire, which the caller derives from the size it accepts; an answer past
// it is ErrLimit. The documents come back as the server sent them, with
// _meta reduced to its ui member: what may be served is the caller's
// policy.
func (c *Client) ReadAppResource(ctx context.Context, uri string, limit int) ([]ResourceContent, error) {
	if !AppResourceURI(uri) || !c.resources {
		return nil, ErrResource
	}
	if limit < maxResponse {
		limit = maxResponse
	}
	if c.modern() {
		// 2026-07-28 mirrors the URI of a read in Mcp-Name, as the name of
		// a tool call (SEP-2243); a server that checks it refuses the read
		// without it.
		c.rpcHeaders = http.Header{"Mcp-Name": {EncodeHeaderValue(uri)}}
		defer func() { c.rpcHeaders = nil }()
	}
	var result struct {
		Contents []ResourceContent `json:"contents"`
	}
	if e := c.rpcBounded(ctx, "resources/read", map[string]any{"uri": uri}, &result, limit); e != nil {
		return nil, e
	}
	if len(result.Contents) == 0 || len(result.Contents) > 8 {
		return nil, ErrResource
	}
	for i := range result.Contents {
		var ok bool
		if result.Contents[i].Meta, ok = uiMeta(result.Contents[i].Meta); !ok {
			return nil, ErrProtocol
		}
	}
	return result.Contents, nil
}
