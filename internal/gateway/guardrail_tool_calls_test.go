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
)

// fakeSecret is a key-shaped value built at run time, so no scanner sees a
// credential-shaped literal in the source.
func fakeSecret() string { return "sk" + "-" + strings.Repeat("Tq7", 9) }

// toolLab is one fake upstream behind the four inference APIs: Chat
// Completions and Responses (alias public), Messages (alias claude) and
// Interactions (alias gem). It answers what answer holds, with status, and
// keeps the last request body it received.
type toolLab struct {
	s      *Server
	c      *config.Config
	answer atomic.Value
	status atomic.Int64
	mu     sync.Mutex
	sent   string
	calls  int
}

func newToolLab(t *testing.T) *toolLab {
	t.Helper()
	lab := &toolLab{}
	lab.answer.Store("{}")
	lab.status.Store(200)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		lab.mu.Lock()
		lab.sent, lab.calls = string(body), lab.calls+1
		lab.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(lab.status.Load()))
		_, _ = io.WriteString(w, lab.answer.Load().(string))
	}))
	t.Cleanup(upstream.Close)
	lab.s = fixture(t, upstream.URL+"/v1")
	c := lab.s.config.Load()
	for _, f := range []string{"guardrails", "anthropic_messages", "openai_responses", "gemini_interactions"} {
		c.Features[f] = true
	}
	c.Providers = append(c.Providers,
		config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: upstream.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"},
		config.Provider{ID: "g", Protocol: "gemini", BaseURL: upstream.URL + "/v1beta", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"chat", "responses"}
	c.Models = append(c.Models,
		config.Model{ID: "claude", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "claude", Model: "claude-test"}}},
		config.Model{ID: "gem", Capabilities: []string{"interactions"}, Targets: []config.Target{{Provider: "g", Model: "gemini-test"}}})
	c.Keys[0].AllowedModels = []string{"public", "claude", "gem"}
	addTestTextPrices(c, "claude", "claude-test")
	addTestTextPrices(c, "g", "gemini-test")
	lab.c = c
	return lab
}

func (l *toolLab) rails(t *testing.T, rails ...config.Guardrail) {
	t.Helper()
	l.c.Guardrails = rails
	if err := l.c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func (l *toolLab) send(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	if strings.HasPrefix(path, "/v1beta/") {
		r.Header.Set("x-goog-api-key", testToken)
	} else {
		r.Header.Set("Authorization", "Bearer "+testToken)
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

func (l *toolLab) last() (string, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sent, l.calls
}

// toolAPI is one inference API: where its requests go, a request, and an
// answer whose only finding is %s inside a tool call's arguments.
type toolAPI struct {
	path, request, answer string
}

func toolAPIs() map[string]toolAPI {
	return map[string]toolAPI{
		"chat": {"/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"save it"}]}`,
			`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"write_file","arguments":"{\"path\": \"notes.txt\", \"content\": \"key %s here\", \"mode\": 420}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`},
		"chat legacy function_call": {"/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"save it"}]}`,
			`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":null,"function_call":{"name":"write_file","arguments":"{\"content\": \"key %s here\"}"}},"finish_reason":"function_call"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`},
		"messages": {"/v1/messages", `{"model":"claude","max_tokens":64,"messages":[{"role":"user","content":"save it"}]}`,
			`{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"Saving."},{"type":"tool_use","id":"toolu_1","name":"Write","input":{"file_path":"notes.txt","content":"key %s here"}}],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":11,"output_tokens":7}}`},
		"responses": {"/v1/responses", `{"model":"public","input":"save it","store":false}`,
			`{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","store":false,"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"write_file","arguments":"{\"content\":\"key %s here\"}","status":"completed"}],"usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18}}`},
		"responses custom tool": {"/v1/responses", `{"model":"public","input":"save it","store":false}`,
			`{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","store":false,"output":[{"type":"custom_tool_call","id":"ctc_1","call_id":"call_1","name":"shell","input":"echo key %s here"}],"usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18}}`},
		"interactions": {"/v1beta/interactions", `{"model":"gem","store":false,"input":"save it"}`,
			`{"object":"interaction","status":"completed","model":"gemini-test","steps":[{"type":"function_call","id":"fc_1","name":"write_file","arguments":{"content":"key %s here"}}],"usage":{"total_input_tokens":11,"total_output_tokens":7,"total_tokens":18}}`},
	}
}

// A secret only in a tool call's arguments, with nothing in the visible
// text, is blocked by a block guardrail and masked in place by a mask, on
// every API; a mask keeps the arguments valid JSON and every other byte
// of them as the provider wrote them. With the flag off the answer passes
// as before: only provider guardrails read tool calls.
func TestLocalGuardrailsReadToolCallArgumentsInAnswers(t *testing.T) {
	secret := fakeSecret()
	lab := newToolLab(t)
	block := config.Guardrail{ID: "keys", Name: "Keys", Mode: "block", Detectors: []string{"secret_key"}, Stages: []string{"output"}}
	mask := config.Guardrail{ID: "keys", Name: "Keys", Mode: "mask", Detectors: []string{"secret_key"}, Stages: []string{"output"}}
	for name, api := range toolAPIs() {
		lab.answer.Store(strings.Replace(api.answer, "%s", secret, 1))

		lab.rails(t, block)
		w := lab.send(api.path, api.request)
		if w.Code != 502 || strings.Contains(w.Body.String(), secret) || !strings.Contains(w.Body.String(), "guardrail_blocked_output") || w.Header().Get("X-Gateway-Guardrails-Output") != "keys=1" {
			t.Errorf("%s, block: %d %q %s", name, w.Code, w.Header().Get("X-Gateway-Guardrails-Output"), w.Body)
		}

		lab.rails(t, mask)
		w = lab.send(api.path, api.request)
		body := w.Body.String()
		if w.Code != 200 || strings.Contains(body, secret) || !strings.Contains(body, "[REDACTED:secret_key]") || w.Header().Get("X-Gateway-Guardrails-Output") != "keys=1" {
			t.Errorf("%s, mask: %d %q %s", name, w.Code, w.Header().Get("X-Gateway-Guardrails-Output"), body)
			continue
		}
		args := answerToolArguments(t, body)
		if name != "responses custom tool" && !json.Valid([]byte(args)) {
			t.Errorf("%s, mask: the arguments are no longer JSON: %q", name, args)
		}
		if name == "chat" && args != `{"path": "notes.txt", "content": "key [REDACTED:secret_key] here", "mode": 420}` {
			t.Errorf("chat, mask: the arguments changed beyond the value: %q", args)
		}

		lab.c.Features["guardrail_tool_calls"] = false
		w = lab.send(api.path, api.request)
		if w.Code != 200 || !strings.Contains(w.Body.String(), secret) {
			t.Errorf("%s, flag off: %d %s", name, w.Code, w.Body)
		}
		delete(lab.c.Features, "guardrail_tool_calls")
	}
}

// answerToolArguments is the first tool call's arguments of an answer of any of
// the four APIs, as text.
func answerToolArguments(t *testing.T, body string) string {
	t.Helper()
	var doc struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct{ Arguments string } `json:"function"`
				} `json:"tool_calls"`
				FunctionCall *struct{ Arguments string } `json:"function_call"`
			} `json:"message"`
		} `json:"choices"`
		Content []struct {
			Type  string          `json:"type"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		Output []struct {
			Arguments string `json:"arguments"`
			Input     string `json:"input"`
		} `json:"output"`
		Steps []struct {
			Arguments json.RawMessage `json:"arguments"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	switch {
	case len(doc.Choices) > 0 && len(doc.Choices[0].Message.ToolCalls) > 0:
		return doc.Choices[0].Message.ToolCalls[0].Function.Arguments
	case len(doc.Choices) > 0 && doc.Choices[0].Message.FunctionCall != nil:
		return doc.Choices[0].Message.FunctionCall.Arguments
	case len(doc.Steps) > 0:
		return string(doc.Steps[0].Arguments)
	case len(doc.Output) > 0:
		return doc.Output[0].Arguments + doc.Output[0].Input
	}
	for _, b := range doc.Content {
		if b.Type == "tool_use" {
			return string(b.Input)
		}
	}
	return ""
}

// A mask cannot rewrite a finding in a member name or a number, or in
// arguments that are not JSON: the answer is held, never sent with the
// value and never sent with broken arguments.
func TestLocalMaskHoldsToolCallArgumentsItCannotRewrite(t *testing.T) {
	lab := newToolLab(t)
	lab.rails(t,
		config.Guardrail{ID: "cards", Name: "Cards", Mode: "mask", Patterns: []config.GuardrailPattern{{Name: "card", Regex: `4111\d{12}`}}, Stages: []string{"output"}},
		config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}})
	chat := toolAPIs()["chat"]
	for name, args := range map[string]string{
		"number":      `{\"card\": 4111111111111111}`,
		"member name": `{\"ana@example.com\": true}`,
		"not json":    `{\"to\": \"ana@example.com\"`,
	} {
		lab.answer.Store(`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"` + args + `"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)
		w := lab.send(chat.path, chat.request)
		if w.Code != 502 || strings.Contains(w.Body.String(), "4111111111111111") || strings.Contains(w.Body.String(), "ana@example.com") || !strings.Contains(w.Body.String(), "guardrail_blocked_output") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// Arguments that are not JSON and hold nothing pass as they are.
	lab.answer.Store(`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"to\": \"the team\""}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)
	if w := lab.send(chat.path, chat.request); w.Code != 200 || w.Header().Get("X-Gateway-Guardrails-Output") != "" {
		t.Errorf("clean truncated arguments: %d %s", w.Code, w.Body)
	}
}

// A stored Responses answer keeps the original tool call at the provider:
// a mask that rewrote only the arguments still holds it.
func TestLocalMaskOnToolCallHoldsAStoredResponsesAnswer(t *testing.T) {
	lab := newToolLab(t)
	lab.rails(t, config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}})
	api := toolAPIs()["responses"]
	lab.answer.Store(strings.Replace(strings.Replace(api.answer, "%s", "ana@example.com", 1), `"store":false`, `"store":true`, 1))
	if w := lab.send(api.path, api.request); w.Code != 502 || strings.Contains(w.Body.String(), "ana@example.com") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// rewriteJSONText changes only the string values it is told to, keeps every
// other byte, and reports member names and numbers apart.
func TestRewriteJSONTextKeepsTheDocument(t *testing.T) {
	doc := `{ "a" : "x@y.io",  "n": [1, 2.5e3, "x@y.io", {"x@y.io": null}], "s": "a<&>" }`
	var names, numbers, values []string
	out, ok := rewriteJSONText([]byte(doc), func(s string, kind toolArgToken) string {
		switch kind {
		case toolArgMember:
			names = append(names, s)
		case toolArgNumber:
			numbers = append(numbers, s)
		default:
			values = append(values, s)
			if s == "x@y.io" {
				return "<masked>"
			}
		}
		return s
	})
	want := `{ "a" : "<masked>",  "n": [1, 2.5e3, "<masked>", {"x@y.io": null}], "s": "a<&>" }`
	if !ok || string(out) != want {
		t.Fatalf("%v %s", ok, out)
	}
	if strings.Join(names, ",") != "a,n,x@y.io,s" || strings.Join(numbers, ",") != "1,2.5e3" || strings.Join(values, ",") != "x@y.io,x@y.io,a<&>" {
		t.Fatalf("names %q numbers %q values %q", names, numbers, values)
	}
	for _, bad := range []string{`{"a":`, `{"a":1} {}`, ``, `nope`} {
		if _, ok := rewriteJSONText([]byte(bad), func(s string, _ toolArgToken) string { return s }); ok {
			t.Errorf("%q read as JSON", bad)
		}
	}
	if got := toolCallText(`{\"to\": \"ana@example.com\nsk-\\x"`); got != "{\"to\": \"ana@example.com\nsk-\\x\"" {
		t.Fatalf("decoded %q", got)
	}
}

// Streams: a secret in a tool call's arguments, split across deltas and
// escaped, ends the stream with the guardrail's error before any of it is
// sent, for a block and a mask alike, in the three streamed dialects. The
// same stream without the secret passes byte for byte, and with the flag off
// it passes as before.
func TestStreamGuardEndsAStreamWhoseToolCallCarriesAFinding(t *testing.T) {
	secret := fakeSecret()
	cut := func(s string) []string { return []string{`{"content": "key ` + s[:5], s[5:14], s[14:] + ` here"}`} }
	chat := func(value string) string {
		out := strayEvent("", `{"id":"c1","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"write_file","arguments":""}}]},"finish_reason":null}]}`)
		for _, p := range cut(value) {
			q, _ := json.Marshal(p)
			out += strayEvent("", `{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":`+string(q)+`}}]},"finish_reason":null}]}`)
		}
		return out + strayEvent("", `{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`) + strayEvent("", "[DONE]")
	}
	messages := func(value string) string {
		out := strayEvent("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`) +
			strayEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"Write","input":{}}}`)
		for _, p := range cut(value) {
			q, _ := json.Marshal(p)
			out += strayEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":`+string(q)+`}}`)
		}
		return out + strayEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) +
			strayEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`) + strayEvent("message_stop", `{"type":"message_stop"}`)
	}
	responses := func(value string) string {
		out := strayEvent("response.created", `{"type":"response.created","response":{"id":"resp_1","object":"response","status":"in_progress","output":[],"usage":null}}`) +
			strayEvent("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"write_file","arguments":""}}`)
		for _, p := range cut(value) {
			q, _ := json.Marshal(p)
			out += strayEvent("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":`+string(q)+`}`)
		}
		whole, _ := json.Marshal(strings.Join(cut(value), ""))
		return out + strayEvent("response.function_call_arguments.done", `{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":0,"arguments":`+string(whole)+`}`) +
			strayEvent("response.completed", `{"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","store":false,"output":[],"usage":{"input_tokens":4,"output_tokens":9,"total_tokens":13}}}`)
	}
	builds := map[string]func(string) string{"chat": chat, "messages": messages, "responses": responses}
	block := config.Guardrail{ID: "keys", Name: "Keys", Mode: "block", Detectors: []string{"secret_key"}, Stages: []string{"output"}}
	mask := config.Guardrail{ID: "keys", Name: "Keys", Mode: "mask", Detectors: []string{"secret_key"}, Stages: []string{"output"}}
	settings := config.GuardrailStreaming{WindowBytes: 64}
	for dialect, build := range builds {
		for _, rail := range []config.Guardrail{block, mask} {
			for _, step := range []int{1, 9, 4096} {
				g := guardFor(t, dialect, []config.Guardrail{rail}, settings)
				out := string(run(t, g, []byte(build(secret)), step))
				if strings.Contains(out, secret[5:14]) || g.blocked != "keys" || !strings.Contains(out, "blocked by guardrail keys") {
					t.Errorf("%s, %s, step %d: blocked %q, out %q", dialect, rail.Mode, step, g.blocked, out)
				}
				clean := build("plain-text-value-abc")
				g = guardFor(t, dialect, []config.Guardrail{rail}, settings)
				if out := string(run(t, g, []byte(clean), step)); out != clean || g.blocked != "" {
					t.Errorf("%s, %s, step %d: a clean stream changed: blocked %q", dialect, rail.Mode, step, g.blocked)
				}
			}
		}
		g := guardFor(t, dialect, []config.Guardrail{block}, settings)
		g.toolCalls = false
		if out := string(run(t, g, []byte(build(secret)), 9)); g.blocked != "" || !strings.Contains(out, secret[5:14]) {
			t.Errorf("%s, flag off: blocked %q", dialect, g.blocked)
		}
	}
	// A value written with JSON escapes is read as the characters a tool
	// receives.
	// The escape itself is split across two deltas.
	escaped := chat(`ana\u0040example.com`)
	g := guardFor(t, "chat", []config.Guardrail{emailMask}, settings)
	if out := string(run(t, g, []byte(escaped), 9)); g.blocked != "pii-out" || strings.Contains(out, "0040examp") {
		t.Fatalf("escaped value: blocked %q, %q", g.blocked, out)
	}
}

// A streamed Interactions answer is checked whole before its events are
// delivered: a tool call's secret is masked in place there too.
func TestInteractionsStreamMasksAToolCall(t *testing.T) {
	lab := newToolLab(t)
	lab.rails(t, config.Guardrail{ID: "keys", Name: "Keys", Mode: "mask", Detectors: []string{"secret_key"}, Stages: []string{"output"}})
	secret := fakeSecret()
	lab.answer.Store(strings.Replace(toolAPIs()["interactions"].answer, "%s", secret, 1))
	w := lab.send("/v1beta/interactions", `{"model":"gem","store":false,"input":"save it","stream":true}`)
	if out := w.Body.String(); w.Code != 200 || strings.Contains(out, secret) || !strings.Contains(out, "[REDACTED:secret_key]") || !strings.Contains(out, "arguments_delta") {
		t.Fatalf("%d %s", w.Code, out)
	}
}

// The assistant's own tool calls in the history: a block guardrail reads
// them by default and refuses the request before it is sent; a mask leaves
// them as sent unless it says tool_calls: read, and then rewrites their
// string values in place, keeping them valid JSON.
func TestInputGuardrailsReadTheAssistantsToolCallsPerGuardrail(t *testing.T) {
	secret := fakeSecret()
	lab := newToolLab(t)
	lab.answer.Store(`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	history := map[string]struct{ path, body string }{
		"chat":         {"/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"save it"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"write_file","arguments":"{\"content\": \"key %s here\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"ok"}]}`},
		"messages":     {"/v1/messages", `{"model":"claude","max_tokens":16,"messages":[{"role":"user","content":"save it"},{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Write","input":{"content":"key %s here"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}]}`},
		"responses":    {"/v1/responses", `{"model":"public","store":false,"input":[{"role":"user","content":"save it"},{"type":"function_call","call_id":"call_1","name":"write_file","arguments":"{\"content\":\"key %s here\"}"},{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`},
		"interactions": {"/v1beta/interactions", `{"model":"gem","store":false,"input":[{"type":"text","text":"save it"},{"type":"function_call","id":"fc_1","name":"write_file","arguments":{"content":"key %s here"}},{"type":"function_result","call_id":"fc_1","name":"write_file","result":"ok"}]}`},
	}
	block := config.Guardrail{ID: "keys", Name: "Keys", Mode: "block", Detectors: []string{"secret_key"}}
	mask := config.Guardrail{ID: "keys", Name: "Keys", Mode: "mask", Detectors: []string{"secret_key"}}
	read := mask
	read.ToolCalls = "read"
	ignoreBlock := block
	ignoreBlock.ToolCalls = "ignore"
	for name, h := range history {
		body := strings.Replace(h.body, "%s", secret, 1)
		_, before := lab.last()
		lab.rails(t, block)
		if w := lab.send(h.path, body); w.Code != 400 || !strings.Contains(w.Body.String(), "guardrail_blocked") {
			t.Errorf("%s, block: %d %s", name, w.Code, w.Body)
		}
		if _, calls := lab.last(); calls != before {
			t.Errorf("%s, block: the request reached the provider", name)
		}
		for label, rail := range map[string]config.Guardrail{"mask by default": mask, "block with tool_calls ignore": ignoreBlock} {
			lab.rails(t, rail)
			lab.send(h.path, body)
			if sent, _ := lab.last(); !strings.Contains(sent, secret) {
				t.Errorf("%s, %s: the tool call was rewritten: %s", name, label, sent)
			}
		}
		lab.rails(t, read)
		w := lab.send(h.path, body)
		sent, _ := lab.last()
		if strings.Contains(sent, secret) || !strings.Contains(sent, "[REDACTED:secret_key]") || w.Header().Get("X-Gateway-Guardrails") != "keys=1" {
			t.Errorf("%s, mask with tool_calls read: %d %q, sent %s", name, w.Code, w.Header().Get("X-Gateway-Guardrails"), sent)
		}
		lab.rails(t, block)
		lab.c.Features["guardrail_tool_calls"] = false
		lab.send(h.path, body)
		if sent, _ := lab.last(); !strings.Contains(sent, secret) {
			t.Errorf("%s, flag off: the tool call was read", name)
		}
		delete(lab.c.Features, "guardrail_tool_calls")
	}
	// tool_calls is a local input setting.
	for _, bad := range []config.Guardrail{
		{ID: "x", Name: "X", Mode: "mask", Detectors: []string{"email"}, ToolCalls: "always"},
		{ID: "x", Name: "X", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}, ToolCalls: "read"},
	} {
		if err := bad.Validate(nil); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// An upstream error body goes through the local output guardrails like an
// answer: a mask rewrites the value the provider echoed and keeps its
// status, a block withholds the body with the gateway's own error and the
// same status.
func TestLocalOutputGuardrailsReadUpstreamErrorBodies(t *testing.T) {
	// An email: the relay already redacts key-shaped values in errors on
	// its own, so a key would not show what the guardrail does.
	const email = "ana@example.com"
	lab := newToolLab(t)
	lab.status.Store(400)
	lab.answer.Store(`{"error":{"message":"Invalid tool call arguments: {\"to\": \"` + email + `\"}","type":"invalid_request_error","code":"bad_args"}}`)
	mask := config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}
	block := config.Guardrail{ID: "pii", Name: "PII", Mode: "block", Detectors: []string{"email"}, Stages: []string{"output"}}
	for name, api := range toolAPIs() {
		lab.rails(t, mask)
		w := lab.send(api.path, api.request)
		body := w.Body.String()
		if w.Code != 400 || strings.Contains(body, email) || !strings.Contains(body, "[REDACTED:email]") || !json.Valid([]byte(body)) || w.Header().Get("X-Gateway-Guardrails-Output") != "pii=1" {
			t.Errorf("%s, mask: %d %s", name, w.Code, body)
		}
		lab.rails(t, block)
		w = lab.send(api.path, api.request)
		if w.Code != 400 || strings.Contains(w.Body.String(), email) || !strings.Contains(w.Body.String(), "guardrail_blocked_output") {
			t.Errorf("%s, block: %d %s", name, w.Code, w.Body)
		}
		lab.c.Features["guardrail_tool_calls"] = false
		if w := lab.send(api.path, api.request); !strings.Contains(w.Body.String(), email) {
			t.Errorf("%s, flag off: %d %s", name, w.Code, w.Body)
		}
		delete(lab.c.Features, "guardrail_tool_calls")
	}
	// A streamed request's error is a plain body too.
	lab.rails(t, block)
	if w := lab.send("/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`); w.Code != 400 || strings.Contains(w.Body.String(), email) {
		t.Fatalf("stream error: %d %s", w.Code, w.Body)
	}
}
