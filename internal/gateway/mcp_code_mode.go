package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/extensions"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// MCP code mode (mcp_code_mode). Instead of every tool definition
// in the model's context, a client gets three bounded operations: search
// (names and one-line descriptions of tools the key may run), schema (the
// input schema of one tool) and execute (a short JavaScript program that
// calls tools with loops and conditions inside the extension sandbox).
//
// Each step of a program goes through the same route as a direct call: the
// key is authenticated again, registry scopes, grants, access-group
// toolsets, schemas and quarantine are checked live, the server credential
// is resolved inside the gateway and the MCP execution trail records the
// call with the run ID as its session. The program never sees a credential,
// a key or a tool it may not run, and its whole run is bounded by steps,
// time, output and per-team concurrency, and cancelled with the request.

func (s *Server) mcpCodeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/mcp/code/search", s.codeModeSearch)
	mux.HandleFunc("POST /v1/mcp/code/schema", s.codeModeSchema)
	mux.HandleFunc("POST /v1/mcp/code/execute", s.codeModeExecute)
}

func (s *Server) jsEngine() (*extensions.JSEngine, error) {
	s.ext.jsOnce.Do(func() {
		m := s.base.Extensions.Effective().CodeMode
		s.ext.js, s.ext.jsErr = extensions.NewJSEngine(context.Background(), extensions.JSLimits{MemoryPages: m.MemoryPages, HeapBytes: m.HeapBytes, StackBytes: 512 << 10,
			Timeout: time.Duration(m.TimeoutMS) * time.Millisecond, MaxProgramBytes: m.MaxProgramBytes, MaxResultBytes: m.MaxResultBytes})
	})
	return s.ext.js, s.ext.jsErr
}

// codeModeAccess is the shared admission of the three operations.
func (s *Server) codeModeAccess(w http.ResponseWriter, r *http.Request) *config.Key {
	w.Header().Set("Cache-Control", "private, no-store")
	c := s.current(r)
	if !c.Features["mcp_code_mode"] || !c.Features["extension_javascript"] || !c.Features["extensions"] || !c.Features["mcp_execution"] || !c.Features["mcp_registry"] {
		problem(w, 404, "feature_disabled", "MCP code mode is disabled")
		return nil
	}
	if !s.sameOrigin(r) {
		problem(w, 403, "origin_forbidden", "Cross-origin MCP code mode is forbidden")
		return nil
	}
	k := s.callerFor(w, r, "mcp:execute")
	if k == nil {
		return nil
	}
	if !s.requireEntitlement(w, r, k, "mcp_execution") || !s.requireEntitlement(w, r, k, "mcp_code_mode") {
		return nil
	}
	if !hasScope(k, "mcp:read") {
		problem(w, 403, "scope_forbidden", "MCP discovery and execution scopes are required")
		return nil
	}
	return k
}

func decodeCodeBody(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return false
	}
	return true
}

// codeServerID is the identifier shape of registry and approved servers;
// anything else never reaches a route or the audit trail.
var codeServerID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// heavySlot takes one of the bounded MCP operation slots, as tool search
// does: each search reads every approval.
func (s *Server) heavySlot(w http.ResponseWriter, r *http.Request) (func(), bool) {
	admit := time.NewTimer(mcpAdmissionWait)
	defer admit.Stop()
	select {
	case s.heavyLimit <- struct{}{}:
		return func() { <-s.heavyLimit }, true
	case <-admit.C:
		// gateway:problem-policy bounded MCP admission intentionally refuses concurrent work
		problem(w, 503, "mcp_busy", "MCP operation capacity is exhausted")
	case <-r.Context().Done():
	}
	return nil, false
}

type codeTool struct {
	ServerID    string `json:"server_id"`
	Tool        string `json:"tool"`
	Description string `json:"description,omitempty"`
}

// searchTools ranks the tools k may run for query; nothing outside the
// grants enters the ranking or the count.
func (s *Server) searchTools(ctx context.Context, r *http.Request, k *config.Key, query string, limit int) ([]codeTool, int, error) {
	docs, err := s.authorizedMCPTools(ctx, r, k)
	if err != nil {
		return nil, 0, err
	}
	scores := lexicalScores(query, docs)
	order := make([]int, len(docs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return scores[order[a]] > scores[order[b]] })
	out := []codeTool{}
	for _, i := range order {
		if len(out) >= limit || strings.TrimSpace(query) != "" && scores[i] <= 0 {
			break
		}
		d := docs[i]
		desc := d.Description
		if len(desc) > 300 {
			cut := 300
			for cut > 0 && !utf8.RuneStart(desc[cut]) {
				cut--
			}
			desc = desc[:cut]
		}
		out = append(out, codeTool{ServerID: d.ServerID, Tool: d.Tool, Description: desc})
	}
	return out, len(docs), nil
}

func (s *Server) codeModeSearch(w http.ResponseWriter, r *http.Request) {
	k := s.codeModeAccess(w, r)
	if k == nil {
		return
	}
	var in struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if !decodeCodeBody(w, r, 8<<10, &in) {
		return
	}
	max := s.base.Extensions.Effective().CodeMode.SearchLimit
	if in.Limit == 0 {
		in.Limit = max
	}
	if in.Limit < 1 || in.Limit > max || utf8.RuneCountInString(in.Query) > 512 || strings.ContainsRune(in.Query, 0) {
		problem(w, 400, "invalid_request", "query is at most 512 characters and limit 1 to code_mode.search_limit")
		return
	}
	release, ok := s.heavySlot(w, r)
	if !ok {
		return
	}
	defer release()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	tools, total, err := s.searchTools(ctx, r, k, in.Query, in.Limit)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP approvals are unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"data": tools, "authorized_tools": total})
}

// codeInner runs the REST tool route for one step of a run, with the run ID
// as the audited session.
func (s *Server) codeInner(ctx context.Context, r *http.Request, runID, serverID string, call bool, body []byte) *mcpCapture {
	ctx = context.WithValue(ctx, mcpSurfaceKey{}, mcpSurface{Surface: "code_mode", SessionID: runID})
	inner := r.Clone(ctx)
	inner.Header = r.Header.Clone()
	for _, h := range []string{"Content-Length", "Accept", "Idempotency-Key"} {
		inner.Header.Del(h)
	}
	inner.Header.Set("Content-Type", "application/json")
	if call {
		inner.Method = http.MethodPost
		inner.URL.Path = "/v1/mcp/servers/" + serverID + "/tools/call"
		inner.Pattern = "POST /v1/mcp/servers/{id}/tools/call"
		inner.Body = io.NopCloser(bytes.NewReader(body))
		inner.ContentLength = int64(len(body))
	} else {
		inner.Method = http.MethodGet
		inner.URL.Path = "/v1/mcp/servers/" + serverID + "/tools"
		inner.Pattern = "GET /v1/mcp/servers/{id}/tools"
		inner.Body = http.NoBody
		inner.ContentLength = 0
	}
	inner.URL.RawQuery = ""
	inner.SetPathValue("id", serverID)
	out := newMCPCapture()
	s.mcpExecute(out, inner, call)
	return out
}

// toolSchema reads one tool's live definition through the listing route.
func (s *Server) toolSchema(ctx context.Context, r *http.Request, runID, serverID, tool string) (map[string]any, int, string) {
	if !config.ValidMCPToolName(tool) || !codeServerID.MatchString(serverID) {
		return nil, 400, "invalid_request"
	}
	capture := s.codeInner(ctx, r, runID, serverID, false, nil)
	if capture.status == 0 {
		// The inner route wrote nothing: the caller went away while it
		// waited for admission.
		return nil, 499, "canceled"
	}
	if capture.status != 200 {
		return nil, capture.status, innerProblemCode(capture.body.Bytes())
	}
	var listing struct {
		Data []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"data"`
	}
	if json.Unmarshal(capture.body.Bytes(), &listing) != nil {
		return nil, 502, "invalid_listing"
	}
	for _, t := range listing.Data {
		if t.Name == tool {
			return map[string]any{"server_id": serverID, "tool": tool, "description": t.Description, "input_schema": t.InputSchema}, 200, ""
		}
	}
	return nil, 404, "not_found"
}

func innerProblemCode(body []byte) string {
	var p struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &p)
	if p.Error.Code == "" {
		return "mcp_operation_failed"
	}
	return p.Error.Code
}

func (s *Server) codeModeSchema(w http.ResponseWriter, r *http.Request) {
	k := s.codeModeAccess(w, r)
	if k == nil {
		return
	}
	var in struct {
		ServerID string `json:"server_id"`
		Tool     string `json:"tool"`
	}
	if !decodeCodeBody(w, r, 4<<10, &in) {
		return
	}
	release, ok := s.heavySlot(w, r)
	if !ok {
		return
	}
	defer release()
	schema, status, code := s.toolSchema(r.Context(), r, "", in.ServerID, in.Tool)
	if r.Context().Err() != nil {
		return
	}
	if status != 200 {
		if status >= 500 {
			// gateway:problem-logged the inner tool route logged the upstream failure it reports
			problem(w, status, code, "The tool definition is unavailable")
			return
		}
		// gateway:problem-client the inner tool route answered this client status; unknown or ungranted tools are 404
		problem(w, status, code, "The tool is unavailable to this key")
		return
	}
	corekit.WriteJSON(w, 200, schema)
}

// codeStep is the audited trace of one host operation: identifiers,
// outcome and sizes, never arguments or results.
type codeStep struct {
	Op          string `json:"op"`
	ServerID    string `json:"server_id,omitempty"`
	Tool        string `json:"tool,omitempty"`
	Status      int    `json:"status"`
	Code        string `json:"code,omitempty"`
	ExecutionID string `json:"execution_id,omitempty"`
	DurationMS  int64  `json:"duration_ms"`
	ResultBytes int    `json:"result_bytes"`
}

func (s *Server) admitCode(team string) (func(), bool) {
	limit := s.base.Extensions.Effective().CodeMode.TeamConcurrency
	s.ext.codeMu.Lock()
	defer s.ext.codeMu.Unlock()
	if s.ext.codeTeams == nil {
		s.ext.codeTeams = map[string]int{}
	}
	// Each run holds its own instance and heap, so runs are also bounded
	// per replica, by the same ceiling as plugin calls.
	if s.ext.codeTeams[team] >= limit || s.ext.codeTotal >= s.base.Extensions.Effective().MaxConcurrency {
		s.ext.codeRefused++
		return nil, false
	}
	s.ext.codeTeams[team]++
	s.ext.codeTotal++
	return func() {
		s.ext.codeMu.Lock()
		defer s.ext.codeMu.Unlock()
		s.ext.codeTeams[team]--
		s.ext.codeTotal--
	}, true
}

func codeError(code, message string) []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": message}})
	return b
}

func (s *Server) codeModeExecute(w http.ResponseWriter, r *http.Request) {
	k := s.codeModeAccess(w, r)
	if k == nil {
		return
	}
	limits := s.base.Extensions.Effective().CodeMode
	var in struct {
		Program string `json:"program"`
	}
	if !decodeCodeBody(w, r, int64(limits.MaxProgramBytes)*6+1024, &in) {
		return
	}
	if strings.TrimSpace(in.Program) == "" || strings.ContainsRune(in.Program, 0) {
		problem(w, 400, "invalid_request", "program must be non-empty text without NUL")
		return
	}
	if len(in.Program) > limits.MaxProgramBytes {
		problem(w, 413, "program_too_large", "program must be at most code_mode.max_program_bytes bytes")
		return
	}
	engine, err := s.jsEngine()
	if err != nil {
		s.fail(w, r, 503, "code_mode_unavailable", "The JavaScript runtime is unavailable", err)
		return
	}
	release, ok := s.admitCode(k.Team)
	if !ok {
		// gateway:problem-client per-team code mode concurrency is a client quota
		problem(w, 429, "code_mode_busy", "This team (code_mode.team_concurrency) or this replica (max_concurrency) already runs as many programs as allowed")
		return
	}
	defer release()
	runID := newExecutionID()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var mu sync.Mutex
	steps := []codeStep{}
	toolBytes := 0
	stopped := ""
	bridge := func(bctx context.Context, op string, payload []byte) []byte {
		mu.Lock()
		defer mu.Unlock()
		if stopped != "" {
			return codeError(stopped, "the run was stopped")
		}
		if len(steps) >= limits.MaxSteps {
			return codeError("step_limit", "code_mode.max_steps reached")
		}
		started := time.Now()
		// Only fixed operation names and validated identifiers reach the
		// trail: it is stored, and must hold no program-chosen content.
		step := codeStep{Op: "unknown"}
		if op == "search" || op == "schema" || op == "call" {
			step.Op = op
		}
		defer func() {
			step.DurationMS = time.Since(started).Milliseconds()
			steps = append(steps, step)
		}()
		sctx, scancel := context.WithTimeout(bctx, time.Duration(limits.StepTimeoutMS)*time.Millisecond)
		defer scancel()
		// Every step reads the live configuration and authenticates the key
		// again, with the scopes and plan rights of the operations: a key
		// revoked, narrowed or moved ends the run at its next step.
		sctx = context.WithValue(sctx, configContextKey{}, s.config.Load())
		fresh := r.WithContext(sctx)
		auth := newMCPCapture()
		live := s.callerFor(auth, fresh, "mcp:execute")
		if live == nil && auth.status >= 500 {
			step.Status, step.Code = 503, "unavailable"
			return codeError("unavailable", "key verification is temporarily unavailable")
		}
		c := s.current(fresh)
		if live == nil || !hasScope(live, "mcp:read") || !c.Features["mcp_code_mode"] || !c.Features["extension_javascript"] || !c.Features["extensions"] ||
			!s.requireEntitlement(newMCPCapture(), fresh, live, "mcp_execution") || !s.requireEntitlement(newMCPCapture(), fresh, live, "mcp_code_mode") {
			stopped, step.Status, step.Code = "key_refused", 401, "key_refused"
			cancel()
			return codeError("key_refused", "the key or the feature was withdrawn")
		}
		var answer any
		switch op {
		case "search":
			var p struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			if json.Unmarshal(payload, &p) != nil || utf8.RuneCountInString(p.Query) > 512 {
				step.Status, step.Code = 400, "invalid_request"
				return codeError("invalid_request", "search takes a query of at most 512 characters")
			}
			if p.Limit <= 0 || p.Limit > limits.SearchLimit {
				p.Limit = limits.SearchLimit
			}
			slot := newMCPCapture()
			release, ok := s.heavySlot(slot, fresh)
			if !ok {
				step.Status, step.Code = 503, "mcp_busy"
				return codeError("mcp_busy", "MCP operation capacity is exhausted")
			}
			tools, _, err := s.searchTools(sctx, fresh, live, p.Query, p.Limit)
			release()
			if err != nil {
				step.Status, step.Code = 503, "unavailable"
				return codeError("unavailable", "tool search is unavailable")
			}
			answer = tools
		case "schema":
			var p struct{ Server, Tool string }
			if json.Unmarshal(payload, &p) != nil || !codeServerID.MatchString(p.Server) || !config.ValidMCPToolName(p.Tool) {
				step.Status, step.Code = 400, "invalid_request"
				return codeError("invalid_request", "schema takes a server and a tool")
			}
			step.ServerID, step.Tool = p.Server, p.Tool
			schema, status, code := s.toolSchema(sctx, fresh, runID, p.Server, p.Tool)
			if status != 200 {
				step.Status, step.Code = status, code
				return codeError(code, "the tool is unavailable to this key")
			}
			size, _ := json.Marshal(schema)
			if len(size) > limits.MaxStepBytes {
				step.Status, step.Code = 200, "step_too_large"
				return codeError("step_too_large", "the tool definition exceeds code_mode.max_step_bytes")
			}
			step.ResultBytes = len(size)
			toolBytes += len(size)
			answer = schema
		case "call":
			var p struct {
				Server    string          `json:"server"`
				Tool      string          `json:"tool"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if json.Unmarshal(payload, &p) != nil || !config.ValidMCPToolName(p.Tool) || !codeServerID.MatchString(p.Server) || len(p.Arguments) > 0 && p.Arguments[0] != '{' {
				step.Status, step.Code = 400, "invalid_request"
				return codeError("invalid_request", "call takes a server, a tool and object arguments")
			}
			step.ServerID, step.Tool = p.Server, p.Tool
			body, _ := json.Marshal(map[string]any{"name": p.Tool, "arguments": p.Arguments})
			capture := s.codeInner(sctx, fresh, runID, p.Server, true, body)
			if capture.status == 0 {
				capture.status = 499
			}
			step.Status, step.ExecutionID = capture.status, capture.header.Get("X-MCP-Execution-Id")
			if capture.status != 200 {
				step.Code = innerProblemCode(capture.body.Bytes())
				return codeError(step.Code, "the tool call was refused or failed; it was not retried")
			}
			var result struct {
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal(capture.body.Bytes(), &result) != nil {
				step.Code = "invalid_result"
				return codeError("invalid_result", "the tool answer is outside the supported schema")
			}
			if len(result.Result) > limits.MaxStepBytes {
				step.Code = "step_too_large"
				return codeError("step_too_large", "the tool answer exceeds code_mode.max_step_bytes")
			}
			step.ResultBytes = len(result.Result)
			toolBytes += len(result.Result)
			answer = result.Result
		default:
			step.Status, step.Code = 400, "unknown_operation"
			return codeError("unknown_operation", "operations are search, schema and call")
		}
		if step.Status == 0 {
			step.Status = 200
		}
		b, err := json.Marshal(map[string]any{"result": answer})
		if err != nil {
			return codeError("invalid_result", "the answer could not be encoded")
		}
		return b
	}
	out := engine.Run(ctx, in.Program, bridge)
	mu.Lock()
	stopped = "run_ended"
	trail := append([]codeStep{}, steps...)
	mu.Unlock()
	status := out.Status
	if out.Status == extensions.StatusCanceled && r.Context().Err() == nil && len(trail) > 0 && trail[len(trail)-1].Code == "key_refused" {
		status = "key_refused"
	}
	var value any
	if out.Status == extensions.StatusOK {
		var wrapped struct {
			Value json.RawMessage `json:"value"`
		}
		_ = json.Unmarshal(out.Result, &wrapped)
		value = wrapped.Value
	}
	calls := 0
	for _, st := range trail {
		if st.Op == "call" {
			calls++
		}
	}
	stepsJSON, _ := json.Marshal(trail)
	record := store.ExtensionExecution{ID: runID, Runtime: "javascript", Hook: "code_mode", TeamID: k.Team, KeyID: k.ID, Outcome: status, DurationMS: int(out.Duration / time.Millisecond),
		OutputBytes: len(out.Result), Steps: stepsJSON, RequestID: requestIDOf(r)}
	if s.store != nil {
		actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		if err := s.store.RecordExtensionExecution(actx, record); err != nil {
			s.ext.codeMu.Lock()
			s.ext.auditFailures++
			s.ext.codeMu.Unlock()
			s.log.WarnContext(r.Context(), "extension_audit_failed", "execution_id", runID, "error", err)
		}
		acancel()
		s.pruneExecutions()
	}
	s.log.InfoContext(r.Context(), "mcp_code_mode", "request_id", requestIDOf(r), "run_id", runID, "key_id", k.ID, "team_id", k.Team, "outcome", status, "steps", len(trail), "tool_calls", calls, "duration_ms", out.Duration.Milliseconds())
	if errors.Is(r.Context().Err(), context.Canceled) {
		return
	}
	body := map[string]any{"run_id": runID, "status": status, "steps": trail,
		"metrics": map[string]any{"steps": len(trail), "tool_calls": calls, "duration_ms": out.Duration.Milliseconds(), "result_bytes": len(out.Result), "tool_result_bytes": toolBytes}}
	if value != nil {
		body["result"] = value
	}
	if out.Error != "" {
		body["error"] = out.Error
	}
	corekit.WriteJSON(w, 200, body)
}
