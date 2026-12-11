package gateway

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Agent session graph (agent_sessions). A client that groups its
// requests with X-Gateway-Session-Id may also declare which agent made a
// request, which turn it belongs to and which session spawned this one. The
// gateway keeps those asserted labels next to what it observed itself (its
// server span, the client's W3C parent span, finish reasons, an MCP tool
// grant, helper request IDs) in a table apart from usage, and answers an
// authorized timeline that tells the two kinds apart. Nothing a client
// declares is authentication; no prompt, answer, tool argument or result is
// read for it.

const (
	agentIDHeader       = "X-Gateway-Agent-Id"
	turnIDHeader        = "X-Gateway-Turn-Id"
	parentSessionHeader = "X-Gateway-Parent-Session-Id"
)

// captureAgentContext reads the three agent headers under agent_sessions.
// An invalid value is refused like an invalid session ID; with the flag off
// the headers are ignored.
func (s *Server) captureAgentContext(w http.ResponseWriter, r *http.Request) bool {
	if !s.current(r).Features["agent_sessions"] || !s.current(r).Features["session_tracking"] {
		return true
	}
	u := usageFor(r)
	if u == nil {
		u = &usageState{} // validate even when nothing is recorded
	}
	for _, h := range []struct {
		name string
		dest *string
	}{{agentIDHeader, &u.agentID}, {turnIDHeader, &u.turnID}, {parentSessionHeader, &u.parentSessionID}, {agentVersionHeader, &u.agentVersion}} {
		name, dest := h.name, h.dest
		values := r.Header.Values(name)
		if len(values) == 0 {
			continue
		}
		if len(values) != 1 || !corekit.ValidEndUser(values[0]) {
			problem(w, 400, "invalid_agent_context", name+" must be one value of 1–128 printable characters")
			return false
		}
		*dest = values[0]
	}
	return true
}

// recordAgentStep stores the agent context of a request that belongs to a
// session, after its usage event was written. It never affects the request.
// ctx bounds it with the rest of its job.
func (s *Server) recordAgentStep(ctx context.Context, r *http.Request, c *config.Config, event store.UsageEvent, u *usageState, span telemetry.SpanContext) {
	if !c.Features["agent_sessions"] || s.store == nil || u == nil || event.SessionID == "" || event.KeyID == "" {
		return
	}
	// An MCP execution is a request log row whose session step
	// is its tool step, recorded by the execution itself: not a model call.
	if unvaluedOperation(event.Operation) {
		return
	}
	reasons := []string{}
	if u.cacheKind == "" {
		for _, reason := range u.genai.reasons {
			if len(reasons) < 16 && telemetry.SafeFinishReason(reason) {
				reasons = append(reasons, reason)
			}
		}
	}
	step := store.AgentStep{Kind: store.AgentStepUsage, Organization: event.Organization, RequestID: event.RequestID, TraceID: event.TraceID, KeyID: event.KeyID, Team: event.Team, Principal: event.Principal, SessionID: event.SessionID,
		ParentSessionID: u.parentSessionID, AgentID: u.agentID, TurnID: u.turnID, SpanID: span.SpanID, ParentSpanID: span.ParentID,
		FinishReasons: reasons, EventAt: event.At, ObservedAt: time.Now()}
	s.writeAgentStep(ctx, r, step)
}

// writeAgentStep stores one step, after the answer is complete and off the
// handler (afterResponse), so a slow database never delays a response.
func (s *Server) writeAgentStep(ctx context.Context, r *http.Request, step store.AgentStep) {
	if step.ParentSessionID == step.SessionID {
		step.ParentSessionID = "" // a session is never its own parent
	}
	ctx, cancel := s.backgroundStoreContext(ctx, 1500*time.Millisecond)
	defer cancel()
	if err := s.store.RecordAgentStep(ctx, step); err != nil {
		s.log.ErrorContext(r.Context(), "agent_step_record_failed", "request_id", step.RequestID, "error", err)
	}
}

// toolStepExpected says an MCP tool call will leave an agent step for the
// root handler to write, so its body is held and completed before that
// write, like a usage record's.
func (s *Server) toolStepExpected(r *http.Request, u *usageState) bool {
	c := s.current(r)
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/mcp/servers/") && strings.HasSuffix(r.URL.Path, "/tools/call") &&
		s.store != nil && u != nil && u.sessionID != "" && u.keyID != "" &&
		c.Features["agent_sessions"] && c.Features["session_tracking"] && c.Features["usage_analytics"]
}

// noteToolStep prepares the step of an MCP tool execution of a session; the
// root handler writes it after the response. Tool calls are not usage
// events, so the row carries its own team, status and duration. Like the
// graph, it needs usage_analytics; rows follow the metadata retention policy
// (see PurgeOrphanAgentSteps).
func (s *Server) noteToolStep(r *http.Request, k *config.Key, server, tool string, status int, started time.Time) {
	// The request's server span, whose traceparent the client received.
	root := telemetry.FromContext(r.Context())
	c := s.current(r)
	u := usageFor(r)
	if !c.Features["agent_sessions"] || !c.Features["session_tracking"] || !c.Features["usage_analytics"] || s.store == nil || u == nil || u.sessionID == "" || k == nil || tool == "" {
		return
	}
	step := store.AgentStep{Kind: store.AgentStepTool, Organization: u.organization, RequestID: requestIDOf(r), TraceID: root.TraceID, KeyID: k.ID, Team: k.Team, Principal: k.Principal, SessionID: u.sessionID,
		ParentSessionID: u.parentSessionID, AgentID: u.agentID, TurnID: u.turnID, SpanID: root.SpanID, ParentSpanID: root.ParentID,
		ToolName: tool, ToolServer: server, Status: status, DurationMS: time.Since(started).Milliseconds(), EventAt: started, ObservedAt: started}
	u.pendingToolStep = &step
}

// runAgentStepRetention removes agent rows whose usage events are gone.
func (s *Server) runAgentStepRetention(ctx context.Context) {
	if s.store == nil {
		return
	}
	deadline := time.Now().Add(20 * time.Second)
	var total int64
	defer func() {
		if total > 0 {
			s.log.InfoContext(ctx, "agent_step_retention", "deleted", total)
		}
	}()
	for time.Now().Before(deadline) {
		bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
		n, err := s.store.PurgeOrphanAgentSteps(bounded, 1000, toolRetainDays(s.config.Load()))
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.log.ErrorContext(ctx, "agent_step_retention_failed", "error", err)
			}
			return
		}
		total += n
		if n < 1000 {
			return
		}
	}
}

type agentGraphView struct {
	SessionID         string             `json:"session_id"`
	ObservedAt        time.Time          `json:"observed_at"`
	From              time.Time          `json:"from"`
	To                time.Time          `json:"to"`
	ParentSessions    []agentGraphParent `json:"parent_sessions"`
	ParentsTruncated  bool               `json:"parent_sessions_truncated"`
	ChildSessions     []agentGraphChild  `json:"child_sessions"`
	ChildrenTruncated bool               `json:"child_sessions_truncated"`
	Agents            []agentGraphGroup  `json:"agents"`
	Turns             []agentGraphGroup  `json:"turns"`
	Traces            []agentGraphGroup  `json:"traces"`
	Steps             []agentGraphStep   `json:"steps"`
	StepsTruncated    bool               `json:"steps_truncated"`
	Edges             []agentGraphEdge   `json:"edges"`
	Totals            agentGraphTotals   `json:"totals"`
	Gaps              []journeyGap       `json:"gaps"`
	Legend            map[string]string  `json:"basis"`
}

type agentGraphParent struct {
	SessionID string `json:"session_id"`
	Basis     string `json:"basis"`
	Visible   bool   `json:"visible"`
}

type agentGraphChild struct {
	SessionID string    `json:"session_id"`
	Basis     string    `json:"basis"`
	Steps     int64     `json:"steps"`
	FirstAt   time.Time `json:"first_at"`
	LastAt    time.Time `json:"last_at"`
}

// agentGraphGroup is an agent, turn or trace and the indexes of its steps.
type agentGraphGroup struct {
	ID      string    `json:"id"`
	Basis   string    `json:"basis"`
	Steps   []int     `json:"steps"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
}

type agentGraphStep struct {
	Index int `json:"index"`
	// Kind is model_call (a usage event) or tool_call (an MCP execution).
	Kind          string    `json:"kind"`
	At            time.Time `json:"at"`
	OffsetMS      int64     `json:"offset_ms"`
	RequestID     string    `json:"request_id"`
	TraceID       string    `json:"trace_id"`
	SpanID        *string   `json:"span_id"`
	ParentSpanID  *string   `json:"parent_span_id"`
	KeyID         string    `json:"key_id"`
	Principal     string    `json:"principal"`
	Operation     string    `json:"operation"`
	Model         string    `json:"model"`
	Provider      *string   `json:"provider"`
	Status        int       `json:"status"`
	Outcome       string    `json:"outcome"`
	DurationMS    int64     `json:"duration_ms"`
	InputTokens   *int64    `json:"input_tokens"`
	OutputTokens  *int64    `json:"output_tokens"`
	FinishReasons []string  `json:"finish_reasons"`
	ToolRequested bool      `json:"tool_requested"`
	ToolName      *string   `json:"tool_name"`
	ToolServer    *string   `json:"tool_server"`
	AgentID       *string   `json:"agent_id"`
	TurnID        *string   `json:"turn_id"`
	Recorded      bool      `json:"agent_context_recorded"`
}

// agentGraphEdge relates two steps. Basis is observed (the gateway saw it)
// or asserted (the client declared it).
type agentGraphEdge struct {
	From     int    `json:"from"`
	To       int    `json:"to"`
	Relation string `json:"relation"`
	Basis    string `json:"basis"`
}

// agentGraphTotals covers the listed steps only (see steps_truncated).
// Token sums are null when no model call reported them: unknown is not zero.
type agentGraphTotals struct {
	Steps        int    `json:"steps"`
	ModelCalls   int    `json:"model_calls"`
	ToolCalls    int    `json:"tool_calls"`
	Errors       int    `json:"errors"`
	DurationMS   int64  `json:"duration_ms"`
	InputTokens  *int64 `json:"input_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
	// Reported counts the model calls that reported each side.
	InputReported  int  `json:"input_reported_steps"`
	OutputReported int  `json:"output_reported_steps"`
	Truncated      bool `json:"truncated"`
	ChildSessions  int  `json:"child_sessions"`
	// IncludesChildren is always false: child sessions keep their own usage.
	IncludesChildren bool `json:"includes_child_sessions"`
}

// agentSessionGraph answers GET /api/v1/admin/sessions/{id}/graph.
// Authorization is the request journey's: logs:read, live team membership
// for scoped roles, applied in SQL before every bound; a missing and a
// foreign session answer the same 404.
func (s *Server) agentSessionGraph(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	c := s.current(r)
	if !c.Features["agent_sessions"] || !c.Features["session_tracking"] || !c.Features["request_logs"] || !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Agent session graph is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Log storage unavailable", errNoStorage)
		return
	}
	id := r.PathValue("id")
	if !corekit.ValidEndUser(id) {
		problem(w, 400, "invalid_session_id", "Session ID must be 1–128 printable characters")
		return
	}
	from, to, err := parseAdminRange(r)
	if err != nil {
		problem(w, 400, "invalid_range", "Range must be valid and within 90 days")
		return
	}
	teams := readerScope(session)
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	records, err := s.store.AgentSessionGraph(ctx, id, teams, from, to)
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, 404, "session_not_found", "Session not found")
		return
	}
	if err != nil {
		s.failAs(w, r, "agent_session_graph_failed", 503, "storage_unavailable", "Agent session graph unavailable", err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, buildAgentGraph(id, from, to, records))
}

func buildAgentGraph(id string, from, to time.Time, rec store.AgentGraphRecords) agentGraphView {
	v := agentGraphView{SessionID: id, ObservedAt: rec.ObservedAt, From: from, To: to, ParentSessions: []agentGraphParent{}, ChildSessions: []agentGraphChild{},
		Agents: []agentGraphGroup{}, Turns: []agentGraphGroup{}, Traces: []agentGraphGroup{}, Steps: []agentGraphStep{}, Edges: []agentGraphEdge{}, Gaps: []journeyGap{},
		StepsTruncated: rec.StepsTruncated, ParentsTruncated: rec.ParentsTrunc, ChildrenTruncated: rec.ChildrenTrunc,
		Legend: map[string]string{"observed": "Seen by the gateway: its own spans and request IDs, the W3C parent span the client propagated, finish reasons, MCP tool grants.", "asserted": "Declared by the client in X-Gateway-Session-Id, X-Gateway-Agent-Id, X-Gateway-Turn-Id or X-Gateway-Parent-Session-Id; not authenticated."}}
	for _, p := range rec.Parents {
		v.ParentSessions = append(v.ParentSessions, agentGraphParent{SessionID: p, Basis: "asserted", Visible: rec.ParentsVisible[p]})
	}
	for _, c := range rec.Children {
		v.ChildSessions = append(v.ChildSessions, agentGraphChild{SessionID: c.SessionID, Basis: "asserted", Steps: c.Steps, FirstAt: c.FirstAt, LastAt: c.LastAt})
	}
	start := rec.Steps[0].At
	bySpan := map[string]int{}
	groups := map[string]map[string]*agentGraphGroup{"agent": {}, "turn": {}, "trace": {}}
	order := map[string][]string{}
	group := func(kind, key, basis string, i int, at time.Time) {
		if key == "" {
			return
		}
		g := groups[kind][key]
		if g == nil {
			g = &agentGraphGroup{ID: key, Basis: basis, Steps: []int{}, FirstAt: at}
			groups[kind][key] = g
			order[kind] = append(order[kind], key)
		}
		g.Steps = append(g.Steps, i)
		g.LastAt = at
	}
	unrecorded := 0
	for i, st := range rec.Steps {
		kind := "model_call"
		if st.Kind == store.AgentStepTool {
			kind = "tool_call"
		}
		step := agentGraphStep{Index: i, Kind: kind, ToolServer: optionalString(st.ToolServer), At: st.At, OffsetMS: st.At.Sub(start).Milliseconds(), RequestID: st.RequestID, TraceID: st.TraceID, KeyID: st.KeyID, Principal: st.Principal,
			Operation: st.Operation, Model: st.Model, Provider: optionalString(st.Provider), Status: st.Status, Outcome: requestResult(st.Status, "", ""), DurationMS: st.DurationMS,
			InputTokens: st.InputTokens, OutputTokens: st.OutputTokens, FinishReasons: []string{}, Recorded: st.Recorded,
			SpanID: optionalString(st.SpanID), ParentSpanID: optionalString(st.ParentSpanID), ToolName: optionalString(st.ToolName), AgentID: optionalString(st.AgentID), TurnID: optionalString(st.TurnID)}
		for _, reason := range st.FinishReasons {
			if telemetry.SafeFinishReason(reason) {
				step.FinishReasons = append(step.FinishReasons, reason)
				if reason == "tool_calls" || reason == "tool_use" || reason == "function_call" {
					step.ToolRequested = true
				}
			}
		}
		if !st.Recorded {
			unrecorded++
		}
		v.Steps = append(v.Steps, step)
		v.Totals.Steps++
		if st.Status >= 400 {
			v.Totals.Errors++
		}
		v.Totals.DurationMS += st.DurationMS
		if kind == "tool_call" {
			v.Totals.ToolCalls++
		} else {
			v.Totals.ModelCalls++
		}
		if st.InputTokens != nil {
			v.Totals.InputTokens = addTokens(v.Totals.InputTokens, *st.InputTokens)
			v.Totals.InputReported++
		}
		if st.OutputTokens != nil {
			v.Totals.OutputTokens = addTokens(v.Totals.OutputTokens, *st.OutputTokens)
			v.Totals.OutputReported++
		}
		if st.SpanID != "" {
			if _, dup := bySpan[st.TraceID+"/"+st.SpanID]; !dup {
				bySpan[st.TraceID+"/"+st.SpanID] = i
			}
		}
		group("agent", st.AgentID, "asserted", i, st.At)
		group("turn", st.TurnID, "asserted", i, st.At)
		group("trace", st.TraceID, "observed", i, st.At)
	}
	for i, st := range rec.Steps {
		// Observed: the client propagated this gateway span as the parent
		// of a later request (W3C traceparent).
		if st.ParentSpanID != "" {
			if j, found := bySpan[st.TraceID+"/"+st.ParentSpanID]; found && j != i {
				v.Edges = append(v.Edges, agentGraphEdge{From: j, To: i, Relation: "caused_by_span", Basis: "observed"})
			}
		}
	}
	// Asserted: each step follows the previous step of its declared turn.
	lastOfTurn := map[string]int{}
	for i, st := range rec.Steps {
		if st.TurnID == "" {
			continue
		}
		if j, ok := lastOfTurn[st.TurnID]; ok {
			v.Edges = append(v.Edges, agentGraphEdge{From: j, To: i, Relation: "same_turn_next", Basis: "asserted"})
		}
		lastOfTurn[st.TurnID] = i
	}
	sort.SliceStable(v.Edges, func(a, b int) bool {
		if v.Edges[a].To != v.Edges[b].To {
			return v.Edges[a].To < v.Edges[b].To
		}
		return v.Edges[a].From < v.Edges[b].From
	})
	for _, key := range order["agent"] {
		v.Agents = append(v.Agents, *groups["agent"][key])
	}
	for _, key := range order["turn"] {
		v.Turns = append(v.Turns, *groups["turn"][key])
	}
	for _, key := range order["trace"] {
		v.Traces = append(v.Traces, *groups["trace"][key])
	}
	v.Totals.ChildSessions = len(v.ChildSessions)
	v.Totals.Truncated = v.StepsTruncated
	gap := func(code, message string) { v.Gaps = append(v.Gaps, journeyGap{Code: code, Message: message}) }
	gap("bodies_not_recorded", "Prompts, answers, tool arguments and tool results are never recorded; tools appear as Chat or Messages finish reasons that requested them and as MCP tool executions through the gateway, by configured grant name.")
	gap("helper_calls_separate", "Gateway helper calls (classification, routing, guardrail moderation) carry no session and are not steps; they appear in the request journey of the request that made them.")
	gap("labels_asserted", "Session, agent, turn and parent session are declared by the client and not authenticated; the key and principal are.")
	gap("spans_not_persisted", "Only the gateway's request span and the client's parent span are kept; attempts, retries and exported spans are not, and trace sampling does not change this graph.")
	gap("child_usage_separate", "Child sessions are listed with their own counts; their usage is never added to this session's totals.")
	if unrecorded > 0 {
		gap("agent_context_missing", "Some requests have no agent context: agent_sessions was off, the record could not be written, or the request predates it.")
	}
	if v.StepsTruncated {
		gap("steps_truncated", "Only the first 200 steps of the session in this range are shown and totaled; narrow the range to see later ones.")
	}
	if v.ChildrenTruncated {
		gap("child_sessions_truncated", "Only the first 50 child sessions are listed.")
	}
	if v.ParentsTruncated || len(v.ParentSessions) > 1 {
		gap("parent_sessions_conflict", "Requests of this session declared more than one parent session; each declaration is listed as asserted.")
	}
	return v
}

func addTokens(sum *int64, n int64) *int64 {
	if sum == nil {
		return &n
	}
	total := *sum + n
	return &total
}

// toolRetainDays is the active metadata retention in days, 0 when usage
// metadata is preserved: tool rows, which have no usage event to follow,
// expire with the same policy.
func toolRetainDays(c *config.Config) int {
	if c == nil || !c.Features["metadata_retention"] {
		return 0
	}
	return c.MetadataRetention.RetainDays
}
