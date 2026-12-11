package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/extensions"
	"github.com/m7gtw/gateway/internal/store"
)

// One rule for every non-streamed output rewrite. An answer whose
// original text stays readable (token logprobs, a stored Responses answer)
// is held, not rewritten.
func TestRewriteLeaksRule(t *testing.T) {
	for _, tc := range []struct {
		capability, body string
		unstored, leaks  bool
	}{
		{"chat", `{"choices":[{"message":{"content":"a"}}]}`, false, false},
		{"chat", `{"choices":[{"message":{"content":"a"},"logprobs":null}]}`, false, false},
		{"chat", `{"choices":[{"message":{"content":"a"},"logprobs":{"content":[{"token":"a"}]}}]}`, false, true},
		{"chat", `{"choices":[{"message":{"content":"a"}},{"message":{"content":"b"},"logprobs":{"content":[{"token":"b"}]}}]}`, false, true},
		{"chat", `{"choices":[{"text":"a","logprobs":{"tokens":["a"]}}]}`, false, true},
		{"chat", `{"choices":[{"message":{"content":"a"},"logprobs":{}}]}`, false, false},
		// Servers that send empty logprobs shapes carry no tokens.
		{"chat", `{"choices":[{"message":{"content":"a"},"logprobs":{"content":null,"refusal":null}}]}`, false, false},
		{"chat", `{"choices":[{"message":{"content":"a"},"logprobs":{"content":[]}}]}`, false, false},
		{"chat", `{"choices":[{"message":{"content":"a"},"logprobs":{"refusal":[{"token":"a"}]}}]}`, false, true},
		{"responses", `{"store":false,"output":[{"type":"message","content":[{"type":"output_text","text":"o","logprobs":[]}]}]}`, false, false},
		{"responses", `{"store":true,"output":[]}`, true, true},
		{"responses", `{"store":null,"output":[]}`, true, true},
		{"responses", `{"output":[]}`, true, false},
		{"responses", `{"output":[]}`, false, true},
		{"responses", `{"store":false,"conversation":{"id":"conv_1"},"output":[]}`, true, true},
		{"responses", `{"store":false,"output":[{"type":"message","content":[{"type":"output_text","text":"o","logprobs":[{"token":"o"}]}]}]}`, true, true},
		{"messages", `{"content":[{"type":"text","text":"x"}]}`, false, false},
		{"chat", `not json`, false, true},
	} {
		if got := rewriteLeaks(tc.capability, []byte(tc.body), tc.unstored); got != tc.leaks {
			t.Errorf("%s %s unstored=%v: leaks=%v", tc.capability, tc.body, tc.unstored, got)
		}
	}
	if jsonFalse(json.RawMessage(`null`)) || !jsonFalse(json.RawMessage(` false `)) || jsonFalse(nil) {
		t.Fatal("store null is not false")
	}
}

// leakLab serves one answer per request through a fixture whose alias
// "public" takes chat, Responses or Messages.
type leakLab struct {
	s      *Server
	answer atomic.Value
}

func newLeakLab(t *testing.T, capability string) *leakLab {
	t.Helper()
	lab := &leakLab{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(lab.answer.Load().(string)))
	}))
	t.Cleanup(upstream.Close)
	lab.s = fixture(t, upstream.URL+"/v1")
	c := lab.s.config.Load()
	c.Features["guardrails"] = true
	c.Keys[0].Scopes = []string{"route:*"}
	switch capability {
	case "responses":
		c.Features["openai_responses"] = true
		c.Models[0].Capabilities = append(c.Models[0].Capabilities, "responses")
	case "messages":
		c.Features["anthropic_messages"] = true
		c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
		c.Models[0].Capabilities = []string{"messages"}
	}
	return lab
}

func (l *leakLab) send(path, answer, request string) *httptest.ResponseRecorder {
	l.answer.Store(answer)
	return leakCall(l.s, path, request)
}

func leakCall(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// Each guardrail kind that rewrites an answer (local mask, applied generic
// redaction) holds it on every endpoint where the original would leak, and
// still rewrites it where it would not.
func TestOutputRewritesHoldAnswersThatWouldLeak(t *testing.T) {
	service, _ := redactionService(t)
	// A mask cannot carry a refusal, so a held mask answers 502
	// guardrail_blocked_output; a provider guardrail answers its refusal.
	kinds := map[string]struct {
		rail     config.Guardrail
		original string
		masked   string
		heldCode int
		heldText string
	}{
		"local mask": {config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}},
			"ana@example.com", "[REDACTED:email]", 502, "guardrail_blocked_output"},
		"generic redaction": {config.Guardrail{ID: "tickets", Name: "Tickets", Mode: "block", Stages: []string{"output"}, Refusal: "Withheld.", Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL, ApplyRedactions: true}},
			"TCK-1234", "[TICKET]", 200, "Withheld."},
	}
	for name, kind := range kinds {
		if err := kind.rail.Validate(map[string]bool{}); err != nil {
			t.Fatal(name, err)
		}
		held := func(t *testing.T, got *httptest.ResponseRecorder) {
			t.Helper()
			if got.Code != kind.heldCode || strings.Contains(got.Body.String(), kind.original) || strings.Contains(got.Body.String(), kind.masked) || !strings.Contains(got.Body.String(), kind.heldText) || strings.Contains(got.Body.String(), "logprobs\":{") {
				t.Fatalf("%s not held: %d %s", name, got.Code, got.Body)
			}
		}
		rewritten := func(t *testing.T, got *httptest.ResponseRecorder) {
			t.Helper()
			if got.Code != 200 || strings.Contains(got.Body.String(), kind.original) || !strings.Contains(got.Body.String(), kind.masked) {
				t.Fatalf("%s not rewritten: %d %s", name, got.Code, got.Body)
			}
		}
		t.Run(name+"/chat", func(t *testing.T) {
			lab := newLeakLab(t, "chat")
			editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Guardrails = []config.Guardrail{kind.rail} })
			ask := `{"model":"public","messages":[{"role":"user","content":"hi"}],"logprobs":true}`
			answer := func(logprobs string) string {
				return `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"write ` + kind.original + `"},"logprobs":` + logprobs + `,"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`
			}
			held(t, lab.send("/v1/chat/completions", answer(`{"content":[{"token":"write"},{"token":" `+kind.original+`"}]}`), ask))
			rewritten(t, lab.send("/v1/chat/completions", answer(`null`), ask))
		})
		t.Run(name+"/responses", func(t *testing.T) {
			lab := newLeakLab(t, "responses")
			editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Guardrails = []config.Guardrail{kind.rail} })
			answer := func(store, logprobs string) string {
				return `{"id":"resp_1","object":"response",` + store + `"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"write ` + kind.original + `","logprobs":` + logprobs + `}]}],"usage":{"input_tokens":1,"output_tokens":2}}`
			}
			unstored := `{"model":"public","input":"hi","store":false}`
			stored := `{"model":"public","input":"hi"}`
			// Stored by the provider: readable through its ID.
			held(t, lab.send("/v1/responses", answer(`"store":true,`, `[]`), stored))
			held(t, lab.send("/v1/responses", answer(``, `[]`), stored))
			held(t, lab.send("/v1/responses", answer(`"store":null,`, `[]`), unstored))
			// Logprobs spell it out.
			held(t, lab.send("/v1/responses", answer(`"store":false,`, `[{"token":"`+kind.original+`"}]`), unstored))
			// Not stored, no logprobs: rewritten, also when the provider
			// does not echo store.
			rewritten(t, lab.send("/v1/responses", answer(`"store":false,`, `[]`), unstored))
			rewritten(t, lab.send("/v1/responses", answer(``, `[]`), unstored))
		})
		t.Run(name+"/responses read outside the request", func(t *testing.T) {
			lab := newLeakLab(t, "responses")
			editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Guardrails = []config.Guardrail{kind.rail} })
			// Refused before dispatch, for a local guardrail too: the
			// conversation items and a background answer are read outside it.
			editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Features["responses_lifecycle"] = true })
			for _, request := range []string{`{"model":"public","input":"hi","store":false,"conversation":"conv_1"}`, `{"model":"public","input":"hi","background":true}`} {
				if got := lab.send("/v1/responses", `{}`, request); got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_output_unsupported") {
					t.Fatalf("%s: %d %s", request, got.Code, got.Body)
				}
			}
		})
		t.Run(name+"/messages", func(t *testing.T) {
			lab := newLeakLab(t, "messages")
			editLiveConfig(lab.s, func(cfg *liveConfig) { cfg.Guardrails = []config.Guardrail{kind.rail} })
			got := lab.send("/v1/messages", `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"write `+kind.original+`"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`,
				`{"model":"public","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
			rewritten(t, got)
		})
	}
}

func guardrailMetrics(s *Server) string {
	w := httptest.NewRecorder()
	s.metrics.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	return w.Body.String()
}

// A local mask rewrites only the visible text: when a finding is left in a
// text it does not rewrite (reasoning, a tool call, a reasoning summary),
// the masked answer is held, and every mask that fired is counted blocked.
func TestLocalMaskHoldsAnswersWithUnmaskedFindings(t *testing.T) {
	pii := config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}
	keys := config.Guardrail{ID: "keys", Name: "Keys", Mode: "mask", Detectors: []string{"secret_key"}, Stages: []string{"output"}}
	chat := newLeakLab(t, "chat")
	editLiveConfig(chat.s, func(cfg *liveConfig) { cfg.Guardrails = []config.Guardrail{pii, keys} })
	ask := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	for name, answer := range map[string]string{
		"reasoning": `{"choices":[{"index":0,"message":{"role":"assistant","content":"mail ana@example.com","reasoning_content":"I will write ana@example.com"}}]}`,
		"tool call": `{"choices":[{"index":0,"message":{"role":"assistant","content":"mail ana@example.com","tool_calls":[{"id":"t","type":"function","function":{"name":"send","arguments":"{\"to\":\"ana@example.com\"}"}}]}}]}`,
	} {
		// The tool call is read on its own with guardrail_tool_calls; this
		// is the rule without it.
		editLiveConfig(chat.s, func(cfg *liveConfig) { cfg.Features["guardrail_tool_calls"] = false })
		got := chat.send("/v1/chat/completions", answer, ask)
		if got.Code != 502 || strings.Contains(got.Body.String(), "ana@example.com") {
			t.Fatalf("%s: %d %s", name, got.Code, got.Body)
		}
	}
	// With guardrail_tool_calls the mask rewrites the tool call's value in
	// place too, so the answer goes out masked.
	editLiveConfig(chat.s, func(cfg *liveConfig) { cfg.Features["guardrail_tool_calls"] = true })
	if got := chat.send("/v1/chat/completions", `{"choices":[{"index":0,"message":{"role":"assistant","content":"mail ana@example.com","tool_calls":[{"id":"t","type":"function","function":{"name":"send","arguments":"{\"to\":\"ana@example.com\"}"}}]}}]}`, ask); got.Code != 200 || strings.Contains(got.Body.String(), "ana@example.com") || !strings.Contains(got.Body.String(), `{\"to\":\"[REDACTED:email]\"}`) {
		t.Fatalf("tool call with the flag: %d %s", got.Code, got.Body)
	}
	// Two masks fired and the answer was held: both are counted blocked.
	got := chat.send("/v1/chat/completions", `{"choices":[{"index":0,"message":{"role":"assistant","content":"ana@example.com sk-abcdefghijklmnopqrstuvwxyz0123"},"logprobs":{"content":[{"token":"x"}]}}]}`, ask)
	if got.Code != 502 || got.Header().Get("X-Gateway-Guardrails-Output") != "keys=1,pii=1" {
		t.Fatalf("two masks: %d %v %s", got.Code, got.Header(), got.Body)
	}
	if body := guardrailMetrics(chat.s); !strings.Contains(body, `guardrail="keys",outcome="blocked"`) || strings.Contains(body, `guardrail="keys",outcome="masked"`) {
		t.Fatal("metrics", body)
	}
	// Masked everywhere it appears: rewritten as before.
	if got := chat.send("/v1/chat/completions", `{"choices":[{"index":0,"message":{"role":"assistant","content":"mail ana@example.com"}}]}`, ask); got.Code != 200 || !strings.Contains(got.Body.String(), "[REDACTED:email]") {
		t.Fatalf("clean mask: %d %s", got.Code, got.Body)
	}
	responses := newLeakLab(t, "responses")
	editLiveConfig(responses.s, func(cfg *liveConfig) { cfg.Guardrails = []config.Guardrail{pii} })
	held := responses.send("/v1/responses", `{"id":"resp_1","object":"response","store":false,"output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"for ana@example.com"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"mail ana@example.com"}]}]}`, `{"model":"public","input":"hi","store":false}`)
	if held.Code != 502 || strings.Contains(held.Body.String(), "ana@example.com") {
		t.Fatalf("responses reasoning: %d %s", held.Code, held.Body)
	}
}

// An extension guardrail's redact verdict on output never rewrites the
// answer: it withholds it, logprobs or a stored Responses answer included.
func TestExtensionOutputRedactWithholdsLeakyAnswersPostgres(t *testing.T) {
	example, err := os.ReadFile("../../extensions/examples/javascript-guardrail/plugin.js")
	if err != nil {
		t.Fatal(err)
	}
	var answer atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(answer.Load().(string)))
	}))
	defer upstream.Close()
	s, _, admin := ownershipFixture(t, upstream.URL+"/v1")
	csrf := strings.Split(admin, ".")[1]
	signer := newExtSigner(t)
	editLiveConfig(s, func(c *config.Config) {
		c.Extensions = config.ExtensionsConfig{TrustedKeys: []config.SkillTrustedKey{{ID: "release", PublicKey: signer.pub}}}
		for _, f := range []string{"extensions", "extension_guardrails", "extension_javascript", "guardrails", "openai_responses"} {
			c.Features[f] = true
		}
	})
	m := extManifest("js-guard", "1.0.0")
	m.Runtime = extensions.RuntimeJavaScript
	m.Limits.MemoryPages = 256
	sig := extensions.Sign(m, example, "release", signer.priv)
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/extensions", admin, csrf, jsUploadBody(m, string(example), &sig, `"activate":true`)); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	var blue store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Blue"}`).Body.Bytes(), &blue)
	editLiveConfig(s, func(c *config.Config) {
		c.Keys[0].Team = blue.ID
		c.Keys[0].Scopes = []string{"route:*"}
		c.Models[0].Capabilities = []string{"chat", "responses"}
		c.Guardrails = []config.Guardrail{{ID: "tickets", Name: "Tickets", Mode: "block", Stages: []string{"output"}, Refusal: "Withheld.", Provider: &config.GuardrailProvider{Type: "extension", Extension: "js-guard"}}}
	})
	for name, tc := range map[string]struct{ path, request, answer string }{
		"chat with logprobs": {"/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}],"logprobs":true}`,
			`{"choices":[{"index":0,"message":{"role":"assistant","content":"see TCK-1234"},"logprobs":{"content":[{"token":"TCK-1234"}]}}]}`},
		"chat without logprobs": {"/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`,
			`{"choices":[{"index":0,"message":{"role":"assistant","content":"see TCK-1234"}}]}`},
		"stored responses": {"/v1/responses", `{"model":"public","input":"hi"}`,
			`{"id":"resp_1","object":"response","store":true,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"see TCK-1234"}]}]}`},
	} {
		answer.Store(tc.answer)
		got := leakCall(s, tc.path, tc.request)
		if got.Code != 200 || strings.Contains(got.Body.String(), "TCK-1234") || strings.Contains(got.Body.String(), "[TICKET]") || !strings.Contains(got.Body.String(), "Withheld.") {
			t.Fatalf("%s: %d %s", name, got.Code, got.Body)
		}
	}
	answer.Store(`{"choices":[{"index":0,"message":{"role":"assistant","content":"all clear"}}]}`)
	if got := leakCall(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 || !strings.Contains(got.Body.String(), "all clear") {
		t.Fatalf("clean answer: %d %s", got.Code, got.Body)
	}
}
