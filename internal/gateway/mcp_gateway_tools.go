package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The gateway's own MCP server. The MCP ingress serves, beside the upstream
// servers it proxies, tools the gateway implements itself, under the
// reserved server ID m7gtw (config.GatewayMCPServerID): on
// /v1/mcp/servers/m7gtw/mcp, and as m7gtw__<tool> on the composed endpoint
// when the operator lists m7gtw in mcp_execution.composition.servers. The
// first set is the management tools (management_mcp, management_mcp.go);
// the second the artifact tools (artifacts, Enterprise, ee/artifacts
// through eehooks).
//
// Nothing about the ingress changes for them. A listing or a call goes
// through mcpExecute like any server's: the key's scopes and plan, its RPM,
// concurrency and MCP slot, the budget of a tool call, the execution trail
// (server kind gateway), the server's input and output guardrails, the
// request log row, the span and the log line. What is different is who
// answers: mcpExecutionAccess admits the key to the reserved server here,
// and mcpExecute hands the operation to gatewayToolsExecute instead of an
// upstream session.
//
// They are offered only to a key bound to a console user (keys[].owner
// kind user), as that user, and only with the scope that opts the key into
// each set: mcp:management for the management tools, mcp:artifacts for the
// artifact tools. Only a global administrator grants either. A management
// tool runs one admin route of the console in process with the session the
// user's console sign-in would hold now (consoleUserSession), and is listed
// only where that session passes the route's role check
// (sessionRouteAllowed). The route itself then applies its own team and
// organization scope, flags and plan, so a tool never reads more than the
// route it wraps. That session has no CSRF token: it can run no write
// route. An artifact tool acts on the user's pages with the user's
// artifacts:* permissions. A key without a user, or whose user may run no
// tool, finds no server at the ID, as with any server it cannot use.
//
// A replay (mcp_request_replay) of an operation on this server runs as the
// replaying operator, never as the key that made it: the operator's own
// console user, through the same session, route and artifacts:* permission
// checks, with no key scope (mcp:management or mcp:artifacts), since the
// console already lets that user run the routes the management tools wrap
// and open the pages the artifact tools list. A tool call replays only for
// a tool the gateway declares read-only, as the read tools and
// artifact_list and artifact_find are; a proposal tool, artifact_publish,
// artifact_share and artifact_delete are not, so their calls are never
// sent again.

// gatewayTool is one tool the gateway serves itself.
type gatewayTool struct {
	name, title, description string
	schema                   map[string]any
	// readOnly, destructive and idempotent are the tool's annotations.
	readOnly, destructive, idempotent bool
	// route is the admin route the tool runs, as its mux pattern; "" for a
	// tool that checks its own permissions (an artifact tool).
	route string
	// limits names the per-minute counter of the tool's calls, its bound,
	// and the bound of one result.
	limits func(c *config.Config) (counter string, perMinute, maxResultBytes int)
	// timeout bounds one call; zero is askToolTimeout.
	timeout time.Duration
	// large names a string argument the schema validator does not measure
	// (it bounds arguments to 64 KiB): the tool bounds it itself.
	large string
	// available reports whether the flags its route needs are on; nil is
	// always.
	available func(c *config.Config) bool
	// meta is the tool's _meta for a client that renders MCP Apps.
	meta map[string]any
	run  func(ctx context.Context, call gatewayToolCall, args map[string]any) askToolResult
}

// gatewayToolCall is what one call runs with: the request, the user's
// session, and the console caller that runs admin routes as them.
type gatewayToolCall struct {
	r       *http.Request
	session adminSession
	caller  askCaller
}

// gatewayToolsKey carries the admission of the gateway's own server for
// one operation: the user's session and the tools it may use.
type gatewayToolsKey struct{}

type gatewayToolsState struct {
	session adminSession
	tools   []gatewayTool
	// artifacts is the actor of the artifact tools and resources, nil when
	// the key is not offered them.
	artifacts *eehooks.ArtifactActor
}

// gatewayToolsOn reports whether any flag that serves tools of the
// gateway's own server is on (artifacts only when its module is linked).
func gatewayToolsOn(c *config.Config) bool {
	return c.Features["management_mcp"] || artifactToolsOn(c)
}

// managementToolLimits are the management tools' limits: their
// calls_per_minute and max_result_bytes.
func managementToolLimits(c *config.Config) (string, int, int) {
	policy := c.ManagementMCP.Effective()
	return "management_mcp:calls", policy.CallsPerMinute, policy.MaxResultBytes
}

// gatewayToolsTrust is the gateway's own server as the execution path and
// the quota see it: no endpoint, kind gateway, so its per-call rates have a
// connection fingerprint of their own (config.QuotaToolConnection).
func gatewayToolsTrust() *config.MCPExecutionServer {
	return &config.MCPExecutionServer{ID: config.GatewayMCPServerID, Kind: config.MCPKindGateway}
}

// gatewayToolNames are the tools the gateway's own server serves with the
// flags of c, to anyone they are offered to: what a per-call rate of the
// server may price.
func gatewayToolNames(c *config.Config) []string {
	names := []string{}
	if c.Features["management_mcp"] {
		names = append(names, config.ManagementMCPToolNames()...)
	}
	if artifactToolsOn(c) {
		for _, t := range eehooks.ArtifactTools(c) {
			names = append(names, t.Name)
		}
	}
	return names
}

// gatewayToolScopes are the key scopes that let a key act as its owner on
// the gateway's own tools; only a global administrator grants them.
var gatewayToolScopes = []string{managementMCPScope, artifactsScope}

// gatewayToolScoped reports whether key k is opted into the tool set that
// scope names. A replay (mcp_request_replay) is the replaying operator's
// own console user acting, through the same session, route and artifacts:*
// permission checks as the console, so it needs no key scope.
func gatewayToolScoped(ctx context.Context, k *config.Key, scope string) bool {
	return hasScope(k, scope) || mcpReplayOf(ctx) != nil
}

// gatewayToolsFor are the tools a user's session may use now through key k:
// a management tool only where its route lets the session through, by role
// and, under team plans (plan, nil when they do not apply), by the plan of
// one of its teams or its organization, as the route itself would.
func (s *Server) gatewayToolsFor(ctx context.Context, c *config.Config, session adminSession, k *config.Key, plan *scopedFeatureRights) []gatewayTool {
	out := []gatewayTool{}
	if c.Features["management_mcp"] && gatewayToolScoped(ctx, k, managementMCPScope) {
		policy := c.ManagementMCP.Effective()
		for _, t := range s.managementTools(c) {
			if policy.Offers(t.name) && (t.available == nil || t.available(c)) && sessionRouteAllowed(session, t.route) && planAdmitsRoute(plan, session, t.route) {
				t.limits = managementToolLimits
				out = append(out, t)
			}
		}
	}
	if artifactToolsOn(c) && gatewayToolScoped(ctx, k, artifactsScope) {
		out = append(out, s.artifactTools(c, artifactActor(session, k))...)
	}
	return out
}

// gatewayToolsAccess admits a key to the gateway's own server, as
// mcpExecutionAccess admits it to an upstream one: the trust it returns
// grants this key exactly the tools its user may use, and the request
// carries the user's session for gatewayToolsExecute.
func (s *Server) gatewayToolsAccess(w http.ResponseWriter, r *http.Request, k *config.Key) (*config.Key, *config.MCPExecutionServer) {
	replayed := mcpReplayOf(r.Context()) != nil
	if replayed && (k.Owner == nil || k.Owner.Kind != config.OwnerKindUser) {
		// gateway:problem-client a replay that may not be sent again is refused before anything runs; the reason is the gateway's own fixed text
		problem(w, http.StatusConflict, "mcp_replay_refused", "a tool of the gateway's own server runs as a console user, so it is replayed only from a named console user's sign-in")
		return nil, nil
	}
	// Ownership alone grants nothing: the key must also hold a scope a
	// global administrator grants for this (gatewayToolScopes), unless it
	// is a replay (gatewayToolScoped).
	if k.Owner == nil || k.Owner.Kind != config.OwnerKindUser || !slices.ContainsFunc(gatewayToolScopes, func(scope string) bool { return gatewayToolScoped(r.Context(), k, scope) }) {
		problem(w, 404, "not_found", "MCP server unavailable")
		return nil, nil
	}
	session, _, err := s.consoleUserSession(r, k.Owner.ID)
	if err != nil && !errors.Is(err, errConsoleUserRefused) {
		s.fail(w, r, 503, "storage_unavailable", "Console user storage unavailable", err)
		return nil, nil
	}
	// A team-scoped user (an organization admin's teams are its
	// organization's) acts through a key of one of its own teams only: a key
	// of another team, or of a team the user has left, reaches nothing.
	if err != nil || corekit.ScopedConsoleRole(session.Role) && !corekit.ContainsString(session.TeamIDs, k.Team) {
		problem(w, 404, "not_found", "MCP server unavailable")
		return nil, nil
	}
	session.KeyID = k.ID
	var plan *scopedFeatureRights
	if c := s.current(r); c.Features["management_mcp"] && gatewayToolScoped(r.Context(), k, managementMCPScope) && scopedPlanApplies(c, session) {
		if plan, err = s.scopedFeatureAccess(r.Context(), r, session); err != nil {
			s.fail(w, r, 503, "entitlement_unavailable", "Scoped feature plans unavailable", err)
			return nil, nil
		}
	}
	tools := s.gatewayToolsFor(r.Context(), s.current(r), session, k, plan)
	if len(tools) == 0 {
		problem(w, 404, "not_found", "MCP server unavailable")
		return nil, nil
	}
	trust := gatewayToolsTrust()
	for _, t := range tools {
		trust.Tools = append(trust.Tools, config.MCPToolGrant{Name: t.name, AllowedKeyIDs: []string{k.ID}})
	}
	state := &gatewayToolsState{session: session, tools: tools}
	if artifactToolsOn(s.current(r)) && gatewayToolScoped(r.Context(), k, artifactsScope) {
		actor := artifactActor(session, k)
		state.artifacts = &actor
	}
	*r = *r.WithContext(context.WithValue(r.Context(), gatewayToolsKey{}, state))
	return k, trust
}

// gatewayToolOf is the gateway's own tool name as admitted for this
// operation, or nil.
func gatewayToolOf(ctx context.Context, name string) *gatewayTool {
	state, _ := ctx.Value(gatewayToolsKey{}).(*gatewayToolsState)
	if state == nil {
		return nil
	}
	for i := range state.tools {
		if state.tools[i].name == name {
			return &state.tools[i]
		}
	}
	return nil
}

// hints are the tool's readOnlyHint and destructiveHint as tools/list
// declares them: always, as booleans.
func (t gatewayTool) hints() mcpclient.Hints {
	hint := func(on bool) mcpclient.Hint {
		if on {
			return mcpclient.HintTrue
		}
		return mcpclient.HintFalse
	}
	return mcpclient.Hints{ReadOnly: hint(t.readOnly), Destructive: hint(t.destructive)}
}

// listed is the tool as tools/list names it; _meta only for a client that
// renders MCP Apps.
func (t gatewayTool) listed(apps bool) map[string]any {
	schema := map[string]any{}
	for k, v := range t.schema {
		schema[k] = v
	}
	schema["additionalProperties"] = false
	out := map[string]any{"name": t.name, "title": t.title, "description": t.description, "inputSchema": schema,
		"annotations": map[string]any{"title": t.title, "readOnlyHint": t.readOnly, "destructiveHint": t.destructive, "idempotentHint": t.idempotent, "openWorldHint": false}}
	if apps && t.meta != nil {
		out["_meta"] = t.meta
	}
	return out
}

func (t gatewayTool) schemaJSON() json.RawMessage {
	raw, _ := json.Marshal(t.listed(false)["inputSchema"])
	return raw
}

// gatewayToolsExecute lists or calls the gateway's own tools after
// mcpExecute admitted the key, the operation and (for a call) the tool
// grant, opened the execution record and ran the input guardrails; charge
// is the call's budget reservation, which mcpExecute settles.
func (s *Server) gatewayToolsExecute(w http.ResponseWriter, r *http.Request, k *config.Key, trust *config.MCPExecutionServer, op mcpOp, name string, args json.RawMessage, charge *callCharge) {
	ctx := r.Context()
	started := time.Now()
	status := http.StatusInternalServerError
	outcome := ""
	span := telemetry.FromContext(ctx).Child()
	call := op.kind == mcpCallTool
	defer func() {
		s.log.InfoContext(ctx, "mcp_operation", "request_id", requestIDOf(r), "trace_id", span.TraceID, "server_id", trust.ID, "kind", config.MCPKindGateway, "tool", name, "key_id", k.ID, "team_id", k.Team, "http_status", status)
		if op.resources() {
			return
		}
		recorded := telemetry.Span{Context: span, Name: "MCP operation", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: requestIDOf(r), Provider: trust.ID}
		if call && telemetry.SafeGenAIIdentifier(name) {
			recorded.Name = "execute_tool " + name
			recorded.GenAI = &telemetry.GenAI{Operation: "execute_tool", ToolName: name, ToolType: "extension", ProviderID: trust.ID, ErrorType: genAIErrorType(ctx, status, nil)}
			if u := usageFor(r); u != nil {
				recorded.GenAI.ConversationID = u.sessionID
			}
			recorded.Attributes = map[string]any{"gateway.mcp.server": trust.ID, "gateway.mcp.tool.outcome": outcome}
		}
		s.tracer.Record(recorded)
		if recorded.GenAI != nil {
			spanTool(r, span, started, status, trust.ID, name)
			s.noteToolStep(r, k, trust.ID, name, status, started)
			s.metrics.MCPGatewayTool(name, outcome)
		} else {
			spanTool(r, span, started, status, trust.ID, "")
		}
	}()
	state, _ := ctx.Value(gatewayToolsKey{}).(*gatewayToolsState)
	if state == nil {
		status = 503
		s.fail(w, r, status, "mcp_trust_unavailable", "The gateway's own MCP server was not admitted for this operation", errors.New("gateway tools state missing"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	surface := mcpSurfaceOf(ctx)
	if op.resources() {
		status = s.gatewayToolResources(w, r, trust, state, op)
		return
	}
	if !call {
		listed := make([]map[string]any, 0, len(state.tools))
		for _, t := range state.tools {
			listed = append(listed, t.listed(surface.Apps))
		}
		status = 200
		_ = json.NewEncoder(w).Encode(map[string]any{"protocol_version": mcpclient.ProtocolVersion, "data": listed})
		return
	}
	tool := gatewayToolOf(ctx, name)
	if tool == nil {
		status = 404
		// gateway:problem-client the adjacent assignment bounds this validation status to 404
		problem(w, status, "not_found", "MCP tool unavailable")
		return
	}
	// A replayed call runs again only for a tool declared read-only when
	// it was called and now (mcp_replay.go): never a proposal tool.
	if replay := mcpReplayOf(ctx); replay != nil {
		if reason := s.mcpReplayRefusal(ctx, trust, tool.name, tool.hints(), replay); reason != "" {
			status, outcome = http.StatusConflict, "refused"
			// gateway:problem-client the adjacent assignment bounds this status to 409; the reason is the gateway's own fixed text
			problem(w, status, "mcp_replay_refused", reason)
			return
		}
	}
	schema, err := mcpclient.CompileSchema(ctx, tool.schemaJSON())
	if err == nil {
		err = schema.Validate(ctx, withoutLarge(args, tool.large))
	}
	var values map[string]any
	if err == nil {
		err = json.Unmarshal(args, &values)
	}
	if err != nil {
		status, outcome = 400, "invalid_arguments"
		// gateway:problem-client the adjacent assignment bounds this validation status to 400
		problem(w, status, "invalid_arguments", "Arguments do not match the tool schema")
		return
	}
	counter, perMinute, maxResultBytes := tool.limits(s.current(r))
	if refused := s.admitGatewayToolCall(w, r, k, counter, perMinute); refused != 0 {
		status, outcome = refused, "rate_limited"
		return
	}
	if err = mcpAuditFrom(ctx).dispatch(ctx, schemaHash(tool.schemaJSON())); err != nil {
		status = 503
		s.fail(w, r, status, "mcp_audit_unavailable", "The MCP execution record could not be written; nothing was run", err)
		return
	}
	charge.send()
	caller := askCaller{s: s, r: r, config: s.current(r), requestID: gatewayToolRequestID(requestIDOf(r))}
	sessionCtx := context.WithValue(ctx, adminSessionContextKey{}, state.session)
	timeout := askToolTimeout
	if tool.timeout > 0 {
		timeout = tool.timeout
	}
	// timeout-policy:fixed bounds the admin routes (or the artifact operation) one tool runs in process; each bounds its own database steps
	runCtx, cancel := context.WithTimeout(sessionCtx, timeout)
	result := tool.run(runCtx, gatewayToolCall{r: r, session: state.session, caller: caller}, values)
	cancel()
	charge.answer(http.StatusOK, true)
	outcome = gatewayToolOutcome(result)
	text, structured := gatewayToolBody(result.body, maxResultBytes)
	failed := result.status >= 400 || structured["error"] == "result_too_large"
	mcpAuditFrom(ctx).setToolError(failed)
	status = s.mcpWriteAnswer(w, r, s.targetAnswerGuardrails(r, config.GuardrailMCPPrefix, trust.ID), map[string]any{"protocol_version": mcpclient.ProtocolVersion, "result": map[string]any{
		"content":           []any{map[string]any{"type": "text", "text": text}},
		"structuredContent": structured,
		"isError":           failed,
	}})
}

// gatewayToolRequestID is the request ID of an admin route a tool runs: the
// call's own, with the documented suffix, cut so it stays within 128 bytes.
func gatewayToolRequestID(id string) string {
	const suffix = ".mcp-tool"
	if len(id)+len(suffix) > 128 {
		id = id[:128-len(suffix)]
	}
	return id + suffix
}

// gatewayToolOutcome is the fixed outcome a call is counted under.
func gatewayToolOutcome(result askToolResult) string {
	body, _ := result.body.(map[string]any)
	switch {
	case result.status < 400 && body["proposal_id"] != nil:
		return "proposed"
	case result.status < 400:
		return "ok"
	case result.status == 400:
		return "invalid_arguments"
	case result.status < 500:
		return "refused"
	}
	return "failed"
}

// gatewayToolBody is the result as the client gets it: secrets redacted
// as for m7 ai (redactAskValue), within max_result_bytes (its longest lists
// halved, and truncated_for_size set), as text and as the structured
// content of the same JSON.
func gatewayToolBody(body any, limit int) (string, map[string]any) {
	raw, _ := json.Marshal(body)
	var generic any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	_ = d.Decode(&generic)
	text := compactJSONWithin(redactAskValue("", generic), limit)
	structured := map[string]any{}
	d = json.NewDecoder(bytes.NewReader([]byte(text)))
	d.UseNumber()
	if d.Decode(&structured) != nil {
		var other any
		_ = json.Unmarshal([]byte(text), &other)
		structured = map[string]any{"result": other}
	}
	return text, structured
}

// admitGatewayToolCall counts one call in the tool set's calls_per_minute
// (management_mcp or artifacts) for the key, in the database's minute
// counters every replica shares, and answers 429 past it. It returns the
// status written, 0 when admitted.
func (s *Server) admitGatewayToolCall(w http.ResponseWriter, r *http.Request, k *config.Key, counter string, perMinute int) int {
	refusal := "Management tool calls exceed management_mcp.calls_per_minute"
	if counter == artifactsCallCounter {
		refusal = "Artifact tool calls exceed artifacts.calls_per_minute"
	}
	return s.admitKeyCalls(w, r, counter, k.ID, perMinute, refusal)
}

// admitKeyCalls counts one call of a key under counter, a policy ID with a
// colon (which an operator's policy ID cannot have, so it is never one of
// theirs), and answers 429 with refusal past perMinute.
func (s *Server) admitKeyCalls(w http.ResponseWriter, r *http.Request, counter, keyID string, perMinute int, refusal string) int {
	repository := s.quotaRepository()
	if repository == nil {
		s.fail(w, r, 503, "rate_limit_unavailable", "Rate limit storage unavailable", errNoStorage)
		return 503
	}
	ctx, cancel := s.admissionContext(r.Context())
	defer cancel()
	err := repository.AdmitRPM(ctx, []config.RatePolicy{{ID: counter, Subject: "key", SubjectID: keyID, RPM: perMinute}})
	var exceeded *store.RateLimitExceeded
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exceeded):
		w.Header().Set("Retry-After", strconv.Itoa(exceeded.RetryAfter))
		// gateway:problem-policy management_mcp.calls_per_minute or artifacts.calls_per_minute bounds the gateway tool calls of one key
		problem(w, 429, "rate_limit_exceeded", refusal+" ("+strconv.Itoa(perMinute)+" per minute) for this key")
		return 429
	}
	s.failAs(w, r, "rate_limit_admission_failed", 503, "rate_limit_unavailable", "Rate limit storage unavailable", err)
	return 503
}

// withoutLarge is the arguments with the named string member emptied, for
// the schema validator, which bounds arguments to 64 KiB: the tool bounds
// that member itself. Anything else, a member that is not a string
// included, is validated as it is.
func withoutLarge(args json.RawMessage, member string) json.RawMessage {
	if member == "" || len(args) <= 64<<10 {
		return args
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return args
	}
	if v := bytes.TrimSpace(fields[member]); len(v) == 0 || v[0] != '"' {
		return args
	}
	fields[member] = json.RawMessage(`""`)
	out, err := json.Marshal(fields)
	if err != nil {
		return args
	}
	return out
}
