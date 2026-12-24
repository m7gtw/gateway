package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// ceilingLab records every body the upstreams receive; the first upstream
// answers 500 when fail is set, so the request falls back to the second.
type ceilingLab struct {
	s    *Server
	mu   sync.Mutex
	sent []map[string]any
	fail bool
}

func newCeilingLab(t *testing.T, ceilings ...config.RequestCeiling) *ceilingLab {
	t.Helper()
	lab := &ceilingLab{}
	handler := func(first bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			lab.mu.Lock()
			lab.sent = append(lab.sent, body)
			fail := lab.fail && first
			lab.mu.Unlock()
			if fail {
				w.WriteHeader(500)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/responses") {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "resp_1", "object": "response", "status": "completed", "model": body["model"], "output": []any{}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "c", "object": "chat.completion", "created": 1, "model": body["model"], "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
		}
	}
	one, two := httptest.NewServer(handler(true)), httptest.NewServer(handler(false))
	t.Cleanup(one.Close)
	t.Cleanup(two.Close)
	s := fixture(t, one.URL+"/v1", two.URL+"/v1")
	c := s.config.Load()
	c.Features[config.RequestCeilingsFlag], c.Features["request_parameter_policy"], c.Features["openai_responses"] = true, true, true
	c.Keys[0].Team = "support"
	c.Models[0].Capabilities = []string{"chat", "responses"}
	c.Models = append(c.Models, config.Model{ID: "small", Capabilities: []string{"chat", "responses"}, Targets: []config.Target{{Provider: "b", Model: "small-upstream"}}}, config.Model{ID: "forbidden", Targets: []config.Target{{Provider: "b", Model: "x"}}})
	addTestTextPrices(c, "b", "small-upstream")
	c.Keys[0].AllowedModels = []string{"public", "small"}
	c.RequestCeilings = ceilings
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	lab.s = s
	return lab
}

func (lab *ceilingLab) post(t *testing.T, path, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	lab.s.Handler().ServeHTTP(w, r)
	return w
}

func (lab *ceilingLab) last() map[string]any {
	lab.mu.Lock()
	defer lab.mu.Unlock()
	if len(lab.sent) == 0 {
		return nil
	}
	return lab.sent[len(lab.sent)-1]
}

func (lab *ceilingLab) all() []map[string]any {
	lab.mu.Lock()
	defer lab.mu.Unlock()
	return append([]map[string]any{}, lab.sent...)
}

const ceilingChat = `{"model":"public","messages":[{"role":"user","content":"hi"}]`

// TestRequestCeilingsCapChat: the tightest level wins (the key's 300 under
// the team's 500), a larger limit is lowered, a request without one gets
// one, an effort above the ceiling is lowered and none is never added; the
// flag off changes nothing.
func TestRequestCeilingsCapChat(t *testing.T) {
	lab := newCeilingLab(t,
		config.RequestCeiling{Team: "support", MaxOutputTokens: 500, ReasoningEffort: "low"},
		config.RequestCeiling{Key: "test", MaxOutputTokens: 300},
		// A looser child never loosens its parent.
		config.RequestCeiling{Team: "support", EndUser: "alice", MaxOutputTokens: 9000, ReasoningEffort: "high"})
	if w := lab.post(t, "/v1/chat/completions", ceilingChat+`,"max_tokens":4000,"reasoning_effort":"high"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	got := lab.last()
	if got["max_tokens"] != 300.0 || got["reasoning_effort"] != "low" {
		t.Fatalf("capped body %v", got)
	}
	if w := lab.post(t, "/v1/chat/completions", ceilingChat+`}`, endUserHeader, "alice"); w.Code != 200 || w.Header().Get("X-Gateway-Request-Ceiling") == "" {
		t.Fatal(w.Code, w.Body.String())
	}
	got = lab.last()
	if got["max_completion_tokens"] != 300.0 || got["reasoning_effort"] != nil {
		t.Fatalf("a limit is set and no effort added: %v", got)
	}
	if w := lab.post(t, "/v1/chat/completions", ceilingChat+`,"max_completion_tokens":100,"reasoning_effort":"minimal"}`); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if got = lab.last(); got["max_completion_tokens"] != 100.0 || got["reasoning_effort"] != "minimal" {
		t.Fatalf("values under the ceiling are kept: %v", got)
	}
	// Provider-native thinking controls forwarded as is.
	lab.post(t, "/v1/chat/completions", ceilingChat+`,"reasoning":{"effort":"high","max_tokens":20000},"extra_body":{"google":{"thinking_config":{"thinking_budget":-1,"thinking_level":"high"}},"thinking":{"type":"enabled","budget_tokens":30000}}}`)
	got = lab.last()
	reasoning, _ := got["reasoning"].(map[string]any)
	extra, _ := got["extra_body"].(map[string]any)
	google, _ := extra["google"].(map[string]any)
	tc, _ := google["thinking_config"].(map[string]any)
	thinking, _ := extra["thinking"].(map[string]any)
	if reasoning["effort"] != "low" || reasoning["max_tokens"] != 1024.0 || tc["thinking_budget"] != 1024.0 || tc["thinking_level"] != "low" || thinking["budget_tokens"] != 1024.0 {
		t.Fatalf("native thinking controls %v", got)
	}
	// An unreadable limit under a ceiling is refused before any call.
	before := len(lab.all())
	if w := lab.post(t, "/v1/chat/completions", ceilingChat+`,"max_tokens":"lots"}`); w.Code != 400 || len(lab.all()) != before {
		t.Fatalf("unreadable limit %d %s", w.Code, w.Body.String())
	}
	lab.s.config.Load().Features[config.RequestCeilingsFlag] = false
	lab.post(t, "/v1/chat/completions", ceilingChat+`,"max_tokens":4000,"reasoning_effort":"high"}`)
	if got = lab.last(); got["max_tokens"] != 4000.0 || got["reasoning_effort"] != "high" {
		t.Fatalf("flag off %v", got)
	}
}

// TestRequestCeilingsEveryAttempt: a target override that raises the limit
// and a fallback to the next target are capped too, and a limit the
// ceiling set is lowered to the target model's own maximum.
func TestRequestCeilingsEveryAttempt(t *testing.T) {
	lab := newCeilingLab(t, config.RequestCeiling{Organization: "acme", MaxOutputTokens: 800}, config.RequestCeiling{Key: "test", ReasoningEffort: "medium"})
	c := lab.s.config.Load()
	c.Models[0].Targets[1].RequestOverrides = map[string]any{"max_tokens": 50000, "reasoning_effort": "high"}
	c.Quotas.Rates = append(c.Quotas.Rates, config.QuotaRate{ProviderID: "b", Model: "upstream-model", MaxOutputTokens: 600})
	lab.fail = true
	if w := lab.post(t, "/v1/chat/completions", ceilingChat+`,"max_tokens":700}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	sent := lab.all()
	if len(sent) != 2 {
		t.Fatalf("%d attempts", len(sent))
	}
	// The organization ceiling is not this key's (it has no organization):
	// only the key's effort applies, and it holds against the override.
	if sent[1]["max_tokens"] != 50000.0 || sent[1]["reasoning_effort"] != "medium" {
		t.Fatalf("the override raised the effort: %v", sent[1])
	}
	c.RequestCeilings = []config.RequestCeiling{{Key: "test", MaxOutputTokens: 800}}
	lab.mu.Lock()
	lab.sent = nil
	lab.mu.Unlock()
	lab.post(t, "/v1/chat/completions", ceilingChat+`}`)
	sent = lab.all()
	if len(sent) != 2 || sent[0]["max_completion_tokens"] != 600.0 || sent[1]["max_tokens"] != 600.0 {
		t.Fatalf("a set limit stays under the model's maximum and the override is capped: %v", sent)
	}
}

// TestRequestCeilingsDefaultModel: a request without a model takes the
// default model, which is checked like a named one; a request that names a
// model keeps it.
func TestRequestCeilingsDefaultModel(t *testing.T) {
	lab := newCeilingLab(t, config.RequestCeiling{Team: "support", DefaultModel: "small"})
	if w := lab.post(t, "/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`); w.Code != 200 || w.Header().Get("X-Gateway-Default-Model") != "small" {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := lab.last(); got["model"] != "small-upstream" {
		t.Fatalf("default model %v", got)
	}
	if w := lab.post(t, "/v1/responses", `{"input":"hi"}`); w.Code != 200 || lab.last()["model"] != "small-upstream" {
		t.Fatalf("responses default model %d %s", w.Code, w.Body.String())
	}
	if w := lab.post(t, "/v1/chat/completions", ceilingChat+`}`); w.Code != 200 || lab.last()["model"] != "upstream-model" {
		t.Fatal("a named model is kept", w.Code)
	}
	// A default the key may not use is refused like a named one.
	lab.s.config.Load().RequestCeilings = []config.RequestCeiling{{Team: "support", DefaultModel: "forbidden"}}
	if w := lab.post(t, "/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`); w.Code != 403 {
		t.Fatalf("forbidden default model %d %s", w.Code, w.Body.String())
	}
	lab.s.config.Load().RequestCeilings = nil
	if w := lab.post(t, "/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`); w.Code != 400 {
		t.Fatalf("no default: %d", w.Code)
	}
}

// TestRequestCeilingsNativeResponses: max_output_tokens and reasoning.effort
// of a native Responses request are capped.
func TestRequestCeilingsNativeResponses(t *testing.T) {
	lab := newCeilingLab(t, config.RequestCeiling{Key: "test", MaxOutputTokens: 256, ReasoningEffort: "low"})
	lab.s.config.Load().Models[0].Targets = lab.s.config.Load().Models[0].Targets[1:]
	if w := lab.post(t, "/v1/responses", `{"model":"public","input":"hi","max_output_tokens":9000,"reasoning":{"effort":"xhigh"}}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	got := lab.last()
	reasoning, _ := got["reasoning"].(map[string]any)
	if got["max_output_tokens"] != 256.0 || reasoning["effort"] != "low" {
		t.Fatalf("native responses %v", got)
	}
	lab.post(t, "/v1/responses", `{"model":"public","input":"hi"}`)
	if got = lab.last(); got["max_output_tokens"] != 256.0 || got["reasoning"] != nil {
		t.Fatalf("a limit is set, no reasoning added: %v", got)
	}
}

func TestCapNativeMessagesAndGemini(t *testing.T) {
	c := &requestCeiling{maxOutput: 1000, effort: "low", effortRank: 2}
	body := map[string]json.RawMessage{"max_tokens": json.RawMessage(`64000`), "thinking": json.RawMessage(`{"type":"enabled","budget_tokens":32000}`)}
	out, changed, err := capNativeBody("messages", body, c, 1000)
	if err != nil || !changed || string(out["max_tokens"]) != "1000" || string(out["thinking"]) != `{"budget_tokens":1024,"type":"enabled"}` || string(body["max_tokens"]) != "64000" {
		t.Fatalf("messages %v %s %s", err, out["max_tokens"], out["thinking"])
	}
	adaptive := map[string]json.RawMessage{"max_tokens": json.RawMessage(`10`), "thinking": json.RawMessage(`{"type":"adaptive"}`), "output_config": json.RawMessage(`{"effort":"max"}`)}
	out, _, _ = capNativeBody("messages", adaptive, c, 1000)
	if string(out["output_config"]) != `{"effort":"low"}` || string(out["thinking"]) != `{"type":"adaptive"}` {
		t.Fatalf("adaptive %s %s", out["output_config"], out["thinking"])
	}
	off := &requestCeiling{effort: "none", effortRank: 0}
	out, _, _ = capNativeBody("messages", adaptive, off, 0)
	if string(out["thinking"]) != `{"type":"disabled"}` {
		t.Fatalf("none turns thinking off: %s", out["thinking"])
	}
	gemini := map[string]json.RawMessage{"generationConfig": json.RawMessage(`{"maxOutputTokens":8192,"thinkingConfig":{"thinkingBudget":-1,"thinkingLevel":"high"}}`)}
	out, _, _ = capNativeBody("generate_content", gemini, c, 1000)
	var gen map[string]any
	_ = json.Unmarshal(out["generationConfig"], &gen)
	tc, _ := gen["thinkingConfig"].(map[string]any)
	if gen["maxOutputTokens"] != 1000.0 || tc["thinkingBudget"] != 1024.0 || tc["thinkingLevel"] != "low" {
		t.Fatalf("gemini %v", gen)
	}
	empty := map[string]json.RawMessage{"contents": json.RawMessage(`[]`)}
	out, _, _ = capNativeBody("generate_content", empty, c, 700)
	if string(out["generationConfig"]) != `{"maxOutputTokens":700}` {
		t.Fatalf("gemini fill %s", out["generationConfig"])
	}
}

func TestRequestCeilingsValidation(t *testing.T) {
	base := func(entries ...config.RequestCeiling) error {
		c := &config.Config{Version: 1, Models: []config.Model{{ID: "public"}}, RequestCeilings: entries}
		return c.ValidateRequestCeilings()
	}
	if err := base(config.RequestCeiling{Team: "support", EndUser: "alice@example.com", MaxOutputTokens: 1}, config.RequestCeiling{Organization: "acme", ReasoningEffort: "none"}, config.RequestCeiling{Key: "k1", DefaultModel: "public"}); err != nil {
		t.Fatal(err)
	}
	for name, entry := range map[string]config.RequestCeiling{
		"no subject":     {MaxOutputTokens: 1},
		"two subjects":   {Team: "support", Key: "k1", MaxOutputTokens: 1},
		"end user alone": {EndUser: "alice", MaxOutputTokens: 1},
		"nothing set":    {Team: "support"},
		"bad effort":     {Team: "support", ReasoningEffort: "extreme"},
		"bad limit":      {Team: "support", MaxOutputTokens: -1},
		"unknown model":  {Team: "support", DefaultModel: "nope"},
	} {
		if base(entry) == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if base(config.RequestCeiling{Team: "support", MaxOutputTokens: 1}, config.RequestCeiling{Team: "support", ReasoningEffort: "low"}) == nil {
		t.Fatal("a repeated subject accepted")
	}
}
