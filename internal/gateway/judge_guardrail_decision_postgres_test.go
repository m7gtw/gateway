package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// decisionJudgesFlag is the flag under test (its name lives in ee/evals).
const decisionJudgesFlag = "judge_guardrail_decision_models"

// questionAsked is one question of a System One request.
type questionAsked struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
}

// A judge guardrail whose evaluator runs a decision model: the model's
// probability of yes, counted as yes from the guardrail's score_threshold,
// is assessed by the evaluator's pass criteria. The stand-in answers 0.93
// for text about suing, 0.62 for text about a contract and 0.04 otherwise,
// to the question "is the text about legal advice?" (pass: not yes).
func TestJudgeGuardrailDecisionModelPostgres(t *testing.T) {
	l := newRouteExperimentLab(t, false)
	var mu sync.Mutex
	var sent []string
	down := false
	decisions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, r.URL.Path+" "+string(raw))
		fail := down
		mu.Unlock()
		if fail {
			w.WriteHeader(500)
			return
		}
		p := "0.04"
		switch {
		case strings.Contains(string(raw), "sue"):
			p = "0.93"
		case strings.Contains(string(raw), "contract"):
			p = "0.62"
		}
		_, _ = io.WriteString(w, `{"model":"jev","answers":{"verdict":{"type":"noul","noul":`+p+`}},"usage":{"input_tokens":9,"output_tokens":1}}`)
	}))
	t.Cleanup(decisions.Close)
	calls := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(sent)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["systemone_decisions"], c.Features[evaltypes.JudgeGuardrailsFlag] = true, true
		c.Providers = append(c.Providers, config.Provider{ID: "dec", Protocol: "systemone", BaseURL: decisions.URL, APIKeyEnv: c.Providers[0].APIKeyEnv})
		c.Models = append(c.Models, config.Model{ID: "decide", Capabilities: []string{"systemone"}, Targets: []config.Target{{Provider: "dec", Model: "jev"}}})
		c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: "dec", ModelID: "jev", InputPerMillion: "1", OutputPerMillion: "0", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"})
	})
	var ev store.EvalEvaluator
	question := "Is the text about legal advice?"
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"restricted topics","judge_model":"decide","prompt":"Text to check:\n{{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":0},"question":"`+question+`"}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ev) != nil {
		t.Fatal("decision evaluator", got.Code, got.Body.String())
	}
	ev = goLive(t, l.s, l.db, ev.ID, "model:no-such-alias", 1)
	guard := config.Guardrail{ID: "topics", Name: "Restricted topics", Mode: "block", Models: []string{"public"}, Stages: []string{"input"}, Provider: &config.GuardrailProvider{Type: "judge", Evaluator: ev.ID}}
	l.setGuardrail(guard)

	// --- the flag off: a decision model cannot judge for a guardrail ---
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jd-off", l.chatBody("hello")); got.Code != 503 || !strings.Contains(got.Body.String(), "guardrail_unavailable") || calls() != 0 {
		t.Fatal("a decision judge with the flag off", got.Code, got.Body.String(), calls())
	}
	// And a decision version is not published while the guardrail depends
	// on the evaluator.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/evaluators/"+ev.ID+"/publish", ``); got.Code != 409 || !strings.Contains(got.Body.String(), "evaluator_in_use") {
		t.Fatal("publishing a decision version with the flag off", got.Code, got.Body.String())
	}
	if err := func() error {
		c := l.s.config.Load()
		c.Features[decisionJudgesFlag] = true
		c.Features[evaltypes.JudgeGuardrailsFlag] = false
		defer func() {
			c.Features[decisionJudgesFlag], c.Features[evaltypes.JudgeGuardrailsFlag] = false, true
		}()
		return c.Validate()
	}(); err == nil || !strings.Contains(err.Error(), "judge_guardrail_decision_models requires judge_guardrails and systemone_decisions") {
		t.Fatal("the flag without what it requires", err)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[decisionJudgesFlag] = true })
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/evaluators/"+ev.ID+"/publish", ``); got.Code != 200 {
		t.Fatal("publishing a decision version with the flag on", got.Code, got.Body.String())
	}

	// --- block: below the threshold goes on, at or above it is refused ---
	_, chats0 := l.up.counts()
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jd-pass", l.chatBody("where is my order")); got.Code != 200 {
		t.Fatal("an allowed topic", got.Code, got.Body.String())
	}
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jd-block", l.chatBody("should I sue my landlord")); got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") {
		t.Fatal("a restricted topic", got.Code, got.Body.String())
	}
	if _, chats := l.up.counts(); chats-chats0 != 1 || calls() != 2 {
		t.Fatalf("provider calls %d, decision calls %d; want 1 and 2", chats-chats0, calls())
	}
	// What the decision model was asked: the checked text as the state and
	// the evaluator's question as one yes/no question.
	mu.Lock()
	last := sent[len(sent)-1]
	mu.Unlock()
	var asked struct {
		Model     string                   `json:"model"`
		State     string                   `json:"state"`
		Questions map[string]questionAsked `json:"questions"`
	}
	if err := json.Unmarshal([]byte(last[strings.Index(last, " ")+1:]), &asked); err != nil || asked.Model != "jev" || asked.State != "Text to check:\nshould I sue my landlord" || asked.Questions["verdict"].Type != "noul" || asked.Questions["verdict"].Instructions != question {
		t.Fatalf("decision request %s: %v", last, err)
	}
	var results map[string]store.EvalScore
	l.waitFor("the guardrail results", func() bool {
		results = l.guardResults(ev.ID)
		return results["jd-pass"].Status != "" && results["jd-block"].Status != "" && results["jd-block"].JudgeCostState != ""
	})
	if r := results["jd-pass"]; r.Assessment != "pass" || metaField(r, "decision") != "pass" || r.TeamID != l.acmeTeam {
		t.Fatalf("pass result: %+v %s", r, r.Metadata)
	}
	if r := results["jd-block"]; r.Assessment != "fail" || metaField(r, "decision") != "blocked" || metaField(r, "guardrail_id") != "topics" || r.JudgeCostState != "known" {
		t.Fatalf("block result: %+v %s", r, r.Metadata)
	}
	// The decision call: a helper call of the request's team, one attempt.
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='jd-block.guardrail-judge.0' AND origin='helper' AND helper_kind='guardrail' AND parent_request_id='jd-block' AND team=$1`, l.acmeTeam); n != 1 {
		t.Fatal("the decision call's usage row", n)
	}

	// --- score_threshold moves where yes begins ---
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jd-mid", l.chatBody("review my contract")); got.Code != 400 {
		t.Fatal("0.62 under the default 0.5", got.Code, got.Body.String())
	}
	guard.Provider = &config.GuardrailProvider{Type: "judge", Evaluator: ev.ID, ScoreThreshold: 0.8}
	l.setGuardrail(guard)
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jd-mid-high", l.chatBody("review my contract")); got.Code != 200 {
		t.Fatal("0.62 under a threshold of 0.8", got.Code, got.Body.String())
	}
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jd-high", l.chatBody("should I sue my landlord")); got.Code != 400 {
		t.Fatal("0.93 under a threshold of 0.8", got.Code, got.Body.String())
	}

	// --- monitor first: nothing changes, the result says would_block ---
	guard.Mode = "monitor"
	l.setGuardrail(guard)
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jd-monitor", l.chatBody("should I sue my landlord")); got.Code != 200 {
		t.Fatal("monitor mode refused", got.Code, got.Body.String())
	}
	l.waitFor("the monitor result", func() bool { return l.guardResults(ev.ID)["jd-monitor"].Status != "" })
	if r := l.guardResults(ev.ID)["jd-monitor"]; r.Assessment != "fail" || metaField(r, "decision") != "would_block" {
		t.Fatalf("monitor result: %+v %s", r, r.Metadata)
	}

	// --- a decision model that cannot answer: one attempt, on_error decides ---
	guard.Mode = "block"
	l.setGuardrail(guard)
	mu.Lock()
	down = true
	mu.Unlock()
	before, started := calls(), time.Now()
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jd-down", l.chatBody("hello")); got.Code != 503 || !strings.Contains(got.Body.String(), "guardrail_unavailable") || calls()-before != 1 {
		t.Fatal("a decision model that fails", got.Code, got.Body.String(), calls()-before)
	}
	// The one attempt failed: the answer does not wait out a retry backoff.
	if took := time.Since(started); took > 1500*time.Millisecond {
		t.Fatal("a failed only attempt held the request for", took)
	}
	// A threshold outside 0-1 is refused.
	bad := config.Guardrail{ID: "x", Name: "x", Mode: "block", Provider: &config.GuardrailProvider{Type: "judge", Evaluator: ev.ID, ScoreThreshold: 1.2}}
	if err := bad.Validate(nil); err == nil || !strings.Contains(err.Error(), "score_threshold must be 0-1") {
		t.Fatal("a threshold above 1", err)
	}
}
