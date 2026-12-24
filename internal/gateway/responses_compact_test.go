package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/realcall"
)

// The provider's compaction answer, as its API reference shows it and the
// real call recorded it: no model, no status, the image setting echoed,
// the compacted window and the Responses usage.
const compactAnswer = `{"id":"resp_compact_1","object":"response.compaction","created_at":1764967971,"image":{"context_compression":"disabled"},"output":[{"id":"msg_000","type":"message","role":"user","status":"completed","content":[{"type":"input_text","text":"Plan a trip"}]},{"id":"cmp_001","type":"compaction","encrypted_content":"c3RhbmQtaW4="}],"usage":{"input_tokens":139,"input_tokens_details":{"cached_tokens":0},"output_tokens":438,"output_tokens_details":{"reasoning_tokens":64},"total_tokens":577}}`

type compactUpstream struct {
	mu     sync.Mutex
	paths  []string
	bodies []map[string]json.RawMessage
	status atomic.Int64
	answer atomic.Value
}

func newCompactUpstream(t *testing.T) (*compactUpstream, *httptest.Server) {
	t.Helper()
	u := &compactUpstream{}
	u.answer.Store(compactAnswer)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]json.RawMessage
		_ = json.Unmarshal(raw, &body)
		u.mu.Lock()
		u.paths = append(u.paths, r.URL.RequestURI())
		u.bodies = append(u.bodies, body)
		u.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer upstream-secret" || r.Header.Get("traceparent") == "" {
			t.Errorf("upstream auth/correlation = %q %q", r.Header.Get("Authorization"), r.Header.Get("traceparent"))
		}
		if status := u.status.Load(); status != 0 {
			w.WriteHeader(int(status))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(u.answer.Load().(string)))
	}))
	t.Cleanup(server.Close)
	return u, server
}

func (u *compactUpstream) calls() ([]string, []map[string]json.RawMessage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.paths...), append([]map[string]json.RawMessage(nil), u.bodies...)
}

func compactCall(s *Server, body string) *httptest.ResponseRecorder {
	return callAs(s, testToken, "POST", "/v1/responses/compact", body)
}

const compactRequest = `{"model":"public","input":[{"role":"user","content":"Plan a trip"},{"role":"assistant","content":"Day 1: Alfama."}],"instructions":"Keep the dates."}`

// POST /v1/responses/compact is the Responses route's compaction: the same
// flag, scope and alias, the provider's /responses/compact path, the body
// passed through with the target's model, the answer relayed as sent.
func TestResponsesCompactRoute(t *testing.T) {
	upstream, server := newCompactUpstream(t)
	s := fixture(t, server.URL+"/v1")
	editLiveConfig(s, func(c *config.Config) {
		c.Features["openai_responses"] = true
		c.Models[0].Capabilities = []string{"responses"}
	})
	got := compactCall(s, compactRequest)
	if got.Code != 200 || got.Body.String() != compactAnswer || got.Header().Get("X-Gateway-Provider") != "a" || got.Header().Get("X-Request-Id") == "" {
		t.Fatalf("compact = %d %s %v", got.Code, got.Body.String(), got.Header())
	}
	paths, bodies := upstream.calls()
	if len(paths) != 1 || paths[0] != "/v1/responses/compact" {
		t.Fatalf("upstream paths = %v", paths)
	}
	if string(bodies[0]["model"]) != `"upstream-model"` || string(bodies[0]["instructions"]) != `"Keep the dates."` || !strings.Contains(string(bodies[0]["input"]), "Day 1: Alfama.") {
		t.Fatalf("upstream body = %v", bodies[0])
	}
	// Refused before any call: a stream or background compaction, a key
	// without the route's scope, the route's flag off.
	for name, tc := range map[string]struct {
		body, scope string
		feature     bool
		status      int
	}{
		"stream":        {strings.TrimSuffix(compactRequest, "}") + `,"stream":true}`, "", true, 422},
		"background":    {strings.TrimSuffix(compactRequest, "}") + `,"background":true}`, "", true, 422},
		"stream text":   {strings.TrimSuffix(compactRequest, "}") + `,"stream":"yes"}`, "", true, 422},
		"wrong scope":   {compactRequest, "route:chat", true, 403},
		"flag off":      {compactRequest, "", false, 404},
		"no model":      {`{"input":"x"}`, "", true, 400},
		"unknown alias": {`{"model":"other","input":"x"}`, "", true, 403},
	} {
		editLiveConfig(s, func(c *config.Config) {
			c.Features["openai_responses"] = tc.feature
			c.Keys[0].Scopes = []string{"route:*"}
			if tc.scope != "" {
				c.Keys[0].Scopes = []string{tc.scope}
			}
		})
		if got := compactCall(s, tc.body); got.Code != tc.status {
			t.Errorf("%s = %d %s", name, got.Code, got.Body.String())
		}
	}
	if paths, _ := upstream.calls(); len(paths) != 1 {
		t.Fatalf("a refused compaction reached the provider: %v", paths)
	}
}

// An alias whose target is translated through Chat Completions cannot
// compact; a target's own Responses path gains the suffix, before its
// query; a path that is not a Responses path is refused before the call.
func TestResponsesCompactTargetPaths(t *testing.T) {
	upstream, server := newCompactUpstream(t)
	s := fixture(t, server.URL+"/v1")
	editLiveConfig(s, func(c *config.Config) {
		c.Features["openai_responses"] = true
		c.Models[0].Capabilities = []string{"responses"}
		c.Models[0].Targets[0].API = config.TargetAPIChatCompletions
	})
	if got := compactCall(s, compactRequest); got.Code != 422 || !strings.Contains(got.Body.String(), "capability_unsupported") {
		t.Fatalf("translated alias = %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Models[0].Targets[0].API = ""
		c.Models[0].Targets[0].Paths = map[string]string{"responses": "/openai/responses?api-version=preview"}
	})
	if got := compactCall(s, compactRequest); got.Code != 200 {
		t.Fatalf("own path = %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Models[0].Targets[0].Paths = map[string]string{"responses": "/openai/deployments/x/run"}
	})
	if got := compactCall(s, compactRequest); got.Code != 422 || !strings.Contains(got.Body.String(), "without a compaction route") {
		t.Fatalf("path without a compaction route = %d %s", got.Code, got.Body.String())
	}
	if paths, _ := upstream.calls(); len(paths) != 1 || paths[0] != "/v1/openai/responses/compact?api-version=preview" {
		t.Fatalf("upstream paths = %v", paths)
	}
}

func TestCompactPath(t *testing.T) {
	for path, want := range map[string]string{
		"/responses":                        "/responses/compact",
		"/v1/responses":                     "/v1/responses/compact",
		"/openai/responses?api-version=x":   "/openai/responses/compact?api-version=x",
		"/responses/":                       "",
		"/chat/completions":                 "",
		"/openai/my-responses":              "",
		"/openai/responses/compact?x=1":     "",
		"/openai/responses-v2?x=/responses": "",
	} {
		if got := compactPath(path); got != want {
			t.Errorf("compactPath(%q) = %q, want %q", path, got, want)
		}
	}
}

// A stateless compaction falls back to the next target like a stateless
// Responses request; one that names a previous response stays on one
// target, as on /v1/responses.
func TestResponsesCompactFallback(t *testing.T) {
	first, firstServer := newCompactUpstream(t)
	first.status.Store(429)
	second, secondServer := newCompactUpstream(t)
	s := fixture(t, firstServer.URL+"/v1", secondServer.URL+"/v1")
	editLiveConfig(s, func(c *config.Config) {
		c.Features["openai_responses"] = true
		c.Models[0].Capabilities = []string{"responses"}
	})
	if got := compactCall(s, compactRequest); got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "b" {
		t.Fatalf("stateless fallback = %d %s", got.Code, got.Body.String())
	}
	if got := compactCall(s, `{"model":"public","input":"x","previous_response_id":"resp_raw"}`); got.Code != 422 || !strings.Contains(got.Body.String(), "stateful_route_requires_one_target") {
		t.Fatalf("stateful compaction on two targets = %d %s", got.Code, got.Body.String())
	}
	a, _ := first.calls()
	b, _ := second.calls()
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("calls: first %v second %v", a, b)
	}
}

// The request parameter policy and the request ceilings set only what a
// compaction takes: never an output limit, sampling or reasoning.
func TestResponsesCompactPolicyFields(t *testing.T) {
	upstream, server := newCompactUpstream(t)
	s := fixture(t, server.URL+"/v1")
	editLiveConfig(s, func(c *config.Config) {
		c.Features["openai_responses"] = true
		c.Features["request_parameter_policy"] = true
		c.Models[0].Capabilities = []string{"responses"}
		c.Models[0].Targets[0].MaxOutputTokens = 512
		c.Models[0].Targets[0].RequestDefaults = map[string]any{"temperature": 0.2, "service_tier": "flex", "reasoning_effort": "low"}
	})
	if got := compactCall(s, compactRequest); got.Code != 200 {
		t.Fatalf("compact = %d %s", got.Code, got.Body.String())
	}
	_, bodies := upstream.calls()
	for _, field := range []string{"max_output_tokens", "temperature", "reasoning"} {
		if _, sent := bodies[0][field]; sent {
			t.Errorf("%s sent on a compaction: %v", field, bodies[0])
		}
	}
	if string(bodies[0]["service_tier"]) != `"flex"` {
		t.Errorf("service_tier not defaulted: %v", bodies[0])
	}
	// The same policy on /v1/responses still sets them.
	if got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"x","store":false}`); got.Code != 200 {
		t.Fatalf("responses = %d %s", got.Code, got.Body.String())
	}
	_, bodies = upstream.calls()
	if string(bodies[1]["max_output_tokens"]) != "512" || len(bodies[1]["temperature"]) == 0 {
		t.Fatalf("responses policy: %v", bodies[1])
	}
}

// An output guardrail reads the compacted window: a mask rewrites the
// readable items, and a block answers a compaction whose window is the
// refusal alone, with the provider's usage.
func TestResponsesCompactOutputGuardrails(t *testing.T) {
	upstream, server := newCompactUpstream(t)
	upstream.answer.Store(strings.Replace(compactAnswer, "Plan a trip", "Plan a trip for ana@example.com", 1))
	s := fixture(t, server.URL+"/v1")
	editLiveConfig(s, func(c *config.Config) {
		c.Features["openai_responses"] = true
		c.Features["guardrails"] = true
		c.Models[0].Capabilities = []string{"responses"}
		c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
	})
	got := compactCall(s, compactRequest)
	if got.Code != 200 || strings.Contains(got.Body.String(), "ana@example.com") || !strings.Contains(got.Body.String(), "[REDACTED:email]") || !strings.Contains(got.Body.String(), `"encrypted_content":"c3RhbmQtaW4="`) {
		t.Fatalf("masked compaction = %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "block", Detectors: []string{"email"}, Stages: []string{"output"}, Refusal: "Withheld by policy."}}
	})
	got = compactCall(s, compactRequest)
	var answer struct {
		Object string            `json:"object"`
		ID     string            `json:"id"`
		Output []json.RawMessage `json:"output"`
		Usage  map[string]any    `json:"usage"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &answer); err != nil || got.Code != 200 || answer.Object != "response.compaction" || len(answer.Output) != 1 || !strings.Contains(string(answer.Output[0]), "Withheld by policy.") || answer.Usage["input_tokens"] == nil || answer.ID == "resp_compact_1" || strings.Contains(got.Body.String(), "ana@example.com") {
		t.Fatalf("blocked compaction = %d %s", got.Code, got.Body.String())
	}
	// An input guardrail reads the window before any call.
	before, _ := upstream.calls()
	editLiveConfig(s, func(c *config.Config) {
		c.Guardrails = []config.Guardrail{{ID: "pii-in", Name: "PII in", Mode: "block", Detectors: []string{"email"}, Stages: []string{"input"}}}
	})
	if got := compactCall(s, `{"model":"public","input":"write to ana@example.com"}`); got.Code < 400 {
		t.Fatalf("input guardrail = %d %s", got.Code, got.Body.String())
	}
	if after, _ := upstream.calls(); len(after) != len(before) {
		t.Fatal("a blocked compaction reached the provider")
	}
}

// The budget profile of a compaction: its members, its output bound (the
// approved rate's max_output_tokens) and its answer's measurement.
func TestQuotaCompactionProfile(t *testing.T) {
	c := validatorQuotaConfig()
	target := config.Target{Provider: "a", Model: "gpt-x"}
	if _, _, reason := quotaCompactionRequest(c, target, decodeNumbers(t, `{"model":"m","input":"hi"}`)); reason != "output_limit_required" {
		t.Fatalf("no output bound: %q", reason)
	}
	c.Quotas.Rates = []config.QuotaRate{{ProviderID: "a", Model: "gpt-x", MaxOutputTokens: 4096}}
	for body, want := range map[string]string{
		`{"model":"m","input":"hi"}`: "",
		`{"model":"m","input":[{"role":"user","content":"hi"},{"type":"compaction","id":"cmp_1","encrypted_content":"abc"}],"instructions":"x","prompt_cache_key":"k","prompt_cache_retention":"24h","safety_identifier":"u","service_tier":"flex"}`: "",
		`{"model":"m","input":"hi","previous_response_id":"resp_1"}`:                         "unsupported_parameter",
		`{"model":"m","input":"hi","max_output_tokens":10}`:                                  "unsupported_parameter",
		`{"model":"m","input":"hi","prompt_cache_retention":"1h"}`:                           "unsupported_parameter",
		`{"model":"m","input":"hi","service_tier":7}`:                                        "unsupported_service_tier",
		`{"model":"m","input":"hi","instructions":["x"]}`:                                    "text_messages_only",
		`{"model":"m","input":[{"type":"compaction","id":"cmp_1"}]}`:                         "stored_state_not_bounded",
		`{"model":"m","input":[{"type":"item_reference","id":"msg_1"}]}`:                     "function_tools_only",
		`{"model":"m","input":[{"type":"compaction","encrypted_content":"a","extra":true}]}`: "stored_state_not_bounded",
	} {
		output, _, reason := quotaCompactionRequest(c, target, decodeNumbers(t, body))
		if reason != want || want == "" && output != 4096 {
			t.Errorf("%s: reason %q output %d, want %q", body, reason, output, want)
		}
	}
	tokens, ok := quotaCompactionMeasurement("gpt-x", decodeNumbers(t, compactAnswer), nil)
	if !ok || tokens.Input != 139 || tokens.Output != 438 {
		t.Fatalf("measurement = %+v %v", tokens, ok)
	}
	for name, answer := range map[string]string{
		"a response":         strings.Replace(compactAnswer, `"response.compaction"`, `"response"`, 1),
		"an error":           strings.Replace(compactAnswer, `"created_at"`, `"error":{"message":"x"},"created_at"`, 1),
		"no compaction item": strings.Replace(compactAnswer, `"type":"compaction"`, `"type":"message"`, 1),
		"another model":      strings.Replace(compactAnswer, `"created_at"`, `"model":"gpt-other","created_at"`, 1),
		"unknown tier":       strings.Replace(compactAnswer, `"created_at"`, `"service_tier":7,"created_at"`, 1),
		"no usage":           strings.Replace(compactAnswer, `"usage"`, `"usage_x"`, 1),
		"untyped item":       strings.Replace(compactAnswer, `"type":"message",`, ``, 1),
	} {
		if _, ok := quotaCompactionMeasurement("gpt-x", decodeNumbers(t, answer), nil); ok {
			t.Errorf("%s measured", name)
		}
	}
	if tokens, ok := quotaCompactionMeasurement("gpt-x", decodeNumbers(t, strings.Replace(compactAnswer, `"created_at"`, `"model":"gpt-x","service_tier":"flex","created_at"`, 1)), nil); !ok || tokens.ServiceTier != "flex" {
		t.Fatalf("named model and tier = %+v %v", tokens, ok)
	}
}

// Compaction counts as a model call (stage denominators, content capture)
// and needs no lifecycle right, unlike the stored-response routes.
func TestResponsesCompactIsAModelCall(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/responses/compact", nil)
	if !stageCountedRequest(r) {
		t.Fatal("compaction not counted as a model call")
	}
	if stageCountedRequest(httptest.NewRequest("POST", "/v1/responses/resp_1/cancel", nil)) {
		t.Fatal("a lifecycle call counted as a model call")
	}
	if !contentCaptureRoute("/v1/responses/compact") {
		t.Fatal("compaction not captured")
	}
	for _, right := range publicFeatureRights(httptest.NewRequest("POST", "/v1/responses/compact", nil), "route:responses", nil) {
		if right == "responses_lifecycle" {
			t.Fatal("compaction requires the lifecycle right")
		}
	}
}

// The real-call check: one compaction of a two-message window through the
// gateway to OpenAI's /responses/compact. The answer must be the
// provider's response.compaction with its compaction item and usage, and
// the budget profile must measure it as the provider wrote it. Replayed
// from its recording; live (package realcall) a few hundred tokens of a
// nano model, well under US$0.01.
func TestResponsesCompactRealOpenAI(t *testing.T) {
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.01", Record: true, Covers: []string{"openai"}})
	t.Setenv("COMPACT_OPENAI_KEY", rc.Key("OPENAI_API_KEY"))
	s := fixture(t, "https://api.openai.com/v1")
	throughSession(s, rc)
	const model = "gpt-5.4-nano-2026-03-17"
	editLiveConfig(s, func(c *config.Config) {
		c.Providers[0].APIKeyEnv = "COMPACT_OPENAI_KEY"
		c.Models[0].Targets[0].Model = model
		addTestTextPrices(c, "a", model)
		c.Models[0].Capabilities = []string{"responses"}
		c.Features["openai_responses"] = true
	})
	got := compactCall(s, `{"model":"public","input":[{"role":"user","content":"Remember: the code word is heron."},{"role":"assistant","content":"Noted: heron."}]}`)
	if got.Code != 200 {
		t.Fatalf("compact: %d %s", got.Code, rc.Redact(got.Body.String()))
	}
	var answer struct {
		Object string `json:"object"`
		Output []struct {
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
		} `json:"output"`
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &answer); err != nil || answer.Object != "response.compaction" || answer.Usage.InputTokens < 1 {
		t.Fatalf("answer: %v %s", err, rc.Redact(got.Body.String()))
	}
	compacted := false
	for _, item := range answer.Output {
		compacted = compacted || item.Type == "compaction" && item.EncryptedContent != ""
	}
	if !compacted {
		t.Fatalf("no compaction item: %s", rc.Redact(got.Body.String()))
	}
	tokens, ok := quotaCompactionMeasurement(model, decodeNumbers(t, got.Body.String()), nil)
	if !ok || tokens.Input != answer.Usage.InputTokens || tokens.Output != answer.Usage.OutputTokens {
		t.Fatalf("the budget profile does not measure the provider's answer: %+v %v", tokens, ok)
	}
	t.Logf("compaction: %d input, %d output tokens, %d items", tokens.Input, tokens.Output, len(answer.Output))
}

// A compaction's request span says so, with the size of the window it was
// sent; an ordinary request's span has none of it.
func TestResponsesCompactSpanAttributes(t *testing.T) {
	input := int64(139)
	u := &usageState{compaction: true, compactedItems: compactionInputItems(json.RawMessage(`[{"role":"user","content":"a"},{"role":"assistant","content":"b"}]`)), inputTokens: &input}
	got := serverSpanAttributes(u)
	if got["gen_ai.conversation.compacted"] != true || got["gateway.compaction.input_items"] != 2 || got["gateway.compaction.input_tokens"] != int64(139) {
		t.Fatalf("compaction span: %v", got)
	}
	if compactionInputItems(json.RawMessage(`"one string"`)) != 1 || compactionInputItems(nil) != 0 {
		t.Fatal("input items")
	}
	if attrs := serverSpanAttributes(&usageState{}); attrs != nil {
		t.Fatalf("ordinary request: %v", attrs)
	}
	if allocs := testing.AllocsPerRun(100, func() { compactionSpanAttributes(&usageState{}) }); allocs != 0 {
		t.Fatalf("an ordinary request allocates %v", allocs)
	}
	// A coding agent's turn that starts from a compaction summary.
	run := &usageState{agentRun: &agentRun{compacted: true}}
	if attrs := compactionSpanAttributes(run); attrs["gen_ai.conversation.compacted"] != true || attrs["gateway.compaction.input_items"] != nil {
		t.Fatalf("compacted turn: %v", attrs)
	}
}
