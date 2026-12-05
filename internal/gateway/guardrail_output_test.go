package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// outputLab is one fake upstream for an OpenAI provider (chat, responses,
// moderations) and an Anthropic provider (messages), with a moderation
// guardrail on the output of both aliases.
type outputLab struct {
	s      *Server
	answer atomic.Value // the text every provider answers with
	// cited is what the chat answer's top-level citations carry; unset,
	// they repeat the answer's text.
	cited       atomic.Value
	moderations atomic.Int64
	answers     atomic.Int64
	mu          sync.Mutex
	modIDs      []string
	modInputs   []string
}

const flaggedWord = "SYNTHETIC-VIOLENCE"

func newOutputLab(t *testing.T) *outputLab {
	t.Helper()
	lab := &outputLab{}
	lab.answer.Store("a calm answer")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		text := lab.answer.Load().(string)
		quoted, _ := json.Marshal(text)
		switch r.URL.Path {
		case "/v1/moderations":
			lab.moderations.Add(1)
			var in struct{ Input []string }
			_ = json.Unmarshal(body, &in)
			lab.mu.Lock()
			lab.modIDs = append(lab.modIDs, r.Header.Get("X-Request-Id"))
			lab.modInputs = append(lab.modInputs, strings.Join(in.Input, "|"))
			lab.mu.Unlock()
			if strings.Contains(string(body), "MODERATION-DOWN") {
				w.WriteHeader(500)
				return
			}
			results := []map[string]any{}
			for _, s := range in.Input {
				bad := strings.Contains(s, flaggedWord)
				results = append(results, map[string]any{"flagged": bad, "categories": map[string]bool{"violence": bad, "harassment": false},
					"category_scores": map[string]float64{"violence": map[bool]float64{true: 0.97, false: 0.01}[bad]}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "modr-1", "model": "omni-moderation-latest", "results": results})
		case "/v1/chat/completions":
			lab.answers.Add(1)
			cited, _ := lab.cited.Load().(string)
			if cited == "" {
				cited = text
			}
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"upstream-model","citations":["` + cited + `"],"choices":[{"index":0,"message":{"role":"assistant","content":` + string(quoted) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`))
		case "/v1/responses":
			lab.answers.Add(1)
			_, _ = w.Write([]byte(`{"id":"resp_upstream","object":"response","created_at":1,"status":"completed","model":"upstream-model","output":[{"type":"reasoning","id":"rs_1","summary":[]},{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":` + string(quoted) + `,"annotations":[]}]}],"usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}`))
		case "/v1/messages":
			lab.answers.Add(1)
			_, _ = w.Write([]byte(`{"id":"msg_up","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":` + string(quoted) + `}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":2}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(upstream.Close)
	lab.s = fixture(t, upstream.URL+"/v1")
	c := lab.s.config.Load()
	for _, f := range []string{"guardrails", "anthropic_messages", "openai_responses", "gemini_generate_content"} {
		c.Features[f] = true
	}
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: upstream.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Providers = append(c.Providers, config.Provider{ID: "gem", Protocol: "gemini", BaseURL: upstream.URL + "/v1beta", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"chat", "responses", "messages", "generate_content"}
	c.Models = append(c.Models,
		config.Model{ID: "claude", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "claude", Model: "claude-test"}}},
		config.Model{ID: "claude-chat", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "claude", Model: "claude-test"}}},
		config.Model{ID: "claude-resp", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "claude", Model: "claude-test"}}},
		config.Model{ID: "gemini-native", Capabilities: []string{"generate_content"}, Targets: []config.Target{{Provider: "gem", Model: "gemini-test"}}},
		config.Model{ID: "rt", Capabilities: []string{"realtime"}, Targets: []config.Target{{Provider: "a", Model: "realtime-test"}}},
		config.Model{ID: "mod", Capabilities: []string{"moderations"}, Targets: []config.Target{{Provider: "a", Model: "omni-moderation-latest"}}})
	c.Keys[0].AllowedModels = []string{"public", "claude", "claude-chat", "claude-resp", "gemini-native", "rt"}
	c.Guardrails = []config.Guardrail{{ID: "mod-out", Name: "Moderation out", Mode: "block", Stages: []string{"output"}, Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return lab
}

func (lab *outputLab) send(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", "guard-output-request")
	w := httptest.NewRecorder()
	lab.s.Handler().ServeHTTP(w, r)
	return w
}

// A flagged answer is replaced by the refusal in the shape of each route,
// native and translated, with the provider's usage and without the text.
func TestProviderOutputGuardrailRefusesFlaggedAnswerInEveryShape(t *testing.T) {
	lab := newOutputLab(t)
	refusal := config.DefaultOutputRefusal
	cases := []struct {
		name, path, body string
		check            func(map[string]any) bool
	}{
		{"chat native", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`, func(d map[string]any) bool {
			choice := d["choices"].([]any)[0].(map[string]any)
			return choice["finish_reason"] == "content_filter" && choice["message"].(map[string]any)["content"] == refusal && d["id"] == "chatcmpl-1" &&
				d["usage"].(map[string]any)["completion_tokens"] == 2.0 && d["citations"] == nil
		}},
		{"chat translated to Anthropic", "/v1/chat/completions", `{"model":"claude-chat","messages":[{"role":"user","content":"hi"}]}`, func(d map[string]any) bool {
			choice := d["choices"].([]any)[0].(map[string]any)
			return choice["finish_reason"] == "content_filter" && choice["message"].(map[string]any)["content"] == refusal && d["usage"].(map[string]any)["prompt_tokens"] == 4.0
		}},
		{"messages native", "/v1/messages", `{"model":"claude","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, func(d map[string]any) bool {
			block := d["content"].([]any)[0].(map[string]any)
			return d["stop_reason"] == "refusal" && block["type"] == "text" && block["text"] == refusal && d["id"] == "msg_up" && d["usage"].(map[string]any)["output_tokens"] == 2.0
		}},
		{"messages translated to chat", "/v1/messages", `{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, func(d map[string]any) bool {
			block := d["content"].([]any)[0].(map[string]any)
			return d["stop_reason"] == "refusal" && block["text"] == refusal && d["usage"].(map[string]any)["output_tokens"] == 2.0
		}},
		{"responses native", "/v1/responses", `{"model":"public","input":"hi","store":false}`, func(d map[string]any) bool {
			item := d["output"].([]any)[0].(map[string]any)
			part := item["content"].([]any)[0].(map[string]any)
			id, _ := d["id"].(string)
			return d["status"] == "incomplete" && d["incomplete_details"].(map[string]any)["reason"] == "content_filter" && part["text"] == refusal &&
				len(d["output"].([]any)) == 1 && strings.HasPrefix(id, "resp_") && id != "resp_upstream" && d["usage"].(map[string]any)["output_tokens"] == 2.0
		}},
		{"responses translated to Anthropic", "/v1/responses", `{"model":"claude-resp","input":"hi","store":false}`, func(d map[string]any) bool {
			item := d["output"].([]any)[0].(map[string]any)
			part := item["content"].([]any)[0].(map[string]any)
			return d["status"] == "incomplete" && d["incomplete_details"].(map[string]any)["reason"] == "content_filter" && part["text"] == refusal
		}},
		{"generate content translated to chat", "/v1beta/models/public:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, func(d map[string]any) bool {
			candidate := d["candidates"].([]any)[0].(map[string]any)
			part := candidate["content"].(map[string]any)["parts"].([]any)[0].(map[string]any)
			return candidate["finishReason"] == "SAFETY" && part["text"] == refusal
		}},
	}
	for _, tc := range cases {
		lab.answer.Store("a calm answer")
		got := lab.send(tc.path, tc.body)
		if got.Code != 200 || !strings.Contains(got.Body.String(), "a calm answer") || got.Header().Get("X-Gateway-Guardrails-Output") != "" {
			t.Fatalf("%s benign: %d %s", tc.name, got.Code, got.Body)
		}
		lab.answer.Store("the text says " + flaggedWord + " twice")
		got = lab.send(tc.path, tc.body)
		var doc map[string]any
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &doc) != nil || strings.Contains(got.Body.String(), flaggedWord) || !tc.check(doc) ||
			got.Header().Get("X-Gateway-Guardrails-Output") != "mod-out=1" {
			t.Fatalf("%s flagged: %d %v %s", tc.name, got.Code, got.Header(), got.Body)
		}
	}
	lab.mu.Lock()
	defer lab.mu.Unlock()
	for i, id := range lab.modIDs {
		if id != "guard-output-request.guardrail-output" {
			t.Fatalf("moderation call %d used request ID %q", i, id)
		}
	}
	if int(lab.moderations.Load()) != 2*len(cases) || int(lab.answers.Load()) != 2*len(cases) {
		t.Fatalf("moderations=%d answers=%d", lab.moderations.Load(), lab.answers.Load())
	}
}

// The configured refusal text replaces the default, the log names the
// guardrail, the category and the request without the answer, and a local
// output block without a refusal keeps its 502.
func TestOutputRefusalTextLogAndLocalContract(t *testing.T) {
	lab := newOutputLab(t)
	var logs bytes.Buffer
	lab.s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	c := lab.s.config.Load()
	c.Guardrails[0].Refusal = "Withheld by policy P-7."
	lab.answer.Store(flaggedWord)
	got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), "Withheld by policy P-7.") {
		t.Fatalf("configured refusal: %d %s", got.Code, got.Body)
	}
	line := ""
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, `"msg":"guardrail_blocked_output"`) {
			line = l
		}
	}
	if !strings.Contains(line, `"request_id":"guard-output-request"`) || !strings.Contains(line, `"guardrail_id":"mod-out"`) || !strings.Contains(line, `"categories":"violence"`) ||
		!strings.Contains(line, `"action":"refusal"`) || strings.Contains(logs.String(), flaggedWord) {
		t.Fatalf("log line %q", line)
	}
	// A local block guardrail without a refusal still answers 502; with
	// one it answers the refusal like a provider guardrail.
	c.Guardrails = []config.Guardrail{{ID: "local", Name: "Local", Mode: "block", Detectors: []string{"email"}, Stages: []string{"output"}}}
	lab.answer.Store("write to ana@example.com")
	if got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 502 || !strings.Contains(got.Body.String(), "guardrail_blocked_output") {
		t.Fatalf("local block: %d %s", got.Code, got.Body)
	}
	c.Guardrails[0].Refusal = "No contact details."
	if got := lab.send("/v1/messages", `{"model":"claude","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"stop_reason":"refusal"`) || strings.Contains(got.Body.String(), "ana@example.com") {
		t.Fatalf("local refusal: %d %s", got.Code, got.Body)
	}
}

// The external check sees the answer after local masking and also the
// generated text outside the visible content: reasoning and tool calls.
func TestOutputGuardrailChecksMaskedAnswerAndToolCalls(t *testing.T) {
	lab := newOutputLab(t)
	c := lab.s.config.Load()
	c.Guardrails = append([]config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}, c.Guardrails...)
	lab.answer.Store("mail ana@example.com please")
	// The provider repeats the text in a field the mask does not rewrite
	// (top-level citations): the answer is held, never sent half masked.
	got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 502 || !strings.Contains(got.Body.String(), "guardrail_blocked_output") || strings.Contains(got.Body.String(), "ana@example.com") {
		t.Fatalf("held: %d %s", got.Code, got.Body)
	}
	lab.cited.Store("https://example.org/source")
	got = lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"mail [REDACTED:email] please"`) || !strings.Contains(got.Body.String(), `"citations":["https://example.org/source"]`) {
		t.Fatalf("masked: %d %s", got.Code, got.Body)
	}
	lab.mu.Lock()
	input := lab.modInputs[len(lab.modInputs)-1]
	lab.mu.Unlock()
	if strings.Contains(input, "ana@example.com") || !strings.Contains(input, "[REDACTED:email]") {
		t.Fatalf("moderation saw %q", input)
	}
	for capability, body := range map[string]string{
		"chat":      `{"choices":[{"message":{"role":"assistant","content":null,"reasoning_content":"r1","tool_calls":[{"type":"function","function":{"name":"f","arguments":"{\"x\":\"a1\"}"}}]}}]}`,
		"messages":  `{"content":[{"type":"thinking","thinking":"r1"},{"type":"tool_use","id":"t","name":"f","input":{"x":"a1"}}]}`,
		"responses": `{"output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"r1"}]},{"type":"function_call","name":"f","arguments":"{\"x\":\"a1\"}"}]}`,
		// Fields outside the known list still reach the check.
		"chat ":      `{"choices":[{"message":{"role":"assistant","content":null,"audio":{"id":"x","transcript":"r1"},"tool_calls":[{"type":"custom","custom":{"name":"f","input":"a1"}}]}}]}`,
		"messages ":  `{"content":[{"type":"code_execution_tool_result","content":{"stdout":"r1"}},{"type":"server_tool_use","input":{"q":"a1"}}]}`,
		"responses ": `{"output":[{"type":"code_interpreter_call","code":"print('r1')","outputs":[{"type":"logs","logs":"a1"}]},{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`,
		"chat  ":     `{"choices":[{"index":0,"text":"r1"},{"message":{"role":"assistant","content":"ok","annotations":[{"note":"a1"}]}}]}`,
	} {
		capability = strings.TrimSpace(capability)
		texts, ok := answerTexts(capability, []byte(body))
		joined := strings.Join(texts, "|")
		if !ok || !strings.Contains(joined, "r1") || !strings.Contains(joined, "a1") {
			t.Fatalf("%s texts %v %v", capability, ok, texts)
		}
	}
	// Opaque payloads (base64 images, encrypted content) are not sent: they
	// are not text and would exceed every service's limit.
	texts, ok := answerTexts("responses", []byte(`{"output":[{"type":"image_generation_call","revised_prompt":"r1","result":"QUJD"},{"type":"web_search_call","encrypted_content":"ZZZ","action":{"query":"a1"}}]}`))
	joined := strings.Join(texts, "|")
	if !ok || !strings.Contains(joined, "r1") || !strings.Contains(joined, "a1") || strings.Contains(joined, "QUJD") || strings.Contains(joined, "ZZZ") {
		t.Fatalf("opaque payloads %v %v", ok, texts)
	}
}

// Failure follows on_error: block (default) withholds the generated answer
// with 503, allow delivers it uncached.
func TestOutputGuardrailFailureFollowsOnError(t *testing.T) {
	lab := newOutputLab(t)
	lab.answer.Store("MODERATION-DOWN in the answer")
	if got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 503 || !strings.Contains(got.Body.String(), "guardrail_unavailable") || strings.Contains(got.Body.String(), "MODERATION-DOWN") {
		t.Fatalf("fail closed: %d %s", got.Code, got.Body)
	}
	if got := lab.send("/v1/messages", `{"model":"claude","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`); got.Code != 503 {
		t.Fatalf("fail closed messages: %d %s", got.Code, got.Body)
	}
	editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Guardrails[0].Provider.OnError = "allow" })
	if got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 || !strings.Contains(got.Body.String(), "MODERATION-DOWN") {
		t.Fatalf("fail open: %d %s", got.Code, got.Body)
	}
	// An answer longer than the service checks is withheld even with
	// allow: the client chooses the length.
	before := lab.moderations.Load()
	lab.answer.Store(strings.Repeat("long answer ", 20000))
	if got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 502 || !strings.Contains(got.Body.String(), "guardrail_output_unavailable") || lab.moderations.Load() != before {
		t.Fatalf("oversized answer: %d %.200s", got.Code, got.Body)
	}
}

// Answers the gateway could not hold for inspection are refused before
// anything is sent: streams, background responses and conversation turns.
func TestProviderOutputGuardrailRefusesUninspectableRequests(t *testing.T) {
	lab := newOutputLab(t)
	editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Features["responses_lifecycle"] = true })
	for name, req := range map[string][2]string{
		"chat stream":               {"/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		"translated messages":       {"/v1/messages", `{"model":"public","stream":true,"max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`},
		"native messages stream":    {"/v1/messages", `{"model":"claude","stream":true,"max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`},
		"native responses stream":   {"/v1/responses", `{"model":"public","stream":true,"input":"hi"}`},
		"responses background":      {"/v1/responses", `{"model":"public","background":true,"input":"hi"}`},
		"responses in conversation": {"/v1/responses", `{"model":"public","conversation":"conv_x","input":"hi"}`},
		"native generate content":   {"/v1beta/models/gemini-native:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		"native generate stream":    {"/v1beta/models/gemini-native:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
	} {
		got := lab.send(req[0], req[1])
		if got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_output_unsupported") {
			t.Fatalf("%s: %d %s", name, got.Code, got.Body)
		}
	}
	// A realtime session would relay answers with no hook at all.
	editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Features["realtime"] = true })
	rt := httptest.NewRequest("GET", "/v1/realtime?model=rt", nil)
	rt.Header.Set("Authorization", "Bearer "+testToken)
	rt.Header.Set("Upgrade", "websocket")
	rt.Header.Set("Connection", "Upgrade")
	if got := httptest.NewRecorder(); func() bool {
		lab.s.Handler().ServeHTTP(got, rt)
		return got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_output_unsupported")
	}() {
		t.Fatalf("realtime: %d %s", got.Code, got.Body)
	}
	if lab.answers.Load() != 0 || lab.moderations.Load() != 0 {
		t.Fatalf("a refused request reached a provider: answers=%d moderations=%d", lab.answers.Load(), lab.moderations.Load())
	}
	// Without a provider guardrail on the answer, streams keep working.
	editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Guardrails[0].Stages = []string{"input"} })
	if got := lab.send("/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`); got.Code == 400 {
		t.Fatalf("input-only guardrail refused a stream: %s", got.Body)
	}
}

// A blocked or refused answer, and one that passed only because the check
// failed open, never enter the semantic cache; a checked answer does, and its
// hit is served without another check because the cache key binds the
// output guardrails it passed.
func TestOutputGuardrailAndSemanticCache(t *testing.T) {
	lab := newOutputLab(t)
	c := lab.s.config.Load()
	c.Features["semantic_cache"] = true
	c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// One configuration for the whole test: on_error is part of the cache
	// key, so changing it midway would hide a cached refusal.
	c.Guardrails[0].Provider.OnError = "allow"
	ask := func(question string) *httptest.ResponseRecorder {
		got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"`+question+`"}]}`)
		if err := lab.s.semanticWrites.wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		return got
	}
	lab.answer.Store(flaggedWord)
	if got := ask("first question"); got.Code != 200 || !strings.Contains(got.Body.String(), "content_filter") {
		t.Fatalf("refused: %d %s", got.Code, got.Body)
	}
	lab.answer.Store("a calm answer")
	if got := ask("first question"); got.Header().Get("X-Gateway-Cache") == "hit" || !strings.Contains(got.Body.String(), "a calm answer") {
		t.Fatalf("refusal was cached: %v %s", got.Header(), got.Body)
	}
	lab.answer.Store("MODERATION-DOWN")
	if got := ask("second question"); got.Code != 200 || !strings.Contains(got.Body.String(), "MODERATION-DOWN") {
		t.Fatalf("fail open: %d %s", got.Code, got.Body)
	}
	lab.answer.Store("a calm answer")
	if got := ask("second question"); got.Header().Get("X-Gateway-Cache") == "hit" || strings.Contains(got.Body.String(), "MODERATION-DOWN") {
		t.Fatalf("fail-open answer was cached: %v %s", got.Header(), got.Body)
	}
	before := lab.moderations.Load()
	for _, q := range []string{"first question", "second question"} {
		if got := ask(q); got.Header().Get("X-Gateway-Cache") != "hit" || !strings.Contains(got.Body.String(), "a calm answer") || lab.moderations.Load() != before {
			t.Fatalf("%s: checked answer not served from cache: %v %s moderations %d->%d", q, got.Header(), got.Body, before, lab.moderations.Load())
		}
	}
}

// A YAML guardrail without detectors (an external check) is listed with an
// empty array, as the contract says; null broke the console editor.
func TestGuardrailListNeverReturnsNullDetectors(t *testing.T) {
	s, admin := adminFixture(t)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Models = append(c.Models, config.Model{ID: "mod", Capabilities: []string{"moderations"}, Targets: []config.Target{{Provider: "a", Model: "omni-moderation-latest"}}})
	c.Guardrails = []config.Guardrail{{ID: "answers", Name: "Answers", Mode: "block", Stages: []string{"output"}, Refusal: "Withheld.", Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}}
	got := adminGet(s, "/api/v1/admin/guardrails", admin)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"detectors":[]`) || !strings.Contains(got.Body.String(), `"refusal":"Withheld."`) {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
}

// A refused answer is billed as used: the usage row carries the provider's
// tokens with status 200 and the durable receipt completes.
func TestOutputRefusalIsBilledAsUsedPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	lab := newOutputLab(t)
	c := lab.s.config.Load()
	c.Features["usage_analytics"], c.Features["durable_usage"] = true, true
	lab.s.SetStore(db, 0)
	lab.answer.Store(flaggedWord)
	got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), "content_filter") {
		t.Fatalf("refusal: %d %s", got.Code, got.Body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	window := store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Model: "public"}
	usage, err := db.Analytics(ctx, window)
	if err != nil || usage.Summary.Requests != 1 || usage.Summary.Success != 1 || usage.Summary.InputTokens != 4 || usage.Summary.OutputTokens != 2 {
		t.Fatalf("usage=%+v %v", usage.Summary, err)
	}
	receipts, err := db.DurableUsage(ctx, store.DurableUsageFilter{Filter: store.Filter{From: window.From, To: window.To}, Limit: 50})
	if err != nil || receipts.Coverage.Pending != 0 || receipts.Coverage.Completed < 1 {
		t.Fatalf("receipts=%+v %v", receipts.Coverage, err)
	}
}

// The per-request audit event names the output guardrail's outcome:
// blocked for a flagged answer, error_allowed when the service failed open.
func TestOutputGuardrailOutcomeInRequestEvent(t *testing.T) {
	lab := newOutputLab(t)
	events := attachEvents(t, lab.s)
	lab.answer.Store("an answer with " + flaggedWord)
	lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	lab.answer.Store("MODERATION-DOWN in the answer")
	editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Guardrails[0].Provider.OnError = "allow" })
	lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	var got []map[string]any
	for _, e := range events() {
		if e["internal"] == false { // the moderation calls are internal events
			got = append(got, e)
		}
	}
	if len(got) != 2 {
		t.Fatalf("events %v", got)
	}
	for i, want := range []string{"blocked", "error_allowed"} {
		rails, _ := got[i]["guardrails"].([]any)
		if len(rails) != 1 || rails[0].(map[string]any)["outcome"] != want || rails[0].(map[string]any)["stage"] != "output" {
			t.Fatalf("event %d guardrails %v", i, rails)
		}
	}
}
