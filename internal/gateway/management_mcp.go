package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Management MCP (management_mcp): the admin API as tools of the gateway's
// own MCP server (mcp_gateway_tools.go). The tools are hand-picked, not
// generated from the OpenAPI document: each wraps one console GET route
// whose answer is already the screen's (no secret, scoped to the reader),
// and its result is shaped for a model the way m7 ai's are (the same
// runners). Generating them would offer several hundred operations, among
// them the routes that answer a secret once, licences, exports and the
// flag catalog itself, and would need a rule per operation to take them out
// again.
//
// Writes are never run from MCP. With management_mcp.writes: propose, the
// proposal tools are m7 ai's (ask_ai_actions.go): the server builds the
// exact request from typed arguments, reads the current state as the user
// and stores a proposal bound to the user (managementProposalBinding). The
// user confirms it in the console, from a signed-in session; the change then
// runs through its admin route with that session's permissions, CSRF and
// audit. A retried call returns the proposal already waiting. Nothing that
// touches secrets, licences, flags or this feature's own settings is
// offered.

// managementMCPOrigin names the management MCP's proposals and audit rows.
const managementMCPOrigin = "management_mcp"

// managementMCPScope is the key scope that opts a key bound to a console
// user into the management tools; only a global administrator without a
// custom role grants it, or changes the owner of a key that holds it.
const managementMCPScope = "mcp:management"

// managementAppURI is the MCP App the usage report renders in.
const managementAppURI = "ui://management/usage-report.html"

// managementProposalsOn reports whether management proposals are offered,
// and decided in the console.
func managementProposalsOn(c *config.Config) bool {
	return c.Features["management_mcp"] && c.ManagementMCP.Effective().Writes == config.ManagementMCPWritesPropose
}

// managementProposalBinding binds a management proposal to its user: any of
// that user's console sessions may decide it, never another user's.
func managementProposalBinding(userID string) string {
	sum := sha256.Sum256([]byte("ask-ai-proposal\x00" + managementMCPOrigin + ":" + userID))
	return hex.EncodeToString(sum[:])
}

func featuresOn(names ...string) func(*config.Config) bool {
	return func(c *config.Config) bool {
		for _, f := range names {
			if !c.Features[f] {
				return false
			}
		}
		return true
	}
}

// managementTools is the catalog: every tool config.ManagementMCPToolNames
// names, with the route it runs.
func (s *Server) managementTools(c *config.Config) []gatewayTool {
	ask := map[string]askToolDef{}
	for _, def := range askTools() {
		ask[def.name] = def
	}
	match := askObject(map[string]any{"match": askStr("optional RE2 pattern: keep only the list items whose JSON matches")})
	console := func(name, title, description, route, resource string, available func(*config.Config) bool) gatewayTool {
		return gatewayTool{name: name, title: title, description: description + " Read only; never includes a secret or a key's value.", schema: match, readOnly: true, idempotent: true, route: route, available: available,
			run: func(ctx context.Context, call gatewayToolCall, args map[string]any) askToolResult {
				in := map[string]any{"resource": resource}
				if m, ok := args["match"].(string); ok {
					in["match"] = m
				}
				return runAskConsole(ctx, call.caller, in)
			}}
	}
	reused := func(name, title, askName, route string, available func(*config.Config) bool) gatewayTool {
		def := ask[askName]
		return gatewayTool{name: name, title: title, description: def.description, schema: def.parameters, readOnly: true, idempotent: true, route: route, available: available,
			run: func(ctx context.Context, call gatewayToolCall, args map[string]any) askToolResult {
				return def.run(ctx, call.caller, args)
			}}
	}
	usageReport := reused("usage_report", "Usage report", "usage_report", "GET /api/admin/analytics", featuresOn("usage_analytics"))
	if c.Features["mcp_apps"] {
		usageReport.meta = map[string]any{"ui": map[string]any{"resourceUri": managementAppURI}}
	}
	tools := []gatewayTool{
		console("whoami", "Who am I", "The console identity this key acts as: the user's role, teams and permissions.", "GET /api/admin/session", "session", nil),
		console("list_models", "List models", "Configured model aliases and their targets, as the user's configuration screen shows them.", "GET /api/admin/config", "models", nil),
		console("list_providers", "List providers", "Provider connections without credentials, as the user's configuration screen shows them.", "GET /api/admin/config", "providers", nil),
		console("list_feature_flags", "List feature flags", "Feature flags and whether each is on.", "GET /api/admin/config", "features", nil),
		console("list_keys", "List keys", "API keys the user may see: owner, team, scopes, models, limits and state.", "GET /api/admin/keys", "keys", featuresOn("identity_management")),
		console("list_teams", "List teams", "Teams the user may see and their policies.", "GET /api/admin/teams", "teams", featuresOn("team_management")),
		usageReport,
		reused("usage_query", "Usage query", "usage_query", "GET /api/admin/analytics/query", featuresOn("usage_analytics")),
		reused("search_request_logs", "Search request logs", "request_logs", "GET /api/admin/logs", featuresOn("request_logs", "usage_analytics")),
		{name: "get_request", title: "Get a request", description: "One request's metadata by request_id, as the user's request log shows it; content only where the user's content permissions allow.", schema: askObject(map[string]any{"request_id": askStr("the request ID")}, "request_id"),
			readOnly: true, idempotent: true, route: "GET /api/admin/requests/{id}", available: featuresOn("usage_analytics"),
			run: func(ctx context.Context, call gatewayToolCall, args map[string]any) askToolResult {
				return runAskConsole(ctx, call.caller, map[string]any{"resource": "request", "id": args["request_id"]})
			}},
		{name: "list_mcp_servers", title: "List MCP servers", description: "The MCP servers of the catalog the user may see. Read only; never includes a credential.", schema: match, readOnly: true, idempotent: true, route: "GET /api/admin/mcp/catalog", available: featuresOn("mcp_catalog"),
			run: func(ctx context.Context, call gatewayToolCall, args map[string]any) askToolResult {
				return runManagementGet(ctx, call.caller, "/api/admin/mcp/catalog", args)
			}},
		console("list_guardrails", "List guardrails", "Guardrails and their settings.", "GET /api/admin/guardrails", "guardrails", featuresOn("guardrails")),
		console("provider_health", "Provider health", "Provider routing health: circuit breakers, latency and destinations, as seen by the replica that answers.", "GET /api/admin/routing-status", "routing_status", routingStatusOn),
	}
	for _, spec := range askActionSpecs() {
		tools = append(tools, gatewayTool{name: spec.tool, title: strings.ReplaceAll(strings.TrimPrefix(spec.tool, "propose_"), "_", " "),
			description: spec.description + " This only stores a proposal: nothing changes until the key's own user confirms it in the console. The answer has the proposal's ID, its link and its expiry; a retried call returns the same proposal.",
			schema:      spec.parameters, destructive: spec.action == "key_revoke" || spec.action == "team_member_remove", idempotent: true, route: spec.pattern, available: featuresOn(spec.features...),
			run: func(ctx context.Context, call gatewayToolCall, args map[string]any) askToolResult {
				return s.runManagementProposal(ctx, call, spec, args)
			}})
	}
	return tools
}

// runManagementGet runs one console GET as the user and keeps the list items
// that match.
func runManagementGet(ctx context.Context, c askCaller, target string, args map[string]any) askToolResult {
	status, body := c.get(ctx, target)
	if status != 200 {
		return askToolResult{body: askProblem(status, body), status: status}
	}
	var doc any
	if json.Unmarshal(body, &doc) != nil {
		return askToolResult{body: map[string]any{"error": "unreadable_result"}, status: 502}
	}
	if m, ok := args["match"].(string); ok && m != "" {
		re, err := compileAskPattern(m, true)
		if err != nil {
			return askToolResult{body: map[string]any{"error": "invalid_pattern", "message": err.Error()}, status: 400}
		}
		doc = filterAskLists(doc, re)
	}
	return askToolResult{body: doc, status: 200}
}

// runManagementProposal stores one proposal for the key's user.
func (s *Server) runManagementProposal(ctx context.Context, call gatewayToolCall, spec askActionSpec, args map[string]any) askToolResult {
	if s.store == nil {
		return *askRefusal(503, "storage_unavailable", "Proposal storage unavailable")
	}
	policy := call.caller.config.ManagementMCP.Effective()
	call.caller.actions = &askActions{session: call.session, actor: corekit.ConsoleActor(call.session), binding: managementProposalBinding(call.session.UserID), requestID: requestIDOf(call.r),
		origin: managementMCPOrigin, ttl: time.Duration(policy.ProposalTTLSeconds) * time.Second}
	view, refused := s.storeAskProposal(ctx, call.caller, spec, args)
	if refused != nil {
		return *refused
	}
	body := map[string]any{"proposal_id": view.ID, "status": "awaiting_confirmation", "expires_at": view.ExpiresAt, "card": view.Card, "reused": view.Reused,
		"note": "Nothing has changed. The key's user reviews this change in the console (pending changes) and confirms or cancels it there; it expires unconfirmed at expires_at. Never say it was done."}
	if origin := s.base.MCPExecution.Ingress.Effective().Origin(); origin != "" {
		body["confirm_url"] = origin + "/#proposal=" + view.ID
	}
	return askToolResult{status: 200, body: body, summary: "proposed: " + view.Card.Title}
}

// The usage report's MCP App: a small view that renders the report a call
// returned, served by the gateway itself under the content policy
// (mcp_execution.apps). It declares no external origin and asks no
// permission; it reads only the result the host hands it.
const managementUsageApp = `<!doctype html><html><head><meta charset="utf-8"><title>Usage report</title>
<style>body{font:14px system-ui,sans-serif;margin:12px}table{border-collapse:collapse}td,th{padding:2px 8px;text-align:left}th{font-weight:600}</style></head>
<body><h1 style="font-size:16px">Usage report</h1><p id="range"></p><table id="totals"></table>
<script>
let next=1;const pending={};
function send(method,params){const id=next++;parent.postMessage({jsonrpc:"2.0",id,method,params},"*");return new Promise(r=>pending[id]=r)}
function row(t,k,v){const tr=t.insertRow();tr.insertCell().textContent=k;tr.insertCell().textContent=String(v)}
function render(result){const d=(result&&result.structuredContent)||{};const s=d.summary||{};
document.getElementById("range").textContent=(d.from||"")+" to "+(d.to||"");const t=document.getElementById("totals");t.textContent="";
for(const k of Object.keys(s).sort()){if(typeof s[k]!=="object")row(t,k,s[k])}}
addEventListener("message",e=>{if(e.source!==parent)return;const m=e.data||{};
if(m.id&&pending[m.id]){pending[m.id](m.result);delete pending[m.id];return}
if(m.method==="ui/notifications/tool-result")render(m.params)});
send("ui/initialize",{protocolVersion:"2026-01-26",appInfo:{name:"m7gtw usage report",version:"1"},appCapabilities:{}}).then(()=>parent.postMessage({jsonrpc:"2.0",method:"ui/notifications/initialized"},"*"));
</script></body></html>`

// gatewayToolResources serves the resource operations of MCP Apps for the
// gateway's own server: the app resources its tools name, to a client that
// declared the extension, under the content policy like any server's. It
// returns the status written.
func (s *Server) gatewayToolResources(w http.ResponseWriter, r *http.Request, trust *config.MCPExecutionServer, state *gatewayToolsState, op mcpOp) int {
	ctx := r.Context()
	started := time.Now()
	span := telemetry.FromContext(ctx).Child()
	status, outcome, size := http.StatusOK, "served", 0
	defer func() {
		noteAppOutcome(ctx, outcome)
		recorded := telemetry.Span{Context: span, Name: op.method(), Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: requestIDOf(r), Provider: trust.ID,
			GenAI: &telemetry.GenAI{Operation: mcpOperation(op), ProviderID: trust.ID, ErrorType: genAIErrorType(ctx, status, nil)}}
		sizeKey := "gateway.mcp.resource.count"
		if op.kind == mcpReadAppResource {
			sizeKey = "gateway.mcp.resource.bytes"
		}
		recorded.Attributes = map[string]any{"mcp.method.name": op.method(), "gateway.mcp.server": trust.ID, "gateway.mcp.outcome": outcome, sizeKey: size}
		s.tracer.Record(recorded)
		spanAppResource(r, span, started, status, trust.ID, op.method(), outcome, size)
	}()
	granted := false
	for _, t := range state.tools {
		granted = granted || t.meta != nil
	}
	if op.kind == mcpListAppResources {
		listed := []any{}
		if granted {
			listed = append(listed, map[string]any{"uri": managementAppURI, "name": "Usage report", "mimeType": mcpclient.AppMIME})
		}
		if state.artifacts != nil {
			pages, err := s.gatewayArtifactResources(r, *state.artifacts)
			if err != nil {
				status, outcome = http.StatusServiceUnavailable, "upstream_failed"
				s.fail(w, r, status, "storage_unavailable", "Artifact storage unavailable", err)
				return status
			}
			listed = append(listed, pages...)
		}
		size = len(listed)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": listed})
		return status
	}
	text, found := managementUsageApp, granted && appResourceKey(op.uri) == managementAppURI
	if !found && state.artifacts != nil && artifactResourceURI(op.uri) {
		page, ok, err := eehooks.ReadArtifactResource(r.Context(), serverHost{s}, r, *state.artifacts, op.uri)
		if err != nil {
			status, outcome = http.StatusServiceUnavailable, "upstream_failed"
			s.fail(w, r, status, "storage_unavailable", "Artifact storage unavailable", err)
			return status
		}
		text, found = page.Text, ok
	}
	if !found {
		status, outcome = http.StatusNotFound, "not_found"
		// gateway:problem-client an unknown resource and one no granted tool names answer alike
		problem(w, status, "not_found", "MCP resource unavailable")
		return status
	}
	policy := s.mcpAppsPolicy(r)
	doc, refusal := admitAppDocument(policy, appDocument{MIMEType: mcpclient.AppMIME, Text: &text}, policy.MaxResourceBytes)
	if refusal != "" {
		status, outcome = http.StatusUnprocessableEntity, strings.TrimPrefix(refusal, "mcp_app_")
		// gateway:problem-policy the operator's content policy refuses this app document
		problem(w, status, refusal, appRefusals[refusal])
		return status
	}
	var blocked bool
	status, blocked = s.mcpWriteAppDocuments(w, r, s.targetAnswerGuardrails(r, config.GuardrailMCPPrefix, trust.ID), []any{map[string]any{"uri": op.uri, "mimeType": mcpclient.AppMIME, "text": *doc.Text}})
	switch {
	case blocked:
		outcome = "guardrail_blocked"
	case status == http.StatusOK:
		size = len(*doc.Text)
	default:
		outcome = "upstream_failed"
	}
	return status
}

func (s *Server) managementMCPRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/management-mcp/settings", s.getManagementMCPSettings)
	mux.HandleFunc("PUT /api/admin/management-mcp/settings", func(w http.ResponseWriter, r *http.Request) { s.writeManagementMCPSettings(w, r, false) })
	mux.HandleFunc("DELETE /api/admin/management-mcp/settings", func(w http.ResponseWriter, r *http.Request) { s.writeManagementMCPSettings(w, r, true) })
	mux.HandleFunc("GET /api/admin/management-mcp/proposals", s.listManagementProposals)
	mux.HandleFunc("POST /api/admin/management-mcp/proposals/{id}/confirm", s.confirmManagementProposal)
	mux.HandleFunc("POST /api/admin/management-mcp/proposals/{id}/cancel", s.cancelManagementProposal)
}

func (s *Server) managementMCPReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["management_mcp"] {
		problem(w, 404, "feature_disabled", "Management MCP is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

// getManagementMCPSettings serves the policy in force, the stored override
// or null, the YAML block with its defaults, each setting's source, the
// tools and the configuration version.
func (s *Server) getManagementMCPSettings(w http.ResponseWriter, r *http.Request) {
	if !s.managementMCPReady(w, r, false) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	m := c.ManagementMCP
	tools := []map[string]any{}
	for _, name := range config.ManagementMCPToolNames() {
		tools = append(tools, map[string]any{"name": name, "group": config.ManagementMCPToolGroup(name), "offered": m.Effective().Offers(name)})
	}
	endpoint := "/v1/mcp/servers/" + config.GatewayMCPServerID + "/mcp"
	if origin := s.base.MCPExecution.Ingress.Effective().Origin(); origin != "" {
		endpoint = origin + endpoint
	}
	adminJSONResponse(w, map[string]any{"version": version, "management_mcp": m.Effective(), "override": m.Override(), "yaml": s.base.ManagementMCP.Base(), "sources": m.Sources(),
		"tools": tools, "server_id": config.GatewayMCPServerID, "endpoint": endpoint, "restart_required": false, "applies_to": "next_request"})
}

func (s *Server) writeManagementMCPSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.managementMCPReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 32<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "management_mcp") {
			problem(w, 400, "invalid_management_mcp_settings", "Management MCP settings take version and, for PUT, the whole management_mcp policy")
			return
		}
	}
	var input struct {
		Version *int64                      `json:"version"`
		Policy  *config.ManagementMCPPolicy `json:"management_mcp"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		problem(w, 400, "invalid_management_mcp_settings", "Invalid management MCP settings: "+managementMCPSettingsError(err))
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.Policy == nil {
		problem(w, 400, "invalid_management_mcp_settings", "Version required; PUT requires the whole management_mcp policy; DELETE accepts version only")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	base := s.config.Load()
	s.controlMu.Unlock()
	candidate, err := cloneConfig(base)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	if candidate.ManagementMCP, err = s.base.ManagementMCP.WithPolicy(input.Policy); err != nil {
		problem(w, 400, "invalid_management_mcp_settings", "Invalid management MCP settings: "+err.Error())
		return
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 400, "invalid_management_mcp_settings", "Management MCP settings are not valid within the configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, changed, err := s.store.SetManagementMCPPolicy(store.WithAuditActor(ctx, corekit.ConsoleActor(actor)), input.Policy, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if changed {
		if err = s.RefreshControl(ctx); err != nil {
			s.fail(w, r, 503, "configuration_sync_pending", "Update committed; refresh configuration before retrying", err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// managementMCPSettingsError keeps a validation message, which names only
// settings and bounds, and hides decoder internals.
func managementMCPSettingsError(err error) string {
	msg := err.Error()
	if strings.HasPrefix(msg, "management_mcp") || strings.HasPrefix(msg, "unknown management_mcp") {
		return msg
	}
	return "management_mcp must be one object with every setting"
}

// listManagementProposals lists the changes the signed-in user's
// management MCP keys proposed and that wait for the user's decision.
func (s *Server) listManagementProposals(w http.ResponseWriter, r *http.Request) {
	if !s.managementMCPReady(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	if len(s.proposalBindings(r, session, managementMCPOrigin)) == 0 {
		problem(w, 404, "feature_disabled", "Management MCP proposals are off, or this session cannot decide them")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListAskProposals(ctx, corekit.ConsoleActor(session), managementProposalBinding(session.UserID), askMaxPendingProposals)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Proposal storage unavailable", err)
		return
	}
	out := make([]askProposalView, 0, len(items))
	for _, p := range items {
		var card askCard
		_ = json.Unmarshal(p.Card, &card)
		out = append(out, askProposalView{ID: p.ID, Action: p.Action, Method: p.Method, Path: p.Path, Body: p.Body, Card: card, State: p.State, ExpiresAt: p.ExpiresAt.UTC()})
	}
	adminJSONResponse(w, map[string]any{"data": out})
}
