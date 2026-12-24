package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Every field of an answer that the walk does not know reaches the checks,
// at every level: beside the choices, beside the message, beside a text
// part. The envelope and a Responses answer's echo of the request do not.
func TestAnswerTextsCoverUnknownFields(t *testing.T) {
	for name, tc := range map[string]struct{ capability, body string }{
		"chat top level":        {"chat", `{"id":"NOT1","model":"NOT2","citations":["FOUND1"],"search_results":[{"title":"FOUND2","url":"https://example.org"}],"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1}}`},
		"chat choice level":     {"chat", `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop","grounding":{"snippet":"FOUND1"},"sources":["FOUND2"]}]}`},
		"chat legacy choice":    {"chat", `{"choices":[{"index":0,"text":"ok","finish_reason":"stop","context":"FOUND1"}],"documents":[{"text":"FOUND2"}]}`},
		"chat text part":        {"chat", `{"choices":[{"message":{"role":"assistant","content":[{"type":"text","text":"ok","annotations":[{"type":"url_citation","title":"FOUND1"}],"citations":["FOUND2"]}]}}]}`},
		"messages citations":    {"messages", `{"id":"NOT1","type":"message","role":"assistant","model":"NOT2","content":[{"type":"text","text":"ok","citations":[{"type":"char_location","cited_text":"FOUND1","document_title":"FOUND2"}]}],"stop_reason":"end_turn","usage":{"input_tokens":1}}`},
		"messages top level":    {"messages", `{"type":"message","content":[{"type":"text","text":"ok","citations":null}],"sources":["FOUND1"],"notes":{"x":"FOUND2"}}`},
		"messages tool output":  {"messages", `{"content":[{"type":"web_search_tool_result","tool_use_id":"t","content":[{"type":"web_search_result","title":"FOUND1","url":"https://example.org","page_age":"FOUND2","encrypted_content":"NOT1"}]}]}`},
		"responses annotations": {"responses", `{"id":"NOT1","object":"response","instructions":"NOT2","metadata":{"k":"NOT3"},"output":[{"type":"message","id":"NOT4","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[{"type":"url_citation","title":"FOUND1","url":"https://example.org/FOUND2"}]}]}]}`},
		"responses item level":  {"responses", `{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[]}],"sources":["FOUND1"]}],"citations":["FOUND2"]}`},
		"responses tool output": {"responses", `{"output":[{"type":"mcp_call","name":"t","arguments":"{}","output":"FOUND1"},{"type":"file_search_call","results":[{"text":"FOUND2"}]}]}`},
		"interactions":          {"interactions", `{"id":"NOT1","object":"interaction","model":"NOT2","status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"ok","annotations":[{"title":"FOUND1"}]}]}],"grounding":{"snippet":"FOUND2"}}`},
	} {
		texts, ok := answerTexts(tc.capability, []byte(tc.body))
		joined := strings.Join(texts, "|")
		if !ok || !strings.Contains(joined, "FOUND1") || !strings.Contains(joined, "FOUND2") || strings.Contains(joined, "NOT") {
			t.Errorf("%s: %v %q", name, ok, texts)
		}
		// A service that rewrites such a text cannot have it applied: the
		// answer is withheld rather than sent as it came.
		changed := append([]string{}, texts...)
		for i := range changed {
			changed[i] = strings.ReplaceAll(changed[i], "FOUND1", "[X]")
		}
		if _, _, applied := replaceAnswerTexts(tc.capability, []byte(tc.body), changed); applied {
			t.Errorf("%s: a redaction of an unknown field was reported as applied", name)
		}
		if out, n, applied := replaceAnswerTexts(tc.capability, []byte(tc.body), texts); !applied || n != 0 || string(out) != tc.body {
			t.Errorf("%s: unchanged texts rewrote the answer: %v %d", name, applied, n)
		}
	}
	// Empty and null values are nothing to check.
	for capability, body := range map[string]string{
		"chat":      `{"citations":[],"extra":null,"choices":[{"index":0,"message":{"role":"assistant","content":"ok","annotations":[]},"finish_reason":"stop","extra":{}}]}`,
		"messages":  `{"content":[{"type":"text","text":"ok","citations":null}],"extra":[]}`,
		"responses": `{"error":null,"output":[{"type":"message","content":[{"type":"output_text","text":"ok","annotations":[],"logprobs":[]}]}]}`,
	} {
		if texts, ok := answerTexts(capability, []byte(body)); !ok || len(texts) != 1 || texts[0] != "ok" {
			t.Errorf("%s: %v %q", capability, ok, texts)
		}
	}
}

// A local mask never sends an answer that still spells the masked value in
// a field it cannot rewrite: citations beside the choices, the cited text
// or the annotations of a text part, a hosted tool's output. Such an answer
// is held; the same answer without the repeat is masked and keeps those
// fields as the provider sent them.
func TestLocalMaskHoldsAnswerThatRepeatsFindingInUnknownField(t *testing.T) {
	const secret = "ana@example.com"
	var answer atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer.Load().(string))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	for _, f := range []string{"guardrails", "anthropic_messages", "openai_responses"} {
		c.Features[f] = true
	}
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: upstream.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"chat", "responses"}
	c.Models = append(c.Models, config.Model{ID: "claude", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "claude", Model: "claude-test"}}})
	c.Keys[0].AllowedModels = []string{"public", "claude"}
	addTestTextPrices(c, "claude", "claude-test")
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	const (
		chat      = "/v1/chat/completions"
		messages  = "/v1/messages"
		responses = "/v1/responses"
	)
	requests := map[string]string{
		chat:      `{"model":"public","messages":[{"role":"user","content":"hi"}]}`,
		messages:  `{"model":"claude","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		responses: `{"model":"public","input":"hi","store":false}`,
	}
	// %s is where the field's text goes: the secret, then a harmless value.
	for name, tc := range map[string]struct{ path, body, kept string }{
		"chat citations":        {chat, `{"id":"c1","object":"chat.completion","model":"upstream-model","citations":["%s"],"choices":[{"index":0,"message":{"role":"assistant","content":"write to ana@example.com"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`, `"citations":["`},
		"chat search results":   {chat, `{"id":"c1","object":"chat.completion","model":"upstream-model","search_results":[{"title":"t","snippet":"%s"}],"choices":[{"index":0,"message":{"role":"assistant","content":"write to ana@example.com"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`, `"search_results":[{`},
		"chat choice field":     {chat, `{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"write to ana@example.com"},"finish_reason":"stop","grounding":{"snippet":"%s"}}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`, `"grounding":{"snippet":"`},
		"chat annotations":      {chat, `{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"write to ana@example.com","annotations":[{"type":"url_citation","url_citation":{"title":"%s","url":"https://example.org"}}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`, `"annotations":[{`},
		"messages citations":    {messages, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"write to ana@example.com","citations":[{"type":"char_location","cited_text":"%s","document_index":0}]}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":2}}`, `"citations":[{`},
		"messages tool output":  {messages, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","title":"%s","url":"https://example.org"}]},{"type":"text","text":"write to ana@example.com"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":2}}`, `"web_search_tool_result"`},
		"messages top level":    {messages, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","sources":["%s"],"content":[{"type":"text","text":"write to ana@example.com"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":2}}`, `"sources":["`},
		"responses annotations": {responses, `{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","store":false,"output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"write to ana@example.com","annotations":[{"type":"url_citation","title":"%s","url":"https://example.org","start_index":0,"end_index":5}]}]}],"usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}`, `"annotations":[{`},
		"responses tool output": {responses, `{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","store":false,"output":[{"type":"mcp_call","id":"mcp_1","name":"lookup","arguments":"{}","output":"%s"},{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"write to ana@example.com","annotations":[]}]}],"usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}`, `"mcp_call"`},
		"responses top level":   {responses, `{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","store":false,"citations":["%s"],"output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"write to ana@example.com","annotations":[]}]}],"usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}`, `"citations":["`},
	} {
		send := func(field string) *httptest.ResponseRecorder {
			answer.Store(strings.Replace(tc.body, "%s", field, 1))
			r := httptest.NewRequest("POST", tc.path, strings.NewReader(requests[tc.path]))
			r.Header.Set("Authorization", "Bearer "+testToken)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			return w
		}
		held := send("see " + secret)
		if held.Code != 502 || !strings.Contains(held.Body.String(), "guardrail_blocked_output") || strings.Contains(held.Body.String(), secret) || held.Header().Get("X-Gateway-Guardrails-Output") != "pii=1" {
			t.Errorf("%s: repeated finding: %d %q %s", name, held.Code, held.Header().Get("X-Gateway-Guardrails-Output"), held.Body)
		}
		// The finding only in the field, the visible text clean: the field
		// cannot be rewritten, so the answer is withheld as well.
		tc.body = strings.Replace(tc.body, "write to ana@example.com", "write to the team", 1)
		only := send("see " + secret)
		if only.Code != 502 || strings.Contains(only.Body.String(), secret) || only.Header().Get("X-Gateway-Guardrails-Output") != "pii=1" {
			t.Errorf("%s: finding only in the field: %d %q %s", name, only.Code, only.Header().Get("X-Gateway-Guardrails-Output"), only.Body)
		}
		if clean := send("public source"); clean.Code != 200 || !strings.Contains(clean.Body.String(), "write to the team") || clean.Header().Get("X-Gateway-Guardrails-Output") != "" {
			t.Errorf("%s: clean answer: %d %s", name, clean.Code, clean.Body)
		}
		tc.body = strings.Replace(tc.body, "write to the team", "write to ana@example.com", 1)
		masked := send("public source")
		body := masked.Body.String()
		if masked.Code != 200 || strings.Contains(body, secret) || !strings.Contains(body, "write to [REDACTED:email]") || !strings.Contains(body, tc.kept) || !strings.Contains(body, "public source") {
			t.Errorf("%s: clean field: %d %s", name, masked.Code, body)
		}
	}
}
