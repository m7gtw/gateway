package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// TestAgentSimulationPostgres: a simulation run plays each scenario as one
// conversation in one session of the request log, ends it at the turn limit
// when the simulated user never stops, and judges the whole transcript.
func TestAgentSimulationPostgres(t *testing.T) {
	l := newTracingLab(t, false, true)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{evaltypes.ExperimentTracesFlag, "session_tracking", "remote_experiments"} {
			c.Features[f] = true
		}
		c.Evaluation.RemoteExperiments.AllowLoopbackHTTP = true
	})
	var ds store.EvalDataset
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"scenarios"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	for id, body := range map[string]string{
		"refund": `{"input":{"goal":"Get a refund for order 42","persona":"An impatient customer","success":"The assistant confirms the refund","opening":"I want my money back for order 42","max_turns":2}}`,
		"hours":  `{"input":{"goal":"Learn the opening hours","persona":"A polite visitor","max_turns":1}}`,
	} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/"+id, body); got.Code != 200 {
			t.Fatal("item", id, got.Code, got.Body.String())
		}
	}
	create := `{"name":"simulated","dataset_id":"` + ds.ID + `","model":"public","evaluator_ids":["` + l.acmeEv.ID + `"],"simulation":{"user_model":"judge","max_turns":3,"temperature":0.7,"seed":42}}`
	// An ordinary run whose item IDs look like a conversation's turns
	// ("q" and "q.a1"): each call counts once, under its own item.
	var plain store.EvalDataset
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"plain"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &plain) != nil {
		t.Fatal("plain dataset", got.Code, got.Body.String())
	}
	for _, id := range []string{"q", "q.a1"} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/datasets/"+plain.ID+"/items/"+id, `{"input":"hello"}`); got.Code != 200 {
			t.Fatal("plain item", id, got.Code, got.Body.String())
		}
	}
	var plainRun store.EvalRun
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", `{"name":"plain","dataset_id":"`+plain.ID+`","model":"public","evaluator_ids":["`+l.acmeEv.ID+`"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &plainRun) != nil {
		t.Fatal("plain run", got.Code, got.Body.String())
	}
	l.waitFor("plain run", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, plainRun.ID) == 1
	})
	var plainDetail struct {
		Run        store.EvalRun       `json:"run"`
		Items      []store.EvalRunItem `json:"items"`
		Simulation *json.RawMessage    `json:"simulation"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+plainRun.ID, l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &plainDetail) != nil {
		t.Fatal("plain detail", got.Code)
	}
	if plainDetail.Run.Cost == nil || plainDetail.Run.Cost.Requests != 4 || plainDetail.Simulation != nil {
		t.Fatalf("plain run cost %+v (want 2 calls and 2 judges), simulation %v", plainDetail.Run.Cost, plainDetail.Simulation)
	}
	for _, it := range plainDetail.Items {
		if it.Cost == nil || it.Cost.Requests != 2 {
			t.Fatalf("plain item %s cost %+v, want its call and its judge", it.ItemID, it.Cost)
		}
	}

	// Off by default: the flag is the operator's.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", create); got.Code != 400 || !strings.Contains(got.Body.String(), "agent_simulation") {
		t.Fatal("simulation without the flag", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["agent_simulation"] = true })
	for name, body := range map[string]string{
		"unknown user model": strings.Replace(create, `"user_model":"judge"`, `"user_model":"nope"`, 1),
		"temperature":        strings.Replace(create, `"temperature":0.7`, `"temperature":3`, 1),
		"concurrency":        strings.Replace(create, `"seed":42`, `"seed":42,"concurrency":5`, 1),
		"ceiling":            strings.Replace(create, `"seed":42`, `"seed":42,"max_cost_usd":-1`, 1),
		"dry run":            strings.Replace(create, `"simulation"`, `"dry_run":true,"simulation"`, 1),
		"turn limit":         strings.Replace(create, `"max_turns":3`, `"max_turns":31`, 1),
		"with sessions":      strings.Replace(create, `"simulation"`, `"sessions":true,"simulation"`, 1),
	} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", body); got.Code != 400 {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	var run store.EvalRun
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", create); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &run) != nil {
		t.Fatal("run", got.Code, got.Body.String())
	}
	var runMeta struct {
		Simulation *struct {
			MaxTurns int `json:"max_turns"`
		} `json:"simulation"`
	}
	if json.Unmarshal(run.Metadata, &runMeta) != nil || run.Total != 2 || run.Origin == "api" || runMeta.Simulation == nil || runMeta.Simulation.MaxTurns != 3 {
		t.Fatalf("run %+v", run)
	}
	l.waitFor("simulation run", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, run.ID) == 1
	})
	items, err := l.s.store.RunItems(t.Context(), run.ID)
	if err != nil || len(items) != 2 {
		t.Fatal("items", len(items), err)
	}
	// The stand-in model never answers the simulator's JSON, so each
	// conversation runs to its scenario's own turn limit.
	want := map[string]struct {
		turns, requests int
	}{"refund": {2, 4}, "hours": {1, 3}}
	for _, it := range items {
		w := want[it.ItemID]
		if it.Status != "completed" || !strings.Contains(it.Output, "[end: turn_limit after "+string(rune('0'+w.turns))+" turns]") {
			t.Fatalf("item %s: %s %q %q", it.ItemID, it.Status, it.Output, it.Error)
		}
		if it.ItemID == "refund" && !strings.HasPrefix(it.Output, "[user] I want my money back for order 42") {
			t.Fatalf("the opening starts the conversation: %q", it.Output)
		}
		session := simulationSession(run, it)
		if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE principal=$1 AND session_id=$2`, "eval:"+run.ID, session); n != w.requests {
			t.Fatalf("item %s: %d requests in its session, want %d", it.ItemID, n, w.requests)
		}
	}
	// The run's cost counts every call of both sides and the judges: 4 + 3
	// conversation calls and 2 judge calls.
	var detail struct {
		Run        store.EvalRun `json:"run"`
		Simulation struct {
			Config eehooks.SimulationConfig `json:"config"`
			Ends   map[string]int           `json:"ends"`
		} `json:"simulation"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+run.ID, l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &detail) != nil {
		t.Fatal("detail", got.Code)
	}
	if detail.Run.Cost == nil || detail.Run.Cost.Requests != 9 || detail.Run.TaskCost == nil || detail.Run.TaskCost.Requests != 7 {
		t.Fatalf("run cost %+v, task %+v", detail.Run.Cost, detail.Run.TaskCost)
	}
	// The simulator check: how the conversations ended, with the settings
	// the run used.
	if detail.Simulation.Ends["turn_limit"] != 2 || detail.Simulation.Config.Concurrency != 2 || detail.Simulation.Config.Seed == nil || *detail.Simulation.Config.Seed != 42 {
		t.Fatalf("simulation %+v", detail.Simulation)
	}
	// Each conversation was judged once, over its whole transcript.
	if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE run_id=$1 AND target_type='run_item'`, run.ID); n != 2 {
		t.Fatalf("%d scores, want 2", n)
	}
	// The agent's second turn carried the whole conversation so far, and
	// the simulated user saw it from its side.
	l.up.mu.Lock()
	agentSecond, userSide, sampled := 0, 0, 0
	for _, b := range l.up.chats {
		if strings.Contains(b, "You play a user talking to an AI assistant") && strings.Contains(b, `"judge-model"`) && strings.Contains(b, `"temperature":0.7`) && strings.Contains(b, `"seed":42`) {
			sampled++
		}
		if !strings.Contains(b, "I want my money back for order 42") {
			continue
		}
		if strings.Contains(b, `"assistant"`) && strings.Count(b, `"role":"user"`) == 2 {
			agentSecond++
		}
		if strings.Contains(b, "You play a user talking to an AI assistant") && strings.Contains(b, "An impatient customer") {
			userSide++
		}
	}
	l.up.mu.Unlock()
	if agentSecond == 0 || userSide == 0 || sampled == 0 {
		t.Fatalf("agent turns with history %d, simulated-user calls with the persona %d, with the simulator's model, temperature and seed %d", agentSecond, userSide, sampled)
	}

	// A spend ceiling below one call's cost: no conversation gets past it.
	var capped store.EvalRun
	ceiling := strings.Replace(create, `"seed":42`, `"seed":42,"max_cost_usd":0.0000001,"concurrency":1`, 1)
	ceiling = strings.Replace(ceiling, `"simulation"`, `"trials":2,"simulation"`, 1)
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", ceiling); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &capped) != nil {
		t.Fatal("capped run", got.Code, got.Body.String())
	}
	l.waitFor("capped run", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, capped.ID) == 1
	})
	cappedItems, _ := l.s.store.RunItems(t.Context(), capped.ID)
	stopped := 0
	for _, it := range cappedItems {
		if strings.Contains(it.Error, "spend ceiling") {
			stopped++
		}
	}
	if len(cappedItems) != 4 || stopped == 0 {
		t.Fatalf("capped run: %d items (2 scenarios x 2 trials), %d stopped by the ceiling", len(cappedItems), stopped)
	}

	// The team's endpoint as the agent under test: each turn posts the
	// conversation so far, in the conversation's session.
	var mu sync.Mutex
	posted := []string{}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Items []struct {
				ItemID    string `json:"item_id"`
				SessionID string `json:"session_id"`
			} `json:"items"`
		}
		_ = json.Unmarshal(raw, &in)
		mu.Lock()
		posted = append(posted, string(raw))
		mu.Unlock()
		outs := []map[string]string{}
		for _, it := range in.Items {
			outs = append(outs, map[string]string{"item_id": it.ItemID, "output": "Remote agent answer for " + it.ItemID})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"outputs": outs})
	}))
	defer endpoint.Close()
	var created struct {
		Endpoint store.RemoteEndpoint `json:"endpoint"`
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/remote-endpoints", `{"team_id":"`+l.acmeTeam+`","name":"agent","url":"`+endpoint.URL+`/run"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &created) != nil {
		t.Fatal("endpoint", got.Code, got.Body.String())
	}
	var remoteRun store.EvalRun
	remote := strings.Replace(create, `"model":"public"`, `"remote_endpoint_id":"`+created.Endpoint.ID+`"`, 1)
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", remote); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &remoteRun) != nil {
		t.Fatal("remote run", got.Code, got.Body.String())
	}
	l.waitFor("remote simulation run", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, remoteRun.ID) == 1
	})
	remoteItems, _ := l.s.store.RunItems(t.Context(), remoteRun.ID)
	for _, it := range remoteItems {
		if it.Status != "completed" || !strings.Contains(it.Output, "[agent] Remote agent answer for "+it.ItemID+".a1") {
			t.Fatalf("remote item %s: %s %q %q", it.ItemID, it.Status, it.Output, it.Error)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	// refund: 2 agent turns; hours: 1.
	if len(posted) != 3 || !strings.Contains(strings.Join(posted, ""), `"session_id":"sim-`) || !strings.Contains(strings.Join(posted, ""), `"messages"`) {
		t.Fatalf("posted to the endpoint: %d %v", len(posted), posted)
	}
}

// simulationSession is the session ID of one conversation, as
// ee/agentsimulation derives it from the run and the item.
func simulationSession(run store.EvalRun, item store.EvalRunItem) string {
	sum := sha256.Sum256([]byte(run.ID + "\x00" + item.ItemID))
	return "sim-" + hex.EncodeToString(sum[:12])
}
