package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/realcall"
)

// The two agent SDK harnesses for real, each against a local
// stand-in model through the gateway: the OpenAI Agents SDK over chat
// completions, and the Claude Agent SDK (its bundled Claude Code CLI) over
// the native Messages API to a stand-in that speaks it, streaming. Opt-in:
// GATEWAY_TEST_AGENT_EVAL_PYTHON names a Python with claude-agent-sdk and
// openai-agents installed (the fast gate never sets it).
func TestAgentEvalsSDKStandinsPostgres(t *testing.T) {
	python := os.Getenv("GATEWAY_TEST_AGENT_EVAL_PYTHON")
	if python == "" {
		t.Skip("set GATEWAY_TEST_AGENT_EVAL_PYTHON to a Python with claude-agent-sdk and openai-agents")
	}
	up := &agentStandin{}
	anth := &messagesStandin{}
	anthURL := anth.serve(t)
	lab, srv, api := agentEvalLab(t, false, up.serve(t), func(c *config.Config) {
		c.Features["anthropic_messages"] = true
		c.Features["stream_usage"] = true
		c.Features[evaltypes.AgentEvaluationsFlag] = true
		c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: anthURL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
		c.Models = append(c.Models, config.Model{ID: "claude-standin", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "claude", Model: "claude-standin-model"}}})
		c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: "claude", ModelID: "claude-standin-model", InputPerMillion: "3", OutputPerMillion: "15", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"})
		for i := range c.Keys {
			c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "claude-standin")
		}
	})
	tasks := `{
  "name": "sdk harnesses", "dataset": "sdk-tasks", "trials": 1,
  "targets": [
    {"label": "openai-agents", "kind": "openai_agents_sdk", "model": "public", "settings": {"max_turns": 4}},
    {"label": "claude-agent", "kind": "claude_agent_sdk", "model": "claude-standin", "settings": {"max_turns": 4}}
  ],
  "tasks": [
    {"id": "write", "prompt": "Write done into answer.txt", "timeout_s": 120,
     "checks": [{"kind": "command", "argv": ["PYTHON", "-c", "import sys; sys.exit(0 if open('answer.txt').read().strip() == 'done' else 3)"]}]}
  ]
}`
	var report struct {
		AgentEval struct {
			ID string `json:"id"`
		} `json:"agent_eval"`
		Outcomes []map[string]any `json:"outcomes"`
	}
	raw := runAgentRunner(t, python, srv.URL, tasks, "--name", "sdk")
	if err := json.Unmarshal(raw, &report); err != nil || len(report.Outcomes) != 2 {
		t.Fatalf("report %v %s", err, raw)
	}
	for _, o := range report.Outcomes {
		if o["outcome"] != "pass" {
			t.Fatalf("outcome %v", o)
		}
	}
	code, body := api(testToken, "GET", "/v1/agent-evals/"+report.AgentEval.ID, "")
	var card agentCard
	if code != 200 || json.Unmarshal(body, &card) != nil {
		t.Fatal(code, string(body))
	}
	logLedger(t, lab)
	for _, sc := range card.Scorecard.Targets {
		// Claude Code marks prompt-cache breakpoints: without a price for
		// cache writes the gateway leaves those calls unvalued (unknown,
		// never zero); their tokens are measured with stream_usage on.
		wantCost := "known"
		if sc.Kind == "claude_agent_sdk" {
			wantCost = "unknown"
		}
		if sc.Passed != 1 || sc.ModelCalls < 2 || sc.ToolCalls < 1 || sc.InputTokens == 0 || sc.AgentCost.State != wantCost {
			t.Fatalf("%s %+v", sc.Label, sc)
		}
	}
	anth.mu.Lock()
	defer anth.mu.Unlock()
	if anth.traced == 0 || anth.untraced != 0 {
		t.Fatalf("Messages calls with the trial's trace %d, without %d", anth.traced, anth.untraced)
	}
}

// messagesStandin answers the native Messages API, streaming or not: a
// request whose tools include Write and whose last user turn asks for
// answer.txt gets a Write tool use (into the working directory the system
// prompt names) until a tool result is in the conversation, then "Done.";
// anything else (the harness's own side calls) "ok".
type messagesStandin struct {
	mu                sync.Mutex
	traced, untraced  int
	workingDirectory  *regexp.Regexp
	workingDirectoryO sync.Once
}

func (u *messagesStandin) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.workingDirectoryO.Do(func() { u.workingDirectory = regexp.MustCompile(`[Ww]orking directory: (/[^\s"\\<]+)`) })
		raw, _ := io.ReadAll(r.Body)
		if !strings.HasSuffix(r.URL.Path, "/messages") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":10}`)
			return
		}
		var in struct {
			Model    string          `json:"model"`
			Stream   bool            `json:"stream"`
			System   json.RawMessage `json:"system"`
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		_ = json.Unmarshal(raw, &in)
		u.mu.Lock()
		if strings.Contains(r.Header.Get("traceparent"), "-") {
			u.traced++
		} else {
			u.untraced++
		}
		u.mu.Unlock()
		hasWrite := false
		for _, tool := range in.Tools {
			hasWrite = hasWrite || tool.Name == "Write"
		}
		lastUser, toolResult := "", false
		for _, m := range in.Messages {
			if m.Role == "user" {
				lastUser = string(m.Content)
				toolResult = toolResult || strings.Contains(string(m.Content), `"tool_result"`)
			}
		}
		dir := ""
		// The harness names its working directory in the system prompt
		// or in an environment block of the first turn.
		if m := u.workingDirectory.FindStringSubmatch(string(raw)); m != nil {
			dir = strings.TrimRight(m[1], `",.`)
		}
		var block map[string]any
		stop := "end_turn"
		switch {
		case hasWrite && !toolResult && strings.Contains(lastUser, "answer.txt") && dir != "":
			block = map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Write", "input": map[string]any{"file_path": dir + "/answer.txt", "content": "done\n"}}
			stop = "tool_use"
		case hasWrite && toolResult:
			block = map[string]any{"type": "text", "text": "Done."}
		default:
			block = map[string]any{"type": "text", "text": "ok"}
		}
		usage := map[string]int{"input_tokens": 50, "output_tokens": 10, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0}
		if !in.Stream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": in.Model, "content": []any{block}, "stop_reason": stop, "usage": usage})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(name string, v any) {
			b, _ := json.Marshal(v)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		}
		event("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": in.Model, "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": 50, "output_tokens": 0, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0}}})
		if block["type"] == "tool_use" {
			input, _ := json.Marshal(block["input"])
			event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}})
			event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		} else {
			event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
			event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": block["text"]}})
		}
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 10}})
		event("message_stop", map[string]any{"type": "message_stop"})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The two SDK harnesses against the real providers through the
// gateway, the fewest calls that prove it (one task, one trial each). It
// runs live only (package realcall; an agent's turns are not reproducible),
// with GATEWAY_TEST_REAL_AGENT_EVAL_PYTHON naming the Python with both SDKs.
func TestAgentEvalsRealProvidersPostgres(t *testing.T) {
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.01"})
	rc.LiveOnly()
	python := os.Getenv("GATEWAY_TEST_REAL_AGENT_EVAL_PYTHON")
	if python == "" {
		t.Fatal("GATEWAY_TEST_REAL_AGENT_EVAL_PYTHON must name a Python with claude-agent-sdk and openai-agents")
	}
	t.Setenv("AGENT_EVAL_OPENAI_API_KEY", rc.Key("OPENAI_API_KEY"))
	t.Setenv("AGENT_EVAL_ANTHROPIC_API_KEY", rc.Key("ANTHROPIC_API_KEY"))
	// GATEWAY_TEST_REAL_AGENT_EVAL_ANTHROPIC_MODEL names another Claude model; GATEWAY_TEST_REAL_AGENT_EVAL_ANTHROPIC_PRICES
	// ("input,output,cache read,cache write,cache write 1h", USD per million
	// tokens, the provider's published prices) is its catalog price.
	claude := "claude-haiku-4-5"
	if v := os.Getenv("GATEWAY_TEST_REAL_AGENT_EVAL_ANTHROPIC_MODEL"); v != "" {
		claude = v
	}
	claudePrices := strings.Split(os.Getenv("GATEWAY_TEST_REAL_AGENT_EVAL_ANTHROPIC_PRICES"), ",")
	up := &agentStandin{}
	lab, srv, api := agentEvalLab(t, false, up.serve(t), func(c *config.Config) {
		c.Features["anthropic_messages"] = true
		c.Features["stream_usage"] = true
		// Claude Code marks prompt-cache breakpoints, and a manual price
		// has no cache-write rate: its calls are valued from the catalog.
		for _, flag := range []string{"price_source_cost_map", "automatic_price_catalog", "external_model_catalog"} {
			c.Features[flag] = len(claudePrices) == 5
		}
		c.Features[evaltypes.AgentEvaluationsFlag] = true
		c.Providers = append(c.Providers,
			config.Provider{ID: "oai", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "AGENT_EVAL_OPENAI_API_KEY"},
			config.Provider{ID: "anth", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "AGENT_EVAL_ANTHROPIC_API_KEY"})
		c.Models = append(c.Models,
			config.Model{ID: "real-mini", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "oai", Model: "gpt-4o-mini-2024-07-18"}}},
			config.Model{ID: "real-haiku", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "anth", Model: claude}}})
		c.PriceBook = append(c.PriceBook,
			config.ManualPrice{ProviderID: "oai", ModelID: "gpt-4o-mini-2024-07-18", InputPerMillion: "0.15", OutputPerMillion: "0.6", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://openai.com/api/pricing/"})
		if len(claudePrices) == 5 {
			// The same prices as an approved budget rate, and a budget on
			// the alias: every call of the agent is admitted against it
			// and settled at what the provider measured.
			for _, flag := range []string{"budget_limits", "quota_native_protocols", "quota_streaming"} {
				c.Features[flag] = true
			}
			anth := c.Providers[len(c.Providers)-1]
			c.Quotas = config.QuotaConfig{
				Policies: []config.QuotaPolicy{{ID: "agent-budget", Subject: "model", SubjectID: "real-haiku", BudgetUSD: "1", BudgetPeriod: "day"}},
				Rates: []config.QuotaRate{{ProviderID: anth.ID, Model: claude, Connection: config.QuotaConnection(anth), InputUSDPerMillion: claudePrices[0], OutputUSDPerMillion: claudePrices[1],
					CacheReadUSDPerMillion: claudePrices[2], CacheWriteUSDPerMillion: claudePrices[3], CacheWrite1hUSDPerMillion: claudePrices[4], Revision: "real_v1"}},
			}
			if err := config.ValidateQuotaConfig(c.Quotas); err != nil {
				t.Fatal(err)
			}
		}
		if len(claudePrices) != 5 {
			c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: "anth", ModelID: claude, InputPerMillion: "1", OutputPerMillion: "5", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://www.anthropic.com/pricing"})
		}
		for i := range c.Keys {
			c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "real-mini", "real-haiku")
		}
	})
	throughSession(lab.s, rc)
	if len(claudePrices) == 5 {
		// The catalog row the cost map would carry for the model, in the
		// feed cache: the run fetches nothing but the provider's answers.
		perToken := func(perMillion string) string {
			r, ok := new(big.Rat).SetString(perMillion)
			if !ok {
				t.Fatalf("price %q", perMillion)
			}
			return r.Quo(r, big.NewRat(1_000_000, 1)).FloatString(12)
		}
		row := `{"input_cost_per_token":` + perToken(claudePrices[0]) + `,"output_cost_per_token":` + perToken(claudePrices[1]) + `,"cache_read_input_token_cost":` + perToken(claudePrices[2]) + `,"cache_creation_input_token_cost":` + perToken(claudePrices[3]) + `,"cache_creation_input_token_cost_above_1hr":` + perToken(claudePrices[4]) + `}`
		lab.s.catalogMu.Lock()
		lab.s.catalogCache["cost_map"] = catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: time.Now(), Models: []catalogModel{{ID: claude, Source: "cost_map", Provider: "anthropic", Mode: "chat", Pricing: json.RawMessage(row)}}}
		lab.s.catalogMu.Unlock()
	}
	targets := []string{
		`{"label": "openai-agents", "kind": "openai_agents_sdk", "model": "real-mini", "settings": {"max_turns": 4}}`,
		`{"label": "claude-agent", "kind": "claude_agent_sdk", "model": "real-haiku", "settings": {"max_turns": 4, "allowed_tools": ["Write"]}}`,
	}
	tasks := `{
  "name": "real sdk harnesses", "dataset": "real-sdk-tasks", "trials": 1,
  "targets": [` + strings.Join(targets, ",") + `],
  "tasks": [
    {"id": "write", "prompt": "Create a file named answer.txt in the current directory containing exactly the word done. Use your file tool, then reply with one word.", "timeout_s": 90,
     "checks": [{"kind": "command", "argv": ["PYTHON", "-c", "import sys; sys.exit(0 if open('answer.txt').read().strip() == 'done' else 3)"]}]}
  ]
}`
	raw := runAgentRunner(t, python, srv.URL, tasks, "--name", "real")
	var report struct {
		AgentEval struct {
			ID string `json:"id"`
		} `json:"agent_eval"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	logLedger(t, lab)
	code, body := api(testToken, "GET", "/v1/agent-evals/"+report.AgentEval.ID, "")
	t.Logf("scorecard %d %s", code, body)
	var card agentCard
	if code != 200 || json.Unmarshal(body, &card) != nil {
		t.Fatal(code)
	}
	for _, sc := range card.Scorecard.Targets {
		if sc.Passed != 1 || sc.ModelCalls < 1 {
			t.Errorf("%s %+v", sc.Label, sc)
		}
	}
	if len(claudePrices) == 5 {
		// Under the budget: one reservation per model call, every one
		// settled at the measured spend, none left at its worst case.
		rows, err := lab.sql.Query(t.Context(), `SELECT state,count(*) FROM gateway_quota_reservations GROUP BY state`)
		if err != nil {
			t.Fatal(err)
		}
		states := map[string]int{}
		for rows.Next() {
			var state string
			var n int
			_ = rows.Scan(&state, &n)
			states[state] = n
		}
		rows.Close()
		// The budget's day counter (in 1e-12 USD) is the ledger's cost.
		var used, valued int64
		_ = lab.sql.QueryRow(t.Context(), `SELECT coalesce(sum(used),0)::bigint FROM gateway_quota_counters WHERE subject='model' AND dimension='day'`).Scan(&used)
		_ = lab.sql.QueryRow(t.Context(), `SELECT coalesce(sum(amount_usd)*1000000000000,0)::bigint FROM gateway_usage_valuations WHERE state='known'`).Scan(&valued)
		t.Logf("budget: reservations %v, model day counter %d, ledger %d (1e-12 USD)", states, used, valued)
		if states["settled"] < 1 || len(states) != 1 || used <= 0 || used != valued {
			t.Errorf("reservations %v, counter %d, ledger %d", states, used, valued)
		}
	}
}

// logLedger logs each usage event's status, error code, measured tokens
// and valuation (no content), for the record of an SDK run.
func logLedger(t *testing.T, l *tracingLab) {
	t.Helper()
	rows, err := l.sql.Query(t.Context(), `SELECT e.status,COALESCE(e.error_code,''),e.input_tokens IS NOT NULL,e.model,COALESCE(v.state,'')||':'||COALESCE(v.reason,'') FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id ORDER BY e.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var status int
		var code, model, valuation string
		var measured bool
		_ = rows.Scan(&status, &code, &measured, &model, &valuation)
		t.Logf("ledger: status %d %s measured=%v model %s valuation %s", status, code, measured, model, valuation)
	}
}
