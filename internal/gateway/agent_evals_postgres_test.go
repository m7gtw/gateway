package gateway

import (
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Agent evaluations. The Python client's runner (a child process,
// python3 -I) runs 3 tasks x 2 targets x 3 trials through the gateway
// against a local stand-in model, checks each outcome on the client
// (predicate, judge and command checks) and records it; the scorecard is
// read back and compared with the ledger. Each trial is one experiment
// trace. Another organization reaches none of it, and a trace of another
// team's traffic adds nothing to a trial's cost. With the analytics store
// engine the trials' spans go to ClickHouse and the scorecard, read from
// PostgreSQL, is the same.
func TestAgentEvalsPostgres(t *testing.T)           { runAgentEvals(t, false) }
func TestAgentEvalsPostgresClickHouse(t *testing.T) { runAgentEvals(t, true) }

// agentStandin is the stand-in model: the rules of
// clients/python/tests/agent_eval_standin.py.
type agentStandin struct {
	mu    sync.Mutex
	calls int
}

func (u *agentStandin) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
			Tools json.RawMessage `json:"tools"`
		}
		_ = json.Unmarshal(raw, &in)
		u.mu.Lock()
		u.calls++
		u.mu.Unlock()
		system, last, tool := "", "", false
		for _, m := range in.Messages {
			text, _ := m.Content.(string)
			switch m.Role {
			case "system":
				system += text
			case "user":
				last = text
			case "tool":
				tool = true
			}
		}
		message := map[string]any{"role": "assistant", "content": "42"}
		switch {
		case strings.HasPrefix(system, "You are a strict evaluator"):
			pass := strings.Contains(last[strings.LastIndex(last, "Answer:")+1:], "Paris")
			v, _ := json.Marshal(map[string]any{"pass": pass, "reason": "stand-in"})
			message["content"] = string(v)
		case strings.Contains(last, "answer.txt") && len(in.Tools) > 0 && !tool:
			message = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "write_file", "arguments": `{"path":"answer.txt","content":"done\n"}`}}}}
		case strings.Contains(last, "answer.txt"):
			message["content"] = "I wrote answer.txt."
		case strings.Contains(last, "capital of France") && in.Model == "weak-model":
			message["content"] = "Lyon"
		case strings.Contains(last, "capital of France"):
			message["content"] = "Paris"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c", "object": "chat.completion", "created": 1764200000, "model": in.Model, "choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

const agentTaskFile = `{
  "name": "support agent",
  "dataset": "agent-tasks",
  "trials": 3,
  "max_concurrency": 4,
  "targets": [
    {"label": "strong", "kind": "model", "model": "public", "settings": {"max_turns": 4}},
    {"label": "weak", "kind": "model", "model": "weak"}
  ],
  "tasks": [
    {"id": "capital", "prompt": "What is the capital of France?", "expected": "Paris",
     "checks": [{"kind": "predicate", "op": "contains", "value": "Paris"}, {"kind": "judge", "model": "judge", "criteria": "Names the capital"}]},
    {"id": "write", "prompt": "Write done into answer.txt",
     "checks": [{"kind": "command", "argv": ["PYTHON", "-c", "import sys; sys.exit(0 if open('answer.txt').read().strip() == 'done' else 3)"], "timeout_s": 30}]},
    {"id": "number", "prompt": "What is six times seven?", "checks": [{"kind": "predicate", "op": "regex", "value": "\\b42\\b"}]}
  ]
}`

// The scorecard as the API answers it (ee/agentevals writes it).
type agentLatency struct {
	MeanMS *float64 `json:"mean_ms"`
	P50MS  *int64   `json:"p50_ms"`
	P95MS  *int64   `json:"p95_ms"`
}

type agentTaskScore struct {
	TaskID   string `json:"task_id"`
	Recorded int    `json:"recorded"`
	Passed   int    `json:"passed"`
	Errors   int    `json:"errors"`
}

type agentTargetScore struct {
	Label    string `json:"label"`
	Kind     string `json:"kind"`
	Model    string `json:"model,omitempty"`
	RunID    string `json:"run_id"`
	Planned  int    `json:"planned"`
	Recorded int    `json:"recorded"`
	Passed   int    `json:"passed"`
	Failed   int    `json:"failed"`
	Errors   int    `json:"errors"`
	Missing  int    `json:"missing"`
	// PassRate counts errors and missing trials as not passed.
	PassRate float64 `json:"pass_rate"`
	// PassAtK is the share of tasks with at least one passing trial,
	// PassAllK the share whose every planned trial passed.
	PassAtK        float64          `json:"pass_at_k"`
	PassAllK       float64          `json:"pass_all_k"`
	AgentCost      store.LedgerCost `json:"agent_cost"`
	JudgeCost      store.LedgerCost `json:"judge_cost"`
	TotalCost      store.LedgerCost `json:"total_cost"`
	CostPerSuccess *string          `json:"cost_per_success_usd"`
	// CostPerSuccessState is the state of the total it divides: partial
	// makes it a lower bound; with unknown or no passing trial it is null.
	CostPerSuccessState string           `json:"cost_per_success_state"`
	InputTokens         int64            `json:"input_tokens"`
	OutputTokens        int64            `json:"output_tokens"`
	ModelCalls          int              `json:"model_calls"`
	ToolCalls           int              `json:"tool_calls"`
	Latency             agentLatency     `json:"latency"`
	ModelLatency        agentLatency     `json:"model_latency"`
	FailureClasses      map[string]int   `json:"failure_classes"`
	PendingCalls        int              `json:"pending_calls"`
	MetricsState        string           `json:"metrics_state"`
	MetricsComplete     bool             `json:"metrics_complete"`
	Tasks               []agentTaskScore `json:"tasks"`
}

type agentCard struct {
	AgentEval store.AgentEval `json:"agent_eval"`
	Scorecard struct {
		Targets     []agentTargetScore `json:"targets"`
		Recommended string             `json:"recommended"`
	} `json:"scorecard"`
	Trials []store.AgentTrial `json:"trials"`
}

type agentAPI func(token, method, path, body string) (int, []byte)

// agentEvalLab is the two-organization lab with the evaluation flags on
// (agent_evaluations off), the stand-in model behind "public", "weak" and
// "judge", priced, and the gateway on a real listener for the runner.
func agentEvalLab(t *testing.T, analyticsStore bool, upstream string, more func(*config.Config)) (*tracingLab, *httptest.Server, agentAPI) {
	t.Helper()
	l := &tracingLab{tenantLab: newTenantLab(t, upstream)}
	t.Setenv("TEST_TRACING_KEY", strings.Repeat("ab", 32))
	if analyticsStore {
		withClickHouse(t, l.s, clickhouseTestConfig(t))
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	}
	scopes := []string{"route:*", "evals:read", "evals:write", "evaluators:read"}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_TRACING_KEY"
		for _, f := range []string{"evals", "evals_public_api", "eval_capture", "durable_usage", evaltypes.EvaluationResultsFlag, evaltypes.EvaluationTracingFlag, "span_store", "request_journey", "usage_valuation", "manual_price_catalog", "usage_analytics", "request_logs", evaltypes.ExperimentTracesFlag} {
			c.Features[f] = true
		}
		c.Models = append(c.Models,
			config.Model{ID: "weak", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "weak-model"}}},
			config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
		c.PriceBook = []config.ManualPrice{
			{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "a", ModelID: "weak-model", InputPerMillion: "0.5", OutputPerMillion: "1", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "a", ModelID: "judge-model", InputPerMillion: "10", OutputPerMillion: "20", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
		for i := range c.Keys {
			c.Keys[i].Scopes = scopes
			c.Keys[i].AllowedModels = []string{"public", "weak", "judge"}
		}
		if more != nil {
			more(c)
		}
	})
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	t.Cleanup(func() { _ = l.s.spans.shutdown(t.Context()) })
	srv := httptest.NewServer(l.s.Handler())
	t.Cleanup(srv.Close)
	api := func(token, method, path, body string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, raw
	}
	return l, srv, api
}

// runAgentRunner runs the Python client's command line (python3 -I, the
// key in the environment) on a task file and returns its JSON report.
func runAgentRunner(t *testing.T, python, gateway, taskFile string, args ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "agent-eval-tasks.json")
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(taskFile, `"PYTHON"`, `"`+python+`"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	clients, _ := filepath.Abs("../../clients/python")
	report := filepath.Join(dir, "agent-eval-report.json")
	argv := append([]string{"-I", "-c", "import sys; sys.path.insert(0, sys.argv.pop(1)); from m7gtw_prompts.agent_eval import main; sys.exit(main(sys.argv[1:]))", clients, "run", file, "--json", report}, args...)
	cmd := exec.CommandContext(t.Context(), python, argv...)
	// The runner gets the gateway key only: no provider key of the test
	// process reaches it or its harnesses.
	env := []string{}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !strings.Contains(name, "API_KEY") && !strings.HasPrefix(name, "AGENT_EVAL_") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "GATEWAY_URL="+gateway, "GATEWAY_API_KEY="+testToken)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("runner: %v\n%s", err, out)
	}
	if strings.Contains(string(out), testToken) {
		t.Fatal("the runner printed the key")
	}
	raw, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func runAgentEvals(t *testing.T, analyticsStore bool) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 runs the client-side runner")
	}
	up := &agentStandin{}
	l, srv, api := agentEvalLab(t, analyticsStore, up.serve(t), nil)

	// --- flag off: nothing answers, before the key is read ---
	if code, _ := api("not-a-key", "POST", "/v1/agent-evals", `{}`); code != 404 {
		t.Fatal("flag off", code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.AgentEvaluationsFlag] = true })

	// --- the runner: 3 tasks x 2 targets x 3 trials ---
	var local struct {
		AgentEval store.AgentEval  `json:"agent_eval"`
		Outcomes  []map[string]any `json:"outcomes"`
	}
	raw := runAgentRunner(t, python, srv.URL, agentTaskFile, "--name", "nightly")
	if err := json.Unmarshal(raw, &local); err != nil || len(local.Outcomes) != 18 || local.AgentEval.ID == "" {
		t.Fatalf("report %v %s", err, raw)
	}
	id := local.AgentEval.ID

	// --- the scorecard, against the ledger ---
	var card agentCard
	l.waitFor("every trial's calls in the ledger", func() bool {
		code, body := api(testToken, "GET", "/v1/agent-evals/"+id, "")
		card = agentCard{}
		return code == 200 && json.Unmarshal(body, &card) == nil && len(card.Scorecard.Targets) == 2 && card.Scorecard.Targets[0].MetricsComplete && card.Scorecard.Targets[1].MetricsComplete
	})
	strong, weak := card.Scorecard.Targets[0], card.Scorecard.Targets[1]
	if strong.Label != "strong" || strong.Planned != 9 || strong.Passed != 9 || strong.PassRate != 1 || strong.PassAllK != 1 || len(strong.FailureClasses) != 0 {
		t.Fatalf("strong %+v", strong)
	}
	if weak.Passed != 6 || weak.Failed != 3 || weak.FailureClasses["wrong_answer"] != 3 || weak.PassAtK != 0.6667 || weak.PassAllK != 0.6667 || weak.Tasks[0].Passed != 0 {
		t.Fatalf("weak %+v", weak)
	}
	// Model calls: capital 1, write 2 (tool call then answer), number 1 per
	// trial; judges: the capital task's trials only.
	if strong.ModelCalls != 12 || strong.AgentCost.Requests != 12 || strong.JudgeCost.Requests != 3 || strong.ToolCalls != 3 || strong.InputTokens != 1200 {
		t.Fatalf("strong calls %+v", strong)
	}
	if card.Scorecard.Recommended != "strong" {
		t.Fatalf("recommended %q", card.Scorecard.Recommended)
	}
	// The costs are the ledger's: the team's usage events of each trial's
	// trace and judge trace, summed exactly.
	for _, sc := range []agentTargetScore{strong, weak} {
		var agentUSD, judgeUSD string
		if err := l.sql.QueryRow(t.Context(), `SELECT COALESCE(sum(v.amount_usd) FILTER (WHERE e.trace_id=i.trace_id),0)::text,COALESCE(sum(v.amount_usd) FILTER (WHERE e.trace_id=i.judge_trace_id),0)::text
FROM gateway_eval_run_items i JOIN gateway_usage_events e ON e.trace_id IN (i.trace_id,i.judge_trace_id) AND e.team=$2 JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE i.run_id=$1`, sc.RunID, l.acmeTeam).Scan(&agentUSD, &judgeUSD); err != nil {
			t.Fatal(err)
		}
		if !sameDecimal(agentUSD, sc.AgentCost.KnownUSD) || !sameDecimal(judgeUSD, sc.JudgeCost.KnownUSD) || sc.AgentCost.State != "known" {
			t.Fatalf("%s cost %+v %+v, ledger %s %s", sc.Label, sc.AgentCost, sc.JudgeCost, agentUSD, judgeUSD)
		}
		per := new(big.Rat).Quo(ratOf(t, sc.TotalCost.KnownUSD), big.NewRat(int64(sc.Passed), 1))
		if sc.CostPerSuccess == nil || ratOf(t, *sc.CostPerSuccess).Cmp(per) != 0 {
			t.Fatalf("%s cost per success %v, want %s", sc.Label, sc.CostPerSuccess, per.FloatString(12))
		}
	}

	// --- experiment traces: each trial's trace is its run item's ---
	var runTraces struct {
		TraceIDs []string `json:"trace_ids"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+strong.RunID+"/traces", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &runTraces) != nil || len(runTraces.TraceIDs) != 9 {
		t.Fatal("run traces", got.Code, got.Body.String())
	}
	code, body := api(testToken, "GET", "/v1/agent-evals/"+id+"?trials=strong", "")
	if code != 200 || json.Unmarshal(body, &card) != nil || len(card.Trials) != 9 {
		t.Fatal("trials", code, string(body))
	}
	trial := card.Trials[0]
	l.waitFor("the trial's trace, named as its run item", func() bool {
		got := adminGet(l.s, "/api/v1/admin/traces/"+trial.TraceID, l.acmeUser)
		return got.Code == 200 && strings.Contains(got.Body.String(), `"run_id":"`+strong.RunID+`"`)
	})
	if got := adminGet(l.s, "/api/v1/admin/traces/"+trial.TraceID, l.globexUser); got.Code == 200 {
		t.Fatal("Globex read Acme's trial trace")
	}

	// --- the console read ---
	if got := adminGet(l.s, "/api/v1/admin/evals/agent-evals/"+id, l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), `"recommended":"strong"`) {
		t.Fatal("console scorecard", got.Code, got.Body.String())
	}

	// --- organization isolation ---
	if got := adminGet(l.s, "/api/v1/admin/evals/agent-evals/"+id, l.globexUser); got.Code != 404 {
		t.Fatal("Globex console read", got.Code)
	}
	if code, _ := api(globexToken, "GET", "/v1/agent-evals/"+id, ""); code != 404 {
		t.Fatal("Globex key read", code)
	}
	if code, _ := api(globexToken, "POST", "/v1/agent-evals/"+id+"/results", `{"results":[{"target":"strong","task_id":"capital","trial":1,"outcome":"fail"}]}`); code != 404 {
		t.Fatal("Globex key wrote", code)
	}
	// Globex runs the same dataset name: its own dataset, its own plan.
	if code, body := api(globexToken, "POST", "/v1/agent-evals", `{"name":"nightly","dataset_name":"agent-tasks","tasks":[{"id":"capital","input":"Other"}],"targets":[{"label":"strong","kind":"model","model":"public"}]}`); code != 201 {
		t.Fatal("Globex plan", code, string(body))
	}
	// A trace of Globex's traffic recorded as an Acme trial counts nothing.
	foreign := "4bf92f3577b34da6a3ce929d0e0e4999"
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"What is six times seven?"}]}`))
	r.Header.Set("Authorization", "Bearer "+globexToken)
	r.Header.Set("traceparent", "00-"+foreign+"-00f067aa0ba902b7-01")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("Globex call", w.Code, w.Body.String())
	}
	l.waitFor("Globex's call in the ledger", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE trace_id=$1`, foreign) == 1
	})
	code, body = api(testToken, "GET", "/v1/agent-evals/"+id+"?trials=weak", "")
	card = agentCard{}
	if code != 200 || json.Unmarshal(body, &card) != nil || len(card.Trials) != 9 {
		t.Fatal(code, string(body))
	}
	// A recorded attempt is final: the same traces again is a retried
	// post; other traces would drop the first attempt's calls.
	first := card.Trials[0]
	again, _ := json.Marshal(map[string]any{"results": []map[string]any{{"target": "weak", "task_id": first.TaskID, "trial": first.Trial, "outcome": first.Outcome, "failure_class": first.FailureClass, "trace_id": first.TraceID, "judge_trace_id": first.JudgeTraceID, "latency_ms": first.LatencyMS}}})
	if code, body := api(testToken, "POST", "/v1/agent-evals/"+id+"/results", string(again)); code != 200 {
		t.Fatal("retried post", code, string(body))
	}
	if code, _ := api(testToken, "POST", "/v1/agent-evals/"+id+"/results", `{"results":[{"target":"weak","task_id":"`+first.TaskID+`","trial":`+strconv.Itoa(first.Trial)+`,"outcome":"pass","trace_id":"`+foreign+`"}]}`); code != 409 {
		t.Fatal("a recorded trial took another trace", code)
	}

	// --- refusals ---
	other := card.Trials[1].TraceID
	for _, c := range []struct {
		body string
		code int
	}{
		{`{"results":[{"target":"nobody","task_id":"number","trial":1,"outcome":"pass"}]}`, 400},
		{`{"results":[{"target":"weak","task_id":"number","trial":4,"outcome":"pass"}]}`, 400},
		{`{"results":[{"target":"weak","task_id":"number","trial":1,"outcome":"pass","failure_class":"wrong_answer"}]}`, 400},
		{`{"results":[{"target":"weak","task_id":"number","trial":1,"outcome":"maybe"}]}`, 400},
		{`{"results":[{"target":"weak","task_id":"number","trial":1,"outcome":"fail","trace_id":"ABC"}]}`, 400},
		{`{"results":[{"target":"weak","task_id":"number","trial":1,"outcome":"fail","checks":[{"name":"x","kind":"shell"}]}]}`, 400},
	} {
		if code, body := api(testToken, "POST", "/v1/agent-evals/"+id+"/results", c.body); code != c.code {
			t.Fatal(c.body, code, string(body))
		}
	}
	// A console dataset is never rewritten by a key; its items run as they are.
	var ds store.EvalDataset
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"curated"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/q1", `{"input":"What is the capital of France?"}`); got.Code != 200 {
		t.Fatal("item", got.Code)
	}
	if code, _ := api(testToken, "POST", "/v1/agent-evals", `{"name":"c1","dataset_name":"curated","tasks":[{"id":"q1","input":"rewritten"}],"targets":[{"label":"a","kind":"model","model":"public"}]}`); code != 409 {
		t.Fatal("a key rewrote a console dataset", code)
	}
	if code, _ := api(testToken, "POST", "/v1/agent-evals", `{"name":"c1","dataset_name":"curated","task_ids":["nope"],"targets":[{"label":"a","kind":"model","model":"public"}]}`); code != 404 {
		t.Fatal("unknown task", code)
	}
	code, body = api(testToken, "POST", "/v1/agent-evals", `{"name":"c1","dataset_name":"curated","task_ids":["q1"],"trials":2,"targets":[{"label":"a","kind":"model","model":"public"}]}`)
	var planned store.AgentEval
	if code != 201 || json.Unmarshal(body, &planned) != nil {
		t.Fatal("task_ids plan", code, string(body))
	}
	if code, _ := api(testToken, "POST", "/v1/agent-evals", `{"name":"c1","dataset_name":"curated","task_ids":["q1"],"targets":[{"label":"a","kind":"model","model":"public"}]}`); code != 409 {
		t.Fatal("a name used twice", code)
	}
	if code, _ := api(testToken, "POST", "/v1/agent-evals/"+planned.ID+"/results", `{"results":[{"target":"a","task_id":"q1","trial":1,"outcome":"error","error":"interrupted","failure_class":"interrupted"}]}`); code != 200 {
		t.Fatal("record", code)
	}
	code, body = api(testToken, "GET", "/v1/agent-evals/"+planned.ID, "")
	card = agentCard{}
	if code != 200 || json.Unmarshal(body, &card) != nil {
		t.Fatal(code)
	}
	if sc := card.Scorecard.Targets[0]; sc.Planned != 2 || sc.Errors != 1 || sc.Missing != 1 || sc.PassRate != 0 || sc.CostPerSuccess != nil || card.Scorecard.Recommended != "" {
		t.Fatalf("partial plan %+v", sc)
	}
	// A trace another run item of the team holds is refused, in any
	// evaluation; a trace of Globex's traffic counts nothing, and a pass
	// with no ledger call leaves the cost unknown, never zero.
	if code, _ := api(testToken, "POST", "/v1/agent-evals/"+planned.ID+"/results", `{"results":[{"target":"a","task_id":"q1","trial":2,"outcome":"pass","trace_id":"`+other+`"}]}`); code != 409 {
		t.Fatal("a trace of another evaluation's trial was taken", code)
	}
	if code, body := api(testToken, "POST", "/v1/agent-evals/"+planned.ID+"/results", `{"results":[{"target":"a","task_id":"q1","trial":2,"outcome":"pass","trace_id":"`+foreign+`","latency_ms":5}]}`); code != 200 {
		t.Fatal("foreign trace", code, string(body))
	}
	code, body = api(testToken, "GET", "/v1/agent-evals/"+planned.ID+"?trials=a", "")
	card = agentCard{}
	if code != 200 || json.Unmarshal(body, &card) != nil {
		t.Fatal(code)
	}
	if sc := card.Scorecard.Targets[0]; sc.Passed != 1 || sc.AgentCost.State != "unknown" || sc.AgentCost.Requests != 0 || sc.CostPerSuccess != nil || sc.MetricsComplete || card.Scorecard.Recommended != "a" {
		t.Fatalf("a foreign trace %+v %q", sc, card.Scorecard.Recommended)
	}
	// The spans reach the store through the span writer's queue, after the
	// call answered and apart from the ledger waited on above: wait for
	// the store to hold them before Globex reads its trace.
	l.waitFor("the spans of Globex's call", func() bool {
		trace, _, err := l.s.readStoredTrace(t.Context(), foreign, nil)
		return err == nil && len(trace.Spans) > 0
	})
	if got := adminGet(l.s, "/api/v1/admin/traces/"+foreign, l.globexUser); got.Code != 200 || strings.Contains(got.Body.String(), planned.ID) || strings.Contains(got.Body.String(), `"experiment"`) {
		t.Fatal("Globex's trace named Acme's experiment", got.Code, got.Body.String())
	}
	// The runner's dataset was versioned once (a rerun of the same tasks
	// writes nothing), each version recorded as the key's.
	if n := l.count(`SELECT count(*) FROM gateway_eval_dataset_versions v JOIN gateway_eval_datasets d ON d.id=v.dataset_id WHERE d.team_id=$1 AND d.name='agent-tasks' AND v.actor LIKE 'key:%' AND v.source='agent_eval'`, l.acmeTeam); n != 1 {
		t.Fatalf("%d versions of the runner's dataset, want 1", n)
	}
	code, body = api(testToken, "POST", "/v1/agent-evals", `{"name":"again","dataset_name":"agent-tasks","tasks":[{"id":"number","input":"What is six times seven?","metadata":{"checks":[{"kind":"predicate","name":"regex"}]}}],"targets":[{"label":"a","kind":"model","model":"public"}]}`)
	if code != 201 {
		t.Fatal("rerun", code, string(body))
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_dataset_versions v JOIN gateway_eval_datasets d ON d.id=v.dataset_id WHERE d.team_id=$1 AND d.name='agent-tasks'`, l.acmeTeam); n != 1 {
		t.Fatalf("an unchanged task wrote a version (%d)", n)
	}
}

// A trial's metrics are complete when every call the gateway accepted for
// it is in the ledger, not when one of them is. The gateway writes a call
// in two steps: the durable receipt before the provider is called, the
// usage event after the answer was served. The test makes those two writes
// itself, in the order of a trial of two calls whose runner records the
// verdict while the second call's usage event is still being written: the
// scorecard reads pending, with the cost a lower bound, until that event is
// written. The same for a judge call; another team's receipt of the same
// trace holds nothing; and without durable receipts nothing proves the
// ledger whole, so the scorecard reads unverified, never complete.
func TestAgentEvalMetricsWaitForAcceptedCallsPostgres(t *testing.T) {
	up := &agentStandin{}
	l, _, api := agentEvalLab(t, false, up.serve(t), func(c *config.Config) { c.Features[evaltypes.AgentEvaluationsFlag] = true })
	ctx := t.Context()
	var plan store.AgentEval
	if code, body := api(testToken, "POST", "/v1/agent-evals", `{"name":"settle","dataset_name":"settle-tasks","tasks":[{"id":"write","input":"Write the file"}],"targets":[{"label":"a","kind":"custom"}]}`); code != 201 || json.Unmarshal(body, &plan) != nil {
		t.Fatal("plan", code, string(body))
	}
	trace, judgeTrace := corekit.RandomHex(16), corekit.RandomHex(16)
	// 100 input and 20 output tokens at 1.25 and 2.5 per million: 0.000175.
	call := func(team, traceID string) (string, store.UsageEvent) {
		e := valuationEvent(team)
		e.RequestID, e.TraceID = "req-"+corekit.RandomHex(8), traceID
		return corekit.RandomHex(16), e
	}
	accept := func(id string, e store.UsageEvent) {
		t.Helper()
		if err := l.db.BeginDurableUsage(ctx, id, e, nil); err != nil {
			t.Fatal("receipt", err)
		}
	}
	write := func(id string, e store.UsageEvent) {
		t.Helper()
		v := store.EvaluateUsage(e, valuationRate(), "")
		if err := l.db.FinalizeDurableUsage(ctx, id, e, &v, false); err != nil {
			t.Fatal("usage event", err)
		}
	}
	read := func() (agentTargetScore, string) {
		t.Helper()
		code, body := api(testToken, "GET", "/v1/agent-evals/"+plan.ID+"?trials=a", "")
		var card agentCard
		if code != 200 || json.Unmarshal(body, &card) != nil || len(card.Scorecard.Targets) != 1 || len(card.Trials) != 1 {
			t.Fatal("scorecard", code, string(body))
		}
		return card.Scorecard.Targets[0], string(body)
	}

	// The first call is whole, the second is accepted and answered, and
	// the runner records the verdict.
	first, firstEvent := call(l.acmeTeam, trace)
	second, secondEvent := call(l.acmeTeam, trace)
	accept(first, firstEvent)
	write(first, firstEvent)
	accept(second, secondEvent)
	if code, body := api(testToken, "POST", "/v1/agent-evals/"+plan.ID+"/results", `{"results":[{"target":"a","task_id":"write","trial":1,"outcome":"pass","trace_id":"`+trace+`","judge_trace_id":"`+judgeTrace+`","latency_ms":7}]}`); code != 200 {
		t.Fatal("record", code, string(body))
	}
	sc, body := read()
	if sc.MetricsComplete || sc.MetricsState != "pending" || sc.PendingCalls != 1 || sc.ModelCalls != 1 || sc.AgentCost.Requests != 1 {
		t.Fatalf("one of two calls written: complete=%v state=%q pending=%d calls=%d, want pending with 1 call written and 1 pending", sc.MetricsComplete, sc.MetricsState, sc.PendingCalls, sc.ModelCalls)
	}
	// The sum does not hold the second call: a lower bound, never known.
	if sc.AgentCost.State != "partial" || sc.CostPerSuccessState != "partial" || !sameDecimal(sc.AgentCost.KnownUSD, "0.000175") {
		t.Fatalf("cost with a call pending %+v %q", sc.AgentCost, sc.CostPerSuccessState)
	}
	if !strings.Contains(body, `"pending_calls":1`) {
		t.Fatal("the trial's ledger does not name its pending call", body)
	}

	// The second call's usage event is written: now the ledger is whole.
	write(second, secondEvent)
	sc, _ = read()
	if !sc.MetricsComplete || sc.MetricsState != "complete" || sc.PendingCalls != 0 || sc.ModelCalls != 2 || sc.AgentCost.Requests != 2 || sc.AgentCost.State != "known" || !sameDecimal(sc.AgentCost.KnownUSD, "0.00035") || sc.InputTokens != 200 {
		t.Fatalf("both calls written %+v", sc)
	}

	// A judge call accepted and not yet written holds the scorecard too.
	judge, judgeEvent := call(l.acmeTeam, judgeTrace)
	accept(judge, judgeEvent)
	if sc, _ = read(); sc.MetricsComplete || sc.MetricsState != "pending" || sc.PendingCalls != 1 || sc.JudgeCost.State != "unknown" || sc.TotalCost.State != "partial" {
		t.Fatalf("a judge call pending %+v", sc)
	}
	write(judge, judgeEvent)
	if sc, _ = read(); !sc.MetricsComplete || sc.JudgeCost.Requests != 1 || !sameDecimal(sc.TotalCost.KnownUSD, "0.000525") {
		t.Fatalf("the judge call written %+v", sc)
	}

	// Another team's receipt of the same trace is not a call of the trial.
	foreign, foreignEvent := call(l.globTeam, trace)
	accept(foreign, foreignEvent)
	if sc, _ = read(); !sc.MetricsComplete || sc.PendingCalls != 0 {
		t.Fatalf("another team's pending receipt held the scorecard %+v", sc)
	}

	// Without durable receipts no call is recorded before its usage
	// event: nothing is known to be missing and nothing proves it.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["durable_usage"] = false })
	if sc, _ = read(); sc.MetricsComplete || sc.MetricsState != "unverified" || sc.ModelCalls != 2 {
		t.Fatalf("without durable receipts %+v", sc)
	}
}

func ratOf(t *testing.T, s string) *big.Rat {
	t.Helper()
	v, ok := new(big.Rat).SetString(s)
	if !ok {
		t.Fatalf("not a decimal: %q", s)
	}
	return v
}
