package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Coding-agent runs recognized from traffic alone, on both span
// engines, with two organizations: recognition from real client request
// shapes, the run list and thread, subagent branches, the compaction
// divider, task capture by the content ladder, the transcript ingest and
// the organization rule.

type agentRunsPage struct {
	Runs []struct {
		TeamID      string `json:"team_id"`
		RunID       string `json:"run_id"`
		Agent       string `json:"agent"`
		AgentType   string `json:"agent_type"`
		RunBasis    string `json:"run_basis"`
		ParentRunID string `json:"parent_run_id"`
		ParentBasis string `json:"parent_basis"`
		ModelCalls  int    `json:"model_calls"`
		ToolSteps   int    `json:"tool_steps"`
		Turns       int    `json:"turns"`
		Compactions int    `json:"compactions"`
		Children    int    `json:"children"`
		Task        struct {
			State string `json:"state"`
			Text  string `json:"text"`
		} `json:"task"`
	} `json:"runs"`
	NextCursor string   `json:"next_cursor"`
	Agents     []string `json:"agents"`
}

type agentThread struct {
	Run struct {
		RunID       string `json:"run_id"`
		TeamID      string `json:"team_id"`
		ParentRunID string `json:"parent_run_id"`
		Task        struct {
			State string `json:"state"`
			Text  string `json:"text"`
		} `json:"task"`
	} `json:"run"`
	Parent *struct {
		RunID string `json:"run_id"`
	} `json:"parent"`
	Branches []struct {
		RunID       string `json:"run_id"`
		ParentBasis string `json:"parent_basis"`
		AgentType   string `json:"agent_type"`
	} `json:"branches"`
	Steps []struct {
		Kind      string `json:"kind"`
		RunID     string `json:"run_id"`
		Source    string `json:"source"`
		Basis     string `json:"basis"`
		Class     string `json:"class"`
		Tool      string `json:"tool"`
		TurnStart bool   `json:"turn_start"`
		RequestID string `json:"request_id"`
		Model     string `json:"model"`
	} `json:"steps"`
	Source         string `json:"source"`
	ToolNamesShown bool   `json:"tool_names_shown"`
}

func (t agentThread) kinds(runID string) string {
	var out []string
	for _, s := range t.Steps {
		if runID != "" && s.RunID != runID {
			continue
		}
		k := s.Kind
		if s.Tool != "" {
			k += ":" + s.Tool
		}
		if s.Class != "" && s.Class != "main" {
			k += "(" + s.Class + ")"
		}
		out = append(out, k)
	}
	return strings.Join(out, " ")
}

// agentCall sends a captured client request through the gateway: its own
// headers, and its conversation reduced to the parts every dialect
// translation accepts (text, tool calls and tool results).
func (l *ladderLab) agentCall(token, fixture, requestID string, headers ...string) *httptest.ResponseRecorder {
	l.t.Helper()
	h, dialect, body := loadAgentFixture(l.t, fixture)
	for i := 0; i+1 < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	if dialect != "messages" && dialect != "chat" {
		l.t.Fatalf("fixture %s: dialect %s is not sent by this lab", fixture, dialect)
	}
	out := map[string]any{"model": "public"}
	path := "/v1/chat/completions"
	if dialect == "messages" {
		path = "/v1/messages"
		out["max_tokens"] = 64
		out["system"] = json.RawMessage(body["system"])
		out["metadata"] = json.RawMessage(body["metadata"])
		if len(body["metadata"]) == 0 {
			delete(out, "metadata")
		}
		var messages []map[string]json.RawMessage
		_ = json.Unmarshal(body["messages"], &messages)
		kept := []map[string]json.RawMessage{}
		for _, m := range messages {
			if string(m["role"]) == `"system"` {
				continue
			}
			var blocks []map[string]json.RawMessage
			if json.Unmarshal(m["content"], &blocks) == nil {
				for _, b := range blocks {
					delete(b, "cache_control")
				}
				m["content"], _ = json.Marshal(blocks)
			}
			kept = append(kept, map[string]json.RawMessage{"role": m["role"], "content": m["content"]})
		}
		out["messages"] = kept
	} else {
		out["messages"] = json.RawMessage(body["messages"])
	}
	w := l.agentPost(token, path, requestID, h, out)
	if w.Code != 200 {
		l.t.Fatalf("%s as %s: %d %s", fixture, requestID, w.Code, w.Body.String())
	}
	return w
}

// agentPost sends one request with a client's headers and answers whatever
// the gateway did.
func (l *ladderLab) agentPost(token, path, requestID string, h http.Header, body any) *httptest.ResponseRecorder {
	l.t.Helper()
	w := l.agentPostAnswered(token, path, requestID, h, body)
	l.s.awaitAfterResponse(context.Background())
	return w
}

// agentPostAnswered is agentPost returning once the answer is complete,
// before the request's records written after it.
func (l *ladderLab) agentPostAnswered(token, path, requestID string, h http.Header, body any) *httptest.ResponseRecorder {
	l.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", path, strings.NewReader(string(raw)))
	for name, values := range h {
		r.Header[name] = values
	}
	r.Header.Set("Content-Type", "application/json")
	if path == "/v1/messages" {
		r.Header.Set("x-api-key", token)
		r.Header.Set("anthropic-version", "2023-06-01")
	} else {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("X-Request-Id", requestID)
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

// traceJSON is the trace view of a request, once its spans are stored and
// done says they are all there.
func (l *ladderLab) traceJSON(requestID, team string, done func(string) bool) string {
	l.t.Helper()
	var body string
	l.waitFor("the trace of "+requestID, func() bool {
		traceID, _, _, err := l.s.traceOfRequest(l.t.Context(), requestID, []string{team})
		if err != nil {
			return false
		}
		body = adminGet(l.s, "/api/v1/admin/traces/"+traceID, l.admin).Body.String()
		return done(body)
	})
	return body
}

func (l *ladderLab) runs(cookie, query string) (int, agentRunsPage, string) {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin/agent-runs?"+query, cookie)
	var p agentRunsPage
	_ = json.Unmarshal(got.Body.Bytes(), &p)
	return got.Code, p, got.Body.String()
}

func (l *ladderLab) thread(cookie, runID, team string) (int, agentThread, string) {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin/agent-runs/"+runID+"?team="+team, cookie)
	var v agentThread
	_ = json.Unmarshal(got.Body.Bytes(), &v)
	return got.Code, v, got.Body.String()
}

func TestAgentRunsPostgres(t *testing.T)           { runAgentRuns(t, false) }
func TestAgentRunsPostgresClickHouse(t *testing.T) { runAgentRuns(t, true) }

func runAgentRuns(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"agent_sessions", "anthropic_messages", traceExplorerFlag} {
			c.Features[f] = true
		}
		for i := range c.Models {
			if c.Models[i].ID == "public" {
				c.Models[i].Capabilities = []string{"chat", "messages"}
			}
		}
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "route:messages")
		}
	})
	const (
		claudeA = "0f025c3f-1934-47ed-9a4e-5e16e68e1d95"
		claudeB = "5d07fafa-aab3-41f4-acf6-e15afe349e63"
		subB    = claudeB + ".a08f93fe0336a5637"
	)

	// --- 0. The flag off: nothing is recognized, the API answers 404. ---
	l.agentCall(testToken, "claude-code-first-request-hint-headers", "off-1")
	l.waitFor("the usage row of off-1", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='off-1'`) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs`) + l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='off-1' AND session_id IS NOT NULL`); n != 0 {
		t.Fatal("a run was recognized with the flag off", n)
	}
	for _, path := range []string{"/api/v1/admin/agent-runs", "/api/v1/admin/agent-runs/" + claudeA} {
		if got := adminGet(l.s, path, l.admin); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatal("flag off", path, got.Code, got.Body.String())
		}
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[agentRecognitionFlag] = true })

	// --- 1. Real client shapes, nothing set up on the client. ---
	// One Claude Code run: a first call, the call that reports a tool step,
	// and a second prompt in the same session.
	l.agentCall(testToken, "claude-code-first-request-hint-headers", "a-1")
	l.agentCall(testToken, "claude-code-tool-step", "a-2")
	l.agentCall(testToken, "claude-code-continue-second-prompt", "a-3")
	// Another: it spawns a subagent, is compacted and goes on.
	l.agentCall(testToken, "claude-code-main-after-agent-spawn", "b-1")
	l.agentCall(testToken, "claude-code-subagent-request", "b-sub")
	l.agentCall(testToken, "claude-code-compaction-request-manual", "b-compact")
	l.agentCall(testToken, "claude-code-first-request-after-compaction", "b-2")
	// A client that sends no run ID, in both organizations with the same
	// bytes; and one that names its own.
	l.agentCall(testToken, "pi-chat-first-request", "pi-acme-1")
	l.agentCall(testToken, "pi-chat-tool-step", "pi-acme-2")
	l.agentCall(globexToken, "pi-chat-first-request", "pi-globex-1")
	l.agentCall(testToken, "opencode-chat-first-request", "oc-1")
	l.agentCall(testToken, "opencode-chat-aux-title", "oc-title")
	// An SDK call is no run.
	if w := l.send(testToken, "POST", "/v1/chat/completions", "plain-1", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`); w.Code != 200 {
		t.Fatal("plain", w.Code, w.Body.String())
	}
	l.waitFor("the runs", func() bool {
		return l.count(`SELECT coalesce(sum(model_calls),0) FROM gateway_agent_runs`) == 12
	})
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='plain-1' AND session_id IS NOT NULL`); n != 0 {
		t.Fatal("an SDK call joined a run")
	}
	// The request log, the agent step and the run agree on the session.
	if n := l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_agent_steps a ON a.request_id=e.request_id AND a.session_id=e.session_id WHERE e.request_id IN('a-1','a-2','a-3') AND e.session_id=$1 AND a.agent_id='claude-code'`, claudeA); n != 3 {
		t.Fatal("request log and agent steps of the run", n)
	}
	// Nothing of the conversation is stored: no task text with task_capture off.
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs WHERE task_ciphertext IS NOT NULL OR task_chars<>0`); n != 0 {
		t.Fatal("task text stored with task_capture off", n)
	}
	var stored string
	_ = l.sql.QueryRow(ctx, `SELECT string_agg(row_to_json(r)::text,' ') FROM gateway_agent_runs r`).Scan(&stored)
	if strings.Contains(stored, "flaky") || strings.Contains(stored, "login test") {
		t.Fatal("conversation text in the run table")
	}

	// The list: roots only by default, the subagent under its parent.
	code, page, raw := l.runs(l.admin, "")
	if code != 200 {
		t.Fatal("list", code, raw)
	}
	byRun := map[string]int{}
	for i, r := range page.Runs {
		byRun[r.TeamID+"/"+r.RunID] = i
		if r.Task.State != "hash_only" || r.Task.Text != "" {
			t.Fatalf("task of %s with task_capture off: %+v", r.RunID, r.Task)
		}
	}
	a, okA := byRun[l.acmeTeam+"/"+claudeA]
	b, okB := byRun[l.acmeTeam+"/"+claudeB]
	if !okA || !okB || len(page.Runs) != 5 {
		t.Fatalf("list has %d runs: %s", len(page.Runs), raw)
	}
	if r := page.Runs[a]; r.Agent != "claude-code" || r.RunBasis != "client" || r.ModelCalls != 3 || r.ToolSteps != 1 || r.Turns != 2 || r.Compactions != 0 || r.Children != 0 {
		t.Fatalf("run A: %+v", r)
	}
	if r := page.Runs[b]; r.ModelCalls != 3 || r.ToolSteps != 1 || r.Turns != 1 || r.Compactions != 1 || r.Children != 1 {
		t.Fatalf("run B: %+v", r)
	}
	if _, listed := byRun[l.acmeTeam+"/"+subB]; listed {
		t.Fatal("a subagent is listed among the roots")
	}
	if strings.Join(page.Agents, ",") != "claude-code,opencode,pi" {
		t.Fatal("agents", page.Agents)
	}
	if _, all, _ := l.runs(l.admin, "scope=all&agent=claude-code"); len(all.Runs) != 3 {
		t.Fatal("scope=all, agent=claude-code", len(all.Runs))
	}
	if _, one, _ := l.runs(l.admin, "limit=1"); len(one.Runs) != 1 || one.NextCursor == "" {
		t.Fatal("first page")
	} else if _, two, _ := l.runs(l.admin, "limit=5&cursor="+one.NextCursor); len(two.Runs) != 4 || two.NextCursor != "" || two.Runs[0].RunID == one.Runs[0].RunID {
		t.Fatal("second page", len(two.Runs), two.NextCursor)
	}
	for _, bad := range []string{"scope=x", "limit=0", "cursor=!!", "from=yesterday", "from=2026-01-01T00:00:00Z&to=2025-01-01T00:00:00Z"} {
		if code, _, _ := l.runs(l.admin, bad); code != 400 {
			t.Fatal("accepted", bad, code)
		}
	}

	// The derived run: the same bytes under each organization are two
	// runs with two IDs, and the title call of the client that names its
	// run joined it without counting a turn.
	var piAcme, piGlobex string
	for _, r := range page.Runs {
		if r.Agent == "pi" && r.TeamID == l.acmeTeam {
			piAcme = r.RunID
			if r.RunBasis != "derived" || r.ModelCalls != 2 || r.ToolSteps != 1 || !strings.HasPrefix(r.RunID, "derived-") {
				t.Fatalf("derived run: %+v", r)
			}
		}
		if r.Agent == "pi" && r.TeamID == l.globTeam {
			piGlobex = r.RunID
		}
		if r.Agent == "opencode" && (r.ModelCalls != 2 || r.Turns != 1) {
			t.Fatalf("opencode run: %+v", r)
		}
	}
	if piAcme == "" || piGlobex == "" || piAcme == piGlobex {
		t.Fatal("derived runs of the two organizations", piAcme, piGlobex)
	}

	// --- 2. The thread, from the spans of the selected engine. ---
	l.waitFor("the spans of the runs", func() bool {
		_, v, _ := l.thread(l.admin, claudeB, l.acmeTeam)
		_, va, _ := l.thread(l.admin, claudeA, l.acmeTeam)
		return len(v.Steps) >= 6 && len(va.Steps) >= 4
	})
	wantSource := "database"
	if analyticsStore {
		wantSource = "analytics_store"
	}
	_, ta, raw := l.thread(l.admin, claudeA, l.acmeTeam)
	if ta.kinds("") != "model_call model_call tool:Bash model_call" || ta.Source != wantSource || !ta.ToolNamesShown {
		t.Fatal("thread A:", ta.kinds(""), ta.Source, raw)
	}
	if !ta.Steps[0].TurnStart || ta.Steps[1].TurnStart || !ta.Steps[3].TurnStart || ta.Steps[2].Basis != "reported" || ta.Steps[0].Basis != "observed" || ta.Steps[0].RequestID != "a-1" || ta.Steps[0].Model == "" {
		t.Fatalf("thread A steps: %+v", ta.Steps)
	}
	_, tb, raw := l.thread(l.admin, claudeB, l.acmeTeam)
	if got := tb.kinds(claudeB); got != "model_call tool:Agent model_call(compaction) compaction model_call" {
		t.Fatal("thread B, main:", got, raw)
	}
	if got := tb.kinds(subB); got != "model_call(subagent)" {
		t.Fatal("thread B, branch:", got)
	}
	if len(tb.Branches) != 1 || tb.Branches[0].RunID != subB || tb.Branches[0].ParentBasis != "client" || tb.Branches[0].AgentType != "general-purpose" {
		t.Fatalf("branches: %+v", tb.Branches)
	}
	if _, sub, _ := l.thread(l.admin, subB, l.acmeTeam); sub.Parent == nil || sub.Parent.RunID != claudeB || sub.Run.ParentRunID != claudeB {
		t.Fatalf("the branch names its parent: %+v", sub.Parent)
	}
	// The request span carries the run; the tool step is a span of its own.
	traceID, spanID, _, terr := l.s.traceOfRequest(t.Context(), "a-2", []string{l.acmeTeam})
	if terr != nil {
		t.Fatal(terr)
	}
	got := adminGet(l.s, "/api/v1/admin/traces/"+traceID, l.admin)
	for _, want := range []string{`"client":"claude-code"`, `"basis":"client"`, `"tool_steps":1`, `"subkind":"client_tool"`, `"name":"client tool"`, `"tool":"Bash"`, `"reported_by":"client"`, `"session_id":"` + claudeA + `"`, spanID} {
		if !strings.Contains(got.Body.String(), want) {
			t.Fatal("trace of a-2 lacks", want, got.Body.String())
		}
	}
	if strings.Contains(got.Body.String(), "flaky") || strings.Contains(got.Body.String(), "echo hi") {
		t.Fatal("conversation text on a span")
	}
	// The explorer's agent field finds the run's requests.
	if code, p, raw := l.explore(l.admin, q("spans", "agent:claude-code span.kind:request")); code != 200 || len(p.Data) != 7 {
		t.Fatal("agent:claude-code", code, len(p.Data), raw)
	}

	// --- 3. Organizations. ---
	// Each organization reads its own runs; a foreign run answers like a
	// missing one, by ID and with the team named.
	if _, p, _ := l.runs(l.orgAdmin, "scope=all"); len(p.Runs) != 5 {
		t.Fatal("acme's organization admin", len(p.Runs))
	}
	if _, p, _ := l.runs(l.globexUser, "scope=all"); len(p.Runs) != 1 || p.Runs[0].RunID != piGlobex || strings.Join(p.Agents, ",") != "pi" {
		t.Fatalf("globex's member: %+v", p)
	}
	for _, path := range []string{claudeA + "?team=", claudeA + "?team=" + l.acmeTeam, piAcme + "?team="} {
		if got := adminGet(l.s, "/api/v1/admin/agent-runs/"+path, l.globexUser); got.Code != 404 {
			t.Fatal("globex read acme's run", path, got.Code)
		}
	}
	if code, _, _ := l.runs(l.globexUser, "team="+l.acmeTeam); code != 403 {
		t.Fatal("a foreign team filter", code)
	}
	if got := adminGet(l.s, "/api/v1/admin/agent-runs/no-such-run", l.admin); got.Code != 404 {
		t.Fatal("missing run", got.Code)
	}

	// --- 4. The task text: only under task_capture, read by the ladder. ---
	editLiveConfig(l.s, func(c *config.Config) { c.AgentRecognition.TaskCapture = config.AgentTaskCapturePreview })
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+l.acmeTeam, `{"purposes":["audit"],"max_bytes":4096}`); got.Code != 200 {
		t.Fatal("policy", got.Code, got.Body.String())
	}
	l.s.contentCache.invalidate()
	// A new run of each organization: Acme has a capture policy, Globex has
	// none. A run recorded before keeps its hash alone.
	l.agentCall(testToken, "opencode-chat-first-request", "task-acme", "x-opencode-session-id", "ses_task_acme")
	l.agentCall(globexToken, "opencode-chat-first-request", "task-globex", "x-opencode-session-id", "ses_task_globex")
	l.agentCall(testToken, "opencode-chat-tool-step", "oc-2")
	l.waitFor("the runs with a task", func() bool {
		return l.count(`SELECT count(*) FROM gateway_agent_runs WHERE run_id IN('ses_task_acme','ses_task_globex')`) == 2 && l.count(`SELECT model_calls FROM gateway_agent_runs WHERE run_id='ses_def35df79ffeFv16TWzzuSN2GO'`) == 3
	})
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs WHERE task_ciphertext IS NOT NULL`); n != 1 {
		t.Fatal("runs with task text (Acme's new run only)", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs WHERE run_id='ses_task_acme' AND task_chars=26 AND task_expires_at>now()+interval '29 days' AND position('flaky' in encode(task_ciphertext,'escape'))=0 AND position('flaky' in row_to_json(gateway_agent_runs)::text)=0`); n != 1 {
		t.Fatal("the task is sealed, with the policy's retention")
	}
	// The same task hashes alike in one team and differently in another.
	if n := l.count(`SELECT count(DISTINCT task_hash) FROM gateway_agent_runs WHERE agent='opencode'`); n != 2 {
		t.Fatal("task hashes of the opencode runs (one per team)", n)
	}
	structureOnlyID, structureOnly := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	noneID, none := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	// The ceiling double hides the store's organization lookup, so it
	// stays only while the readers below are checked.
	identities := l.s.identityRepository()
	l.s.SetIdentityRepository(&ceilingRepository{Repository: identities, ceilings: map[string][]string{
		structureOnlyID: {"session:read", "config:read", "logs:read", permContentStructure},
		noneID:          {"session:read", "config:read", "logs:read"},
	}}, 4)
	taskOf := func(cookie, run string) (string, string) {
		_, p, raw := l.runs(cookie, "scope=all&run="+run)
		if len(p.Runs) != 1 {
			t.Fatal("run", run, raw)
		}
		return p.Runs[0].Task.State, p.Runs[0].Task.Text
	}
	audits := func() int {
		return l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='agent_run_task.read' AND target_id=$1`, "run:ses_task_acme team:"+l.acmeTeam+" view:sent")
	}
	if state, text := taskOf(l.acmeUser, "ses_task_acme"); state != "shown" || text != `"Fix the flaky login test"` {
		t.Fatal("a team administrator reads the task", state, text)
	}
	if audits() != 1 {
		t.Fatal("the read was not audited", audits())
	}
	for name, cookie := range map[string]string{"structure only": structureOnly, "no content permission": none} {
		if state, text := taskOf(cookie, "ses_task_acme"); state != "withheld" || text != "" {
			t.Fatal(name, "read the task:", state, text)
		}
	}
	if audits() != 1 {
		t.Fatal("a withheld task was audited as read")
	}
	if state, _ := taskOf(l.admin, "ses_task_globex"); state != "hash_only" {
		t.Fatal("a team without a capture policy kept its task", state)
	}
	if state, _ := taskOf(l.admin, "ses_def35df79ffeFv16TWzzuSN2GO"); state != "hash_only" {
		t.Fatal("a run recorded before task capture got a task", state)
	}
	// The thread shows it too, audited again; tool names follow
	// content_structure:read.
	if _, v, _ := l.thread(l.acmeUser, "ses_task_acme", l.acmeTeam); v.Run.Task.State != "shown" || audits() != 2 {
		t.Fatal("thread task", v.Run.Task.State, audits())
	}
	if _, v, _ := l.thread(none, claudeA, l.acmeTeam); v.ToolNamesShown || strings.Contains(v.kinds(""), "Bash") || v.kinds("") != "model_call model_call tool model_call" {
		t.Fatal("tool names without content_structure:read:", v.kinds(""))
	}
	// The trace view and the explorer keep the same rule: no tool name
	// without content_structure:read.
	if got := adminGet(l.s, "/api/v1/admin/traces/"+traceID, none); got.Code != 200 || strings.Contains(got.Body.String(), "Bash") || strings.Contains(got.Body.String(), "toolu_") || !strings.Contains(got.Body.String(), `"subkind":"client_tool"`) {
		t.Fatal("tool name in the trace view without content_structure:read", got.Code, got.Body.String())
	}
	if code, _, raw := l.explore(none, q("spans", "span.kind:tool")); code != 200 || strings.Contains(raw, "Bash") || strings.Contains(raw, "Grep") {
		t.Fatal("tool name in the explorer without content_structure:read", code, raw)
	}
	if _, v, _ := l.thread(structureOnly, claudeA, l.acmeTeam); !v.ToolNamesShown || !strings.Contains(v.kinds(""), "tool:Bash") {
		t.Fatal("tool names with content_structure:read:", v.kinds(""))
	}
	l.s.SetIdentityRepository(identities, 4)
	// A content key rotation counts the task as a record and moves
	// it: the text is read under the new key, and the old one is free.
	t.Setenv("TEST_VIEWS_CONTENT_KEY_NEXT", strings.Repeat("6d", 32))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ContentEncryptionKeyEnv, c.Storage.ContentEncryptionPreviousKeyEnv = "TEST_VIEWS_CONTENT_KEY_NEXT", "TEST_VIEWS_CONTENT_KEY"
	})
	keys, err := config.ContentEncryptionKeys(l.s.config.Load().Storage)
	if err != nil || len(keys) != 2 {
		t.Fatal("content keys", err, len(keys))
	}
	usage, err := l.db.ContentKeyUsage(ctx)
	captures := int64(l.count(`SELECT count(*) FROM gateway_content_captures`))
	if err != nil || len(usage) != 1 || usage[0].Ref != keys[1].Ref || usage[0].Records != captures+1 {
		t.Fatalf("key usage before the rewrap: %+v %v", usage, err)
	}
	if refs, err := l.db.LiveContentKeyRefs(ctx); err != nil || len(refs) != 1 || refs[0] != keys[1].Ref {
		t.Fatal("live key references", refs, err)
	}
	opts := store.ContentRewrapOptions{BatchSize: 10, RequestID: "rewrap-test", LockTimeout: time.Second}
	if res, err := l.db.RewrapAgentRunTasks(ctx, keys[0].Ref, opts, AgentTaskRewrapTransform(keys)); err != nil || res.Pending != 1 || res.Rewrapped != 0 {
		t.Fatalf("rewrap check: %+v %v", res, err)
	}
	opts.Apply = true
	if res, err := l.db.RewrapAgentRunTasks(ctx, keys[0].Ref, opts, AgentTaskRewrapTransform(keys)); err != nil || res.Rewrapped != 1 || res.AlreadyCurrent != 1 || res.Unreadable+res.UnknownKey != 0 {
		t.Fatalf("rewrap: %+v %v", res, err)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Storage.ContentEncryptionPreviousKeyEnv = "" })
	if state, text := taskOf(l.acmeUser, "ses_task_acme"); state != "shown" || text != `"Fix the flaky login test"` {
		t.Fatal("the task under the new key", state, text)
	}
	// Erasing the team's captured content erases the task text with it, and
	// a later run keeps its own.
	if got := l.asAdmin("POST", "/api/v1/admin/content-captures/delete", `{"team":"`+l.acmeTeam+`"}`); got.Code != 200 {
		t.Fatal("erase", got.Code, got.Body.String())
	}
	if state, text := taskOf(l.admin, "ses_task_acme"); state != "hash_only" || text != "" {
		t.Fatal("task after the team's content was erased", state, text)
	}
	l.agentCall(testToken, "opencode-chat-first-request", "task-acme-2", "x-opencode-session-id", "ses_task_acme")
	l.agentCall(testToken, "opencode-chat-first-request", "task-acme-3", "x-opencode-session-id", "ses_later_task")
	l.waitFor("the run after the erasure", func() bool {
		return l.count(`SELECT count(*) FROM gateway_agent_runs WHERE run_id='ses_later_task' AND task_ciphertext IS NOT NULL`) == 1
	})
	if state, _ := taskOf(l.admin, "ses_task_acme"); state != "hash_only" {
		t.Fatal("an erased task came back with the run's next request", state)
	}
	if _, err := l.sql.Exec(ctx, `UPDATE gateway_agent_runs SET task_expires_at=now()-interval '1 hour' WHERE run_id='ses_later_task'`); err != nil {
		t.Fatal(err)
	}
	if state, text := taskOf(l.admin, "ses_later_task"); state != "expired" || text != "" {
		t.Fatal("expired task", state, text)
	}
	// Past its retention the text is gone for every reader, then purged.
	l.s.runAgentRunRetention(ctx)
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs WHERE task_ciphertext IS NOT NULL OR task_key_ref IS NOT NULL`); n != 0 {
		t.Fatal("expired task text was not purged", n)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.AgentRecognition.TaskCapture = "" })

	// --- 5. Transcript ingest over OTLP. ---
	span := func(trace, id, parent, op string, start int, attrs ...string) string {
		list := []string{`{"key":"gen_ai.operation.name","value":{"stringValue":"` + op + `"}}`}
		for i := 0; i+1 < len(attrs); i += 2 {
			if strings.HasPrefix(attrs[i+1], "#") {
				list = append(list, `{"key":"`+attrs[i]+`","value":{"intValue":"`+attrs[i+1][1:]+`"}}`)
			} else {
				list = append(list, `{"key":"`+attrs[i]+`","value":{"stringValue":"`+attrs[i+1]+`"}}`)
			}
		}
		at := time.Now().Add(-time.Minute).Add(time.Duration(start) * time.Second)
		p := ""
		if parent != "" {
			p = `"parentSpanId":"` + parent + `",`
		}
		return fmt.Sprintf(`{"traceId":"%s","spanId":"%s",%s"name":"anything a client writes","kind":1,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[%s],"status":{"code":1}}`, trace, id, p, at.UnixNano(), at.Add(time.Second).UnixNano(), strings.Join(list, ","))
	}
	const upTrace = "aaaabbbbccccddddeeeeffff00001111"
	secret := "TRANSCRIPT-SECRET-TEXT"
	upload := func(spans ...string) string {
		return `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeSpans":[{"scope":{"name":"plugin"},"spans":[` + strings.Join(spans, ",") + `]}]}]}`
	}
	transcript := upload(
		span(upTrace, "1111111111111111", "", "invoke_agent", 0, "gen_ai.conversation.id", claudeA, "gen_ai.agent.name", "claude-code", "gen_ai.agent.id", claudeA, "gen_ai.input.messages", secret),
		span(upTrace, "2222222222222222", "1111111111111111", "chat", 1, "gen_ai.conversation.id", claudeA, "gen_ai.agent.name", "claude-code", "gen_ai.request.model", "claude-test", "gen_ai.usage.input_tokens", "#20", "gen_ai.usage.output_tokens", "#8", "gen_ai.output.messages", secret),
		span(upTrace, "3333333333333333", "1111111111111111", "execute_tool", 2, "gen_ai.conversation.id", claudeA, "gen_ai.tool.name", "Grep", "gen_ai.tool.call.id", "toolu_up_1", "gen_ai.tool.call.arguments", secret, "gen_ai.tool.call.result", secret),
		span(upTrace, "4444444444444444", "1111111111111111", "invoke_agent", 3, "gen_ai.conversation.id", claudeA, "gen_ai.agent.name", "Explore", "gen_ai.agent.id", "abc"),
		span(upTrace, "5555555555555555", "4444444444444444", "chat", 4, "gen_ai.conversation.id", claudeA, "gen_ai.agent.name", "Explore", "gen_ai.agent.id", "abc", "gen_ai.request.model", "claude-test"),
		span(upTrace, "6666666666666666", "", "compaction", 5, "gen_ai.conversation.id", claudeA, "gen_ai.agent.id", claudeA),
		span(upTrace, "7777777777777777", "", "chat", 6),                                             // no conversation
		span(upTrace, "8888888888888888", "", "embeddings", 7, "gen_ai.conversation.id", claudeA),    // not a transcript operation
		span("not-a-trace-id", "9999999999999999", "", "chat", 8, "gen_ai.conversation.id", claudeA), // unusable ID
	)
	post := func(token, contentType, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/traces", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		return w
	}
	// The caller is checked before the flag: with the ingest off or on, no
	// key answers 401 and a key without the scope 403, in the same words, so
	// neither learns whether the ingest is on. Only Globex's key, which
	// holds traces:write, is told.
	editLiveConfig(l.s, func(c *config.Config) {
		for i := range c.Keys {
			if c.Keys[i].ID == "globex" {
				c.Keys[i].Scopes = append(c.Keys[i].Scopes, "traces:write")
			}
		}
	})
	refusals := map[bool][2]string{}
	for _, on := range []bool{false, true} {
		editLiveConfig(l.s, func(c *config.Config) { c.Features[agentTranscriptIngestFlag] = on })
		noKey, noScope := post("not-a-key", "application/json", transcript), post(testToken, "application/json", transcript)
		if noKey.Code != 401 {
			t.Fatal("ingest without a key, flag", on, noKey.Code, noKey.Body.String())
		}
		if noScope.Code != 403 || !strings.Contains(noScope.Body.String(), "scope_forbidden") {
			t.Fatal("ingest without traces:write, flag", on, noScope.Code, noScope.Body.String())
		}
		refusals[on] = [2]string{noKey.Body.String(), noScope.Body.String()}
		if w := post(globexToken, "application/json", `{"resourceSpans":[]}`); on && w.Code != 200 || !on && (w.Code != 404 || !strings.Contains(w.Body.String(), "feature_disabled")) {
			t.Fatal("ingest with the scope, flag", on, w.Code, w.Body.String())
		}
	}
	if refusals[false] != refusals[true] {
		t.Fatal("a refused caller can tell the flag:", refusals)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		for i := range c.Keys {
			if c.Keys[i].ID != "globex" {
				c.Keys[i].Scopes = append(c.Keys[i].Scopes, "traces:write")
			}
		}
	})
	if w := post(testToken, "application/x-protobuf", transcript); w.Code != 415 {
		t.Fatal("protobuf", w.Code)
	}
	if w := post(testToken, "application/json", `{"resourceSpans":`); w.Code != 400 {
		t.Fatal("malformed", w.Code)
	}
	spansBefore := l.count(`SELECT model_calls*1000+tool_steps FROM gateway_agent_runs WHERE run_id=$1`, claudeA)
	w := post(testToken, "application/json", transcript)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"rejectedSpans":"3"`) {
		t.Fatal("ingest", w.Code, w.Body.String())
	}
	stepsOf := func() agentThread {
		_, v, _ := l.thread(l.admin, claudeA, l.acmeTeam)
		return v
	}
	l.waitFor("the transcript's steps", func() bool { return strings.Contains(stepsOf().kinds(""), "transcript_call") })
	up := stepsOf()
	var uploaded []string
	for _, s := range up.Steps {
		if s.Source == "transcript" {
			if s.Basis != "uploaded" {
				t.Fatal("basis of a transcript step", s.Basis)
			}
			k := s.Kind
			if s.Tool != "" {
				k += ":" + s.Tool
			}
			uploaded = append(uploaded, k+"@"+strings.TrimPrefix(s.RunID, claudeA))
		}
	}
	if got := strings.Join(uploaded, " "); got != "turn@ transcript_call@ tool:Grep@ turn@.abc transcript_call@.abc compaction@" {
		t.Fatal("uploaded steps:", got)
	}
	if !strings.Contains(up.kinds(claudeA), "model_call model_call tool:Bash model_call") {
		t.Fatal("the traffic's steps stay:", up.kinds(claudeA))
	}
	if len(up.Branches) != 1 || up.Branches[0].RunID != claudeA+".abc" || up.Branches[0].ParentBasis != "transcript" || up.Branches[0].AgentType != "explore" {
		t.Fatalf("the transcript's branch: %+v", up.Branches)
	}
	// The run the traffic counted keeps its counters; the branch only the
	// transcript knows takes the transcript's.
	if n := l.count(`SELECT model_calls*1000+tool_steps FROM gateway_agent_runs WHERE run_id=$1 AND from_transcript AND from_traffic AND compactions=0`, claudeA); n != spansBefore {
		t.Fatal("counters of a run the traffic counted", n, spansBefore)
	}
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs WHERE run_id=$1 AND run_basis='transcript' AND model_calls=1 AND turns=1 AND from_transcript AND NOT from_traffic AND agent='claude-code' AND key_id='test'`, claudeA+".abc"); n != 1 {
		t.Fatal("the transcript-only branch")
	}
	// No uploaded content and no uploaded name or ID is stored.
	if code, p, raw := l.explore(l.admin, q("spans", "span.kind:app")); code != 200 || len(p.Data) != 6 || strings.Contains(raw, secret) || strings.Contains(raw, upTrace) || strings.Contains(raw, "anything a client writes") {
		t.Fatal("app spans", code, len(p.Data), raw)
	}
	// The whole session again, as a plugin sends it after the next turn,
	// with one more span: only that one is written.
	more := upload(span(upTrace, "1111111111111111", "", "invoke_agent", 0, "gen_ai.conversation.id", claudeA, "gen_ai.agent.id", claudeA),
		span(upTrace, "2222222222222222", "1111111111111111", "chat", 1, "gen_ai.conversation.id", claudeA),
		span(upTrace, "aaaaaaaaaaaaaaaa", "", "invoke_agent", 9, "gen_ai.conversation.id", claudeA, "gen_ai.agent.id", claudeA))
	if w := post(testToken, "application/json", more); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatal("second upload", w.Code, w.Body.String())
	}
	l.waitFor("the added span", func() bool {
		_, p, _ := l.explore(l.admin, q("spans", "span.kind:app"))
		return len(p.Data) == 7
	})
	// The same upload with another organization's key is that team's own
	// run and spans: it joins nothing of Acme's.
	if w := post(globexToken, "application/json", transcript); w.Code != 200 {
		t.Fatal("globex upload", w.Code, w.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs WHERE run_id=$1 AND team_id=$2 AND run_basis='transcript' AND key_id='globex' AND NOT from_traffic`, claudeA, l.globTeam); n != 1 {
		t.Fatal("globex's transcript run")
	}
	l.waitFor("globex's transcript", func() bool {
		_, v, _ := l.thread(l.globexUser, claudeA, l.globTeam)
		return len(v.Steps) == 6
	})
	if _, v, _ := l.thread(l.globexUser, claudeA, l.globTeam); strings.Contains(v.kinds(""), "model_call") || v.Run.TeamID != l.globTeam {
		t.Fatal("globex's thread shows acme's requests:", v.kinds(""))
	}
	if _, v, _ := l.thread(l.acmeUser, claudeA, l.acmeTeam); len(v.Steps) != len(up.Steps)+1 {
		t.Fatal("acme's thread changed with globex's upload", len(v.Steps), len(up.Steps))
	}
	// Bounds.
	editLiveConfig(l.s, func(c *config.Config) { c.AgentRecognition.TranscriptIngest.MaxSpans = 2 })
	if w := post(testToken, "application/json", transcript); w.Code != 413 || !strings.Contains(w.Body.String(), "too_many_spans") {
		t.Fatal("too many spans", w.Code, w.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.AgentRecognition.TranscriptIngest.MaxSpans, c.AgentRecognition.TranscriptIngest.MaxRequestBytes = 0, 1024
	})
	if w := post(testToken, "application/json", transcript); w.Code != 413 || !strings.Contains(w.Body.String(), "request_too_large") {
		t.Fatal("too large", w.Code, w.Body.String())
	}

	// --- 6. A team that moves keeps its runs in the organization that recorded them. ---
	// A team of its own: one with members of its organization cannot move.
	movable, movableToken := l.team("Movable", l.globex), "gw_movable_token_with_enough_entropy_"+corekit.RandomHex(8)
	hash := sha256.Sum256([]byte(movableToken))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Keys = append(c.Keys, config.Key{ID: "movable", Principal: "movable-app", Kind: "service_account", Team: movable, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	})
	l.agentCall(movableToken, "pi-chat-first-request", "pi-movable-1")
	var before string
	l.waitFor("the movable team's run", func() bool {
		_, p, _ := l.runs(l.admin, "scope=all&team="+movable)
		if len(p.Runs) == 1 {
			before = p.Runs[0].RunID
		}
		return before != ""
	})
	if got := l.asAdmin("PUT", "/api/admin/teams/"+movable+"/organization", `{"organization_id":"`+l.acme+`","version":`+l.teamVersion(movable)+`}`); got.Code != 200 {
		t.Fatal("move", got.Code, got.Body.String())
	}
	if _, p, raw := l.runs(l.orgAdmin, "scope=all&team="+movable); len(p.Runs) != 0 {
		t.Fatal("the new organization's administrator reads what the team recorded under the former one:", raw)
	}
	if got := adminGet(l.s, "/api/v1/admin/agent-runs/"+before+"?team="+movable, l.orgAdmin); got.Code != 404 {
		t.Fatal("a run of the former organization by its ID", got.Code)
	}
	l.agentCall(movableToken, "pi-chat-first-request", "pi-movable-2")
	l.waitFor("the moved team's new run", func() bool {
		_, p, _ := l.runs(l.orgAdmin, "scope=all&team="+movable)
		return len(p.Runs) == 1
	})
	if _, p, _ := l.runs(l.orgAdmin, "scope=all&team="+movable); p.Runs[0].RunID == before || p.Runs[0].ModelCalls != 1 {
		t.Fatalf("the same bytes under the new organization are a new run: %+v", p.Runs[0])
	}
	// A gateway-wide administrator stands above organizations and keeps both.
	if _, p, _ := l.runs(l.admin, "scope=all&agent=pi&team="+movable); len(p.Runs) != 2 {
		t.Fatal("the gateway administrator's view of the moved team", len(p.Runs))
	}
	// The former organization's administrator keeps the run recorded
	// there, in its list, narrowed to the team that left and by its ID,
	// and never the run the team records since. A team role of the former
	// organization reads neither.
	_, formerSecret := l.user(`{"name":"Globex admin","role":"org_admin","organization_id":"` + l.globex + `"}`)
	former, _ := l.login(formerSecret)
	for _, query := range []string{"scope=all", "scope=all&team=" + movable} {
		_, p, raw := l.runs(former, query)
		found := 0
		for _, run := range p.Runs {
			if run.TeamID == movable {
				found++
				if run.RunID != before {
					t.Fatal("the former organization's administrator reads a run recorded after the team left:", raw)
				}
			}
		}
		if found != 1 {
			t.Fatalf("the former organization's administrator, %s: %d runs of the team that left, want the one recorded there: %s", query, found, raw)
		}
	}
	// (Spans are written behind the response: wait for the step.)
	l.waitFor("the steps of the run recorded in the former organization", func() bool {
		_, v, _ := l.thread(former, before, movable)
		return len(v.Steps) > 0
	})
	if code, v, raw := l.thread(former, before, movable); code != 200 || v.Run.RunID != before || v.Run.TeamID != movable || !strings.Contains(v.kinds(""), "model_call") {
		t.Fatal("the former organization's administrator, the run recorded there by its ID:", code, raw)
	}
	_, later, _ := l.runs(l.orgAdmin, "scope=all&team="+movable)
	if code, _, raw := l.thread(former, later.Runs[0].RunID, movable); code != 404 {
		t.Fatal("the former organization's administrator reads a run recorded after the team left:", code, raw)
	}
	if code, p, raw := l.runs(l.globexUser, "scope=all&team="+movable); code != 403 || len(p.Runs) != 0 {
		t.Fatal("a team role of the former organization names the team that left:", code, raw)
	}
	if code, _, raw := l.thread(l.globexUser, before, movable); code != 404 {
		t.Fatal("a team role of the former organization reads the moved team's run:", code, raw)
	}

	// --- 7. An upload counts in the key's requests-per-minute policies. ---
	editLiveConfig(l.s, func(c *config.Config) {
		c.AgentRecognition.TranscriptIngest.MaxRequestBytes = 0
		c.Features["rate_limits"] = true
		c.RatePolicies = []config.RatePolicy{{ID: "ingest-rpm", Subject: "key", SubjectID: "test", RPM: 2}}
	})
	// The counters are per clock minute: the uploads of one check stay in one.
	sameMinute := func() {
		if left := 60 - time.Now().Second(); left < 8 {
			time.Sleep(time.Duration(left) * time.Second)
		}
	}
	sameMinute()
	limited := func(n int) string {
		id := fmt.Sprintf("%016x", 0xabc0+n)
		return upload(span(strings.Repeat("c", 31)+fmt.Sprint(n), id, "", "invoke_agent", 0, "gen_ai.conversation.id", "ses_rate_limited", "gen_ai.agent.id", "ses_rate_limited"))
	}
	for n := 1; n <= 2; n++ {
		if w := post(testToken, "application/json", limited(n)); w.Code != 200 {
			t.Fatal("upload inside the limit", n, w.Code, w.Body.String())
		}
	}
	for n := 3; n <= 4; n++ {
		w := post(testToken, "application/json", limited(n))
		if w.Code != 429 || !strings.Contains(w.Body.String(), "rate_limit_exceeded") || w.Header().Get("Retry-After") == "" {
			t.Fatal("upload past the limit", n, w.Code, w.Header().Get("Retry-After"), w.Body.String())
		}
	}
	// What was refused stored nothing: the run has the two turns let through.
	if n := l.count(`SELECT turns FROM gateway_agent_runs WHERE run_id='ses_rate_limited'`); n != 2 {
		t.Fatal("turns of the rate-limited run", n)
	}
	l.waitFor("the spans of the uploads let through", func() bool {
		_, v, _ := l.thread(l.admin, "ses_rate_limited", l.acmeTeam)
		return len(v.Steps) == 2
	})
	// The counter is the one an inference request of the key counts in, with
	// the answer an inference route gives; another key is not in it.
	if w := l.send(testToken, "POST", "/v1/chat/completions", "rate-chat", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`); w.Code != 429 || !strings.Contains(w.Body.String(), "rate_limit_exceeded") || w.Header().Get("Retry-After") == "" {
		t.Fatal("an inference request of the limited key", w.Code, w.Body.String())
	}
	if w := post(globexToken, "application/json", limited(5)); w.Code != 200 {
		t.Fatal("another key's upload", w.Code, w.Body.String())
	}
	if w := l.send(globexToken, "POST", "/v1/chat/completions", "rate-chat-globex", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`); w.Code != 200 {
		t.Fatal("another key's inference request", w.Code, w.Body.String())
	}
	// A refused caller spends nothing of the limit: authentication and the
	// scope come first.
	editLiveConfig(l.s, func(c *config.Config) {
		c.RatePolicies = []config.RatePolicy{{ID: "ingest-rpm-team", Subject: "team", SubjectID: l.globTeam, RPM: 1}}
	})
	sameMinute()
	if w := post("not-a-key", "application/json", limited(6)); w.Code != 401 {
		t.Fatal("no key under a rate policy", w.Code)
	}
	if w := post(globexToken, "application/json", limited(6)); w.Code != 200 {
		t.Fatal("the team's first upload", w.Code, w.Body.String())
	}
	if w := post(globexToken, "application/json", limited(7)); w.Code != 429 {
		t.Fatal("the team's second upload", w.Code, w.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["rate_limits"] = false
		c.RatePolicies = nil
	})

	// --- 8. Tool steps written as call/output pairs: each counts once. ---
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["openai_responses"] = true
		for i := range c.Models {
			if c.Models[i].ID == "public" {
				c.Models[i].Capabilities = append(c.Models[i].Capabilities, "responses")
			}
		}
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "route:responses")
		}
	})
	const pairsRun = "ses-pairs-0001"
	pairsHeaders, _, pairsBody := loadAgentFixture(t, "pi-responses-first-request")
	pairsHeaders.Set("session_id", pairsRun)
	pairsHeaders.Set("x-client-request-id", pairsRun)
	var pairsInput []json.RawMessage
	if err := json.Unmarshal(pairsBody["input"], &pairsInput); err != nil || len(pairsInput) != 2 {
		t.Fatal("the fixture's input", err, len(pairsInput))
	}
	pair := func(id, name string) []json.RawMessage {
		return []json.RawMessage{json.RawMessage(`{"type":"function_call","call_id":"` + id + `","name":"` + name + `","arguments":"{}"}`), json.RawMessage(`{"type":"function_call_output","call_id":"` + id + `","output":"ok"}`)}
	}
	respond := func(requestID string, items ...[]json.RawMessage) {
		t.Helper()
		input := append([]json.RawMessage{}, pairsInput...)
		for _, it := range items {
			input = append(input, it...)
		}
		if w := l.agentPost(testToken, "/v1/responses", requestID, pairsHeaders, map[string]any{"model": "public", "input": input}); w.Code != 200 {
			t.Fatal(requestID, w.Code, w.Body.String())
		}
	}
	pairsState := func() int {
		return l.count(`SELECT coalesce(sum(model_calls*1000000+tool_steps*1000+cardinality(counted_call_ids)),0) FROM gateway_agent_runs WHERE run_id=$1 AND team_id=$2`, pairsRun, l.acmeTeam)
	}
	toolSpans := func(requestID string, want int) string {
		t.Helper()
		body := l.traceJSON(requestID, l.acmeTeam, func(body string) bool { return strings.Count(body, `"subkind":"client_tool"`) >= want })
		if n := strings.Count(body, `"subkind":"client_tool"`); n != want {
			t.Fatalf("%s has %d client tool spans, want %d: %s", requestID, n, want, body)
		}
		return body
	}
	respond("pairs-1")
	// Two tools of one model answer, each call next to its result: both are
	// steps of this request, each a span.
	respond("pairs-2", pair("call_p1", "read"), pair("call_p2", "bash"))
	if got := pairsState(); got != 2002002 {
		t.Fatal("after the request with two pairs", got)
	}
	if body := toolSpans("pairs-2", 2); !strings.Contains(body, `"tool_steps":2`) || !strings.Contains(body, `"tool":"read"`) || !strings.Contains(body, `"tool":"bash"`) {
		t.Fatal("trace of pairs-2", body)
	}
	// The next request sends them again with one more pair: one step more.
	respond("pairs-3", pair("call_p1", "read"), pair("call_p2", "bash"), pair("call_p3", "edit"))
	if got := pairsState(); got != 3003003 {
		t.Fatal("after one more pair", got)
	}
	if body := toolSpans("pairs-3", 1); !strings.Contains(body, `"tool_steps":1`) || !strings.Contains(body, `"tool":"edit"`) || strings.Contains(body, `"tool":"read"`) {
		t.Fatal("trace of pairs-3", body)
	}
	// The same request sent again adds a model call and no step.
	respond("pairs-4", pair("call_p1", "read"), pair("call_p2", "bash"), pair("call_p3", "edit"))
	if got := pairsState(); got != 4003003 {
		t.Fatal("after the request sent again", got)
	}
	if body := toolSpans("pairs-4", 0); strings.Contains(body, `"tool_steps"`) {
		t.Fatal("trace of pairs-4", body)
	}
	l.waitFor("the thread of the pairs run", func() bool {
		_, v, _ := l.thread(l.admin, pairsRun, l.acmeTeam)
		return len(v.Steps) == 7
	})
	if _, v, _ := l.thread(l.admin, pairsRun, l.acmeTeam); strings.Count(v.kinds(""), "model_call") != 4 || strings.Count(v.kinds(""), "tool:") != 3 || !strings.HasSuffix(v.kinds(""), "tool:edit model_call") {
		t.Fatal("thread of the pairs run:", v.kinds(""))
	}
	// A failed call counts no step: the call sent again brings it.
	l.up.failing.Store(true)
	if w := l.agentPost(testToken, "/v1/responses", "pairs-5", pairsHeaders, map[string]any{"model": "public", "input": append(append([]json.RawMessage{}, pairsInput...), append(append(append(pair("call_p1", "read"), pair("call_p2", "bash")...), pair("call_p3", "edit")...), pair("call_p4", "grep")...)...)}); w.Code < 500 {
		t.Fatal("a call with the upstream down", w.Code, w.Body.String())
	}
	l.up.failing.Store(false)
	if got := pairsState(); got != 5003003 {
		t.Fatal("after a failed call", got)
	}
	respond("pairs-6", pair("call_p1", "read"), pair("call_p2", "bash"), pair("call_p3", "edit"), pair("call_p4", "grep"))
	if got := pairsState(); got != 6004004 {
		t.Fatal("after the failed call was sent again", got)
	}

	// --- 9. Two derived runs that begin with the same bytes. ---
	// Acme's key sent pi's first request and its tool step in section 1.
	// The same two requests again are a second run, a generation of the
	// derived ID, with its own calls and its own tool step.
	generations := func(team, base string) string {
		rows, err := l.sql.Query(ctx, `SELECT run_id||'='||model_calls||'/'||tool_steps||'/'||turns||'/'||errors FROM gateway_agent_runs WHERE team_id=$1 AND run_id LIKE $2 ORDER BY first_at,run_id`, team, base+"%")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			out = append(out, strings.TrimPrefix(row, base))
		}
		return strings.Join(out, " ")
	}
	if got := generations(l.acmeTeam, piAcme); got != "=2/1/1/0" {
		t.Fatal("the derived run before its second generation:", got)
	}
	l.agentCall(testToken, "pi-chat-first-request", "gen-2a")
	l.agentCall(testToken, "pi-chat-tool-step", "gen-2b")
	if got := generations(l.acmeTeam, piAcme); got != "=2/1/1/0 -g2=2/1/1/0" {
		t.Fatal("two runs that begin alike:", got)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id IN('gen-2a','gen-2b') AND session_id=$1`, piAcme+"-g2"); n != 2 {
		t.Fatal("the request log of the second generation", n)
	}
	if code, v, raw := l.thread(l.admin, piAcme+"-g2", l.acmeTeam); code != 200 || v.Run.RunID != piAcme+"-g2" {
		t.Fatal("the second generation by its ID", code, raw)
	}
	// And a third; a tool step with nothing new joins the newest.
	l.agentCall(testToken, "pi-chat-first-request", "gen-3a")
	l.agentCall(testToken, "pi-chat-tool-step", "gen-3b")
	l.agentCall(testToken, "pi-chat-tool-step", "gen-3c")
	if got := generations(l.acmeTeam, piAcme); got != "=2/1/1/0 -g2=2/1/1/0 -g3=3/1/1/0" {
		t.Fatal("three runs that begin alike:", got)
	}
	// A run another key of the team names with an ID shaped like a
	// generation is not one: this key's next call stays in its own newest.
	var acmeOrg string
	_ = l.sql.QueryRow(ctx, `SELECT organization_id FROM gateway_agent_runs WHERE team_id=$1 AND run_id=$2`, l.acmeTeam, piAcme).Scan(&acmeOrg)
	if err := l.db.RecordAgentRun(ctx, store.AgentRunObservation{TeamID: l.acmeTeam, OrganizationID: acmeOrg, RunID: piAcme + "-g9", KeyID: "another-key", Agent: "pi", RunBasis: store.AgentRunBasisClient, At: time.Now(), ModelCalls: 1}); err != nil {
		t.Fatal(err)
	}
	if id, _, err := l.db.NewestAgentRunGeneration(ctx, l.acmeTeam, acmeOrg, "test", piAcme); err != nil || id != piAcme+"-g3" {
		t.Fatal("a foreign row was taken for a generation:", id, err)
	}
	if _, err := l.sql.Exec(ctx, `DELETE FROM gateway_agent_runs WHERE run_id=$1`, piAcme+"-g9"); err != nil {
		t.Fatal(err)
	}
	// The other organization's identical traffic is its own run, untouched.
	if got := generations(l.globTeam, piGlobex); got != "=1/0/1/0" {
		t.Fatal("the other organization's derived run:", got)
	}
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs WHERE team_id<>$1 AND run_id LIKE $2`, l.acmeTeam, piAcme+"%"); n != 0 {
		t.Fatal("a generation outside its team", n)
	}
	// A first call that failed and is sent again is one run: nothing was
	// answered yet, so the second fresh start is the retry.
	retryHeaders, _, retryBody := loadAgentFixture(t, "pi-chat-first-request")
	var retryMessages []map[string]json.RawMessage
	if err := json.Unmarshal(retryBody["messages"], &retryMessages); err != nil || len(retryMessages) != 2 {
		t.Fatal("the fixture's messages", err, len(retryMessages))
	}
	retryMessages[1]["content"] = json.RawMessage(`"Rename the helper package"`)
	first := map[string]any{"model": "public", "messages": retryMessages}
	l.up.failing.Store(true)
	if w := l.agentPost(testToken, "/v1/chat/completions", "retry-1", retryHeaders, first); w.Code < 500 {
		t.Fatal("a first call with the upstream down", w.Code, w.Body.String())
	}
	l.up.failing.Store(false)
	var retryRun string
	if err := l.sql.QueryRow(ctx, `SELECT session_id FROM gateway_usage_events WHERE request_id='retry-1'`).Scan(&retryRun); err != nil || !strings.HasPrefix(retryRun, "derived-") || retryRun == piAcme {
		t.Fatal("the run of the failed first call", retryRun, err)
	}
	if got := generations(l.acmeTeam, retryRun); got != "=1/0/0/1" {
		t.Fatal("the run after its first call failed:", got)
	}
	for _, id := range []string{"retry-2", "retry-3"} {
		if w := l.agentPost(testToken, "/v1/chat/completions", id, retryHeaders, first); w.Code != 200 {
			t.Fatal(id, w.Code, w.Body.String())
		}
	}
	// The second call answered, so the third is a new run.
	if got := generations(l.acmeTeam, retryRun); got != "=2/0/1/1 -g2=1/0/1/0" {
		t.Fatal("a failed first call, its retry, and the same request after an answer:", got)
	}
	// With the database out of reach the base ID is used and the request is
	// served.
	if got := l.s.agentRunGeneration(httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(canceledContext()), &usageState{team: l.acmeTeam, organization: l.acme, keyID: "test"}, &agentRun{baseRunID: retryRun, freshStart: true, notedAt: time.Now()}); got != retryRun {
		t.Fatal("generation with the read failing:", got)
	}

	// --- 10. Retention. ---
	editLiveConfig(l.s, func(c *config.Config) { c.AgentRecognition.RetentionDays = 1 })
	if _, err := l.sql.Exec(ctx, `UPDATE gateway_agent_runs SET last_at=now()-interval '2 days' WHERE agent='pi'`); err != nil {
		t.Fatal(err)
	}
	l.s.runAgentRunRetention(ctx)
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs WHERE agent='pi'`); n != 0 {
		t.Fatal("runs past retention_days", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_agent_runs`); n == 0 {
		t.Fatal("retention removed runs inside it")
	}
}

func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// TestAgentRunToolStepsCountOnceWhateverTheTimingPostgres: a run's tool
// steps are counted once whatever the order of the folds. With the runs
// table held, two calls of a run are answered before either fold is
// written and before either can read what the run counted (the second
// call repeats the first call's steps and adds one); once the table is
// free both folds land, and each step counts once. Before, a call whose
// read of the counted steps did not answer in time added no step at all,
// and the count depended on a read made before the previous fold was
// written.
func TestAgentRunToolStepsCountOnceWhateverTheTimingPostgres(t *testing.T) {
	l := newLadderLab(t, false)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"agent_sessions", "openai_responses", agentRecognitionFlag} {
			c.Features[f] = true
		}
		for i := range c.Models {
			if c.Models[i].ID == "public" {
				c.Models[i].Capabilities = append(c.Models[i].Capabilities, "responses")
			}
		}
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "route:responses")
		}
	})
	const run = "ses-timing-0001"
	headers, _, body := loadAgentFixture(t, "pi-responses-first-request")
	headers.Set("session_id", run)
	headers.Set("x-client-request-id", run)
	var base []json.RawMessage
	if err := json.Unmarshal(body["input"], &base); err != nil {
		t.Fatal(err)
	}
	pair := func(id string) []json.RawMessage {
		return []json.RawMessage{json.RawMessage(`{"type":"function_call","call_id":"` + id + `","name":"read","arguments":"{}"}`), json.RawMessage(`{"type":"function_call_output","call_id":"` + id + `","output":"ok"}`)}
	}
	respond := func(requestID string, ids ...string) {
		t.Helper()
		input := append([]json.RawMessage{}, base...)
		for _, id := range ids {
			input = append(input, pair(id)...)
		}
		if w := l.agentPostAnswered(testToken, "/v1/responses", requestID, headers, map[string]any{"model": "public", "input": input}); w.Code != 200 {
			t.Fatal(requestID, w.Code, w.Body.String())
		}
	}
	state := func() int {
		return l.count(`SELECT coalesce(sum(model_calls*1000000+tool_steps*1000+cardinality(counted_call_ids)),0) FROM gateway_agent_runs WHERE run_id=$1 AND team_id=$2`, run, l.acmeTeam)
	}
	respond("timing-1")
	l.s.awaitAfterResponse(context.Background())
	if got := state(); got != 1000000 {
		t.Fatal("the run's first call", got)
	}
	release := lockTables(t, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"), "gateway_agent_runs")
	respond("timing-2", "call_t1", "call_t2", "call_t3")
	respond("timing-3", "call_t1", "call_t2", "call_t3", "call_t4")
	release()
	if !l.s.awaitAfterResponse(context.Background()) {
		t.Fatal("the folds did not finish")
	}
	if got := state(); got != 3004004 {
		t.Fatal("three calls and four tool steps, each counted once", got)
	}
	// A repeat of the last call (a client retry) adds its model call and
	// no tool step.
	respond("timing-4", "call_t1", "call_t2", "call_t3", "call_t4")
	l.s.awaitAfterResponse(context.Background())
	if got := state(); got != 4004004 {
		t.Fatal("after a repeat", got)
	}
}
