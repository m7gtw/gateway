package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// aguiEvents is what the fake agent streams: the events of one AG-UI run,
// with a custom event type the gateway does not know.
const aguiEvents = "data: {\"type\":\"RUN_STARTED\",\"threadId\":\"t1\",\"runId\":\"r1\"}\n\n" +
	"data: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"messageId\":\"m1\",\"delta\":\"hello\"}\n\n" +
	"data: {\"type\":\"FUTURE_EVENT\",\"value\":1}\n\n" +
	"data: {\"type\":\"RUN_FINISHED\",\"threadId\":\"t1\",\"runId\":\"r1\"}\n\n"

type fakeAGUIAgent struct {
	mu     sync.Mutex
	seen   []string
	bodies []string
}

func (f *fakeAGUIAgent) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.seen = append(f.seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get("Accept"))
		f.bodies = append(f.bodies, string(body))
		f.mu.Unlock()
		switch {
		case r.URL.Path == "/missing":
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/locked" && r.Header.Get("Authorization") == "":
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method != http.MethodPost:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case r.URL.Path == "/redirect":
			http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
		case r.URL.Path == "/refuse":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(422)
			w.Write([]byte(`{"detail":"messages are required"}`))
		case r.URL.Path == "/echo-credential":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(422)
			w.Write([]byte(`{"detail":"bad input for ` + r.Header.Get("Authorization") + `"}`))
		case r.URL.Path == "/echo-escaped":
			// As an encoder that escapes the solidus would quote it.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(422)
			w.Write([]byte(`{"detail":"` + strings.ReplaceAll(r.Header.Get("X-Agent-Key"), "/", `\/`) + `"}`))
		case r.URL.Path == "/long":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(422)
			w.Write([]byte(`{"detail":"` + strings.Repeat("x", aguiErrorMaxBody) + `"}`))
		case r.URL.Path == "/html":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(400)
			w.Write([]byte(`<script>alert(1)</script>`))
		case r.URL.Path == "/boom":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(500)
			w.Write([]byte(`{"trace":"internal stack"}`))
		case r.URL.Path == "/failed-stream":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(500)
			w.Write([]byte("data: {\"internal\":\"stack\"}\n\n"))
		case r.URL.Path == "/odd-type":
			w.Header().Set("Content-Type", "Text/Event-Stream; charset=utf-8")
			w.Write([]byte(aguiEvents))
		case r.URL.Path == "/json":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true}`))
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte(aguiEvents))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (f *fakeAGUIAgent) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.seen)
}

func (f *fakeAGUIAgent) last() (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen[len(f.seen)-1], f.bodies[len(f.bodies)-1]
}

func TestAGUIGatewayRelaysRunsWithTheAgentCredential(t *testing.T) {
	agent := &fakeAGUIAgent{}
	url := agent.serve(t)
	var a2aSeen []string
	a2a := fakeAgent(t, &a2aSeen)
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	t.Setenv("CHAT_AGENT_TOKEN", "agent-secret")
	t.Setenv("SLASH_AGENT_TOKEN", "ab/cd+ef==")
	c.Features["ag_ui_agents"] = true
	c.Agents = []config.Agent{
		{ID: "chat", Name: "Chat", Protocol: "ag_ui", URL: url + "/run", AuthHeader: "Authorization", SecretEnv: "CHAT_AGENT_TOKEN", Teams: []string{"platform"}},
		{ID: "other-team", Name: "Other", Protocol: "ag_ui", URL: url + "/run", Teams: []string{"research"}},
		{ID: "redirector", Name: "Redirect", Protocol: "ag_ui", URL: url + "/redirect", Teams: []string{"platform"}},
		{ID: "refuser", Name: "Refuser", Protocol: "ag_ui", URL: url + "/refuse", Teams: []string{"platform"}},
		{ID: "no-stream", Name: "No stream", Protocol: "ag_ui", URL: url + "/json", Teams: []string{"platform"}},
		{ID: "locked", Name: "Locked", Protocol: "ag_ui", URL: url + "/locked", Teams: []string{"platform"}},
		{ID: "echoer", Name: "Echoer", Protocol: "ag_ui", URL: url + "/echo-credential", AuthHeader: "Authorization", SecretEnv: "CHAT_AGENT_TOKEN", Teams: []string{"platform"}},
		{ID: "escaper", Name: "Escaper", Protocol: "ag_ui", URL: url + "/echo-escaped", AuthHeader: "X-Agent-Key", SecretEnv: "SLASH_AGENT_TOKEN", Teams: []string{"platform"}},
		{ID: "long", Name: "Long", Protocol: "ag_ui", URL: url + "/long", Teams: []string{"platform"}},
		{ID: "html", Name: "HTML", Protocol: "ag_ui", URL: url + "/html", Teams: []string{"platform"}},
		{ID: "boom", Name: "Boom", Protocol: "ag_ui", URL: url + "/boom", Teams: []string{"platform"}},
		{ID: "failed-stream", Name: "Failed stream", Protocol: "ag_ui", URL: url + "/failed-stream", Teams: []string{"platform"}},
		{ID: "odd-type", Name: "Odd type", Protocol: "ag_ui", URL: url + "/odd-type", Teams: []string{"platform"}},
		{ID: "off", Name: "Off", Protocol: "ag_ui", URL: url + "/run", Teams: []string{"platform"}, Disabled: true},
		{ID: "echo", Name: "Echo", URL: a2a.URL + "/rpc", Teams: []string{"platform"}},
	}
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "agents:invoke")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// The input is forwarded byte for byte, members the gateway does not
	// know included, and the events come back as the agent sent them.
	input := `{"threadId":"t1","runId":"r1","state":{"a":1,"A":2},"messages":[{"id":"u1","role":"user","content":"hi"}],"tools":[],"context":[],"forwardedProps":{"x":"y"},"futureMember":true}`
	run := call(s, "POST", "/ag-ui/chat", testToken, input)
	if run.Code != 200 || run.Header().Get("Content-Type") != "text/event-stream" || run.Body.String() != aguiEvents {
		t.Fatal("run", run.Code, run.Header(), run.Body.String())
	}
	if seen, body := agent.last(); seen != "POST /run Bearer agent-secret text/event-stream" || body != input {
		t.Fatal("agent call", seen, body)
	}
	if strings.Contains(run.Body.String()+run.Header().Get("Location"), "agent-secret") {
		t.Fatal("credential leaked")
	}
	before := agent.calls()
	for name, tc := range map[string]struct {
		path string
		code int
		body string
	}{
		"another team's agent":      {"/ag-ui/other-team", 404, "agent_not_found"},
		"a disabled agent":          {"/ag-ui/off", 404, "agent_not_found"},
		"an A2A agent on this path": {"/ag-ui/echo", 404, "agent_not_found"},
		"an unknown agent":          {"/ag-ui/nobody", 404, "agent_not_found"},
	} {
		if got := call(s, "POST", tc.path, testToken, input); got.Code != tc.code || !strings.Contains(got.Body.String(), tc.body) {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	// An AG-UI agent is not an A2A agent: the A2A route does not serve it.
	c.Features["a2a_agents"] = true
	if got := call(s, "POST", "/a2a/chat", testToken, `{"jsonrpc":"2.0","id":1,"method":"message/send"}`); got.Code != 404 || !strings.Contains(got.Body.String(), "agent_not_found") {
		t.Fatal("AG-UI agent served as A2A", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/a2a/chat/.well-known/agent-card.json", testToken, ""); got.Code != 404 {
		t.Fatal("AG-UI agent has a card", got.Code)
	}
	if agent.calls() != before {
		t.Fatal("a refused call reached the agent")
	}
	if got := call(s, "POST", "/ag-ui/redirector", testToken, input); got.Code != 502 || !strings.Contains(got.Body.String(), "agent_unavailable") || strings.Contains(got.Body.String(), "evil.example") {
		t.Fatal("redirect followed", got.Code, got.Body.String())
	}
	if got := call(s, "POST", "/ag-ui/refuser", testToken, input); got.Code != 422 || !strings.Contains(got.Body.String(), "messages are required") || got.Header().Get("Content-Type") != "application/json" {
		t.Fatal("agent refusal", got.Code, got.Body.String())
	}
	// A refusal of the gateway's credential, or a failure of the agent, is
	// not the client's: it answers 502 and the agent's body stays behind.
	for _, id := range []string{"locked", "boom", "failed-stream"} {
		if got := call(s, "POST", "/ag-ui/"+id, testToken, input); got.Code != 502 || !strings.Contains(got.Body.String(), "agent_unavailable") || strings.Contains(got.Body.String(), "stack") {
			t.Fatal(id, got.Code, got.Body.String())
		}
	}
	// A refusal that quotes the agent's credential is never relayed.
	if got := call(s, "POST", "/ag-ui/echoer", testToken, input); got.Code != 502 || strings.Contains(got.Body.String(), "agent-secret") {
		t.Fatal("credential echoed to the client", got.Code, got.Body.String())
	}
	if got := call(s, "POST", "/ag-ui/escaper", testToken, input); got.Code != 502 || strings.Contains(got.Body.String(), "cd+ef") {
		t.Fatal("escaped credential echoed to the client", got.Code, got.Body.String())
	}
	// A refusal over the bound is cut and no longer labelled JSON.
	if got := call(s, "POST", "/ag-ui/long", testToken, input); got.Code != 422 || got.Body.Len() != aguiErrorMaxBody || got.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatal("over-long refusal", got.Code, got.Body.Len(), got.Header())
	}
	// A refusal that is not JSON is relayed as plain text, never as markup.
	if got := call(s, "POST", "/ag-ui/html", testToken, input); got.Code != 400 || got.Header().Get("Content-Type") != "text/plain; charset=utf-8" || got.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("non-JSON refusal", got.Code, got.Header())
	}
	if got := call(s, "POST", "/ag-ui/odd-type", testToken, input); got.Code != 200 || got.Body.String() != aguiEvents {
		t.Fatal("media type in another case", got.Code, got.Body.String())
	}
	if got := call(s, "POST", "/ag-ui/no-stream", testToken, input); got.Code != 502 || !strings.Contains(got.Body.String(), "agent_unavailable") {
		t.Fatal("answer without a stream", got.Code, got.Body.String())
	}
	before = agent.calls()
	if got := call(s, "POST", "/ag-ui/chat", testToken, `{"runId":"r1"}`); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_run_input") {
		t.Fatal("input without a thread", got.Code, got.Body.String())
	}
	if got := call(s, "POST", "/ag-ui/chat", testToken, `{"threadId":"t1","pad":"`+strings.Repeat("x", a2aMaxBody)+`"}`); got.Code != 413 {
		t.Fatal("oversized input", got.Code)
	}
	if agent.calls() != before {
		t.Fatal("an invalid input reached the agent")
	}
	// The key's list names each agent's protocol and gateway URL, and never
	// the agent's own address.
	list := call(s, "GET", "/v1/agents", testToken, "").Body.String()
	for _, want := range []string{`"id":"chat"`, `"protocol":"ag_ui"`, `/ag-ui/chat"`, `"protocol":"a2a"`, `/a2a/echo"`, `/a2a/echo/.well-known/agent-card.json"`} {
		if !strings.Contains(list, want) {
			t.Fatal("list lacks", want, list)
		}
	}
	if strings.Contains(list, "other-team") || strings.Contains(list, url) || strings.Contains(list, `/ag-ui/chat/.well-known`) {
		t.Fatal("list", list)
	}
	// Each protocol has its own switch.
	c.Features["a2a_agents"] = false
	list = call(s, "GET", "/v1/agents", testToken, "").Body.String()
	if !strings.Contains(list, `"id":"chat"`) || strings.Contains(list, `"id":"echo"`) {
		t.Fatal("list with A2A off", list)
	}
	c.Features["a2a_agents"], c.Features["ag_ui_agents"] = true, false
	if off := call(s, "POST", "/ag-ui/chat", testToken, input); off.Code != 404 || !strings.Contains(off.Body.String(), "feature_disabled") {
		t.Fatal("flag off", off.Code, off.Body.String())
	}
	if list = call(s, "GET", "/v1/agents", testToken, "").Body.String(); strings.Contains(list, `"id":"chat"`) || !strings.Contains(list, `"id":"echo"`) {
		t.Fatal("list with AG-UI off", list)
	}
	c.Features["a2a_agents"] = false
	if off := call(s, "GET", "/v1/agents", testToken, ""); off.Code != 404 {
		t.Fatal("both flags off", off.Code)
	}
	c.Features["ag_ui_agents"] = true
	c.Keys[0].Scopes = []string{"route:*"}
	if denied := call(s, "POST", "/ag-ui/chat", testToken, input); denied.Code != 403 {
		t.Fatal("key without agents:invoke", denied.Code)
	}
	if anonymous := call(s, "POST", "/ag-ui/chat", "", input); anonymous.Code != 401 {
		t.Fatal("no key", anonymous.Code)
	}
}

// The thread is read by exact name, in the spellings the protocol's SDKs
// accept, from the top level only: state and messages are the client's.
func TestAGUIThreadIsReadUnambiguously(t *testing.T) {
	for input, want := range map[string]string{
		`{"threadId":"t1"}`:              "t1",
		`{"thread_id":"t1","runId":"r"}`: "t1",
		`{"runId":"r","threadId":"t1","state":{"threadId":"x","THREADID":"y"},"messages":[{"threadId":"z"}]}`: "t1",
		`{"threadId":"` + strings.Repeat("a", 256) + `"}`:                                                     strings.Repeat("a", 256),
	} {
		if got, detail := aguiThread([]byte(input)); got != want || detail != "" {
			t.Fatalf("%.80s: thread %q, refused %q", input, got, detail)
		}
	}
	for name, input := range map[string]string{
		"no thread":         `{"runId":"r"}`,
		"empty thread":      `{"threadId":""}`,
		"null thread":       `{"threadId":null}`,
		"not a string":      `{"threadId":7}`,
		"repeated":          `{"threadId":"mine","threadId":"theirs"}`,
		"both spellings":    `{"threadId":"mine","thread_id":"theirs"}`,
		"another case":      `{"threadId":"mine","ThreadID":"theirs"}`,
		"only another case": `{"THREADID":"theirs"}`,
		"other underscores": `{"threadId":"mine","thread__id":"theirs"}`,
		"NUL":               `{"threadId":"a\u0000b"}`,
		"control character": `{"threadId":"a\nb"}`,
		"leading space":     `{"threadId":" t1"}`,
		"trailing space":    `{"threadId":"t1 "}`,
		"lone surrogate":    `{"threadId":"a\ud800b"}`,
		"invalid UTF-8":     "{\"threadId\":\"a\xffb\"}",
		"escaped name":      `{"threadId":"mine","thread\u0049d":"theirs"}`,
		"too long":          `{"threadId":"` + strings.Repeat("a", 257) + `"}`,
		"an array":          `[{"threadId":"t1"}]`,
		"two documents":     `{"threadId":"t1"}{"threadId":"t2"}`,
		"trailing text":     `{"threadId":"t1"} x`,
		"truncated":         `{"threadId":"t1"`,
		"empty":             ``,
		"not JSON":          `threadId=t1`,
	} {
		if got, detail := aguiThread([]byte(input)); got != "" || detail == "" {
			t.Fatalf("%s accepted as thread %q", name, got)
		}
	}
}

func TestAGUIAgentConfigValidation(t *testing.T) {
	valid := func(a config.Agent) error {
		c := fixture(t, "http://localhost:1/v1").config.Load()
		c.Agents = []config.Agent{a}
		return c.Validate()
	}
	base := config.Agent{ID: "chat", Name: "Chat", URL: "https://a.example/run", Teams: []string{"platform"}}
	for _, protocol := range []string{"", "a2a", "ag_ui"} {
		a := base
		a.Protocol = protocol
		if err := valid(a); err != nil {
			t.Fatal("protocol", protocol, err)
		}
	}
	if a := base; a.EffectiveProtocol() != config.AgentProtocolA2A {
		t.Fatal("an agent without a protocol is not A2A")
	}
	for _, protocol := range []string{"AG_UI", "ag-ui", "acp", " "} {
		a := base
		a.Protocol = protocol
		if valid(a) == nil {
			t.Fatal("protocol accepted", protocol)
		}
	}
	a := base
	a.Protocol, a.CardURL = "ag_ui", "https://a.example/.well-known/agent-card.json"
	if valid(a) == nil {
		t.Fatal("an AG-UI agent took a card URL")
	}
}

func TestAGUITracePropagation(t *testing.T) {
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	var agentTrace, agentRequestID string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agentTrace, agentRequestID = r.Header.Get("traceparent"), r.Header.Get("X-Request-Id")
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(aguiEvents))
	}))
	defer agent.Close()
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	c.Features["ag_ui_agents"] = true
	c.Agents = []config.Agent{{ID: "chat", Name: "Chat", Protocol: "ag_ui", URL: agent.URL, Teams: []string{"platform"}}}
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "agents:invoke")
	r := httptest.NewRequest("POST", "/ag-ui/chat", strings.NewReader(`{"threadId":"t1","runId":"r1"}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("traceparent", "00-"+traceID+"-00f067aa0ba902b7-01")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(agentTrace, traceID) || agentRequestID == "" || agentRequestID != w.Header().Get("X-Request-Id") {
		t.Fatalf("AG-UI trace %q request %q (response %q, status %d)", agentTrace, agentRequestID, w.Header().Get("X-Request-Id"), w.Code)
	}
}

// An AG-UI agent's input guardrails read the run's messages and context: a
// mask rewrites exactly what the agent receives (state and forwardedProps
// as sent), a block refuses before the agent is called. Its answer is a
// stream of events: an enforcing output guardrail refuses the run before the
// agent is called; monitors alone let it run.
func TestAGUIGuardrails(t *testing.T) {
	agent := &fakeAGUIAgent{}
	url := agent.serve(t)
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	c.Features["ag_ui_agents"], c.Features["guardrails"] = true, true
	c.Agents = []config.Agent{
		{ID: "chat", Name: "Chat", Protocol: "ag_ui", URL: url + "/run", Teams: []string{"platform"}},
		{ID: "other", Name: "Other", Protocol: "ag_ui", URL: url + "/run", Teams: []string{"platform"}},
	}
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "agents:invoke")
	c.Guardrails = []config.Guardrail{
		{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Models: []string{"agent:chat"}},
		{ID: "blk", Name: "Codeword", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "codeword", Regex: "forbidden-codeword"}}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	input := `{"threadId":"t1","runId":"r1","state":{"owner":"ana@example.com"},"messages":[{"id":"u1","role":"user","content":"mail ana@example.com"},{"id":"u2","role":"user","content":[{"type":"text","text":"or bob@example.com"},{"type":"binary","mimeType":"image/png","data":"AAAA"}]},{"id":"t1","role":"tool","toolCallId":"c1","content":"found carol@example.com"}],"tools":[],"context":[{"description":"signed-in user","value":"dan@example.com"}],"forwardedProps":{"reply_to":"eve@example.com"}}`
	run := call(s, "POST", "/ag-ui/chat", testToken, input)
	if run.Code != 200 || run.Body.String() != aguiEvents || run.Header().Get("X-Gateway-Guardrails") != "pii=4" {
		t.Fatal(run.Code, run.Header(), run.Body.String())
	}
	_, sent := agent.last()
	for _, leaked := range []string{"mail ana@", "bob@", "carol@", "dan@"} {
		if strings.Contains(sent, leaked) {
			t.Fatal("agent received", leaked, sent)
		}
	}
	if strings.Count(sent, "[REDACTED:email]") != 4 || !strings.Contains(sent, `"owner":"ana@example.com"`) || !strings.Contains(sent, `"reply_to":"eve@example.com"`) || !strings.Contains(sent, `"data":"AAAA"`) {
		t.Fatal("agent received", sent)
	}
	// Not covered by pii: forwarded byte for byte.
	plain := `{"threadId":"t2","runId":"r2","messages":[{"id":"u1","role":"user","content":"mail ana@example.com"}]}`
	if got := call(s, "POST", "/ag-ui/other", testToken, plain); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if _, body := agent.last(); body != plain {
		t.Fatal("rewritten", body)
	}
	before := agent.calls()
	blocked := call(s, "POST", "/ag-ui/other", testToken, `{"threadId":"t3","runId":"r3","messages":[{"id":"u1","role":"user","content":"say forbidden-codeword"}]}`)
	if blocked.Code != 400 || !strings.Contains(blocked.Body.String(), `"guardrail_blocked"`) || agent.calls() != before {
		t.Fatal(blocked.Code, blocked.Body.String())
	}
	// A member the guardrails read in another spelling is refused.
	if got := call(s, "POST", "/ag-ui/chat", testToken, `{"threadId":"t4","runId":"r4","Messages":[{"id":"u1","role":"user","content":"say forbidden-codeword"}]}`); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_run_input") || agent.calls() != before {
		t.Fatal(got.Code, got.Body.String())
	}

	c.Guardrails = []config.Guardrail{{ID: "out-pii", Name: "PII out", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}, Models: []string{"agent:chat"}}}
	refused := call(s, "POST", "/ag-ui/chat", testToken, plain)
	if refused.Code != 400 || !strings.Contains(refused.Body.String(), "guardrail_output_unsupported") || agent.calls() != before {
		t.Fatal(refused.Code, refused.Body.String())
	}
	if got := call(s, "POST", "/ag-ui/other", testToken, plain); got.Code != 200 || agent.calls() != before+1 {
		t.Fatal("uncovered agent refused", got.Code)
	}
	c.Guardrails = []config.Guardrail{{ID: "watch", Name: "Watch", Mode: "monitor", Detectors: []string{"email"}, Stages: []string{"output"}}}
	if got := call(s, "POST", "/ag-ui/chat", testToken, plain); got.Code != 200 || got.Body.String() != aguiEvents {
		t.Fatal("monitor refused a run", got.Code, got.Body.String())
	}
}

func TestAGUIPathsAreDataPlane(t *testing.T) {
	if !protectedSourcePath("/ag-ui/chat") || !dataPlane("/ag-ui/chat") {
		t.Fatal("/ag-ui/ is not treated as a key-authenticated data path")
	}
}
