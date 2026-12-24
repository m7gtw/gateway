package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The values the reversible tests hide. quotedValue holds characters JSON
// escapes, so a restore into a JSON document shows whether it stays valid.
const (
	anaEmail    = "ana.souza@example.com"
	beaEmail    = "bea@example.org"
	quotedValue = `Q"a\b"q`
)

// reversibleLab is one fake upstream behind Chat Completions and Responses
// (alias public), native Messages (alias claude) and Messages translated to
// Chat Completions (alias msgchat). handle answers each upstream request;
// the lab keeps every body the upstream received and the gateway's logs.
type reversibleLab struct {
	s      *Server
	c      *config.Config
	handle atomic.Value
	mu     sync.Mutex
	sent   []string
	logs   *lockedBuffer
}

// reversiblePII masks emails and the quoted pattern reversibly.
func reversiblePII() config.Guardrail {
	return config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Reversible: true,
		Patterns: []config.GuardrailPattern{{Name: "quoted", Regex: `Q"[a-z\\]+"q`}}}
}

func newReversibleLab(t *testing.T, rails ...config.Guardrail) *reversibleLab {
	t.Helper()
	lab := &reversibleLab{logs: &lockedBuffer{}}
	lab.handle.Store(func(w http.ResponseWriter, _, _ string) { writeJSONAnswer(w, "{}") })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		lab.mu.Lock()
		lab.sent = append(lab.sent, string(body))
		lab.mu.Unlock()
		lab.handle.Load().(func(http.ResponseWriter, string, string))(w, r.URL.Path, string(body))
	}))
	t.Cleanup(upstream.Close)
	lab.s = fixture(t, upstream.URL+"/v1")
	lab.s.log = slog.New(slog.NewJSONHandler(lab.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c := lab.s.config.Load()
	// A loaded configuration holds every default; this one is built by hand.
	for _, f := range []string{"guardrails", "guardrail_tool_calls", "anthropic_messages", "openai_responses", config.ReversibleMaskFlag} {
		c.Features[f] = true
	}
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: upstream.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"chat", "responses"}
	c.Models = append(c.Models,
		config.Model{ID: "claude", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "claude", Model: "claude-test"}}},
		config.Model{ID: "msgchat", Capabilities: []string{"messages"}, Targets: c.Models[0].Targets})
	c.Keys[0].AllowedModels = []string{"public", "claude", "msgchat"}
	addTestTextPrices(c, "claude", "claude-test")
	lab.c = c
	if len(rails) == 0 {
		rails = []config.Guardrail{reversiblePII()}
	}
	lab.rails(t, rails...)
	return lab
}

func (l *reversibleLab) rails(t *testing.T, rails ...config.Guardrail) {
	t.Helper()
	l.c.Guardrails = rails
	if err := l.c.Validate(); err != nil {
		t.Fatal(err)
	}
}

// answer makes the upstream answer one JSON body.
func (l *reversibleLab) answer(body string) {
	l.handle.Store(func(w http.ResponseWriter, _, _ string) { writeJSONAnswer(w, body) })
}

// stream makes the upstream answer the events of a stream, each flushed on
// its own, and then end.
func (l *reversibleLab) stream(events ...string) {
	l.handle.Store(func(w http.ResponseWriter, _, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			_, _ = io.WriteString(w, event)
			w.(http.Flusher).Flush()
		}
	})
}

func writeJSONAnswer(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

func (l *reversibleLab) send(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

// last is the latest body the upstream received.
func (l *reversibleLab) last() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.sent) == 0 {
		return ""
	}
	return l.sent[len(l.sent)-1]
}

// everySent is every body the upstream received, joined.
func (l *reversibleLab) everySent() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.sent, "\n")
}

func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func piiChatRequest(user string, more ...string) string {
	extra := ""
	if len(more) > 0 {
		extra = "," + strings.Join(more, ",")
	}
	return `{"model":"public","messages":[{"role":"user","content":` + quoted(user) + `}` + extra + `]}`
}

func piiChatAnswer(content string) string {
	return `{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":` + quoted(content) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`
}

// The vault issues one placeholder per value and label, numbers them in
// the order they are found, steps around text of a placeholder's shape the
// request already carries, and falls back to the irreversible mask when it
// cannot keep a value.
func TestPlaceholderVaultIssuesAndRestores(t *testing.T) {
	for text, want := range map[string]bool{
		"[EMAIL_1]": true, "[EMAIL_ADDRESS_12]": true, "[US_SSN_999999]": true, "[A1_2]": true,
		"[EMAIL_0]": false, "[EMAIL_01]": false, "[EMAIL_1234567]": false, "[email_1]": false, "[EMAIL-1]": false,
		"[EMAIL_]": false, "[_1]": false, "[1_1]": false, "[EMAIL]": false, "[EMAIL_1": false, "EMAIL_1]": false, "[REDACTED:email]": false,
	} {
		if got := placeholderEnd(text, 0) == len(text); got != want {
			t.Errorf("placeholderEnd(%q) = %v", text, got)
		}
	}
	v := newPlaceholderVault()
	if !v.reserve(map[string]json.RawMessage{"messages": json.RawMessage(`[{"content":"the form says [EMAIL_2] and [NOTE_1]"}]`)}) {
		t.Fatal("reserve refused a small request")
	}
	first, again, second, phone := v.placeholder("email", anaEmail), v.placeholder("email", anaEmail), v.placeholder("email", beaEmail), v.placeholder("phone", anaEmail)
	if first != "[EMAIL_1]" || again != first || second != "[EMAIL_3]" || phone != "[PHONE_1]" || v.size() != 3 {
		t.Fatalf("issued %q %q %q %q, %d values", first, again, second, phone, v.size())
	}
	// A bracket spelled as a JSON escape is still text of a placeholder's
	// shape.
	escaped := newPlaceholderVault()
	if !escaped.reserve(map[string]json.RawMessage{"input": json.RawMessage(`"see \u005bEMAIL_1]"`)}) || escaped.placeholder("email", anaEmail) != "[EMAIL_2]" {
		t.Errorf("an escaped placeholder was not reserved: %v", escaped.reserved)
	}
	// A value too long, an empty one and a name that fits no label keep the
	// irreversible mask; so does everything once the vault is full.
	if got := v.placeholder("email", strings.Repeat("x", vaultMaxValueBytes+1)); got != "[REDACTED:email]" {
		t.Errorf("long value: %q", got)
	}
	if got := v.placeholder("bad-name", "value"); got != "[REDACTED:bad-name]" {
		t.Errorf("unfit name: %q", got)
	}
	full := newPlaceholderVault()
	for i := 0; i < vaultMaxEntries; i++ {
		full.placeholder("n", strconv.Itoa(i))
	}
	if got := full.placeholder("n", "one more"); got != "[REDACTED:n]" || full.size() != vaultMaxEntries {
		t.Errorf("past the bound: %q, %d values", got, full.size())
	}
	if got := full.placeholder("n", "7"); got != "[N_8]" {
		t.Errorf("a value already held past the bound: %q", got)
	}
	// A finding that takes in a placeholder is kept as the text it stood for.
	if token := v.placeholder("line", "to "+first+" today"); v.values[token] != "to "+anaEmail+" today" {
		t.Errorf("nested value %q", v.values[token])
	}
	// Only exact placeholders of this vault come back.
	text := "a " + first + " b [EMAIL_2] c [EMAIL_9] d [email_1] e " + second + "."
	if got, want := v.replace(text, false, true), "a "+anaEmail+" b [EMAIL_2] c [EMAIL_9] d [email_1] e "+beaEmail+"."; got != want || v.restored != 2 || v.unrecognized != 2 {
		t.Errorf("restored %q (%d restored, %d unrecognized)", got, v.restored, v.unrecognized)
	}
	// Inside a JSON document a value is written escaped.
	q := newPlaceholderVault()
	token := q.placeholder("quoted", quotedValue)
	var doc map[string]any
	if out := q.answerText(`{"note": "see ` + token + `", "` + token + `": 1}`); json.Unmarshal([]byte(out), &doc) != nil || doc["note"] != "see "+quotedValue || !strings.Contains(out, `"`+token+`": 1`) {
		t.Errorf("JSON text restored as %s", out)
	}
	if out := q.answerText(token + " is quoted"); out != quotedValue+" is quoted" {
		t.Errorf("plain text restored as %s", out)
	}
	// The end of a text that may begin a placeholder of this vault.
	for text, want := range map[string]string{"see [": "[", "see [EMA": "[EMA", "see [EMAIL_": "[EMAIL_", "see [EMAIL_1": "[EMAIL_1", "see [EMAIL_1]": "", "see [EMAIL_2": "", "see [X": "", "see": "", "[PHONE_1 x": ""} {
		if got := v.partial(text); got != want {
			t.Errorf("partial(%q) = %q, want %q", text, got, want)
		}
	}
	// A known value is masked again where it stands whole.
	if got, want := v.maskKnown("to "+anaEmail+", x"+anaEmail+", "+beaEmail+"."), "to [EMAIL_1], x"+anaEmail+", [EMAIL_3]."; got != want {
		t.Errorf("maskKnown: %q", got)
	}
	inside := newPlaceholderVault()
	inside.placeholder("code", "1")
	inside.placeholder("email", anaEmail)
	if got := inside.maskKnown("to " + anaEmail + " at 1"); got != "to [EMAIL_1] at [CODE_1]" {
		t.Errorf("a value inside a placeholder was masked: %q", got)
	}
}

// A reversible mask sends placeholders to the provider and the client gets
// its values back, in the visible text and in tool-call arguments (which
// stay valid JSON), on every API. Reasoning keeps the placeholder, and so
// does one the model changed or invented.
func TestReversibleMaskRestoresTheAnswer(t *testing.T) {
	lab := newReversibleLab(t)
	user := "Write to " + anaEmail + " and " + beaEmail + ", ref " + quotedValue
	text := "Mail for [EMAIL_1] and [EMAIL_2], not [EMAIL_3] or [email_1] or EMAIL_1."
	wantText := "Mail for " + anaEmail + " and " + beaEmail + ", not [EMAIL_3] or [email_1] or EMAIL_1."
	args := `{"to": "[EMAIL_1]", "note": "ref [QUOTED_1]", "cc": ["[EMAIL_2]"], "[EMAIL_1]": 3}`
	for name, api := range map[string]struct{ path, request, answer string }{
		"chat": {"/v1/chat/completions", piiChatRequest(user),
			`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":` + quoted(text) + `,"reasoning_content":"thinking of [EMAIL_1]","tool_calls":[{"id":"call_1","type":"function","function":{"name":"send","arguments":` + quoted(args) + `}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`},
		"messages": {"/v1/messages", `{"model":"claude","max_tokens":64,"messages":[{"role":"user","content":` + quoted(user) + `}]}`,
			`{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"thinking","thinking":"thinking of [EMAIL_1]","signature":"c2ln"},{"type":"text","text":` + quoted(text) + `},{"type":"tool_use","id":"toolu_1","name":"send","input":` + args + `}],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":11,"output_tokens":7}}`},
		"messages over chat": {"/v1/messages", `{"model":"msgchat","max_tokens":64,"messages":[{"role":"user","content":` + quoted(user) + `}]}`,
			`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":` + quoted(text) + `,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"send","arguments":` + quoted(args) + `}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`},
		"responses": {"/v1/responses", `{"model":"public","store":false,"input":` + quoted(user) + `}`,
			`{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","store":false,"output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"thinking of [EMAIL_1]"}]},{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":` + quoted(text) + `,"annotations":[]}]},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"send","arguments":` + quoted(args) + `,"status":"completed"},{"type":"custom_tool_call","id":"ctc_1","call_id":"call_2","name":"shell","input":"mail [EMAIL_2]"}],"usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18}}`},
	} {
		t.Run(name, func(t *testing.T) {
			lab.answer(api.answer)
			w := lab.send(api.path, api.request)
			sent := lab.last()
			if w.Code != 200 || w.Header().Get("X-Gateway-Guardrails") != "pii=3" {
				t.Fatalf("%d %q %s", w.Code, w.Header().Get("X-Gateway-Guardrails"), w.Body)
			}
			if strings.Contains(sent, "example.") || strings.Contains(sent, `a\\b`) || !strings.Contains(sent, "Write to [EMAIL_1] and [EMAIL_2], ref [QUOTED_1]") {
				t.Fatalf("sent to the provider: %s", sent)
			}
			got := w.Body.String()
			if n := w.Header().Get("Content-Length"); n != "" && n != strconv.Itoa(len(got)) {
				t.Errorf("Content-Length %s for %d bytes", n, len(got))
			}
			if !json.Valid([]byte(got)) || !strings.Contains(got, quoted(wantText)[1:len(quoted(wantText))-1]) {
				t.Fatalf("answer text not restored: %s", got)
			}
			// The reasoning is not masked again when it comes back as
			// history, so it keeps the placeholder.
			if !strings.Contains(got, "thinking of [EMAIL_1]") && name != "messages over chat" {
				t.Errorf("reasoning was restored: %s", got)
			}
			var restored struct {
				To   string   `json:"to"`
				Note string   `json:"note"`
				CC   []string `json:"cc"`
				Key  int      `json:"[EMAIL_1]"`
			}
			if err := json.Unmarshal([]byte(answerArguments(t, got)), &restored); err != nil || restored.To != anaEmail || restored.Note != "ref "+quotedValue || len(restored.CC) != 1 || restored.CC[0] != beaEmail || restored.Key != 3 {
				t.Errorf("tool arguments %s: %v", answerArguments(t, got), err)
			}
			if name == "responses" && !strings.Contains(got, `"input":"mail `+beaEmail+`"`) {
				t.Errorf("custom tool input not restored: %s", got)
			}
		})
	}
	// Counts are logged; values and placeholders never are.
	if logs := lab.logs.text(); strings.Contains(logs, "example.") || strings.Contains(logs, "[EMAIL_") || !strings.Contains(logs, `"msg":"guardrail_placeholders_restored"`) || !strings.Contains(logs, `"unrecognized":1`) {
		t.Errorf("logs: %s", logs)
	}
}

// answerArguments finds the arguments of the function call of an answer in
// any of the three shapes, as JSON text.
func answerArguments(t *testing.T, body string) string {
	t.Helper()
	var doc struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct{ Arguments string }
				} `json:"tool_calls"`
			}
		}
		Content []struct {
			Type  string
			Input json.RawMessage
		}
		Output []struct {
			Type      string
			Arguments string
		}
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	for _, c := range doc.Choices {
		for _, call := range c.Message.ToolCalls {
			return call.Function.Arguments
		}
	}
	for _, b := range doc.Content {
		if b.Type == "tool_use" {
			return string(b.Input)
		}
	}
	for _, item := range doc.Output {
		if item.Type == "function_call" {
			return item.Arguments
		}
	}
	t.Fatalf("no tool call in %s", body)
	return ""
}

// When the client sends the restored answer back as history, every value
// leaves as the placeholder it had: in the assistant's text, in its tool
// calls and in the tool's result. The numbering is the same on every turn.
func TestReversibleMaskMasksTheHistoryAgain(t *testing.T) {
	lab := newReversibleLab(t)
	lab.answer(piiChatAnswer("ok"))
	for name, h := range map[string]struct{ path, body string }{
		"chat":      {"/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"Write to ` + anaEmail + `"},{"role":"assistant","content":"Writing to ` + anaEmail + `","tool_calls":[{"id":"call_1","type":"function","function":{"name":"send","arguments":"{\"to\": \"` + anaEmail + `\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"sent to ` + anaEmail + `, bounced for ` + beaEmail + `"}]}`},
		"messages":  {"/v1/messages", `{"model":"claude","max_tokens":16,"messages":[{"role":"user","content":"Write to ` + anaEmail + `"},{"role":"assistant","content":[{"type":"text","text":"Writing to ` + anaEmail + `"},{"type":"tool_use","id":"toolu_1","name":"send","input":{"to":"` + anaEmail + `"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sent to ` + anaEmail + `, bounced for ` + beaEmail + `"}]}]}`},
		"responses": {"/v1/responses", `{"model":"public","store":false,"input":[{"role":"user","content":"Write to ` + anaEmail + `"},{"type":"function_call","call_id":"call_1","name":"send","arguments":"{\"to\":\"` + anaEmail + `\"}"},{"type":"function_call_output","call_id":"call_1","output":"sent to ` + anaEmail + `, bounced for ` + beaEmail + `"}]}`},
	} {
		w := lab.send(h.path, h.body)
		sent := lab.last()
		if w.Code != 200 || strings.Contains(sent, "example.") || strings.Count(sent, "[EMAIL_1]") < 3 || strings.Count(sent, "[EMAIL_2]") != 1 || strings.Contains(sent, "REDACTED") {
			t.Errorf("%s: %d, sent %s", name, w.Code, sent)
		}
	}
	// tool_calls: ignore would send the restored values on.
	bad := reversiblePII()
	bad.ToolCalls = "ignore"
	if err := bad.Validate(nil); err == nil || !strings.Contains(err.Error(), "tool_calls cannot be ignore") {
		t.Errorf("reversible with tool_calls ignore: %v", err)
	}
}

// Where the answer cannot be restored the mask stays irreversible: with the
// flag off the guardrail is refused; another route, a conversation the
// provider keeps and a call the gateway makes to itself get
// [REDACTED:<name>], and nothing is put back.
func TestReversibleMaskFallsBackToTheIrreversibleMask(t *testing.T) {
	lab := newReversibleLab(t)
	lab.c.Models[0].Capabilities = []string{"chat", "responses", "embeddings"}
	// Background responses need their lifecycle flag.
	lab.c.Features["responses_lifecycle"] = true
	lab.rails(t, reversiblePII())
	for name, tc := range map[string]struct{ path, request, answer string }{
		"embeddings":           {"/v1/embeddings", `{"model":"public","input":"index ` + anaEmail + `"}`, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"upstream-model","usage":{"prompt_tokens":1,"total_tokens":1}}`},
		"previous_response_id": {"/v1/responses", `{"model":"public","previous_response_id":"resp_0","input":"Write to ` + anaEmail + `"}`, `{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"to [EMAIL_1]","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
		"item_reference":       {"/v1/responses", `{"model":"public","store":false,"input":[{"type":"item_reference","id":"msg_0"},{"role":"user","content":"Write to ` + anaEmail + `"}]}`, `{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","store":false,"output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"to [EMAIL_1]","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
		"background":           {"/v1/responses", `{"model":"public","background":true,"input":"Write to ` + anaEmail + `"}`, `{"id":"resp_1","object":"response","status":"queued","model":"upstream-model","background":true,"output":[],"usage":null}`},
	} {
		lab.answer(tc.answer)
		w := lab.send(tc.path, tc.request)
		if sent := lab.last(); w.Code != 200 || strings.Contains(sent, anaEmail) || !strings.Contains(sent, "[REDACTED:email]") || strings.Contains(sent, "[EMAIL_1]") || strings.Contains(w.Body.String(), anaEmail) {
			t.Errorf("%s: %d %s, sent %s", name, w.Code, w.Body, sent)
		}
	}
	// A call the gateway makes to itself reads its own answer: restoring it
	// would hand the values to gateway code.
	lab.answer(piiChatAnswer("to [EMAIL_1]"))
	rec := lab.s.internalCall(t.Context(), "POST", "/v1/chat/completions", []byte(piiChatRequest("Write to "+anaEmail)), &lab.c.Keys[0], "internal-1")
	if sent := lab.last(); rec.Code != 200 || !strings.Contains(sent, "[REDACTED:email]") || strings.Contains(rec.Body.String(), anaEmail) {
		t.Errorf("internal call: %d %s, sent %s", rec.Code, rec.Body, sent)
	}
	// The flag gates the setting, and the setting is a mask at the input
	// stage.
	lab.c.Features[config.ReversibleMaskFlag] = false
	if err := lab.c.Validate(); err == nil || !strings.Contains(err.Error(), "guardrail pii is reversible: requires guardrail_reversible_masking") {
		t.Errorf("reversible without the flag: %v", err)
	}
	lab.c.Features[config.ReversibleMaskFlag], lab.c.Features["guardrail_tool_calls"] = true, false
	if err := lab.c.Validate(); err == nil || !strings.Contains(err.Error(), "guardrail_reversible_masking requires guardrails and guardrail_tool_calls") {
		t.Errorf("flag without guardrail_tool_calls: %v", err)
	}
	for _, bad := range []config.Guardrail{
		{ID: "x", Name: "X", Mode: "block", Detectors: []string{"email"}, Reversible: true},
		{ID: "x", Name: "X", Mode: "monitor", MonitorAction: "mask", Detectors: []string{"email"}, Reversible: true},
		{ID: "x", Name: "X", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}, Reversible: true},
	} {
		if err := bad.Validate(nil); err == nil || !strings.Contains(err.Error(), "reversible applies only to mode mask with the input stage") {
			t.Errorf("accepted %+v: %v", bad, err)
		}
	}
}

// One request never reads another's values: a placeholder the provider
// answers that this request did not issue stays as it is, with requests of
// different values running at the same time.
func TestReversibleVaultBelongsToOneRequest(t *testing.T) {
	lab := newReversibleLab(t)
	lab.handle.Store(func(w http.ResponseWriter, _, _ string) {
		writeJSONAnswer(w, piiChatAnswer("first [EMAIL_1], second [EMAIL_2]"))
	})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mine := fmt.Sprintf("user%d@example.net", i)
			request := piiChatRequest("Write to " + mine)
			want := "first " + mine + ", second [EMAIL_2]"
			if i%2 == 1 {
				// Every other request holds two values.
				request, want = piiChatRequest("Write to "+mine+" and "+beaEmail), "first "+mine+", second "+beaEmail
			}
			w := lab.send("/v1/chat/completions", request)
			var doc struct {
				Choices []struct{ Message struct{ Content string } }
			}
			if json.Unmarshal(w.Body.Bytes(), &doc) != nil || len(doc.Choices) != 1 || doc.Choices[0].Message.Content != want {
				t.Errorf("request %d: %s", i, w.Body)
			}
		}()
	}
	wg.Wait()
	if sent := lab.everySent(); strings.Contains(sent, "@example") {
		t.Errorf("a value reached the provider: %s", sent)
	}
}

// deltaChunk is one Chat Completions stream event with a delta.
func deltaChunk(delta string) string {
	return `data: {"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":` + delta + `,"finish_reason":null}]}` + "\n\n"
}

func chatContent(text string) string { return deltaChunk(`{"content":` + quoted(text) + `}`) }

func chatArguments(fragment string) string {
	return deltaChunk(`{"tool_calls":[{"index":0,"function":{"arguments":` + quoted(fragment) + `}}]}`)
}

// streamEvents reads the data of every event of a client stream, and
// whether it ended with [DONE].
func streamEvents(t *testing.T, body string) (events []map[string]json.RawMessage, done bool) {
	t.Helper()
	for _, block := range strings.Split(body, "\n\n") {
		for _, line := range strings.Split(block, "\n") {
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			if data == "[DONE]" {
				done = true
				continue
			}
			var doc map[string]json.RawMessage
			if err := json.Unmarshal([]byte(data), &doc); err != nil {
				t.Fatalf("event %q: %v", data, err)
			}
			events = append(events, doc)
		}
	}
	return events, done
}

// chatStreamText joins the content and the first tool call's arguments of
// a Chat Completions stream.
func chatStreamText(t *testing.T, body string) (content, arguments string, events int, done bool) {
	t.Helper()
	docs, done := streamEvents(t, body)
	for _, doc := range docs {
		var choices []struct {
			Delta struct {
				Content   string
				ToolCalls []struct {
					Function struct{ Arguments string }
				} `json:"tool_calls"`
			}
		}
		_ = json.Unmarshal(doc["choices"], &choices)
		for _, c := range choices {
			content += c.Delta.Content
			for _, call := range c.Delta.ToolCalls {
				arguments += call.Function.Arguments
			}
		}
	}
	return content, arguments, len(docs), done
}

const streamChatRequest = `{"model":"public","stream":true,"messages":[{"role":"user","content":"Write to ` + anaEmail + ` and ` + beaEmail + `, ref Q\"a\\b\"q"}]}`

// A placeholder split across the chunks of a stream, at any byte, is put
// back whole: in the visible text and inside the partial JSON of a tool
// call, with no event added or dropped.
func TestReversibleMaskRestoresPlaceholdersSplitAcrossChunks(t *testing.T) {
	lab := newReversibleLab(t)
	text := "Mail [EMAIL_1] then [EMAIL_2]; not [EMAIL_3] nor [link](x) [E."
	wantText := "Mail " + anaEmail + " then " + beaEmail + "; not [EMAIL_3] nor [link](x) [E."
	args := `{"to":"[EMAIL_1]","note":"ref [QUOTED_1]","cc":["[EMAIL_2]"]}`
	check := func(label string, events []string) {
		t.Helper()
		lab.stream(append(append([]string{deltaChunk(`{"role":"assistant","content":""}`)}, events...), deltaChunk(`{}`), "data: [DONE]\n\n")...)
		w := lab.send("/v1/chat/completions", streamChatRequest)
		content, arguments, n, done := chatStreamText(t, w.Body.String())
		if w.Code != 200 || !done || n != len(events)+2 {
			t.Fatalf("%s: %d, %d events for %d, done %v: %s", label, w.Code, n, len(events)+2, done, w.Body)
		}
		if content != wantText {
			t.Fatalf("%s: content %q", label, content)
		}
		var restored struct {
			To, Note string
			CC       []string
		}
		if err := json.Unmarshal([]byte(arguments), &restored); err != nil || restored.To != anaEmail || restored.Note != "ref "+quotedValue || len(restored.CC) != 1 || restored.CC[0] != beaEmail {
			t.Fatalf("%s: arguments %s: %v", label, arguments, err)
		}
	}
	// Two chunks, cut at every byte of the text and of the arguments.
	for cut := 0; cut <= len(text); cut++ {
		argCut := cut * len(args) / len(text)
		check("cut at "+strconv.Itoa(cut), []string{chatContent(text[:cut]), chatContent(text[cut:]), chatArguments(args[:argCut]), chatArguments(args[argCut:])})
	}
	// One byte per chunk.
	var events []string
	for i := range text {
		events = append(events, chatContent(text[i:i+1]))
	}
	for i := range args {
		events = append(events, chatArguments(args[i:i+1]))
	}
	check("byte by byte", events)
	if sent := lab.everySent(); strings.Contains(sent, "example.") || !strings.Contains(sent, "[EMAIL_1] and [EMAIL_2], ref [QUOTED_1]") {
		t.Errorf("sent to the provider: %s", sent)
	}
}

// A placeholder the stream cannot rejoin is never completed by a guess:
// when another text comes between its two halves, or the stream is cut in
// the middle of it, the client gets the halves as the provider sent them.
func TestReversibleMaskLeavesAPlaceholderItCannotRejoin(t *testing.T) {
	lab := newReversibleLab(t)
	// A tool-call delta between the two halves.
	lab.stream(chatContent("to [EMA"), chatArguments(`{"x":1}`), chatContent("IL_1] now"), "data: [DONE]\n\n")
	w := lab.send("/v1/chat/completions", streamChatRequest)
	if content, _, n, done := chatStreamText(t, w.Body.String()); content != "to [EMAIL_1] now" || n != 3 || !done || strings.Contains(w.Body.String(), "example.") {
		t.Errorf("interleaved: %q, %d events, done %v", content, n, done)
	}
	// The provider ends the stream inside a placeholder, without [DONE].
	lab.stream(chatContent("to [EMAIL_1] and [EMAIL_"))
	w = lab.send("/v1/chat/completions", streamChatRequest)
	if content, _, n, done := chatStreamText(t, w.Body.String()); content != "to "+anaEmail+" and [EMAIL_" || n != 1 || done {
		t.Errorf("cut stream: %q, %d events, done %v", content, n, done)
	}
	// The same with the last event unfinished: its bytes leave as they came.
	lab.stream(chatContent("to [EMAIL_1]"), `data: {"id":"c1","choices":[{"index":0,"delta":{"content":"[EMAIL_2]`)
	w = lab.send("/v1/chat/completions", streamChatRequest)
	if got := w.Body.String(); !strings.Contains(got, anaEmail) || !strings.HasSuffix(got, `"content":"[EMAIL_2]`) || strings.Contains(got, beaEmail) {
		t.Errorf("unfinished event: %s", got)
	}
	// A structured output streamed as text gets its values escaped.
	lab.stream(chatContent(`{"note": "`), chatContent(`[QUOTED_1]"}`), "data: [DONE]\n\n")
	w = lab.send("/v1/chat/completions", streamChatRequest)
	var doc map[string]string
	if content, _, _, _ := chatStreamText(t, w.Body.String()); json.Unmarshal([]byte(content), &doc) != nil || doc["note"] != quotedValue {
		t.Errorf("structured output: %q", content)
	}
}

// restoredMessagesStream is a native Messages stream: a thinking block, a text
// block in the given pieces, a tool_use block whose input comes in the
// given pieces.
func restoredMessagesStream(text, arguments []string) []string {
	event := func(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }
	out := []string{
		event("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"usage":{"input_tokens":11,"output_tokens":1}}}`),
		event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`),
		event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"about [EMAIL_1]"}}`),
		event("content_block_stop", `{"type":"content_block_stop","index":0}`),
		event("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`),
	}
	for _, piece := range text {
		out = append(out, event("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":`+quoted(piece)+`}}`))
	}
	out = append(out, event("content_block_stop", `{"type":"content_block_stop","index":1}`),
		event("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"send","input":{}}}`))
	for _, piece := range arguments {
		out = append(out, event("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":`+quoted(piece)+`}}`))
	}
	return append(out, event("content_block_stop", `{"type":"content_block_stop","index":2}`),
		event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":7}}`),
		event("message_stop", `{"type":"message_stop"}`))
}

// messagesStreamText joins the text, thinking and partial JSON deltas of a
// client's Messages stream.
func messagesStreamText(t *testing.T, body string) (text, thinking, arguments string, events int) {
	t.Helper()
	docs, _ := streamEvents(t, body)
	for _, doc := range docs {
		var delta struct {
			Text, Thinking string
			PartialJSON    string `json:"partial_json"`
		}
		if rawJSONString(doc["type"]) == "content_block_delta" {
			_ = json.Unmarshal(doc["delta"], &delta)
		}
		text, thinking, arguments = text+delta.Text, thinking+delta.Thinking, arguments+delta.PartialJSON
	}
	return text, thinking, arguments, len(docs)
}

// The same on a Messages stream, native and translated from a Chat
// Completions provider: text and tool input restored across deltas, the
// thinking left alone.
func TestReversibleMaskRestoresMessagesStreams(t *testing.T) {
	lab := newReversibleLab(t)
	text := "Mail [EMAIL_1] then [EMAIL_2]."
	wantText := "Mail " + anaEmail + " then " + beaEmail + "."
	args := `{"to":"[EMAIL_1]","note":"ref [QUOTED_1]"}`
	request := func(model string) string {
		return `{"model":"` + model + `","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Write to ` + anaEmail + ` and ` + beaEmail + `, ref Q\"a\\b\"q"}]}`
	}
	verify := func(label string, w *httptest.ResponseRecorder, thinks bool) {
		t.Helper()
		got, thinking, arguments, _ := messagesStreamText(t, w.Body.String())
		var restored struct{ To, Note string }
		if w.Code != 200 || got != wantText || json.Unmarshal([]byte(arguments), &restored) != nil || restored.To != anaEmail || restored.Note != "ref "+quotedValue {
			t.Fatalf("%s: %d text %q arguments %s", label, w.Code, got, arguments)
		}
		if thinks && thinking != "about [EMAIL_1]" {
			t.Fatalf("%s: thinking %q", label, thinking)
		}
	}
	for cut := 0; cut <= len(text); cut++ {
		argCut := cut * len(args) / len(text)
		upstream := restoredMessagesStream([]string{text[:cut], text[cut:]}, []string{args[:argCut], args[argCut:]})
		lab.stream(upstream...)
		w := lab.send("/v1/messages", request("claude"))
		verify("native, cut at "+strconv.Itoa(cut), w, true)
		if _, _, _, n := messagesStreamText(t, w.Body.String()); n != len(upstream) {
			t.Fatalf("native, cut at %d: %d events for %d", cut, n, len(upstream))
		}
		lab.stream(deltaChunk(`{"role":"assistant","content":""}`), chatContent(text[:cut]), chatContent(text[cut:]),
			deltaChunk(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"send","arguments":""}}]}`),
			chatArguments(args[:argCut]), chatArguments(args[argCut:]),
			`data: {"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n", "data: [DONE]\n\n")
		verify("over chat, cut at "+strconv.Itoa(cut), lab.send("/v1/messages", request("msgchat")), false)
	}
	if sent := lab.everySent(); strings.Contains(sent, "example.") {
		t.Errorf("a value reached the provider: %s", sent)
	}
}

// A Responses stream says its text in deltas and again whole, in the done
// events and the completed response: all of them carry the values.
func TestReversibleMaskRestoresResponsesStreams(t *testing.T) {
	lab := newReversibleLab(t)
	text := "Mail [EMAIL_1] then [EMAIL_2]."
	wantText := "Mail " + anaEmail + " then " + beaEmail + "."
	args := `{"to":"[EMAIL_1]","note":"ref [QUOTED_1]"}`
	event := func(data string) string {
		var head struct{ Type string }
		_ = json.Unmarshal([]byte(data), &head)
		return "event: " + head.Type + "\ndata: " + data + "\n\n"
	}
	message := `{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":` + quoted(text) + `,"annotations":[]}]}`
	call := `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"send","arguments":` + quoted(args) + `,"status":"completed"}`
	for cut := 0; cut <= len(text); cut++ {
		argCut := cut * len(args) / len(text)
		upstream := []string{
			event(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"in_progress","model":"upstream-model","store":false,"output":[]}}`),
			event(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}`),
			event(`{"type":"response.content_part.added","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`),
			event(`{"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"delta":` + quoted(text[:cut]) + `}`),
			event(`{"type":"response.output_text.delta","sequence_number":4,"item_id":"msg_1","output_index":0,"content_index":0,"delta":` + quoted(text[cut:]) + `}`),
			event(`{"type":"response.output_text.done","sequence_number":5,"item_id":"msg_1","output_index":0,"content_index":0,"text":` + quoted(text) + `}`),
			event(`{"type":"response.content_part.done","sequence_number":6,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":` + quoted(text) + `,"annotations":[]}}`),
			event(`{"type":"response.output_item.done","sequence_number":7,"output_index":0,"item":` + message + `}`),
			event(`{"type":"response.output_item.added","sequence_number":8,"output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"send","arguments":"","status":"in_progress"}}`),
			event(`{"type":"response.function_call_arguments.delta","sequence_number":9,"item_id":"fc_1","output_index":1,"delta":` + quoted(args[:argCut]) + `}`),
			event(`{"type":"response.function_call_arguments.delta","sequence_number":10,"item_id":"fc_1","output_index":1,"delta":` + quoted(args[argCut:]) + `}`),
			event(`{"type":"response.function_call_arguments.done","sequence_number":11,"item_id":"fc_1","output_index":1,"arguments":` + quoted(args) + `}`),
			event(`{"type":"response.output_item.done","sequence_number":12,"output_index":1,"item":` + call + `}`),
			event(`{"type":"response.completed","sequence_number":13,"response":{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","store":false,"output":[` + message + `,` + call + `],"usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18}}}`),
		}
		lab.stream(upstream...)
		w := lab.send("/v1/responses", `{"model":"public","store":false,"stream":true,"input":"Write to `+anaEmail+` and `+beaEmail+`, ref Q\"a\\b\"q"}`)
		docs, _ := streamEvents(t, w.Body.String())
		if w.Code != 200 || len(docs) != len(upstream) {
			t.Fatalf("cut at %d: %d, %d events for %d: %s", cut, w.Code, len(docs), len(upstream), w.Body)
		}
		var deltas, arguments string
		for i, doc := range docs {
			if got, _ := strconv.Atoi(string(doc["sequence_number"])); got != i {
				t.Fatalf("cut at %d: event %d has sequence_number %d", cut, i, got)
			}
			switch kind := rawJSONString(doc["type"]); kind {
			case "response.output_text.delta":
				deltas += rawJSONString(doc["delta"])
			case "response.function_call_arguments.delta":
				arguments += rawJSONString(doc["delta"])
			case "response.output_text.done":
				if got := rawJSONString(doc["text"]); got != wantText {
					t.Fatalf("cut at %d: %s says %q", cut, kind, got)
				}
			case "response.content_part.done", "response.output_item.done", "response.completed":
				whole := string(doc["part"]) + string(doc["item"]) + string(doc["response"])
				if strings.Contains(whole, "[EMAIL_") || strings.Contains(whole, "[QUOTED_") {
					t.Fatalf("cut at %d: %s kept a placeholder: %s", cut, kind, whole)
				}
			case "response.function_call_arguments.done":
				var restored struct{ To, Note string }
				if json.Unmarshal([]byte(rawJSONString(doc["arguments"])), &restored) != nil || restored.To != anaEmail || restored.Note != "ref "+quotedValue {
					t.Fatalf("cut at %d: done arguments %s", cut, doc["arguments"])
				}
			}
		}
		var restored struct{ To, Note string }
		if deltas != wantText || json.Unmarshal([]byte(arguments), &restored) != nil || restored.To != anaEmail || restored.Note != "ref "+quotedValue {
			t.Fatalf("cut at %d: deltas %q, arguments %s", cut, deltas, arguments)
		}
	}
	if sent := lab.everySent(); strings.Contains(sent, "example.") {
		t.Errorf("a value reached the provider: %s", sent)
	}
}

// A reversible Presidio mask numbers what the analyzer finds, next to a
// local reversible mask: the provider reads placeholders, the client its
// own values, and a value the gateway put back into a tool call is masked
// again in the history even though the analyzer never reads tool calls.
func TestReversiblePresidioMask(t *testing.T) {
	analyzer := newSpanAnalyzer(t, map[string]string{"Maria Silva": "PERSON", "Curitiba": "LOCATION"})
	names := presidioMaskRail(analyzer.URL)
	names.Reversible = true
	lab := newReversibleLab(t)
	lab.c.Features[config.PresidioMaskFlag] = true
	lab.rails(t, reversiblePII(), names)
	lab.answer(piiChatAnswer("[PERSON_1] of [LOCATION_1] reads [EMAIL_1]; [PERSON_2] does not."))
	history := `{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"name\": \"Maria Silva\", \"city\": \"Curitibanos\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"found"}`
	w := lab.send("/v1/chat/completions", piiChatRequest("Maria Silva, de Curitiba, usa "+anaEmail, history))
	sent := lab.last()
	if w.Code != 200 || strings.Contains(sent, "Maria") || strings.Contains(sent, "Curitiba,") || strings.Contains(sent, anaEmail) ||
		!strings.Contains(sent, "[PERSON_1], de [LOCATION_1], usa [EMAIL_1]") || !strings.Contains(sent, `\"name\": \"[PERSON_1]\", \"city\": \"Curitibanos\"`) {
		t.Fatalf("%d, sent %s", w.Code, sent)
	}
	if got := w.Body.String(); !strings.Contains(got, "Maria Silva of Curitiba reads "+anaEmail+"; [PERSON_2] does not.") {
		t.Fatalf("answer %s", got)
	}
	// The analyzer was sent the local placeholder, never the email.
	for _, text := range analyzer.sent() {
		if strings.Contains(text, anaEmail) || !strings.Contains(text, "[EMAIL_1]") {
			t.Errorf("analyzer read %q", text)
		}
	}
}

// The answer cache works on the text the input guardrails let through, for
// every mask: its key and the text sent to the embedding provider hold the
// mask, never the value. So two requests that differ only in a masked value
// share an entry, and under a reversible mask each client reads its own
// value from it.
func TestAnswerCacheReadsTheMaskedRequest(t *testing.T) {
	for name, rail := range map[string]config.Guardrail{
		"mask":       {ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}},
		"reversible": reversiblePII(),
	} {
		t.Run(name, func(t *testing.T) {
			f := semanticCacheFixture(t, semanticPolicy())
			c := f.s.config.Load()
			c.Features["guardrails"], c.Features["guardrail_tool_calls"], c.Features[config.ReversibleMaskFlag] = true, true, true
			c.Guardrails = []config.Guardrail{rail}
			if err := c.Validate(); err != nil {
				t.Fatal(err)
			}
			placeholder := map[bool]string{false: "[REDACTED:email]", true: "[EMAIL_1]"}[rail.Reversible]
			first := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function for "+anaEmail)))
			if first.Code != 200 || first.Header().Get("X-Gateway-Cache") != "miss" {
				t.Fatalf("first: %d %q %s", first.Code, first.Header().Get("X-Gateway-Cache"), first.Body)
			}
			second := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function for "+beaEmail)))
			if second.Header().Get("X-Gateway-Cache") != "hit" || second.Header().Get("X-Gateway-Cache-Kind") != "exact" || f.chats.Load() != 1 || strings.Contains(second.Body.String(), anaEmail) {
				t.Fatalf("second: %v, %d provider calls: %s", second.Header(), f.chats.Load(), second.Body)
			}
			if rail.Reversible && (!strings.Contains(first.Body.String(), anaEmail) || !strings.Contains(second.Body.String(), beaEmail)) {
				t.Fatalf("each client reads its own value: %s then %s", first.Body, second.Body)
			}
			// A question that is only similar goes to the embedding provider.
			similar := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("fix this function for "+beaEmail)))
			if similar.Header().Get("X-Gateway-Cache-Kind") != "semantic" {
				t.Fatalf("similar: %v", similar.Header())
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.embedded) == 0 {
				t.Fatal("nothing was embedded")
			}
			for _, text := range f.embedded {
				if strings.Contains(text, "@example") || !strings.Contains(text, placeholder) {
					t.Errorf("the embedding provider was sent %q", text)
				}
			}
		})
	}
}

// A streamed answer that begins with a placeholder is plain text, not a
// JSON list: its value arrives as it is, as in an answer that is not
// streamed. A streamed JSON list still gets its values escaped.
func TestReversibleMaskReadsAStreamThatOpensWithAPlaceholderAsText(t *testing.T) {
	lab := newReversibleLab(t)
	for _, pieces := range [][]string{{"[QUOTED_1], your order"}, {"[", "QUOTED_1], your order"}, {" \n[QUOTED_", "1], your", " order"}} {
		var events []string
		for _, piece := range pieces {
			events = append(events, chatContent(piece))
		}
		lab.stream(append(events, "data: [DONE]\n\n")...)
		w := lab.send("/v1/chat/completions", streamChatRequest)
		if content, _, _, _ := chatStreamText(t, w.Body.String()); strings.TrimSpace(content) != quotedValue+", your order" {
			t.Errorf("%q: content %q", pieces, content)
		}
		lab.answer(piiChatAnswer(strings.Join(pieces, "")))
		var whole struct {
			Choices []struct{ Message struct{ Content string } }
		}
		if w := lab.send("/v1/chat/completions", piiChatRequest("ref "+quotedValue)); json.Unmarshal(w.Body.Bytes(), &whole) != nil || strings.TrimSpace(whole.Choices[0].Message.Content) != quotedValue+", your order" {
			t.Errorf("%q, not streamed: %s", pieces, w.Body)
		}
	}
	lab.stream(chatContent(`[`), chatContent(`"[QUOTED_1]", {"note": "[QUOTED_`), chatContent(`1]"}]`), "data: [DONE]\n\n")
	w := lab.send("/v1/chat/completions", streamChatRequest)
	var list []any
	if content, _, _, _ := chatStreamText(t, w.Body.String()); json.Unmarshal([]byte(content), &list) != nil || len(list) != 2 || list[0] != quotedValue {
		t.Errorf("JSON list: %q", content)
	}
}

// An event that carries nothing of the answer (a ping) between the two
// halves of a placeholder does not end the wait: the placeholder is put
// back, and the ping leaves in its place, after the event it followed.
func TestReversibleMaskWaitsThroughAPing(t *testing.T) {
	lab := newReversibleLab(t)
	delta := func(text string) string {
		return "event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + quoted(text) + `}}` + "\n\n"
	}
	lab.stream(
		"event: message_start\ndata: "+`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"usage":{"input_tokens":11,"output_tokens":1}}}`+"\n\n",
		"event: content_block_start\ndata: "+`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`+"\n\n",
		delta("to [EMA"), "event: ping\ndata: "+`{"type":"ping"}`+"\n\n", delta("IL_1] now"),
		"event: content_block_stop\ndata: "+`{"type":"content_block_stop","index":0}`+"\n\n",
		"event: message_delta\ndata: "+`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":7}}`+"\n\n",
		"event: message_stop\ndata: "+`{"type":"message_stop"}`+"\n\n")
	w := lab.send("/v1/messages", `{"model":"claude","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Write to `+anaEmail+`"}]}`)
	text, _, _, _ := messagesStreamText(t, w.Body.String())
	docs, _ := streamEvents(t, w.Body.String())
	var order []string
	for _, doc := range docs {
		order = append(order, rawJSONString(doc["type"]))
	}
	if want := "message_start content_block_start content_block_delta ping content_block_delta content_block_stop message_delta message_stop"; text != "to "+anaEmail+" now" || strings.Join(order, " ") != want {
		t.Errorf("text %q, events %v", text, order)
	}
}

// A value the vault holds is masked wherever else the request says it, even
// where the detector does not find it again: here the analyzer reads the
// name once, and its other mentions (the user's own text, an earlier answer
// the gateway restored, a tool's result) leave as the same placeholder.
func TestReversibleMaskMasksAKnownValueTheDetectorMissed(t *testing.T) {
	analyzer := newSpanAnalyzer(t, nil)
	analyzer.answer.Store(`[{"entity_type":"PERSON","start":0,"end":11,"score":0.9}]`)
	names := presidioMaskRail(analyzer.URL)
	names.Reversible = true
	lab := newReversibleLab(t)
	lab.c.Features[config.PresidioMaskFlag] = true
	lab.rails(t, names)
	lab.answer(piiChatAnswer("ok"))
	w := lab.send("/v1/chat/completions", piiChatRequest("Maria Silva pediu. Ligue para Maria Silva hoje.",
		`{"role":"assistant","content":"Ligando para Maria Silva."}`, `{"role":"tool","tool_call_id":"call_1","content":"Maria Silva atendeu; Maria Silvana, não."}`))
	if sent := lab.last(); w.Code != 200 || strings.Contains(strings.ReplaceAll(sent, "Maria Silvana", ""), "Maria") || strings.Count(sent, "[PERSON_1]") != 4 || !strings.Contains(sent, "Maria Silvana") {
		t.Fatalf("%d, sent %s", w.Code, sent)
	}
}
