package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// mcpArgumentDenied is the refusal of a call whose arguments fall outside
// the conditions of its tool grant: an authorization refusal, apart from a
// schema error (invalid_arguments) and from a guardrail block.
const mcpArgumentDenied = "mcp_argument_denied"

func mcpToolAllowed(grant config.MCPToolGrant, key *config.Key) bool {
	// Each configured axis is required (AND); lists within an axis are alternatives (OR).
	return (len(grant.AllowedTeamIDs)+len(grant.AllowedKeyIDs) > 0) && (len(grant.AllowedTeamIDs) == 0 || slices.Contains(grant.AllowedTeamIDs, key.Team)) && (len(grant.AllowedKeyIDs) == 0 || slices.Contains(grant.AllowedKeyIDs, key.ID))
}
func (s *Server) mcpExecutionAccess(w http.ResponseWriter, r *http.Request) (*config.Key, *config.MCPExecutionServer) {
	c := s.current(r)
	if !c.Features["mcp_execution"] || !c.Features["mcp_registry"] {
		problem(w, 404, "feature_disabled", "MCP execution is disabled")
		return nil, nil
	}
	if !s.sameOrigin(r) {
		problem(w, 403, "origin_forbidden", "Cross-origin MCP execution is forbidden")
		return nil, nil
	}
	k := s.callerFor(w, r, "mcp:execute")
	if k == nil {
		return nil, nil
	}
	if !s.requireEntitlement(w, r, k, "mcp_execution") {
		return nil, nil
	}
	if !hasScope(k, "mcp:read") {
		problem(w, 403, "scope_forbidden", "MCP discovery and execution scopes are required")
		return nil, nil
	}
	id := r.PathValue("id")
	for _, registry := range c.MCP {
		if registry.ID != id || registry.Disabled || registry.Transport != "streamable_http" {
			continue
		}
		for _, scope := range registry.Scopes {
			if !mcpScopeAllowed(c, k, registry.ID, scope) {
				problem(w, 404, "not_found", "MCP server unavailable")
				return nil, nil
			}
		}
		// Trust is taken from immutable boot config, not the mutable registry snapshot.
		for i := range s.base.MCPExecution.Servers {
			trusted := &s.base.MCPExecution.Servers[i]
			if trusted.ID == id && trusted.EndpointURL == registry.URL {
				for _, grant := range trusted.Tools {
					if mcpToolAllowed(grant, k) {
						return k, trusted
					}
				}
			}
		}
	}
	// A console-approved server is trusted only when no boot entry claims the
	// ID; its grants are the approvals of the reviewed snapshot.
	if trusted := s.activeManagedTrust(r.Context(), r, id); trusted != nil {
		for _, grant := range trusted.Tools {
			if mcpToolAllowed(grant, k) {
				return k, trusted
			}
		}
	}
	problem(w, 404, "not_found", "MCP server unavailable")
	return nil, nil
}
func (s *Server) mcpTools(w http.ResponseWriter, r *http.Request)    { s.mcpExecute(w, r, false) }
func (s *Server) mcpCallTool(w http.ResponseWriter, r *http.Request) { s.mcpExecute(w, r, true) }
func (s *Server) mcpExecute(w http.ResponseWriter, r *http.Request, call bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	controller := http.NewResponseController(w)
	bodyComplete := r.Body == nil || r.Body == http.NoBody
	closeInput := func() {
		r.Close = true
		w.Header().Set("Connection", "close")
		// Also stop net/http from draining a rejected or partial body forever.
		_ = controller.SetReadDeadline(time.Now())
	}
	defer func() {
		if !bodyComplete {
			closeInput()
		}
	}()
	k, trust := s.mcpExecutionAccess(w, r)
	if k == nil {
		if !bodyComplete {
			closeInput()
		}
		return
	}
	// Admission covers body decoding as well as initialize/list/call. A byte
	// limit alone does not bound the number or duration of slow body readers.
	// A burst waits briefly for a slot instead of failing at once:
	// ten parallel agent calls used to turn six into 503s.
	// timeout-policy:local waits for one of the process's MCP operation slots, with no I/O
	admit := time.NewTimer(mcpAdmissionWait)
	defer admit.Stop()
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	case <-admit.C:
		if !bodyComplete {
			closeInput()
		}
		// gateway:problem-policy bounded MCP admission intentionally refuses concurrent work
		problem(w, 503, "mcp_busy", "MCP operation capacity is exhausted")
		return
	case <-r.Context().Done():
		return
	}
	// timeout-policy:outbound bounds the whole MCP operation: the body read and the upstream MCP server's initialize, listing or call
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	name := ""
	args := json.RawMessage(`{}`)
	// conditions are the argument conditions of the grant that allows
	// this call (mcp_argument_conditions).
	var conditions []config.MCPArgumentCondition
	if call {
		deadline, _ := ctx.Deadline()
		if err := controller.SetReadDeadline(deadline); err != nil {
			closeInput()
			s.fail(w, r, 503, "mcp_transport_unavailable", "MCP request transport cannot enforce a read deadline", err)
			return
		}
		defer func() {
			if bodyComplete {
				_ = controller.SetReadDeadline(time.Time{})
			}
		}()
		var body struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 70<<10)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		var extra any
		if decoder.Decode(&body) != nil || decoder.Decode(&extra) != io.EOF || !config.ValidMCPToolName(body.Name) {
			closeInput()
			problem(w, 400, "invalid_request", "Expected a tool name and JSON object arguments")
			return
		}
		bodyComplete = true
		name = body.Name
		if len(body.Arguments) > 0 {
			args = body.Arguments
		}
		allowed := false
		for _, grant := range trust.Tools {
			if grant.Name == name && mcpToolAllowed(grant, k) {
				allowed = true
				conditions = grant.Arguments
			}
		}
		allowed = allowed && s.current(r).GroupToolAllowed(k.GroupRefs, s.mcpRegistryScopes(r, trust.ID), trust.ID, name)
		if !allowed {
			problem(w, 404, "not_found", "MCP tool unavailable")
			return
		}
	}
	// An authorized tool call or listing is a request log row like any
	// other operation, so its request ID opens its journey and
	// trace. It calls no model provider: no provider (an MCP server ID is
	// not a provider ID and must not merge into provider rollups), zero
	// model tokens (measured: none are used) and no valuation row.
	if u := usageFor(r); u != nil {
		zero := int64(0)
		u.operation, u.inputTokens, u.outputTokens = mcpOperation(call), &zero, &zero
	}
	// A tool call is priced under a budget; a listing is discovery and
	// stays free, through every entry point (REST, ingress, composition,
	// code mode), which all run here.
	var charge *callCharge
	if call {
		var ok bool
		if charge, ok = s.reserveCall(w, r, func() quotaCall { return toolQuotaCall(trust, name) }); !ok {
			return
		}
		defer s.settleCall(r, charge)
	}
	// The record is written before anything is sent.
	argsBytes := 0
	if call {
		argsBytes = len(args)
	}
	audited := &mcpAuditWriter{ResponseWriter: w}
	r, record, proceed := s.beginMCPAudit(audited, r, k, trust, call, name, argsBytes)
	if !proceed {
		return
	}
	w = audited
	ctx = r.Context()
	defer record.finish(ctx, audited)
	// The server's input guardrails read the arguments before anything is
	// sent; a mask rewrites what the server gets (guardrail_agents.go). The
	// Mcp-Param-* headers are checked against what the client sent.
	clientArgs := args
	if call {
		var ok bool
		if args, ok = s.mcpGuardArguments(w, r, trust.ID, args); !ok {
			return
		}
		// The grant's argument conditions read what the server would get,
		// after any mask, and before anything is sent. They are part of
		// the grant, so they hold whatever the flag says now: turning
		// mcp_argument_conditions off stops new conditions, never lifts
		// one. The refusal names the argument (the operator's own word),
		// never the value, and is the record's outcome in the audit trail.
		if denied := config.MCPArgumentsAllowed(conditions, args); denied != "" {
			// gateway:problem-client the argument name is the operator's own configured word, bounded and without control characters; the value is never echoed
			problem(w, 403, mcpArgumentDenied, "The grant for this tool does not allow the value sent for the argument "+strconv.Quote(denied))
			return
		}
	}
	if trust.Kind == "openapi" {
		s.openAPIExecute(w, r, k, trust, call, name, args, charge)
		return
	}
	var credential string
	if trust.Auth == config.MCPAuthTokenExchange {
		var ok bool
		if credential, ok = s.mcpExchangedCredential(ctx, w, r, trust, k); !ok {
			return
		}
	} else if trust.Auth == config.MCPAuthPerUserOAuth {
		var ok bool
		// A reused grant overrides the class.
		record.setCredential("user_oauth")
		if credential, ok = s.mcpUserCredential(ctx, w, r, trust, k); !ok {
			return
		}
	} else if trust.Auth == config.MCPAuthClientCredentials {
		var ok bool
		record.setCredential("boot")
		if credential, ok = s.mcpClientCredential(ctx, w, r, trust); !ok {
			return
		}
	} else if trust.Auth == config.MCPAuthAWSSigV4 {
		// The request is signed below; no bearer is sent.
		record.setCredential("boot")
		if !s.current(r).Features["mcp_aws_sigv4"] {
			// gateway:problem-policy SigV4 execution is disabled by the operator
			problem(w, 503, "mcp_aws_sigv4_disabled", "This MCP server authenticates with AWS SigV4, which is disabled")
			return
		}
	} else if trust.Auth == config.MCPAuthPerUserStatic {
		var ok bool
		record.setCredential("user_static")
		if credential, ok = s.mcpUserStaticCredential(ctx, w, r, trust, k, true); !ok {
			return
		}
	} else {
		var credErr error
		var source string
		// A user's own credential, where the server allows it, comes
		// before the team and boot credentials.
		found := false
		if trust.AllowUserCredential && s.current(r).Features["mcp_user_static_credentials"] {
			var ok bool
			if credential, ok = s.mcpUserStaticCredential(ctx, w, r, trust, k, false); !ok {
				return
			}
			if found = credential != ""; found {
				record.setCredential("user_static")
			}
		}
		if !found {
			if credential, source, credErr = s.mcpCredentialWithSource(ctx, r, trust, k.Team); credErr != nil {
				s.fail(w, r, 503, "mcp_credentials_unavailable", "MCP upstream credential is unavailable", credErr)
				return
			}
			record.setCredential(source)
		}
	}
	policy := s.base.MCPExecution
	network := mcpclient.NetworkPolicy{AllowedOrigins: policy.AllowedOrigins, AllowedPrivateCIDRs: policy.AllowedPrivateCIDRs, AllowLoopbackHTTP: policy.AllowLoopbackHTTP}
	if trust.Managed {
		network = s.managedPolicy(trust.EndpointURL)
	}
	client, e := mcpclient.NewHTTPClient(trust.EndpointURL, network)
	if e == nil && trust.Auth == config.MCPAuthAWSSigV4 {
		e = s.mcpSigV4Client(s.current(r).Features, client, trust)
	}
	if e != nil {
		s.fail(w, r, 503, "mcp_trust_unavailable", "MCP boot trust is unavailable", e)
		return
	}
	span := telemetry.FromContext(r.Context()).Child()
	headers := make(http.Header)
	headers.Set("X-Request-Id", requestIDOf(r))
	headers.Set("traceparent", span.Traceparent())
	session := mcpclient.New(trust.EndpointURL, credential, client, headers)
	session.SetMode(s.mcpUpstreamMode(r, trust))
	defer session.Close(ctx)
	started := time.Now()
	status := http.StatusBadGateway
	defer func() {
		s.log.InfoContext(r.Context(), "mcp_operation", "request_id", requestIDOf(r), "trace_id", span.TraceID, "server_id", trust.ID, "tool", name, "key_id", k.ID, "team_id", k.Team, "http_status", status)
		// execute_tool of the GenAI conventions: the configured
		// tool grant name, never its arguments or result.
		// A listing names no tool and keeps its generic span.
		recorded := telemetry.Span{Context: span, Name: "MCP operation", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: requestIDOf(r), Provider: trust.ID}
		if name != "" && telemetry.SafeGenAIIdentifier(name) {
			recorded.Name = "execute_tool " + name
			recorded.GenAI = &telemetry.GenAI{Operation: "execute_tool", ToolName: name, ToolType: "extension", ProviderID: trust.ID, ErrorType: genAIErrorType(r.Context(), status, nil)}
			if u := usageFor(r); u != nil {
				recorded.GenAI.ConversationID = u.sessionID
			}
		}
		s.tracer.Record(recorded)
		// The span store keeps the tool under the exported span id; only a
		// configured, safe tool name is recorded.
		if recorded.GenAI != nil {
			spanTool(r, span, started, status, trust.ID, name)
		} else {
			spanTool(r, span, started, status, trust.ID, "")
		}
		if recorded.GenAI != nil {
			s.noteToolStep(r, k, trust.ID, name, status, started)
		}
	}()
	if e = session.Initialize(ctx); e != nil {
		if errors.Is(e, mcpclient.ErrUnauthorized) && trust.Auth == config.MCPAuthClientCredentials {
			// The server refused a token it had accepted: mint anew next time.
			s.forgetMCPClientToken(trust, credential)
		}
		status = s.mcpUpstreamProblem(w, r, e, "MCP initialization failed for the supported protocol profile")
		return
	}
	s.noteMCPNegotiation(r, trust.ID, session)
	record.setUpstreamProtocol(session.Negotiated())
	tools, e := session.Tools(ctx)
	if e != nil {
		status = s.mcpUpstreamProblem(w, r, e, "MCP tool discovery failed for the supported profile")
		return
	}
	registryScopes := s.mcpRegistryScopes(r, trust.ID)
	var quarantined map[string]bool
	if trust.Managed {
		quarantined, _ = s.quarantine(ctx, trust, tools, session.Unsupported())
	}
	permitted := make([]mcpclient.Tool, 0)
	for _, tool := range tools {
		if trust.Managed && (quarantined[tool.Name] || trust.ApprovedSchemas[tool.Name] != schemaHash(tool.InputSchema)) {
			continue
		}
		if !s.current(r).GroupToolAllowed(k.GroupRefs, registryScopes, trust.ID, tool.Name) {
			continue
		}
		for _, grant := range trust.Tools {
			if tool.Name == grant.Name && mcpToolAllowed(grant, k) {
				permitted = append(permitted, tool)
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if !call {
		status = 200
		_ = json.NewEncoder(w).Encode(map[string]any{"protocol_version": mcpclient.ProtocolVersion, "upstream_protocol_version": session.Negotiated(), "data": permitted})
		return
	}
	for _, tool := range permitted {
		if tool.Name == name {
			// Arguments are checked before the call is recorded as sent.
			if e := tool.ValidateArguments(ctx, args); e != nil {
				status = 400
				// gateway:problem-client the adjacent assignment bounds this validation status to 400 409 or 404
				problem(w, status, "invalid_arguments", "Arguments do not match the supported tool schema")
				return
			}
			// A stateless ingress call must mirror the tool's x-mcp-header
			// parameters exactly (2026-07-28); nothing is sent otherwise.
			if e := mcpCheckParamHeaders(ctx, tool, clientArgs); e != nil {
				status = 400
				// gateway:problem-client the adjacent assignment bounds this validation status to 400 409 or 404
				problem(w, status, "mcp_header_mismatch", "Mcp-Param headers do not match the tool arguments")
				return
			}
			if e := record.dispatch(ctx, schemaHash(tool.InputSchema)); e != nil {
				status = 503
				s.fail(w, r, status, "mcp_audit_unavailable", "The MCP execution record could not be written; nothing was sent", e)
				return
			}
			rails := s.targetAnswerGuardrails(r, config.GuardrailMCPPrefix, trust.ID)
			callCtx := ctx
			if slices.ContainsFunc(rails, func(g config.Guardrail) bool { return !g.Monitor() }) {
				// A progress message arrives before the answer it describes
				// and cannot be held for the output guardrails: it is
				// dropped, and the progress itself still flows.
				callCtx = mcpclient.WithoutProgressMessages(ctx)
			}
			charge.send()
			result, e := session.Call(callCtx, tool, args)
			mcpCallAnswer(charge, e)
			if e != nil {
				if errors.Is(e, mcpclient.ErrArguments) || errors.Is(e, mcpclient.ErrSchema) {
					status = 400
					// gateway:problem-client the adjacent assignment bounds this validation status to 400 409 or 404
					problem(w, status, "invalid_arguments", "Arguments do not match the supported tool schema")
				} else {
					status = s.mcpUpstreamProblem(w, r, e, "MCP tool call failed; it was not retried")
				}
				return
			}
			if isError, ok := mcpToolErrorOf(result); ok {
				record.setToolError(isError)
			}
			status = s.mcpWriteAnswer(w, r, rails, map[string]any{"protocol_version": mcpclient.ProtocolVersion, "upstream_protocol_version": session.Negotiated(), "result": result})
			return
		}
	}
	if quarantined[name] {
		status = 409
		// gateway:problem-client the adjacent assignment bounds this validation status to 400 409 or 404
		problem(w, status, "mcp_tool_quarantined", "The tool schema changed since it was approved; an administrator must review it again")
		return
	}
	status = 404
	// gateway:problem-client the adjacent assignment bounds this validation status to 400 409 or 404
	problem(w, status, "not_found", "MCP tool unavailable in the supported schema profile")
}

// toolQuotaCall is the rate a tool call reserves against: the server's ID,
// the tool's name and the server's endpoint fingerprint.
func toolQuotaCall(trust *config.MCPExecutionServer, name string) quotaCall {
	return quotaCall{unit: config.QuotaUnitToolCall, providerID: trust.ID, model: name, variant: "mcp", connection: config.QuotaToolConnection(*trust)}
}

// mcpCallAnswer records what a tool call's outcome proves. A result,
// even one the tool marks as an error, is the server's answer to a call
// it ran. Arguments, schema and header checks fail before the call leaves;
// a refused credential is a refusal before work. Anything else (no
// answer, a timeout, a server error, an answer outside the protocol) is
// unknown.
func mcpCallAnswer(charge *callCharge, e error) {
	switch {
	case e == nil:
		charge.answer(http.StatusOK, true)
	case errors.Is(e, mcpclient.ErrArguments), errors.Is(e, mcpclient.ErrSchema), errors.Is(e, mcpclient.ErrTool), errors.Is(e, mcpclient.ErrHeaderMismatch):
		charge.unsent()
	case errors.Is(e, mcpclient.ErrUnauthorized):
		charge.answer(http.StatusUnauthorized, true)
	}
}

func (s *Server) mcpRegistryScopes(r *http.Request, id string) []string {
	for _, m := range s.current(r).MCP {
		if m.ID == id {
			return m.Scopes
		}
	}
	return nil
}

// mcpUpstreamMode is the protocol policy toward a server: 2025-11-25
// while mcp_protocol_2026_07_28 is off, else its boot override or the
// gateway's mcp_execution.protocol_version.
func (s *Server) mcpUpstreamMode(r *http.Request, trust *config.MCPExecutionServer) string {
	return s.base.MCPExecution.UpstreamProtocol(s.current(r).Features["mcp_protocol_2026_07_28"], trust)
}

// noteMCPNegotiation counts the negotiated revision and logs an auto
// fallback to 2025-11-25, so a downgrade is never silent.
func (s *Server) noteMCPNegotiation(r *http.Request, serverID string, session *mcpclient.Client) {
	s.metrics.MCPProtocol("upstream", session.Negotiated(), session.Fallback())
	if session.Fallback() != "" {
		s.log.WarnContext(r.Context(), "mcp_protocol_fallback", "request_id", requestIDOf(r), "server_id", serverID, "protocol_version", session.Negotiated(), "reason", session.Fallback())
	}
}

// mcpAdmissionWait bounds how long an MCP operation queues for a slot.
var mcpAdmissionWait = 3 * time.Second

// mcpUpstreamProblem names the failure an operator can fix: a
// refused credential, an unreachable server and a timeout used to share one
// generic 502. It returns the status written.
func (s *Server) mcpUpstreamProblem(w http.ResponseWriter, r *http.Request, err error, fallback string) int {
	// mcpclient errors are fixed classes, never tool arguments or results.
	status, code, detail := 502, "mcp_upstream_failed", fallback
	switch {
	case errors.Is(err, mcpclient.ErrTimeout):
		status, code, detail = 504, "mcp_upstream_timeout", "The MCP server did not answer in time; the call was not retried"
	case errors.Is(err, mcpclient.ErrUnauthorized):
		code, detail = "mcp_upstream_unauthorized", "The MCP server refused the gateway's credential"
	case errors.Is(err, mcpclient.ErrUnreachable):
		code, detail = "mcp_upstream_unreachable", "The MCP server is unreachable (connection refused or name not resolved)"
	case errors.Is(err, mcpclient.ErrVersion):
		code, detail = "mcp_upstream_protocol_version", "The MCP server does not support the protocol revision this gateway requires for it; nothing was downgraded"
	case errors.Is(err, mcpclient.ErrInputRequired):
		code, detail = "mcp_upstream_input_required", "The MCP server asked for client input (elicitation, sampling or roots), which this gateway does not provide"
	}
	s.failAs(w, r, "mcp_upstream_failed", status, code, detail, err)
	if stoppedByPanic(r.Context()) {
		return http.StatusServiceUnavailable
	}
	if clientCanceled(r.Context()) {
		return corekit.StatusClientClosedRequest
	}
	return status
}
