package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func graphHasEdge(v agentGraphView, from, to int, relation, basis string) bool {
	for _, e := range v.Edges {
		if e.From == from && e.To == to && e.Relation == relation && e.Basis == basis {
			return true
		}
	}
	return false
}

func graphHasGap(v agentGraphView, code string) bool {
	for _, g := range v.Gaps {
		if g.Code == code {
			return true
		}
	}
	return false
}

func TestBuildAgentGraphSeparatesObservedFromAsserted(t *testing.T) {
	at := time.Date(2026, 11, 14, 3, 0, 0, 0, time.UTC)
	in, out := int64(10), int64(4)
	trace := strings.Repeat("a", 32)
	steps := []store.AgentGraphStep{
		{Kind: "usage", At: at, RequestID: "r1", TraceID: trace, KeyID: "k", Operation: "chat", Model: "m", Provider: "p", Status: 200, DurationMS: 30, InputTokens: &in, OutputTokens: &out,
			Recorded: true, AgentID: "planner", TurnID: "t1", SpanID: "1111111111111111", ParentSpanID: "0000000000000001", FinishReasons: []string{"tool_calls"}},
		{Kind: "usage", At: at.Add(10 * time.Millisecond), RequestID: "r1.classify", TraceID: trace, KeyID: "k", Operation: "chat", Model: "router", Status: 200, DurationMS: 5, Recorded: true, SpanID: "2222222222222222"},
		{Kind: "tool", At: at.Add(40 * time.Millisecond), RequestID: "r2", TraceID: trace, KeyID: "k", Operation: "mcp", Status: 200, DurationMS: 8, Recorded: true, AgentID: "planner", TurnID: "t1",
			SpanID: "3333333333333333", ParentSpanID: "1111111111111111", ToolName: "lookup", ToolServer: "kb"},
		{Kind: "usage", At: at.Add(60 * time.Millisecond), RequestID: "r3", TraceID: strings.Repeat("b", 32), KeyID: "k", Operation: "chat", Model: "m", Status: 499, DurationMS: 2, OutputTokens: &out},
		{Kind: "usage", At: at.Add(70 * time.Millisecond), RequestID: "r1", TraceID: trace, KeyID: "k2", Operation: "chat", Model: "m", Status: 200, Recorded: true, ParentSessionID: "root", FinishReasons: []string{"stop", "<bad>"}},
	}
	rec := store.AgentGraphRecords{Steps: steps, Parents: []string{"root", "other"}, ParentsVisible: map[string]bool{"root": true}, ObservedAt: at.Add(time.Second),
		Children: []store.AgentChildSession{{SessionID: "child", Steps: 3, FirstAt: at, LastAt: at}}}
	v := buildAgentGraph("s1", at.Add(-time.Hour), at.Add(time.Hour), rec)
	if !graphHasEdge(v, 0, 2, "caused_by_span", "observed") || !graphHasEdge(v, 0, 2, "same_turn_next", "asserted") {
		t.Fatalf("edges = %+v", v.Edges)
	}
	// A request ID that merely looks derived ("r1.classify") is the
	// client's choice, never an observed helper relationship.
	for _, e := range v.Edges {
		if e.To == 1 {
			t.Fatalf("client-chosen request ID produced an edge: %+v", e)
		}
	}
	// A reused request ID never becomes a second helper parent; r1 (k2)
	// is a later duplicate, not a target of edges.
	for _, e := range v.Edges {
		if e.From == 4 {
			t.Fatalf("duplicate request ID used as parent: %+v", e)
		}
	}
	if !v.Steps[0].ToolRequested || v.Steps[2].Kind != "tool_call" || *v.Steps[2].ToolName != "lookup" || v.Steps[3].Outcome != "client_closed" || v.Steps[4].OffsetMS != 70 {
		t.Fatalf("steps = %+v", v.Steps)
	}
	if got := v.Steps[4].FinishReasons; len(got) != 1 || got[0] != "stop" {
		t.Fatalf("unsafe reason kept: %v", got)
	}
	if v.Totals.Steps != 5 || v.Totals.ModelCalls != 4 || v.Totals.ToolCalls != 1 || v.Totals.Errors != 1 || *v.Totals.InputTokens != 10 || *v.Totals.OutputTokens != 8 ||
		v.Totals.InputReported != 1 || v.Totals.OutputReported != 2 || v.Totals.ChildSessions != 1 || v.Totals.IncludesChildren || v.Totals.Truncated {
		t.Fatalf("totals = %+v", v.Totals)
	}
	// Unknown usage is not zero: no reported token gives null sums.
	none := buildAgentGraph("s2", at, at, store.AgentGraphRecords{Steps: []store.AgentGraphStep{{Kind: "usage", At: at, RequestID: "x", Status: 200}}, StepsTruncated: true})
	if none.Totals.InputTokens != nil || none.Totals.OutputTokens != nil || !none.Totals.Truncated || !graphHasGap(none, "steps_truncated") {
		t.Fatalf("unknown totals = %+v", none.Totals)
	}
	if len(v.Agents) != 1 || v.Agents[0].Basis != "asserted" || len(v.Agents[0].Steps) != 2 || len(v.Traces) != 2 || v.Traces[0].Basis != "observed" || len(v.Turns) != 1 {
		t.Fatalf("groups = %+v %+v %+v", v.Agents, v.Turns, v.Traces)
	}
	if len(v.ParentSessions) != 2 || !v.ParentSessions[0].Visible || v.ParentSessions[1].Visible || v.ParentSessions[0].Basis != "asserted" {
		t.Fatalf("parents = %+v", v.ParentSessions)
	}
	for _, code := range []string{"bodies_not_recorded", "labels_asserted", "agent_context_missing", "parent_sessions_conflict", "child_usage_separate"} {
		if !graphHasGap(v, code) {
			t.Errorf("missing gap %s: %+v", code, v.Gaps)
		}
	}
}

func TestAgentContextHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["session_tracking"], c.Features["request_logs"] = true, true
	send := func(header, value string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"x"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Gateway-Session-Id", "s1")
		r.Header.Add(header, value)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		s.awaitAfterResponse(context.Background())
		return w
	}
	// With the flag off the headers are ignored, even invalid ones.
	if w := send(agentIDHeader, "bad\x01"); w.Code != 200 {
		t.Fatalf("flag off: %d %s", w.Code, w.Body.String())
	}
	c.Features["agent_sessions"] = true
	for _, h := range []string{agentIDHeader, turnIDHeader, parentSessionHeader} {
		if w := send(h, strings.Repeat("x", 129)); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_agent_context") {
			t.Fatalf("%s too long: %d %s", h, w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"x"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Add(agentIDHeader, "a")
	r.Header.Add(agentIDHeader, "b")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	s.awaitAfterResponse(context.Background())
	if w.Code != 400 {
		t.Fatalf("repeated header: %d", w.Code)
	}
	if w := send(agentIDHeader, "planner"); w.Code != 200 {
		t.Fatalf("valid: %d %s", w.Code, w.Body.String())
	}
}

// TestAgentSessionGraphPostgres proves this through the gateway and
// PostgreSQL: recording only under the flag, observed span causality from a
// propagated traceparent, parent/child sessions, tool steps, team filtering
// before the bounds, identical 404s, live membership revocation and the
// retention sweep that never outlives usage.
func TestAgentSessionGraphPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer upstream.Close()
	db, _ := isolatedPostgresStore(t)
	s, bootstrap := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Providers[0].BaseURL = upstream.URL
	for _, feature := range []string{"console_users", "team_scoped_console", "team_management", "identity_management", "usage_analytics", "request_logs", "ui", "session_tracking", "chat_completions"} {
		c.Features[feature] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(bootstrap, ".")[1]
	chat := func(session string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"prompt-canary"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Gateway-Session-Id", session)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		s.awaitAfterResponse(context.Background())
		if w.Code != 200 {
			t.Fatalf("chat: %d %s", w.Code, w.Body.String())
		}
		return w
	}
	// Flag off: nothing is recorded and the graph is closed.
	chat("run-off", map[string]string{agentIDHeader: "planner"})
	if got := adminGet(s, "/api/admin/sessions/run-off/graph", bootstrap); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatalf("flag off: %d %s", got.Code, got.Body.String())
	}
	c.Features["agent_sessions"] = true
	first := chat("run-1", map[string]string{agentIDHeader: "planner", turnIDHeader: "turn-1", "X-Request-Id": "agent-r1"})
	// The client continues its trace from the gateway's answer: that is an
	// observed causal edge, not a declared one.
	chat("run-1", map[string]string{agentIDHeader: "planner", turnIDHeader: "turn-1", "X-Request-Id": "agent-r2", "traceparent": first.Header().Get("traceparent")})
	chat("run-1-child", map[string]string{agentIDHeader: "researcher", parentSessionHeader: "run-1", "X-Request-Id": "agent-child"})
	// A session declaring itself as parent is not its own child.
	chat("run-1", map[string]string{parentSessionHeader: "run-1", "X-Request-Id": "agent-r3"})
	trace, _, _, _ := telemetry.ParseTraceparent(first.Header().Get("traceparent"))
	if err := db.RecordAgentStep(ctx, store.AgentStep{Kind: store.AgentStepTool, RequestID: "agent-tool", TraceID: trace, KeyID: "test", SessionID: "run-1", AgentID: "planner", TurnID: "turn-1", ToolName: "lookup", ToolServer: "kb", Status: 200, DurationMS: 4, ObservedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	var v agentGraphView
	decode := func(path, cookie string) int {
		t.Helper()
		v = agentGraphView{}
		got := adminGet(s, path, cookie)
		if got.Code == 200 {
			if got.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("graph must not be cached")
			}
			if strings.Contains(got.Body.String(), "prompt-canary") {
				t.Fatal("graph leaked request content")
			}
			if err := json.Unmarshal(got.Body.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
		}
		return got.Code
	}
	if code := decode("/api/admin/sessions/run-1/graph", bootstrap); code != 200 || len(v.Steps) != 4 {
		t.Fatalf("graph: %d %+v", code, v.Steps)
	}
	if !graphHasEdge(v, 0, 1, "caused_by_span", "observed") || !graphHasEdge(v, 0, 1, "same_turn_next", "asserted") {
		t.Fatalf("edges: %+v", v.Edges)
	}
	if !v.Steps[0].ToolRequested || *v.Steps[0].AgentID != "planner" || v.Steps[0].SpanID == nil || v.Steps[3].Kind != "tool_call" || len(v.ParentSessions) != 0 {
		t.Fatalf("steps: %+v parents %+v", v.Steps, v.ParentSessions)
	}
	if len(v.ChildSessions) != 1 || v.ChildSessions[0].SessionID != "run-1-child" || v.Totals.InputTokens == nil || *v.Totals.InputTokens != 15 || v.Totals.IncludesChildren {
		t.Fatalf("children/totals: %+v %+v", v.ChildSessions, v.Totals)
	}
	if code := decode("/api/admin/sessions/run-1-child/graph", bootstrap); code != 200 || len(v.ParentSessions) != 1 || !v.ParentSessions[0].Visible {
		t.Fatalf("child graph: %d %+v", code, v.ParentSessions)
	}
	// Steps written while the flag was off report the missing context.
	if code := decode("/api/admin/sessions/run-off/graph", bootstrap); code != 200 || v.Steps[0].Recorded || !graphHasGap(v, "agent_context_missing") {
		t.Fatalf("flag-off history: %d %+v", code, v)
	}

	// Team scoping: two teams with sessions of the same name.
	createTeam := func(name string) string {
		t.Helper()
		w := adminProviderRequest(s, "POST", "/api/admin/teams", bootstrap, csrf, `{"name":"`+name+`"}`)
		var result struct {
			ID string `json:"id"`
		}
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("team create: %d %s", w.Code, w.Body.String())
		}
		return result.ID
	}
	one, two := createTeam("Agents One"), createTeam("Agents Two")
	now := time.Now().UTC().Add(-time.Minute)
	for i, team := range []string{one, two, two} {
		id := "scoped-" + itoa64(int64(i))
		if err := db.Record(ctx, store.UsageEvent{At: now.Add(time.Duration(i) * time.Millisecond), RequestID: id, TraceID: strings.Repeat("d", 32), Principal: team, KeyID: "key_" + team, Team: team, Operation: "chat", Model: "public", Status: 200, SessionID: "shared-run"}); err != nil {
			t.Fatal(err)
		}
		if err := db.RecordAgentStep(ctx, store.AgentStep{Kind: store.AgentStepUsage, RequestID: id, TraceID: strings.Repeat("d", 32), KeyID: "key_" + team, Team: team, SessionID: "shared-run", AgentID: "agent-" + team, ObservedAt: now.Add(time.Duration(i) * time.Millisecond)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.RecordAgentStep(ctx, store.AgentStep{Kind: store.AgentStepUsage, RequestID: "two-child", TraceID: "t", KeyID: "key_" + two, Team: two, SessionID: "two-child-run", ParentSessionID: "shared-run", ObservedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.Record(ctx, store.UsageEvent{At: now, RequestID: "two-child", TraceID: "t", KeyID: "key_" + two, Team: two, Operation: "chat", Model: "public", Status: 200, SessionID: "two-child-run"}); err != nil {
		t.Fatal(err)
	}
	userCreate := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, `{"name":"Agent Reader","role":"team_viewer","team_ids":["`+one+`"]}`)
	var created struct {
		User struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		} `json:"user"`
		Secret string `json:"secret"`
	}
	if userCreate.Code != 201 || json.Unmarshal(userCreate.Body.Bytes(), &created) != nil {
		t.Fatalf("user create: %d %s", userCreate.Code, userCreate.Body.String())
	}
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+created.Secret+`"}`)
	if login.Code != 200 {
		t.Fatal(login.Code, login.Body.String())
	}
	viewer := login.Result().Cookies()[0].String()
	if code := decode("/api/admin/sessions/shared-run/graph", viewer); code != 200 || len(v.Steps) != 1 || *v.Steps[0].AgentID != "agent-"+one || len(v.ChildSessions) != 0 {
		t.Fatalf("scoped graph: %d %+v %+v", code, v.Steps, v.ChildSessions)
	}
	foreign := adminGet(s, "/api/admin/sessions/run-1/graph", viewer)
	missing := adminGet(s, "/api/admin/sessions/never-seen/graph", viewer)
	if foreign.Code != 404 || missing.Code != 404 || foreign.Body.String() != missing.Body.String() {
		t.Fatalf("foreign and missing must be indistinguishable: %d %s / %d %s", foreign.Code, foreign.Body.String(), missing.Code, missing.Body.String())
	}
	moved := adminProviderRequest(s, "PUT", "/api/admin/users/"+created.User.ID, bootstrap, csrf, `{"version":`+itoa64(created.User.Version)+`,"name":"Agent Reader","role":"team_viewer","team_ids":["`+two+`"]}`)
	if moved.Code != 200 {
		t.Fatalf("membership change: %d %s", moved.Code, moved.Body.String())
	}
	if code := decode("/api/admin/sessions/shared-run/graph", viewer); code != 200 || len(v.Steps) != 2 || len(v.ChildSessions) != 1 {
		t.Fatalf("new membership: %d %+v %+v", code, v.Steps, v.ChildSessions)
	}
	if got := adminGet(s, "/api/admin/sessions/shared-run/graph?from=2020-01-01T00:00:00Z", bootstrap); got.Code != 400 {
		t.Fatalf("range over 90 days: %d", got.Code)
	}

	// A reused request ID (same trace and key) keeps one agent row per
	// event: neither event shows the other's labels.
	for i, agent := range []string{"first", "second"} {
		at := now.Add(time.Duration(10+i) * time.Millisecond)
		if err := db.Record(ctx, store.UsageEvent{At: at, RequestID: "reused", TraceID: "r", KeyID: "test", Team: "platform", Operation: "chat", Model: "public", Status: 200, SessionID: "reuse-run"}); err != nil {
			t.Fatal(err)
		}
		if err := db.RecordAgentStep(ctx, store.AgentStep{Kind: store.AgentStepUsage, RequestID: "reused", TraceID: "r", KeyID: "test", Team: "platform", SessionID: "reuse-run", AgentID: agent, EventAt: at, ObservedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	if code := decode("/api/admin/sessions/reuse-run/graph", bootstrap); code != 200 || len(v.Steps) != 2 || *v.Steps[0].AgentID != "first" || *v.Steps[1].AgentID != "second" {
		t.Fatalf("reused request ID: %d %+v", code, v.Steps)
	}

	// Retention: once usage older than a step is gone, the step goes too.
	old := time.Now().UTC().Add(-48 * time.Hour)
	if err := db.RecordAgentStep(ctx, store.AgentStep{Kind: store.AgentStepUsage, RequestID: "ancient", TraceID: "t", KeyID: "test", SessionID: "old-run", ObservedAt: old}); err != nil {
		t.Fatal(err)
	}
	n, err := db.PurgeOrphanAgentSteps(ctx, 1000, 0)
	if err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if n, err = db.PurgeOrphanAgentSteps(ctx, 1000, 0); err != nil || n != 0 {
		t.Fatalf("purge removed live steps: %d %v", n, err)
	}
	// A tool row follows an active retention policy, not the 90-day floor.
	if err := db.RecordAgentStep(ctx, store.AgentStep{Kind: store.AgentStepTool, RequestID: "old-tool", TraceID: "t", KeyID: "test", Team: "platform", SessionID: "old-run", ToolName: "lookup", ObservedAt: time.Now().Add(-10 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if n, err = db.PurgeOrphanAgentSteps(ctx, 1000, 0); err != nil || n != 0 {
		t.Fatalf("preserved metadata purged a tool row: %d %v", n, err)
	}
	if n, err = db.PurgeOrphanAgentSteps(ctx, 1000, 7); err != nil || n != 1 {
		t.Fatalf("7-day retention kept a 10-day tool row: %d %v", n, err)
	}
	c.Features["session_tracking"] = false
	if got := adminGet(s, "/api/admin/sessions/run-1/graph", bootstrap); got.Code != 404 {
		t.Fatalf("session_tracking off: %d", got.Code)
	}
}

// TestAgentToolStepThroughMCPPostgres records an MCP tool execution of a
// session as a tool step, by grant name only, and shows it in the graph.
func TestAgentToolStepThroughMCPPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, _, _ := mcpExecutionFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	for _, feature := range []string{"ui", "usage_analytics", "request_logs", "session_tracking", "agent_sessions"} {
		c.Features[feature] = true
	}
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/v1/mcp/servers/internal/tools/call", strings.NewReader(`{"name":"lookup","arguments":{"city":"private-argument-city"}}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Gateway-Session-Id", "tool-run")
	r.Header.Set(agentIDHeader, "planner")
	r.Header.Set("X-Request-Id", "tool-step-1")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
	s.awaitAfterResponse(context.Background())
	if w.Code != 200 {
		t.Fatalf("tool call: %d %s", w.Code, w.Body.String())
	}
	records, err := db.AgentSessionGraph(context.Background(), "tool-run", nil, time.Now().Add(-time.Hour), time.Now().Add(time.Minute))
	if err != nil || len(records.Steps) != 1 {
		t.Fatalf("graph: %v %+v", err, records.Steps)
	}
	st := records.Steps[0]
	if st.Kind != store.AgentStepTool || st.ToolName != "lookup" || st.ToolServer != "internal" || st.AgentID != "planner" || st.Team != "platform" || st.Status != 200 || st.RequestID != "tool-step-1" || st.SpanID == "" {
		t.Fatalf("tool step: %+v", st)
	}
	body, _ := json.Marshal(buildAgentGraph("tool-run", time.Now(), time.Now(), records))
	for _, secret := range []string{"private-argument-city", "synthetic-private-tool-result"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("graph carries tool content: %s", secret)
		}
	}
}
