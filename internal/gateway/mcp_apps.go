package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
)

// MCP Apps on the ingress (mcp_apps). A tool's _meta.ui names a ui:// HTML
// resource that an MCP host renders in a sandboxed frame. With the flag on
// the ingress negotiates the extension, keeps each tool's _meta.ui for a
// client that declared it, and serves resources/list and resources/read for
// app resources.
//
// Upstream, the gateway declares the extension on every operation while the
// flag is on, and on none while it is off. The extension lets a server list
// other tools to a host that declares it, so the variant a server serves
// must not depend on who calls: a console-managed server is reviewed, and
// its drift computed, against that one variant. Who calls decides only what
// the gateway passes on: a surface that does not render apps gets no
// _meta.ui and no app-only tools, and a UI tool offered to models keeps its
// place there, since the extension requires its results to carry a text
// fallback.
//
// One rule decides what a key reads: a ui:// resource of a server is
// visible to a key exactly when a tool the key may run on that server names
// it. There is no separate resource grant to forget, a tool-level grant
// narrows the resources with the tools, and a resource no granted tool names
// answers as one that does not exist.
//
// Visibility: a tool whose _meta.ui.visibility leaves out "model" is an
// app-only tool. The gateway cannot tell an app's call from a model's (the
// host forwards both the same way), so it uses what the client declared: an
// app-only tool is listed to, and callable by, only a client that declared
// the extension, which is a host that keeps such tools away from its model
// as the extension requires. Every other surface (a client that did not
// declare it, the REST facade, code mode) neither lists nor calls it, nor
// reads a resource only app-only tools name. A tool whose _meta.ui the
// gateway cannot read counts as app-only (mcpclient.Tool.AppOnly).

// mcpOpKind is what one run of the execution handler does.
type mcpOpKind int

const (
	mcpListTools mcpOpKind = iota
	mcpCallTool
	mcpListAppResources
	mcpReadAppResource
)

// mcpOp is one operation on a server; uri is the upstream ui:// resource of
// a read.
type mcpOp struct {
	kind mcpOpKind
	uri  string
}

// method is the MCP method the execution trail records.
func (o mcpOp) method() string {
	switch o.kind {
	case mcpCallTool:
		return "tools/call"
	case mcpListAppResources:
		return "resources/list"
	case mcpReadAppResource:
		return "resources/read"
	}
	return "tools/list"
}

func (o mcpOp) resources() bool {
	return o.kind == mcpListAppResources || o.kind == mcpReadAppResource
}

// mcpAppsKey carries the request's one decision on MCP Apps.
type mcpAppsKey struct{}

// mcpAppsDecision is that decision: whether the caller gets MCP Apps, and
// the content policy (mcp_execution.apps) in force when it was made. The
// policy can change at run time; a request keeps the one it started with,
// so a read is never checked against two policies.
type mcpAppsDecision struct {
	on     bool
	policy config.MCPAppsConfig
}

// decideMCPApps makes the one decision of a request on MCP Apps: the flag,
// and the caller's team or organization plan including mcp_apps. Every step
// of the request reads it with mcpAppsOn (the capabilities, what the
// session declared, the tools' _meta.ui, app-only tools, the own-name
// lookup and the resource methods), so no two steps can disagree, and a
// caller whose plan leaves the feature out gets the ingress exactly as with
// the flag off. It is made once and kept in the request's context, which
// the inner operations of the ingress inherit. false means the plan could
// not be read, and the failure was answered.
func (s *Server) decideMCPApps(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	c := s.current(r)
	if _, decided := r.Context().Value(mcpAppsKey{}).(*mcpAppsDecision); decided || !c.Features["mcp_apps"] {
		// With the flag off there is nothing to keep: an absent decision
		// reads as off, and the request pays nothing for the feature.
		return true
	}
	on := true
	held := newMCPCapture()
	if !s.requireEntitlement(held, r, k, "mcp_apps") {
		if held.status != http.StatusForbidden {
			// The plan could not be read: the request fails closed.
			relayMCPCapture(w, held)
			return false
		}
		on = false
	}
	*r = *r.WithContext(context.WithValue(r.Context(), mcpAppsKey{}, &mcpAppsDecision{on: on, policy: c.MCPExecution.Apps.Effective()}))
	return true
}

// mcpAppsOn is the request's decision on MCP Apps; off when none was made.
func (s *Server) mcpAppsOn(r *http.Request) bool {
	d, _ := r.Context().Value(mcpAppsKey{}).(*mcpAppsDecision)
	return d != nil && d.on
}

// mcpAppsPolicy is the content policy the request started with; the one in
// force now when no decision was made (the flag was off).
func (s *Server) mcpAppsPolicy(r *http.Request) config.MCPAppsConfig {
	if d, _ := r.Context().Value(mcpAppsKey{}).(*mcpAppsDecision); d != nil {
		return d.policy
	}
	return s.current(r).MCPExecution.Apps.Effective()
}

// mcpAppsDeclared is whether the request's operations declare MCP Apps to
// the upstream server: whenever the flag was on when the request's decision
// was made, whatever the caller's plan or capabilities. The server's
// variant is then the operator's choice alone.
func (s *Server) mcpAppsDeclared(r *http.Request) bool {
	_, decided := r.Context().Value(mcpAppsKey{}).(*mcpAppsDecision)
	return decided
}

// relayMCPCapture writes a problem held in a capture as it was written, and
// returns its code; the request's records name that code.
func relayMCPCapture(w http.ResponseWriter, held *mcpCapture) string {
	for name, values := range held.header {
		w.Header()[name] = values
	}
	// Every answer held here is a JSON problem. Its type is set here rather
	// than taken from the copied headers, so a step that left it unset can
	// never have the relayed bytes sniffed or rendered as HTML.
	w.Header().Set("Content-Type", "application/json")
	var p struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(held.body.Bytes(), &p)
	noteProblemCode(w, p.Error.Code)
	// gateway:problem-logged the step that wrote the held answer owns and logged its failure; it is relayed as written
	w.WriteHeader(held.status)
	_, _ = w.Write(held.body.Bytes())
	return p.Error.Code
}

// declaresApps reports whether client capabilities name the MCP Apps
// extension.
func declaresApps(capabilities json.RawMessage) bool {
	var c struct {
		Extensions map[string]json.RawMessage `json:"extensions"`
	}
	return json.Unmarshal(capabilities, &c) == nil && c.Extensions[mcpclient.UIExtension] != nil
}

// mcpIngressCapabilities are the server capabilities the ingress advertises:
// tools, and with mcp_apps the resources it serves and the extension.
func (s *Server) mcpIngressCapabilities(r *http.Request) map[string]any {
	out := map[string]any{"tools": map[string]any{"listChanged": false}}
	if s.mcpAppsOn(r) {
		out["resources"] = map[string]any{"listChanged": false, "subscribe": false}
		out["extensions"] = map[string]any{mcpclient.UIExtension: map[string]any{}}
	}
	return out
}

// Outcomes of gateway_mcp_app_resources_total, and the problem codes of a
// refused document.
const (
	appTooLarge       = "mcp_app_too_large"
	appMIMERefused    = "mcp_app_mime_refused"
	appContentInvalid = "mcp_app_content_invalid"
	appDomainRefused  = "mcp_app_domain_refused"
)

// appRefusals are the fixed texts of the content-policy refusals: what the
// operator can change, never the document.
var appRefusals = map[string]string{
	appTooLarge:       "The app resource exceeds mcp_execution.apps.max_resource_bytes",
	appMIMERefused:    "The app resource is not text/html;profile=mcp-app",
	appContentInvalid: "The app resource is not one UTF-8 HTML document",
	appDomainRefused:  "The app resource declares a domain outside mcp_execution.apps.allowed_domains",
}

// mcpAppResources serves a listing or a read of a server's app resources
// once the caller's tools are known, and returns the status written, the
// outcome gateway_mcp_app_resources_total counts and the size served (the
// resources listed, or the bytes of the documents read). permitted are the
// tools this key may run on the server now: they are the whole
// authorization of its resources.
func (s *Server) mcpAppResources(w http.ResponseWriter, r *http.Request, session *mcpclient.Client, trust *config.MCPExecutionServer, permitted []mcpclient.Tool, op mcpOp) (int, string, int) {
	ctx := r.Context()
	// A granted resource is found by its address with the scheme folded,
	// as URIs compare (a parser may write UI:// as ui://), and read under
	// the address its tool names.
	granted := map[string]string{}
	appOnly := mcpSurfaceOf(ctx).AppOnly
	for _, tool := range permitted {
		if tool.AppOnly() && !appOnly {
			// What only an app-only tool names is no more this client's
			// than the tool is.
			continue
		}
		if uri := tool.AppResource(); uri != "" {
			granted[appResourceKey(uri)] = uri
		}
	}
	policy := s.mcpAppsPolicy(r)
	if op.kind == mcpListAppResources {
		listed := []mcpclient.Resource{}
		if len(granted) > 0 {
			var e error
			if listed, e = session.AppResources(ctx); e != nil {
				return s.mcpUpstreamProblem(w, r, e, "MCP resource discovery failed for the supported profile"), "upstream_failed", 0
			}
		}
		out := make([]mcpclient.Resource, 0, len(listed))
		for _, res := range listed {
			if _, ok := granted[appResourceKey(res.URI)]; !ok {
				continue
			}
			ui, refusal := admitAppMeta(policy, res.Meta["ui"])
			if refusal != "" {
				// A resource whose declared policy would be refused on
				// read is not offered at all.
				continue
			}
			res.Meta = uiMember(ui)
			out = append(out, res)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
		return http.StatusOK, "served", len(out)
	}
	upstream, ok := granted[appResourceKey(op.uri)]
	if !ok {
		// gateway:problem-client an unknown resource and one no granted tool names answer alike
		problem(w, http.StatusNotFound, "not_found", "MCP resource unavailable")
		return http.StatusNotFound, "not_found", 0
	}
	// The wire carries the document JSON-escaped and maybe as base64. An
	// encoder may write each <, > and & as a six-byte escape (Go's does),
	// so six times the accepted size and some envelope bound every honest
	// answer; what is served is still measured on the decoded text.
	contents, e := session.ReadAppResource(ctx, upstream, 6*policy.MaxResourceBytes+64<<10)
	refuse := func(code string) (int, string, int) {
		// gateway:problem-policy the operator's content policy refuses this app document
		problem(w, http.StatusUnprocessableEntity, code, appRefusals[code])
		return http.StatusUnprocessableEntity, strings.TrimPrefix(code, "mcp_app_"), 0
	}
	switch {
	case errors.Is(e, mcpclient.ErrLimit):
		return refuse(appTooLarge)
	case errors.Is(e, mcpclient.ErrResource):
		// gateway:problem-client the server offers no such resource
		problem(w, http.StatusNotFound, "not_found", "MCP resource unavailable")
		return http.StatusNotFound, "not_found", 0
	case e != nil:
		return s.mcpUpstreamProblem(w, r, e, "MCP resource read failed; it was not retried"), "upstream_failed", 0
	}
	items := make([]any, 0, len(contents))
	total := 0
	for _, content := range contents {
		doc, refusal := admitAppDocument(policy, appDocument{MIMEType: content.MIMEType, Text: content.Text, Blob: content.Blob, UI: content.Meta["ui"]}, policy.MaxResourceBytes-total)
		if refusal != "" {
			return refuse(refusal)
		}
		total += len(*doc.Text)
		// The answer names the resource that was asked for, whatever URI
		// the server wrote.
		item := map[string]any{"uri": op.uri, "mimeType": mcpclient.AppMIME, "text": *doc.Text}
		if meta := uiMember(doc.UI); meta != nil {
			item["_meta"] = meta
		}
		items = append(items, item)
	}
	status, blocked := s.mcpWriteAppDocuments(w, r, s.targetAnswerGuardrails(r, config.GuardrailMCPPrefix, trust.ID), items)
	switch {
	case blocked:
		return status, "guardrail_blocked", 0
	case status == http.StatusOK:
		return status, "served", total
	}
	return status, "upstream_failed", 0
}

// appResourceKey is how two ui:// addresses compare: the scheme without
// regard to case (RFC 3986), the rest as written.
func appResourceKey(uri string) string {
	if !mcpclient.AppResourceURI(uri) {
		return uri
	}
	return mcpclient.AppScheme + uri[len(mcpclient.AppScheme):]
}

// appOutcomeKey carries where a resource operation of the ingress records
// its outcome, so that it is counted once wherever it ended.
type appOutcomeKey struct{}

// noteAppOutcome records the outcome of the resource operation in flight.
func noteAppOutcome(ctx context.Context, outcome string) {
	if held, ok := ctx.Value(appOutcomeKey{}).(*string); ok {
		*held = outcome
	}
}

// appStatusOutcome is the outcome a resource operation's status alone
// tells: what its span records when the operation ended before the
// resource method (appEarlyOutcome reads the answer too).
func appStatusOutcome(status int) string {
	switch status {
	case 0, corekit.StatusClientClosedRequest:
		return "cancelled"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return "upstream_failed"
	}
	return "refused"
}

// appEarlyOutcome is the outcome of a resource operation that ended before
// it reached the resource method: the client went away (cancelled), the
// server or its resource is not the key's (not_found), the server failed at
// initialize or tool discovery (upstream_failed), the caller has not
// connected a per-user server (auth_required), or the gateway refused
// before asking it (refused: no MCP operation slot, the execution record or
// the server's credential unavailable, the plan or the scope). A message
// over the key's limits is refused before any operation starts, and is not
// one.
func appEarlyOutcome(c *mcpCapture) string {
	if outcome := appStatusOutcome(c.status); outcome != "refused" {
		return outcome
	}
	var p struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(c.body.Bytes(), &p) == nil && p.Error.Code == "mcp_auth_required" {
		return "auth_required"
	}
	return "refused"
}

// appOperation is the operation gateway_mcp_app_resources_total counts for
// an ingress method; templates/list reaches no server and counts none.
func appOperation(method string) (string, bool) {
	switch method {
	case "resources/list":
		return "list", true
	case "resources/read":
		return "read", true
	}
	return "", false
}

func uiMember(ui json.RawMessage) map[string]json.RawMessage {
	if len(ui) == 0 {
		return nil
	}
	return map[string]json.RawMessage{"ui": ui}
}

// mcpWriteAppDocuments writes the admitted documents of a read through the
// server's output guardrails, as a tool result is written: each document is
// a text resource of the answer the guardrails already know how to read, so
// a mask rewrites the HTML and a block withholds it. blocked reports a
// guardrail's refusal.
func (s *Server) mcpWriteAppDocuments(w http.ResponseWriter, r *http.Request, rails []config.Guardrail, items []any) (status int, blocked bool) {
	if len(rails) == 0 {
		encoder := json.NewEncoder(w)
		// The document is HTML: escaping its markup would only grow it.
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(map[string]any{"result": map[string]any{"contents": items}})
		return http.StatusOK, false
	}
	content := make([]any, 0, len(items))
	for _, item := range items {
		content = append(content, map[string]any{"type": "resource", "resource": item})
	}
	held := newMCPCapture()
	s.mcpWriteAnswer(held, r, rails, map[string]any{"result": map[string]any{"content": content}})
	if held.status != http.StatusOK {
		// The guardrail stage answered itself: a block without a refusal
		// text, or a guardrail service that could not inspect the document.
		// The execution record names the refusal as the stage wrote it.
		code := relayMCPCapture(w, held)
		return held.status, strings.HasPrefix(code, "guardrail_blocked")
	}
	var answer struct {
		Result struct {
			Content []struct {
				Resource json.RawMessage `json:"resource"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if json.Unmarshal(held.body.Bytes(), &answer) != nil || answer.Result.IsError || len(answer.Result.Content) != len(items) {
		// A guardrail's refusal replaced the answer: for a tool that is a
		// result marked isError, for a document it is a refusal to serve.
		// gateway:problem-policy an output guardrail of the server blocked the app document
		problem(w, http.StatusUnprocessableEntity, "guardrail_blocked_output", "The app resource was blocked by an output guardrail")
		return http.StatusUnprocessableEntity, true
	}
	documents := make([]json.RawMessage, 0, len(items))
	for _, item := range answer.Result.Content {
		documents = append(documents, item.Resource)
	}
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(map[string]any{"result": map[string]any{"contents": documents}})
	return http.StatusOK, false
}

// Namespacing on the composed endpoint. A server's ui://<rest> is offered
// as ui://<server>/<rest>: the scheme stays ui:// (a host renders nothing
// else), the server is the first segment, and a read finds its server from
// the URI alone, on any replica, without a table that could collide.

// composedAppURI is the composed form of a server's resource URI; empty
// when upstream is not a ui:// URI.
func composedAppURI(server, upstream string) string {
	if !mcpclient.AppResourceURI(upstream) {
		return ""
	}
	return mcpclient.AppScheme + server + "/" + upstream[len(mcpclient.AppScheme):]
}

// splitComposedAppURI is the inverse: the server segment as written and the
// server's own URI. The server's URI is held to the bound of any app
// resource address, so the composed one may be longer by the server segment
// and its slash.
func splitComposedAppURI(composed string) (server, upstream string, ok bool) {
	if len(composed) <= len(mcpclient.AppScheme) || !strings.EqualFold(composed[:len(mcpclient.AppScheme)], mcpclient.AppScheme) {
		return "", "", false
	}
	server, rest, found := strings.Cut(composed[len(mcpclient.AppScheme):], "/")
	upstream = mcpclient.AppScheme + rest
	if !found || !config.ComposableServerID(server) || rest == "" || !mcpclient.AppResourceURI(upstream) {
		return "", "", false
	}
	return server, upstream, true
}

// composedAppServer resolves the server segment of a composed URI among the
// servers the key reaches. The match is exact, or, because a URI parser may
// fold the case of what it takes for a host, the one server whose ID equals
// it without regard to case. An exact match wins wherever it stands.
func composedAppServer(reachable []string, segment string) (string, bool) {
	if slices.Contains(reachable, segment) {
		return segment, true
	}
	folded := ""
	for _, id := range reachable {
		if strings.EqualFold(id, segment) {
			if folded != "" {
				return "", false
			}
			folded = id
		}
	}
	return folded, folded != ""
}

// namespaceToolUI rewrites the resource a composed tool names to its
// composed URI, in the nested key and in the deprecated flat one.
func namespaceToolUI(meta map[string]any, server string) {
	if ui, ok := meta["ui"].(map[string]any); ok {
		if uri, ok := ui["resourceUri"].(string); ok {
			if composed := composedAppURI(server, uri); composed != "" {
				ui["resourceUri"] = composed
			}
		}
	}
	if uri, ok := meta["ui/resourceUri"].(string); ok {
		if composed := composedAppURI(server, uri); composed != "" {
			meta["ui/resourceUri"] = composed
		}
	}
}

// mcpNoAppResources answers a resource operation on a server that has no
// app resources by construction, and returns its outcome.
func mcpNoAppResources(w http.ResponseWriter, op mcpOp) string {
	w.Header().Set("Content-Type", "application/json")
	if op.kind == mcpListAppResources {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		return "served"
	}
	// gateway:problem-client the server offers no such resource
	problem(w, http.StatusNotFound, "not_found", "MCP resource unavailable")
	return "not_found"
}

// appResourceNotFound is the one answer for a resource that does not exist,
// that no tool granted to the key names, that is not a ui:// resource, or
// whose server the key cannot use: none of them is told from another.
func appResourceNotFound() *rpcError {
	return &rpcError{Code: rpcUnavailable, Message: "MCP resource unavailable", Data: map[string]any{"http_status": http.StatusNotFound, "code": "not_found"}}
}

// mcpIngressAppResources serves resources/list, resources/templates/list
// and resources/read of the ingress for an authenticated message.
func (s *Server) mcpIngressAppResources(r *http.Request, k *config.Key, serverID string, session store.MCPIngressSession, method string, params json.RawMessage) (map[string]any, *rpcError) {
	switch method {
	case "resources/templates/list":
		// An app resource is one fixed document a tool names: there is no
		// template to offer, and a client that asks gets an empty list
		// rather than an error it would have to special-case.
		return map[string]any{"resourceTemplates": []any{}}, nil
	case "resources/list":
		var p struct {
			Cursor string `json:"cursor"`
		}
		if len(params) > 0 && json.Unmarshal(params, &p) != nil {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "Invalid resources/list params"}
		}
		if serverID == "" {
			return s.mcpComposedAppList(r, k, session, p.Cursor)
		}
		if p.Cursor != "" {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "Unknown cursor: this server's resources fit one page"}
		}
		items, e := s.mcpIngressAppList(r, session, serverID)
		if e != nil {
			return nil, e
		}
		return map[string]any{"resources": items}, nil
	}
	var p struct {
		URI string `json:"uri"`
	}
	if json.Unmarshal(params, &p) != nil || p.URI == "" {
		// A read is counted once whatever ends it: one that names no
		// resource finds none.
		s.metrics.MCPAppResource("read", "not_found")
		return nil, &rpcError{Code: rpcInvalidParams, Message: "resources/read needs a uri"}
	}
	// Only ui:// resources are served: the extension defines no other, and
	// the content policy is written for its one document type.
	target, upstream := serverID, p.URI
	if serverID == "" {
		segment, rest, ok := splitComposedAppURI(p.URI)
		if ok {
			target, ok = composedAppServer(s.composedServers(r, k), segment)
		}
		if !ok {
			s.metrics.MCPAppResource("read", "not_found")
			return nil, appResourceNotFound()
		}
		upstream = rest
	} else if !mcpclient.AppResourceURI(p.URI) {
		s.metrics.MCPAppResource("read", "not_found")
		return nil, appResourceNotFound()
	}
	c := s.mcpIngressInner(r, session, target, mcpOp{kind: mcpReadAppResource, uri: upstream}, nil)
	if c.status == http.StatusNotFound {
		return nil, appResourceNotFound()
	}
	if c.status != http.StatusOK {
		return nil, mcpInnerError(c, false)
	}
	var read struct {
		Result struct {
			Contents []map[string]json.RawMessage `json:"contents"`
		} `json:"result"`
	}
	if json.Unmarshal(c.body.Bytes(), &read) != nil || len(read.Result.Contents) == 0 {
		return nil, &rpcError{Code: rpcInternalError, Message: "MCP resource read failed; it was not retried"}
	}
	// The client is answered about the URI it asked for.
	asked, _ := json.Marshal(p.URI)
	for _, item := range read.Result.Contents {
		item["uri"] = asked
		if serverID == "" {
			if meta := composedAppMeta(item["_meta"]); meta != nil {
				item["_meta"] = meta
			} else {
				delete(item, "_meta")
			}
		}
	}
	return map[string]any{"contents": read.Result.Contents}, nil
}

// composedAppMeta is a document's _meta as the composed endpoint serves it:
// without _meta.ui.domain. The extension lets an app ask for a dedicated
// sandbox origin, an origin of one server's app; the composed endpoint is
// one connection to several servers, and a host that granted the origin
// there would grant it for all of them. The per-server endpoint keeps it as
// the server wrote it.
func composedAppMeta(raw json.RawMessage) json.RawMessage {
	var meta map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &meta) != nil {
		return raw
	}
	var ui map[string]json.RawMessage
	if json.Unmarshal(meta["ui"], &ui) != nil || ui["domain"] == nil {
		return raw
	}
	delete(ui, "domain")
	if len(ui) == 0 {
		delete(meta, "ui")
	} else {
		meta["ui"], _ = json.Marshal(ui)
	}
	if len(meta) == 0 {
		return nil
	}
	out, _ := json.Marshal(meta)
	return out
}

// mcpIngressAppList lists one server's app resources for the session,
// under the server's own URIs.
func (s *Server) mcpIngressAppList(r *http.Request, session store.MCPIngressSession, serverID string) ([]map[string]any, *rpcError) {
	c := s.mcpIngressInner(r, session, serverID, mcpOp{kind: mcpListAppResources}, nil)
	if c.status != http.StatusOK {
		return nil, mcpInnerError(c, false)
	}
	var listed struct {
		Data []map[string]any `json:"data"`
	}
	d := json.NewDecoder(bytes.NewReader(c.body.Bytes()))
	d.UseNumber()
	if d.Decode(&listed) != nil {
		return nil, &rpcError{Code: rpcInternalError, Message: "MCP resource listing failed"}
	}
	if listed.Data == nil {
		listed.Data = []map[string]any{}
	}
	return listed.Data, nil
}

// mcpComposedAppList is resources/list of the composed endpoint: the app
// resources of every composed server the key reaches, each under its
// composed URI, in pages. As with tools, a server that fails or exceeds its
// discovery bound is left out and named in _meta.
func (s *Server) mcpComposedAppList(r *http.Request, k *config.Key, session store.MCPIngressSession, cursor string) (map[string]any, *rpcError) {
	owner := session.ID
	if owner == "" {
		owner = "k:" + k.ID
	}
	after := ""
	if cursor != "" {
		var e *rpcError
		if after, e = composedCursorAfter(cursor, owner); e != nil {
			return nil, e
		}
	}
	cfg := s.base.MCPExecution.Composition.Effective()
	// timeout-policy:outbound the composed listing discovers each MCP server in turn, each within composition.discovery_timeout_seconds
	overall, stop := context.WithTimeout(r.Context(), mcpComposedDiscoveryBudget)
	defer stop()
	entries := []map[string]any{}
	unavailable := []string{}
	for _, id := range s.composedServers(r, k) {
		if overall.Err() != nil {
			unavailable = append(unavailable, id)
			continue
		}
		ctx, cancel := context.WithTimeout(overall, time.Duration(cfg.DiscoveryTimeoutSeconds)*time.Second)
		items, e := s.mcpIngressAppList(r.WithContext(ctx), session, id)
		cancel()
		if e != nil {
			unavailable = append(unavailable, id)
			continue
		}
		for _, item := range items {
			original, _ := item["uri"].(string)
			composed := composedAppURI(id, original)
			if composed == "" {
				continue
			}
			item["uri"] = composed
			meta, _ := item["_meta"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
			}
			// The sandbox origin is one server's (composedAppMeta).
			if ui, ok := meta["ui"].(map[string]any); ok {
				delete(ui, "domain")
				if len(ui) == 0 {
					delete(meta, "ui")
				}
			}
			meta["m7gtw/server"] = id
			meta["m7gtw/resource"] = original
			item["_meta"] = meta
			entries = append(entries, item)
		}
	}
	// The URI is unique: the server segment separates two servers with the
	// same path.
	sort.Slice(entries, func(i, j int) bool { return entries[i]["uri"].(string) < entries[j]["uri"].(string) })
	page := []map[string]any{}
	next := ""
	for _, entry := range entries {
		uri := entry["uri"].(string)
		if after != "" && uri <= after {
			continue
		}
		if len(page) == cfg.PageSize {
			next = composedCursorFor(owner, page[len(page)-1]["uri"].(string))
			break
		}
		page = append(page, entry)
	}
	result := map[string]any{"resources": page}
	if next != "" {
		result["nextCursor"] = next
	}
	if len(unavailable) > 0 {
		result["_meta"] = map[string]any{"m7gtw/unavailable_servers": unavailable}
	}
	return result, nil
}

// mcpComposedOwnName resolves, for a client that declared MCP Apps, a tool
// called on the composed endpoint by a name with no composed reading. The
// HTML of an app is written against one server and names its tools as that
// server does, and the host forwards the call with nothing that says which
// resource rendered it; so such a name is looked up as a server's own tool
// name among the tools the composed listing offers the key, on every
// composed server. The call goes ahead only when exactly one server has it:
// two are never guessed between, because each server has its own grants,
// and when a server could not be asked (its listing failed, or the
// discovery budget ran out first) the name is not resolved at all, since the
// server that did not answer may be the other owner. A tool the listing
// does not offer (its composed name too long) is no owner, so an ambiguity
// names only tools that can be called by the names it gives.
func (s *Server) mcpComposedOwnName(r *http.Request, k *config.Key, session store.MCPIngressSession, servers []string, name string, args json.RawMessage) (any, *rpcError) {
	cfg := s.base.MCPExecution.Composition.Effective()
	// timeout-policy:outbound the lookup discovers each MCP server in turn, each within composition.discovery_timeout_seconds
	overall, stop := context.WithTimeout(r.Context(), mcpComposedDiscoveryBudget)
	defer stop()
	owners := []string{}
	unavailable := []string{}
	for _, id := range servers {
		if overall.Err() != nil {
			unavailable = append(unavailable, id)
			continue
		}
		ctx, cancel := context.WithTimeout(overall, time.Duration(cfg.DiscoveryTimeoutSeconds)*time.Second)
		listed, e := s.mcpIngressList(r.WithContext(ctx), k, id, session, "")
		cancel()
		if e != nil {
			unavailable = append(unavailable, id)
			continue
		}
		for _, raw := range listed.(map[string]any)["tools"].([]json.RawMessage) {
			var tool struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(raw, &tool) == nil && tool.Name == name && config.ValidMCPToolName(id+config.MCPToolSeparator+name) {
				owners = append(owners, id)
			}
		}
	}
	if len(unavailable) > 0 {
		return nil, &rpcError{Code: rpcUnavailable, Message: "Tool name cannot be resolved: a composed server it may name is unavailable", Data: map[string]any{"code": "mcp_tool_unresolved", "unavailable_servers": unavailable}}
	}
	switch len(owners) {
	case 0:
		return nil, &rpcError{Code: rpcInvalidParams, Message: "Unknown tool"}
	case 1:
		return s.mcpIngressCallServer(r, session, owners[0], name, args)
	}
	composed := make([]string, 0, len(owners))
	for _, id := range owners {
		composed = append(composed, id+config.MCPToolSeparator+name)
	}
	sort.Strings(composed)
	return nil, &rpcError{Code: rpcInvalidParams, Message: "Ambiguous tool name: call the tool by its composed name", Data: map[string]any{"code": "mcp_tool_ambiguous", "tools": composed}}
}
