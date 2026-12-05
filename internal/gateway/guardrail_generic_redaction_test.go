package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// redactionService answers the generic guardrail API: it
// replaces TCK-<digits> with [TICKET] and, on markers in the texts, answers
// a malformed redaction.
func redactionService(t *testing.T) (*httptest.Server, *[][]string) {
	t.Helper()
	var mu sync.Mutex
	seen := &[][]string{}
	ticket := regexp.MustCompile(`TCK-[0-9]+`)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Texts []string `json:"texts"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		*seen = append(*seen, in.Texts)
		mu.Unlock()
		joined := strings.Join(in.Texts, "\n")
		out := make([]any, len(in.Texts))
		for i, text := range in.Texts {
			out[i] = ticket.ReplaceAllString(text, "[TICKET]")
		}
		switch {
		case strings.Contains(joined, "ODDTEXTS"):
			w.Write([]byte(`{"action":"BLOCKED","texts":"not a list"}`))
			return
		case strings.Contains(joined, "BLOCKME"):
			w.Write([]byte(`{"action":"BLOCKED"}`))
			return
		case strings.Contains(joined, "FEWER"):
			out = out[:len(out)-1]
		case strings.Contains(joined, "MORE"):
			out = append(out, "extra")
		case strings.Contains(joined, "NOTSTRING"):
			out[len(out)-1] = 7
		case strings.Contains(joined, "NULLTEXT"):
			out[len(out)-1] = nil
		case strings.Contains(joined, "HUGE"):
			out[len(out)-1] = strings.Repeat("x", 2*len(in.Texts[len(in.Texts)-1])+4097)
		case strings.Contains(joined, "NOTEXTS"):
			w.Write([]byte(`{"action":"GUARDRAIL_INTERVENED"}`))
			return
		case strings.Contains(joined, "TOOLARG"):
			for i, text := range in.Texts {
				out[i] = strings.ReplaceAll(text, "TOOLARG", "[CUT]")
			}
		}
		action := "NONE"
		for i, text := range in.Texts {
			if i < len(out) && out[i] != text {
				action = "GUARDRAIL_INTERVENED"
			}
		}
		if len(out) != len(in.Texts) {
			action = "GUARDRAIL_INTERVENED"
		}
		b, _ := json.Marshal(map[string]any{"action": action, "texts": out})
		w.Write(b)
	}))
	t.Cleanup(service.Close)
	return service, seen
}

func TestGenericGuardrailAppliesRedactionsOnInput(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	service, seen := redactionService(t)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	rail := config.Guardrail{ID: "tickets", Name: "Tickets", Mode: "block", Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL + "/check", ApplyRedactions: true}}
	after := config.Guardrail{ID: "after", Name: "After", Mode: "block", Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL + "/after"}}
	c.Guardrails = []config.Guardrail{rail, after}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(bodies) == 0 {
			return ""
		}
		return bodies[len(bodies)-1]
	}
	// A conversation with a system text, a user text in parts, an assistant
	// tool call and a last user text: only the third and fourth texts carry
	// a ticket, so only they change, in place.
	request := func(last string) string {
		return `{"model":"public","messages":[` +
			`{"role":"system","content":"be brief"},` +
			`{"role":"user","content":[{"type":"text","text":"first part"},{"type":"text","text":"see TCK-1234"},{"type":"image_url","image_url":{"url":"https://img.test/a.png"}}]},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"ticket\":\"TCK-1234\"}"}}]},` +
			`{"role":"tool","tool_call_id":"call_1","content":"TCK-1234 is open"},` +
			`{"role":"user","content":` + last + `}]}`
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, request(`"and TCK-99 too"`))
	if got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "tickets=3" {
		t.Fatalf("redaction: %d %v %s", got.Code, got.Header(), got.Body)
	}
	var sent struct {
		Messages []map[string]json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(last()), &sent); err != nil || len(sent.Messages) != 5 {
		t.Fatalf("upstream body: %s", last())
	}
	want := []string{`"be brief"`,
		`[{"text":"first part","type":"text"},{"text":"see [TICKET]","type":"text"},{"image_url":{"url":"https://img.test/a.png"},"type":"image_url"}]`,
		`null`, `"[TICKET] is open"`, `"and [TICKET] too"`}
	for i, m := range sent.Messages {
		if string(m["content"]) != want[i] {
			t.Fatalf("message %d content %s, want %s", i, m["content"], want[i])
		}
	}
	// Roles and the tool call are the client's, untouched.
	if string(sent.Messages[2]["role"]) != `"assistant"` || !strings.Contains(string(sent.Messages[2]["tool_calls"]), `TCK-1234`) || string(sent.Messages[3]["tool_call_id"]) != `"call_1"` {
		t.Fatalf("structure changed: %s", last())
	}
	// The next guardrail checked the redacted text.
	checks := *seen
	if len(checks) != 2 || strings.Contains(strings.Join(checks[1], " "), "TCK-") || len(checks[1]) != len(checks[0]) {
		t.Fatalf("later check saw %v", checks)
	}

	// Malformed redactions fail closed with on_error block, and let the
	// original through with on_error allow, as any service failure.
	for _, marker := range []string{"FEWER", "MORE", "NOTSTRING", "NULLTEXT", "HUGE", "NOTEXTS"} {
		c.Guardrails[0].Provider.OnError = ""
		before := len(bodies)
		if got := call(s, "POST", "/v1/chat/completions", testToken, request(`"`+marker+` TCK-5"`)); got.Code != 503 || !strings.Contains(got.Body.String(), "guardrail_unavailable") || len(bodies) != before {
			t.Fatalf("%s with on_error block: %d %s", marker, got.Code, got.Body)
		}
		c.Guardrails[0].Provider.OnError = "allow"
		if got := call(s, "POST", "/v1/chat/completions", testToken, request(`"`+marker+` TCK-5"`)); got.Code != 200 || !strings.Contains(last(), marker+" TCK-5") {
			t.Fatalf("%s with on_error allow: %d %s", marker, got.Code, last())
		}
	}
	c.Guardrails[0].Provider.OnError = ""
	if got := call(s, "POST", "/v1/chat/completions", testToken, request(`"BLOCKME"`)); got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") {
		t.Fatalf("blocked: %d", got.Code)
	}
	// Off (the default): the answer is advice and the request is unchanged.
	c.Guardrails[0].Provider.ApplyRedactions = false
	if got := call(s, "POST", "/v1/chat/completions", testToken, request(`"and TCK-99 too"`)); got.Code != 200 || !strings.Contains(last(), "and TCK-99 too") || got.Header().Get("X-Gateway-Guardrails") != "" {
		t.Fatalf("advisory: %d %v %s", got.Code, got.Header(), last())
	}
	// Without the option a texts field of another shape is not read: a
	// BLOCKED answer still blocks, even under on_error allow.
	c.Guardrails[0].Provider.OnError = "allow"
	if got := call(s, "POST", "/v1/chat/completions", testToken, request(`"ODDTEXTS"`)); got.Code != 400 {
		t.Fatalf("odd texts without the option: %d %s", got.Code, got.Body)
	}
	c.Guardrails[0].Provider.OnError = ""
	// Messages and Responses requests take the same redaction.
	c.Guardrails[0].Provider.ApplyRedactions = true
	c.Guardrails = c.Guardrails[:1]
	for capability, raw := range map[string]string{
		"messages":  `{"model":"public","max_tokens":5,"system":"note TCK-1","messages":[{"role":"user","content":[{"type":"text","text":"hi TCK-2"}]}]}`,
		"responses": `{"model":"public","instructions":"be brief TCK-3","input":[{"role":"user","content":[{"type":"input_text","text":"hi TCK-4"}]}]}`,
	} {
		var body map[string]json.RawMessage
		_ = json.Unmarshal([]byte(raw), &body)
		w := httptest.NewRecorder()
		if !s.applyGuardrails(w, httptest.NewRequest("POST", "/v1/x", nil), "public", capability, body) {
			t.Fatal(capability, w.Code, w.Body.String())
		}
		out, _ := json.Marshal(body)
		if strings.Contains(string(out), "TCK-") || strings.Count(string(out), "[TICKET]") != 2 || w.Header().Get("X-Gateway-Guardrails") != "tickets=2" {
			t.Fatalf("%s: %s", capability, out)
		}
	}
}

func TestGenericGuardrailAppliesRedactionsOnOutput(t *testing.T) {
	var answer atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(answer.Load().(string)))
	}))
	defer upstream.Close()
	service, _ := redactionService(t)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "tickets", Name: "Tickets", Mode: "block", Stages: []string{"output"}, Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL, ApplyRedactions: true}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	ask := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	answer.Store(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"open TCK-1234 now"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":3}}`)
	got := call(s, "POST", "/v1/chat/completions", testToken, ask)
	if got.Code != 200 || strings.Contains(got.Body.String(), "TCK-1234") || !strings.Contains(got.Body.String(), `"content":"open [TICKET] now"`) || got.Header().Get("X-Gateway-Guardrails-Output") != "tickets=1" || !strings.Contains(got.Body.String(), `"finish_reason":"stop"`) {
		t.Fatalf("output redaction: %d %v %s", got.Code, got.Header(), got.Body)
	}
	// A redaction inside a tool call cannot be applied: the answer is
	// withheld with the refusal, neither the original nor a half answer.
	answer.Store(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"calling","tool_calls":[{"id":"t","type":"function","function":{"name":"f","arguments":"{\"q\":\"TOOLARG\"}"}}]},"finish_reason":"tool_calls"}]}`)
	got = call(s, "POST", "/v1/chat/completions", testToken, ask)
	if got.Code != 200 || strings.Contains(got.Body.String(), "TOOLARG") || !strings.Contains(got.Body.String(), "content_filter") {
		t.Fatalf("tool call redaction: %d %s", got.Code, got.Body)
	}
	// A malformed redaction follows on_error.
	answer.Store(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"FEWER TCK-1"}}]}`)
	if got := call(s, "POST", "/v1/chat/completions", testToken, ask); got.Code != 503 || strings.Contains(got.Body.String(), "TCK-1") {
		t.Fatalf("malformed output redaction: %d %s", got.Code, got.Body)
	}
	c.Guardrails[0].Provider.OnError = "allow"
	if got := call(s, "POST", "/v1/chat/completions", testToken, ask); got.Code != 200 || !strings.Contains(got.Body.String(), "FEWER TCK-1") {
		t.Fatalf("malformed output redaction allowed: %d %s", got.Code, got.Body)
	}
	// Off: the answer goes out as the provider wrote it.
	c.Guardrails[0].Provider.ApplyRedactions = false
	answer.Store(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"open TCK-1234 now"}}]}`)
	if got := call(s, "POST", "/v1/chat/completions", testToken, ask); got.Code != 200 || !strings.Contains(got.Body.String(), "TCK-1234") {
		t.Fatalf("advisory output: %d %s", got.Code, got.Body)
	}
}

// replaceAnswerTexts writes each replacement where answerTexts read it, in
// every answer shape, and refuses a change it cannot write.
func TestReplaceAnswerTextsKeepsOrderAndStructure(t *testing.T) {
	cases := []struct {
		capability, body string
		edit             map[int]string
		want             []string
		fixed            bool
	}{
		{"chat", `{"choices":[{"index":0,"message":{"role":"assistant","content":"a","refusal":"b","reasoning_content":"r"}},{"index":1,"message":{"role":"assistant","content":[{"type":"text","text":"c"}]}}]}`,
			map[int]string{1: "B", 3: "C"}, []string{`"refusal":"B"`, `"text":"C"`, `"content":"a"`, `"reasoning_content":"r"`}, false},
		{"chat", `{"choices":[{"message":{"role":"assistant","content":"a","reasoning_content":"r"}}]}`, map[int]string{1: "R"}, nil, true},
		{"messages", `{"content":[{"type":"thinking","thinking":"t","signature":"s"},{"type":"text","text":"x"},{"type":"tool_use","id":"u","name":"n","input":{"k":"v"}}]}`,
			map[int]string{1: "X"}, []string{`"text":"X"`, `"thinking":"t"`, `"input":{"k":"v"}`}, false},
		{"messages", `{"content":[{"type":"tool_use","id":"u","name":"n","input":{"k":"v"}}]}`, map[int]string{0: `{"k":"w"}`}, nil, true},
		{"responses", `{"store":false,"output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"s"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"o","annotations":[],"logprobs":[]}]}]}`,
			map[int]string{1: "O"}, []string{`"text":"O"`, `"annotations":[]`, `"summary_text","text":"s"`}, false},
		{"responses", `{"store":false,"output":[{"type":"function_call","name":"f","arguments":"{}x"}]}`, map[int]string{0: "y"}, nil, true},
		{"chat", `{"choices":[{"message":{"role":"assistant","content":"a"},"logprobs":null}]}`, map[int]string{0: "A"}, []string{`"content":"A"`}, false},
	}
	for i, tc := range cases {
		texts, ok := answerTexts(tc.capability, []byte(tc.body))
		if !ok {
			t.Fatal(i, "parse")
		}
		next := append([]string{}, texts...)
		for at, v := range tc.edit {
			next[at] = v
		}
		out, changed, applied := replaceAnswerTexts(tc.capability, []byte(tc.body), next)
		if applied == tc.fixed {
			t.Fatalf("case %d applied=%v texts=%q", i, applied, texts)
		}
		if tc.fixed {
			continue
		}
		if changed != len(tc.edit) {
			t.Fatalf("case %d changed %d", i, changed)
		}
		for _, w := range tc.want {
			if !strings.Contains(string(out), w) {
				t.Fatalf("case %d: %s lacks %s", i, out, w)
			}
		}
		again, _ := answerTexts(tc.capability, out)
		if strings.Join(again, "|") != strings.Join(next, "|") {
			t.Fatalf("case %d reads back %q, want %q", i, again, next)
		}
	}
	// A count that does not match is never applied.
	if _, _, applied := replaceAnswerTexts("chat", []byte(`{"choices":[{"message":{"content":"a"}}]}`), []string{"a", "b"}); applied {
		t.Fatal("extra replacement applied")
	}
	if _, _, applied := replaceAnswerTexts("chat", []byte(`{"choices":[{"message":{"content":"a","refusal":"b"}}]}`), []string{"a"}); applied {
		t.Fatal("missing replacement applied")
	}
}

// A streamed window cannot be rewritten: a redaction the guardrail would
// apply ends the stream like a block, nothing held is released.
func TestGenericGuardrailRedactionEndsAStream(t *testing.T) {
	service, _ := redactionService(t)
	rail := config.Guardrail{ID: "tickets", Name: "Tickets", Mode: "block", Stages: []string{"output"}, Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL, ApplyRedactions: true}}
	g := guardFor(t, "chat", []config.Guardrail{rail}, config.GuardrailStreaming{})
	out := run(t, g, chatStream(sentences(30, "TCK-1234", 3)...), 64)
	if strings.Contains(chatText(t, out), "TCK-1234") || !strings.Contains(string(out), "guardrail_blocked_output") {
		t.Fatalf("stream: %s", out[max(0, len(out)-400):])
	}
	rail.Provider.ApplyRedactions = false
	g = guardFor(t, "chat", []config.Guardrail{rail}, config.GuardrailStreaming{})
	out = run(t, g, chatStream(sentences(30, "TCK-1234", 3)...), 64)
	if !strings.Contains(chatText(t, out), "TCK-1234") || strings.Contains(string(out), "guardrail_") {
		t.Fatalf("advisory stream: %s", out[max(0, len(out)-400):])
	}
}

// The guardrail's timeout is the deadline of its check, and the deadline
// cancels the call.
func TestGuardrailCheckTimeoutIsPerGuardrail(t *testing.T) {
	canceled := make(chan struct{}, 4)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server notices the closed connection only after the body.
		_, _ = io.ReadAll(r.Body)
		select {
		case <-r.Context().Done():
			canceled <- struct{}{}
		case <-time.After(3 * time.Second):
			w.Write([]byte(`{"action":"NONE"}`))
		}
	}))
	defer slow.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	for _, apply := range []bool{false, true} {
		c.Guardrails = []config.Guardrail{{ID: "slow", Name: "Slow", Mode: "block", Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: slow.URL, Timeout: "200ms", ApplyRedactions: apply}}}
		started := time.Now()
		got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
		if got.Code != 503 || time.Since(started) > 2*time.Second {
			t.Fatalf("apply=%v: %d after %s", apply, got.Code, time.Since(started))
		}
		select {
		case <-canceled:
		case <-time.After(2 * time.Second):
			t.Fatalf("apply=%v: the deadline did not cancel the call", apply)
		}
	}
	if d := (config.GuardrailProvider{}).CheckTimeout(); d != 5*time.Second {
		t.Fatal("default", d)
	}
}

// The console API persists apply_redactions and timeout, refuses values
// out of bounds, and only a role that manages guardrails may change them.
func TestGenericGuardrailRedactionSettingsAdminPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1/v1")
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(c *config.Config) {
		c.Features["guardrails"], c.Features["guardrail_management"], c.Features["granular_rbac"] = true, true, true
	})
	put := func(session, token, provider string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/tickets", session, token, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"tickets","name":"Tickets","mode":"block","detectors":[],"provider":`+provider+`,"disabled":true}}`)
	}
	ok := `{"type":"generic_api","endpoint":"http://guard:8080/check","apply_redactions":true,"timeout":"750ms"}`
	for name, bad := range map[string]string{
		"timeout too long":     `{"type":"generic_api","endpoint":"http://guard:8080/check","timeout":"31s"}`,
		"timeout too short":    `{"type":"generic_api","endpoint":"http://guard:8080/check","timeout":"10ms"}`,
		"redactions elsewhere": `{"type":"presidio","endpoint":"http://presidio:3000","entities":["PERSON"],"apply_redactions":true}`,
		"timeout not a string": `{"type":"generic_api","endpoint":"http://guard:8080/check","timeout":5}`,
	} {
		if got := put(admin, csrf, bad); got.Code < 400 || got.Code >= 500 {
			t.Fatalf("%s: %d %s", name, got.Code, got.Body)
		}
	}
	for _, role := range []string{"viewer", "operator"} {
		_, session := namedConsoleUser(t, s, admin, csrf, role)
		if got := put(session, strings.Split(session, ".")[1], ok); got.Code != 403 {
			t.Fatalf("%s changed a guardrail: %d %s", role, got.Code, got.Body)
		}
	}
	if strings.Contains(adminGet(s, "/api/v1/admin/guardrails", admin).Body.String(), `"tickets"`) {
		t.Fatal("a refused change was stored")
	}
	if got := put(admin, csrf, ok); got.Code != 200 {
		t.Fatalf("admin: %d %s", got.Code, got.Body)
	}
	saved := adminGet(s, "/api/v1/admin/guardrails", admin).Body.String()
	if !strings.Contains(saved, `"apply_redactions":true,"timeout":"750ms"`) {
		t.Fatalf("not persisted: %s", saved)
	}
	var live *config.Guardrail
	for i, g := range s.config.Load().Guardrails {
		if g.ID == "tickets" {
			live = &s.config.Load().Guardrails[i]
		}
	}
	if live == nil || !live.Provider.ApplyRedactions || live.Provider.CheckTimeout() != 750*time.Millisecond {
		t.Fatalf("live config: %+v", live)
	}
}
