package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/openapitools"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// API-operation tools generated from OpenAPI documents. A source
// is a console-managed server of kind openapi: importing a document makes a
// draft snapshot of generated tools; an administrator approves tools per
// team (side-effecting methods need an explicit acknowledgement), and only
// the approved snapshot's mapping runs, through the same execution routes,
// grants and egress guard as MCP servers. The gateway never fetches the
// document or a reference, never follows a redirect and never retries.

func (s *Server) mcpOpenAPIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/admin/mcp/openapi-sources", s.createOpenAPISource)
	mux.HandleFunc("PUT /api/admin/mcp/openapi-sources/{id}", s.updateOpenAPISource)
	mux.HandleFunc("GET /api/admin/mcp/openapi-sources/{id}/snapshots/{snapshot}", s.openAPISnapshot)
}

func (s *Server) openAPIReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	session, ok := s.mcpManagedReady(w, r, write)
	if !ok {
		return session, false
	}
	if !s.current(r).Features["mcp_openapi_tools"] {
		problem(w, 404, "feature_disabled", "OpenAPI tools are disabled")
		return session, false
	}
	return session, true
}

type openAPIInput struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	BaseURL        string `json:"base_url"`
	Auth           string `json:"auth"`
	SecurityScheme string `json:"security_scheme"`
	Spec           string `json:"spec"`
	Version        *int64 `json:"version"`
}

// generateOpenAPI validates the source settings and turns the document into
// a spec row and snapshot tools; it writes the problem on refusal.
func (s *Server) generateOpenAPI(w http.ResponseWriter, r *http.Request, in openAPIInput) (store.MCPOpenAPISpec, []store.MCPSnapshotTool, openapitools.Result, bool) {
	limits := s.base.MCPExecution.OpenAPI.Effective()
	if !s.validManaged(w, in.ID, in.Name, in.BaseURL, "none") {
		return store.MCPOpenAPISpec{}, nil, openapitools.Result{}, false
	}
	switch {
	case in.Auth == "none" && in.SecurityScheme == "":
	case in.Auth == "team_credential" && in.SecurityScheme != "" && len(in.SecurityScheme) <= 128:
		if !s.current(r).Features["mcp_team_credentials"] {
			problem(w, 400, "invalid_openapi_source", "team_credential requires mcp_team_credentials")
			return store.MCPOpenAPISpec{}, nil, openapitools.Result{}, false
		}
	default:
		problem(w, 400, "invalid_openapi_source", "auth must be none without a security_scheme, or team_credential with one")
		return store.MCPOpenAPISpec{}, nil, openapitools.Result{}, false
	}
	res, err := openapitools.Generate([]byte(in.Spec), openapitools.Options{MaxBytes: limits.MaxSpecBytes, MaxOperations: limits.MaxOperations, SecurityScheme: in.SecurityScheme})
	if err != nil {
		// gateway:problem-client the generator error is a fixed class plus bounded document facts, never document text
		problem(w, 422, "unsupported_openapi_document", err.Error())
		return store.MCPOpenAPISpec{}, nil, openapitools.Result{}, false
	}
	listed := false
	for _, server := range res.Servers {
		listed = listed || strings.TrimRight(server, "/") == strings.TrimRight(in.BaseURL, "/")
	}
	if !listed {
		res.Diagnostics = append(res.Diagnostics, "base_url is not one of the document's servers; the administrator's base_url is used")
	}
	tools := make([]store.MCPSnapshotTool, 0, len(res.Operations))
	for _, op := range res.Operations {
		desc := op.Description
		if desc == "" {
			desc = op.Method + " " + op.Path
		}
		tool := store.MCPSnapshotTool{Name: op.Tool, Description: desc, SchemaSHA256: op.Hash(openapitools.Binding(in.BaseURL, res.SecurityHeader, res.SecurityPrefix)), Unsupported: len(op.Unsupported) > 0}
		if s.current(r).Features["mcp_tool_scan"] {
			// A generated tool's description is text of the imported
			// document, reviewed like a server's own.
			tool.Findings = mcpToolFindings(op.Tool, desc)
		}
		tools = append(tools, tool)
	}
	ops, _ := json.Marshal(res.Operations)
	diags, _ := json.Marshal(res.Diagnostics)
	spec := store.MCPOpenAPISpec{SpecSHA256: res.SpecSHA256, OpenAPIVersion: res.OpenAPIVersion, Title: res.Title, SpecVersion: res.Version, BaseURL: in.BaseURL, SecurityScheme: in.SecurityScheme, SecurityHeader: res.SecurityHeader, SecurityPrefix: res.SecurityPrefix, Operations: ops, Diagnostics: diags}
	return spec, tools, res, true
}

func (s *Server) decodeOpenAPIInput(w http.ResponseWriter, r *http.Request, in *openAPIInput) bool {
	// JSON escaping can double a document; the generator bounds the bytes.
	r.Body = http.MaxBytesReader(w, r.Body, int64(2*s.base.MCPExecution.OpenAPI.Effective().MaxSpecBytes+64<<10))
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(in) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return false
	}
	in.Name = strings.TrimSpace(in.Name)
	return true
}

func (s *Server) createOpenAPISource(w http.ResponseWriter, r *http.Request) {
	session, ok := s.openAPIReady(w, r, true)
	if !ok {
		return
	}
	var in openAPIInput
	if !s.decodeOpenAPIInput(w, r, &in) {
		return
	}
	spec, tools, res, ok := s.generateOpenAPI(w, r, in)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	m, snapshotID, err := s.store.CreateMCPOpenAPISource(ctx, store.MCPManagedServer{ID: in.ID, Name: in.Name, Auth: in.Auth, SubmittedBy: corekit.ConsoleActor(session)}, spec, tools, requestIDOf(r))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, map[string]any{"server": m, "snapshot_id": snapshotID, "operations": res.Operations, "diagnostics": res.Diagnostics, "document_servers": res.Servers})
}

func (s *Server) updateOpenAPISource(w http.ResponseWriter, r *http.Request) {
	session, ok := s.openAPIReady(w, r, true)
	if !ok {
		return
	}
	var in openAPIInput
	if !s.decodeOpenAPIInput(w, r, &in) {
		return
	}
	if in.ID != "" && in.ID != r.PathValue("id") {
		problem(w, 400, "invalid_openapi_source", "The body ID must match the path")
		return
	}
	in.ID = r.PathValue("id")
	if in.Version == nil {
		problem(w, 400, "invalid_openapi_source", "version is required")
		return
	}
	spec, tools, res, ok := s.generateOpenAPI(w, r, in)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	m, snapshotID, err := s.store.UpdateMCPOpenAPISource(ctx, in.ID, in.Name, in.Auth, *in.Version, spec, tools, corekit.ConsoleActor(session), requestIDOf(r))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"server": m, "snapshot_id": snapshotID, "operations": res.Operations, "diagnostics": res.Diagnostics, "document_servers": res.Servers})
}

// openAPISnapshot shows a reviewer the exact mapping of one snapshot.
func (s *Server) openAPISnapshot(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.openAPIReady(w, r, false); !ok {
		return
	}
	var snapshot int64
	if _, err := fmt.Sscan(r.PathValue("snapshot"), &snapshot); err != nil || snapshot <= 0 {
		problem(w, 400, "invalid_request", "snapshot must be a positive integer")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	spec, err := s.store.GetMCPOpenAPISpec(ctx, r.PathValue("id"), snapshot)
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, spec)
}

// openAPIOperations reads the approved mapping a trust runs.
func (s *Server) openAPIOperations(ctx context.Context, trust *config.MCPExecutionServer) (store.MCPOpenAPISpec, []openapitools.Operation, error) {
	spec, err := s.store.GetMCPOpenAPISpec(ctx, trust.ID, trust.Snapshot)
	if err != nil {
		return spec, nil, err
	}
	var ops []openapitools.Operation
	if err = json.Unmarshal(spec.Operations, &ops); err != nil {
		return spec, nil, err
	}
	return spec, ops, nil
}

// openAPIApprovalChecked refuses approving a side-effecting generated tool
// without the explicit acknowledgement, and anything outside the snapshot.
func (s *Server) openAPIApprovalChecked(w http.ResponseWriter, r *http.Request, id string, snapshot int64, tools []store.MCPToolApproval, acknowledged bool) bool {
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	spec, err := s.store.GetMCPOpenAPISpec(ctx, id, snapshot)
	if err != nil {
		s.managedProblem(w, r, err)
		return false
	}
	var ops []openapitools.Operation
	if json.Unmarshal(spec.Operations, &ops) != nil {
		s.fail(w, r, 503, "storage_unavailable", "OpenAPI mapping unreadable", errors.New("invalid stored operations"))
		return false
	}
	for _, t := range tools {
		for _, op := range ops {
			if op.Tool == t.Name && !op.ReadOnly && !acknowledged {
				problem(w, 400, "side_effects_unacknowledged", "Approving "+op.Method+" "+op.Tool+" needs acknowledge_side_effects: true")
				return false
			}
		}
	}
	return true
}

type openAPITool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations map[string]any  `json:"annotations"`
}

// openAPIExecute lists or calls the approved generated tools of trust after
// mcpExecute admitted the key, the server and (for a call) the tool grant;
// charge is the call's budget reservation, which mcpExecute settles.
func (s *Server) openAPIExecute(w http.ResponseWriter, r *http.Request, k *config.Key, trust *config.MCPExecutionServer, call bool, name string, args json.RawMessage, charge *callCharge) {
	ctx := r.Context()
	started := time.Now()
	status := http.StatusBadGateway
	span := telemetry.FromContext(ctx).Child()
	defer func() {
		s.log.InfoContext(ctx, "mcp_operation", "request_id", requestIDOf(r), "trace_id", span.TraceID, "server_id", trust.ID, "kind", "openapi", "tool", name, "key_id", k.ID, "team_id", k.Team, "http_status", status)
		recorded := telemetry.Span{Context: span, Name: "MCP operation", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: requestIDOf(r), Provider: trust.ID}
		if name != "" && telemetry.SafeGenAIIdentifier(name) {
			recorded.Name = "execute_tool " + name
			recorded.GenAI = &telemetry.GenAI{Operation: "execute_tool", ToolName: name, ToolType: "extension", ProviderID: trust.ID, ErrorType: genAIErrorType(ctx, status, nil)}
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
	spec, ops, err := s.openAPIOperations(ctx, trust)
	if err != nil {
		status = 503
		s.fail(w, r, status, "storage_unavailable", "OpenAPI mapping unavailable", err)
		return
	}
	permitted := []openapitools.Operation{}
	binding := openapitools.Binding(spec.BaseURL, spec.SecurityHeader, spec.SecurityPrefix)
	for _, op := range ops {
		if len(op.Unsupported) > 0 || trust.ApprovedSchemas[op.Tool] != op.Hash(binding) {
			continue
		}
		if !s.current(r).GroupToolAllowed(k.GroupRefs, s.mcpRegistryScopes(r, trust.ID), trust.ID, op.Tool) {
			continue
		}
		for _, grant := range trust.Tools {
			if grant.Name == op.Tool && mcpToolAllowed(grant, k) {
				permitted = append(permitted, op)
				break
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if !call {
		out := make([]openAPITool, 0, len(permitted))
		for _, op := range permitted {
			out = append(out, openAPITool{Name: op.Tool, Description: op.Description, InputSchema: op.InputSchema, Annotations: map[string]any{"readOnlyHint": op.ReadOnly, "destructiveHint": op.Method == "DELETE", "idempotentHint": op.Method != "POST" && op.Method != "PATCH", "openWorldHint": true, "method": op.Method, "path": op.Path}})
		}
		status = 200
		_ = json.NewEncoder(w).Encode(map[string]any{"protocol_version": mcpclient.ProtocolVersion, "data": out})
		return
	}
	var op *openapitools.Operation
	for i := range permitted {
		if permitted[i].Tool == name {
			op = &permitted[i]
		}
	}
	if op == nil {
		status = 404
		// gateway:problem-client the adjacent assignment bounds this validation status to 404
		problem(w, status, "not_found", "MCP tool unavailable")
		return
	}
	schema, err := mcpclient.CompileSchema(ctx, op.InputSchema)
	if err == nil {
		err = schema.Validate(ctx, args)
	}
	var values map[string]any
	if err == nil {
		d := json.NewDecoder(bytes.NewReader(args))
		d.UseNumber()
		err = d.Decode(&values)
	}
	if err != nil {
		status = 400
		// gateway:problem-client the adjacent assignment bounds this validation status to 400
		problem(w, status, "invalid_arguments", "Arguments do not match the generated tool schema")
		return
	}
	req, err := openAPIRequest(ctx, spec.BaseURL, *op, values)
	if err != nil {
		status = 400
		// gateway:problem-client the adjacent assignment bounds this validation status to 400
		problem(w, status, "invalid_arguments", "Arguments cannot be placed in the request path")
		return
	}
	if op.Credential {
		credential, source, credErr := s.mcpCredentialWithSource(ctx, r, trust, k.Team)
		if credErr != nil || credential == "" {
			status = 409
			// gateway:problem-client a missing team credential is an operator setup step, nothing was sent
			problem(w, status, "mcp_credential_required", "No credential is configured for this team on this API source; nothing was sent")
			return
		}
		req.Header.Set(spec.SecurityHeader, spec.SecurityPrefix+credential)
		mcpAuditFrom(ctx).setCredential(source)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "m7gtw-openapi-tools")
	req.Header.Set("X-Request-Id", requestIDOf(r))
	req.Header.Set("traceparent", span.Traceparent())
	limits := s.base.MCPExecution.OpenAPI.Effective()
	client, err := mcpclient.NewHTTPClient(spec.BaseURL, s.managedPolicy(spec.BaseURL))
	if err != nil {
		status = 503
		s.fail(w, r, status, "mcp_trust_unavailable", "API source is outside the egress policy", err)
		return
	}
	client.Timeout = time.Duration(limits.RequestTimeoutSeconds) * time.Second
	defer client.CloseIdleConnections()
	// The call is recorded as sent before the request leaves.
	if err = mcpAuditFrom(ctx).dispatch(ctx, op.Hash(binding)); err != nil {
		status = 503
		s.fail(w, r, status, "mcp_audit_unavailable", "The MCP execution record could not be written; nothing was sent", err)
		return
	}
	charge.send()
	resp, err := client.Do(req)
	if err != nil {
		status = s.mcpUpstreamProblem(w, r, mcpTransportClass(ctx, err), "API call failed; it was not retried")
		return
	}
	defer resp.Body.Close()
	// An HTTP API's status is its answer to the call: a body cut short or
	// over the bound the gateway relays does not undo what it did.
	charge.answer(resp.StatusCode, true)
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limits.MaxResponseBytes)+1))
	if err != nil {
		status = s.mcpUpstreamProblem(w, r, mcpTransportClass(ctx, err), "API response could not be read; the call was not retried")
		return
	}
	if len(body) > limits.MaxResponseBytes {
		status = 502
		s.failAs(w, r, "mcp_upstream_failed", status, "mcp_openapi_response_too_large", "The API response exceeded max_response_bytes; the call was not retried", errors.New("response above the configured bound"))
		return
	}
	text := string(body)
	if !utf8.Valid(body) {
		text = fmt.Sprintf("Binary response of %d bytes omitted", len(body))
	}
	structured := map[string]any{"http_status": resp.StatusCode}
	var parsed any
	if json.Valid(body) && json.Unmarshal(body, &parsed) == nil {
		structured["body"] = parsed
	}
	mcpAuditFrom(ctx).setToolError(resp.StatusCode < 200 || resp.StatusCode > 299)
	// The server's output guardrails read the answer (guardrail_agents.go).
	status = s.mcpWriteAnswer(w, r, s.targetAnswerGuardrails(r, config.GuardrailMCPPrefix, trust.ID), map[string]any{"protocol_version": mcpclient.ProtocolVersion, "result": map[string]any{
		"content":           []any{map[string]any{"type": "text", "text": text}},
		"isError":           resp.StatusCode < 200 || resp.StatusCode > 299,
		"structuredContent": structured,
	}})
}

// mcpTransportClass maps a transport failure onto the MCP error classes so
// the problem names what an operator can fix.
func mcpTransportClass(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "Client.Timeout"):
		return fmt.Errorf("%w: %v", mcpclient.ErrTimeout, err)
	case errors.Is(err, mcpclient.ErrTrust):
		return err
	}
	return fmt.Errorf("%w: %v", mcpclient.ErrUnreachable, err)
}

// openAPIRequest places validated arguments into the mapped request. Path
// values are escaped segment by segment and dot segments are refused, so an
// argument can never leave the mapped path or the base URL's origin.
func openAPIRequest(ctx context.Context, base string, op openapitools.Operation, values map[string]any) (*http.Request, error) {
	baseURL, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	path := op.Path
	query := url.Values{}
	scalar := func(v any) (string, bool) {
		switch x := v.(type) {
		case string:
			return x, true
		case json.Number:
			return x.String(), true
		case bool:
			if x {
				return "true", true
			}
			return "false", true
		}
		return "", false
	}
	for _, p := range op.Params {
		v, ok := values[p.Name]
		if !ok || v == nil {
			if p.Required {
				return nil, errors.New("missing required parameter")
			}
			continue
		}
		if p.In == "path" {
			// A path value fills one segment: no separator of any kind, so
			// even an upstream that decodes %2F cannot be steered elsewhere.
			s, ok := scalar(v)
			if !ok || s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/\\") {
				return nil, errors.New("invalid path value")
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(s))
			continue
		}
		if p.Array {
			items, _ := v.([]any)
			for _, item := range items {
				s, ok := scalar(item)
				if !ok {
					return nil, errors.New("invalid query value")
				}
				query.Add(p.Name, s)
			}
			continue
		}
		s, ok := scalar(v)
		if !ok {
			return nil, errors.New("invalid query value")
		}
		query.Set(p.Name, s)
	}
	target := *baseURL
	target.RawPath = strings.TrimRight(baseURL.EscapedPath(), "/") + path
	unescaped, err := url.PathUnescape(target.RawPath)
	if err != nil {
		return nil, err
	}
	target.Path = unescaped
	target.RawQuery = query.Encode()
	var body io.Reader
	if op.Body {
		if raw, ok := values["body"]; ok {
			encoded, err := json.Marshal(raw)
			if err != nil {
				return nil, err
			}
			body = bytes.NewReader(encoded)
		}
	}
	req, err := http.NewRequestWithContext(ctx, op.Method, target.String(), body)
	if err != nil {
		return nil, err
	}
	if req.URL.Scheme != baseURL.Scheme || req.URL.Host != baseURL.Host || req.URL.EscapedPath() != target.RawPath {
		return nil, errors.New("request left the base origin or the mapped path")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}
