package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func fakeAgent(t *testing.T, seen *[]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		switch {
		case r.URL.Path == "/.well-known/agent-card.json":
			w.Write([]byte(`{"name":"Echo","version":"1.0","protocolVersion":"0.3.0","url":"http://internal.example/rpc","preferredTransport":"JSONRPC","additionalInterfaces":[{"url":"http://internal.example/rpc","transport":"JSONRPC"},{"url":"http://internal.example/grpc","transport":"GRPC"}],"securitySchemes":{"internal":{"type":"apiKey"}},"skills":[{"id":"echo","name":"Echo"}]}`))
		case r.URL.Path == "/redirect":
			http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
		default:
			var call struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			json.NewDecoder(r.Body).Decode(&call)
			if call.Method == "message/stream" {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"kind\":\"status-update\",\"final\":true}}\n\n"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(call.ID) + `,"result":{"kind":"message","role":"agent","parts":[{"kind":"text","text":"echo via ` + call.Method + `"}]}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestA2AGatewayProxiesWithTheAgentCredential(t *testing.T) {
	var seen []string
	agent := fakeAgent(t, &seen)
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	t.Setenv("ECHO_AGENT_TOKEN", "agent-secret")
	c.Features["a2a_agents"] = true
	c.Agents = []config.Agent{
		{ID: "echo", Name: "Echo", URL: agent.URL + "/rpc", AuthHeader: "Authorization", SecretEnv: "ECHO_AGENT_TOKEN", Teams: []string{"platform"}},
		{ID: "other-team", Name: "Other", URL: agent.URL + "/rpc", Teams: []string{"research"}},
		{ID: "redirector", Name: "Redirect", URL: agent.URL + "/redirect", Teams: []string{"platform"}},
	}
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "agents:invoke")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	card := call(s, "GET", "/a2a/echo/.well-known/agent-card.json", testToken, "")
	var got map[string]any
	json.Unmarshal(card.Body.Bytes(), &got)
	if card.Code != 200 || !strings.HasSuffix(got["url"].(string), "/a2a/echo") || strings.Contains(card.Body.String(), "internal.example") || strings.Contains(card.Body.String(), "agent-secret") || got["securitySchemes"].(map[string]any)["gateway"] == nil {
		t.Fatal("card", card.Code, card.Body.String())
	}
	// gRPC would bypass the gateway, so only the JSON-RPC interface remains.
	if interfaces := got["additionalInterfaces"].([]any); len(interfaces) != 1 {
		t.Fatal("non JSON-RPC interface kept", interfaces)
	}
	send := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":7,"method":"SendMessage","params":{"message":{"role":"user","parts":[{"kind":"text","text":"hi"}],"messageId":"m1"}}}`)
	if send.Code != 200 || !strings.Contains(send.Body.String(), "echo via SendMessage") || !strings.Contains(send.Body.String(), `"id":7`) {
		t.Fatal("send", send.Code, send.Body.String())
	}
	if last := seen[len(seen)-1]; last != "POST /rpc Bearer agent-secret" {
		t.Fatal("agent credential", last)
	}
	stream := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":1,"method":"message/stream","params":{}}`)
	if stream.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(stream.Body.String(), `"final":true`) {
		t.Fatal("stream", stream.Header(), stream.Body.String())
	}
	if bad := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":2,"method":"CreateTaskPushNotificationConfig"}`); !strings.Contains(bad.Body.String(), "-32601") {
		t.Fatal("unknown method forwarded", bad.Body.String())
	}
	if bad := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"1.0","id":2,"method":"message/send"}`); !strings.Contains(bad.Body.String(), "-32600") {
		t.Fatal("wrong version", bad.Body.String())
	}
	before := len(seen)
	if other := call(s, "POST", "/a2a/other-team", testToken, `{"jsonrpc":"2.0","id":1,"method":"message/send"}`); other.Code != 404 || len(seen) != before {
		t.Fatal("other team's agent reached", other.Code)
	}
	if redirect := call(s, "POST", "/a2a/redirector", testToken, `{"jsonrpc":"2.0","id":1,"method":"message/send"}`); !strings.Contains(redirect.Body.String(), "redirected") {
		t.Fatal("redirect followed", redirect.Body.String())
	}
	list := call(s, "GET", "/v1/agents", testToken, "")
	if !strings.Contains(list.Body.String(), `"id":"echo"`) || strings.Contains(list.Body.String(), "other-team") || strings.Contains(list.Body.String(), agent.URL) {
		t.Fatal("list", list.Body.String())
	}
	c.Keys[0].Scopes = []string{"route:*"}
	if denied := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":1,"method":"message/send"}`); denied.Code != 403 {
		t.Fatal("key without agents:invoke", denied.Code)
	}
	c.Features["a2a_agents"] = false
	if off := call(s, "GET", "/v1/agents", testToken, ""); off.Code != 404 {
		t.Fatal("flag off", off.Code)
	}
}

func TestAgentConfigValidation(t *testing.T) {
	if c := fixture(t, "http://localhost:1/v1").config.Load(); func() error {
		c.Agents = []config.Agent{{ID: "ok", Name: "ok", URL: "https://a.example/rpc", AuthHeader: "X-Api-Key", SecretEnv: "K", Teams: []string{"platform"}}}
		return c.Validate()
	}() != nil {
		t.Fatal("valid agent refused")
	}
	for name, a := range map[string]config.Agent{
		"bad id":           {ID: "Echo!", Name: "x", URL: "https://a.example/rpc"},
		"public http":      {ID: "x", Name: "x", URL: "http://a.example/rpc"},
		"secret no header": {ID: "x", Name: "x", URL: "https://a.example/rpc", SecretEnv: "X"},
		"bad team":         {ID: "x", Name: "x", URL: "https://a.example/rpc", Teams: []string{"Bad Team"}},
	} {
		s := fixture(t, "http://localhost:1/v1")
		c := s.config.Load()
		c.Agents = []config.Agent{a}
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// A value a caller sends is data, never a reference to a secret of the
// gateway: an A2A message whose push-notification credentials, metadata and
// text are shaped like env., vault., file: and ${...} references reaches
// the agent byte for byte, and nothing the agent receives holds the value
// of the variables they name. The push-notification configuration methods
// themselves are not relayed.
func TestA2ACallerValuesAreNeverResolvedAsSecretReferences(t *testing.T) {
	var bodies [][]byte
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, append([]byte(r.Header.Get("Authorization")+"\n"), body...))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"kind":"message","role":"agent","parts":[{"kind":"text","text":"ok"}]}}`))
	}))
	defer agent.Close()
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	t.Setenv("ECHO_AGENT_TOKEN", "agent-"+"secret")
	t.Setenv("TEST_CALLER_NAMED_VARIABLE", "variable-"+"value")
	c.Features["a2a_agents"] = true
	c.Agents = []config.Agent{{ID: "echo", Name: "Echo", URL: agent.URL + "/rpc", AuthHeader: "Authorization", SecretEnv: "ECHO_AGENT_TOKEN", Teams: []string{"platform"}}}
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "agents:invoke")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	references := []string{"env.TEST_CALLER_NAMED_VARIABLE", "vault.TEST_CALLER_NAMED_VARIABLE", "env:TEST_CALLER_NAMED_VARIABLE", "file:/proc/self/environ", "${TEST_CALLER_NAMED_VARIABLE}", "os.environ/TEST_CALLER_NAMED_VARIABLE", "ECHO_AGENT_TOKEN"}
	for _, ref := range references {
		body := `{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"configuration":{"pushNotificationConfig":{"url":"https://hooks.example/a2a","token":"` + ref + `","authentication":{"schemes":["Bearer"],"credentials":"` + ref + `"}}},"metadata":{"secret":"` + ref + `"},"message":{"role":"user","messageId":"m1","parts":[{"kind":"text","text":"` + ref + `"}]}}}`
		before := len(bodies)
		if got := call(s, "POST", "/a2a/echo", testToken, body); got.Code != 200 || len(bodies) != before+1 {
			t.Fatalf("%s: %d %s", ref, got.Code, got.Body.String())
		}
		sent := string(bodies[len(bodies)-1])
		auth, payload, _ := strings.Cut(sent, "\n")
		if auth != "Bearer agent-secret" || payload != body {
			t.Errorf("%s: the agent received %q", ref, sent)
		}
		if strings.Contains(payload, "variable-value") || strings.Contains(payload, "agent-secret") {
			t.Errorf("%s was resolved", ref)
		}
	}
	before := len(bodies)
	for _, method := range []string{"tasks/pushNotificationConfig/set", "CreateTaskPushNotificationConfig"} {
		got := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":2,"method":"`+method+`","params":{"taskId":"t","pushNotificationConfig":{"url":"https://hooks.example/a2a","token":"env.TEST_CALLER_NAMED_VARIABLE"}}}`)
		if !strings.Contains(got.Body.String(), "-32601") {
			t.Errorf("%s: %d %s", method, got.Code, got.Body.String())
		}
	}
	if len(bodies) != before {
		t.Fatal("a push-notification configuration reached the agent")
	}
}

// guardedAgent is an A2A agent that keeps the body of every call and answers
// in the shape of its method with reply wherever an answer carries text.
type guardedAgent struct {
	mu     sync.Mutex
	bodies []string
	reply  string
}

func (g *guardedAgent) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.bodies = append(g.bodies, string(body))
		text, _ := json.Marshal(g.reply)
		g.mu.Unlock()
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &call)
		switch call.Method {
		case "message/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"kind\":\"status-update\",\"final\":true}}\n\n", call.ID)
		case "tasks/get":
			// A task: its status message, an artifact (a text, a data and
			// a file part) and its history, with the text in metadata and a
			// file name too, which are not read.
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%[1]s,"result":{"kind":"task","id":"t1","contextId":"c1","status":{"state":"completed","message":{"kind":"message","role":"agent","messageId":"s1","parts":[{"kind":"text","text":%[2]s}]}},"artifacts":[{"artifactId":"a1","parts":[{"kind":"text","text":%[2]s},{"kind":"data","data":{"note":%[2]s,"n":1,"none":null}},{"kind":"file","file":{"uri":"https://files.example/x","name":%[2]s}}]}],"history":[{"kind":"message","role":"user","messageId":"h1","parts":[{"kind":"text","text":%[2]s}]}],"metadata":{"trace":%[2]s}}}`, call.ID, text)
		default:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"kind":"message","role":"agent","messageId":"r1","parts":[{"kind":"text","text":%s}]}}`, call.ID, text)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (g *guardedAgent) calls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.bodies)
}

func (g *guardedAgent) last() map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out map[string]any
	_ = json.Unmarshal([]byte(g.bodies[len(g.bodies)-1]), &out)
	return out
}

// a2aRPCError is the JSON-RPC error of an A2A answer.
type a2aRPCError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

func a2aErrorOf(t *testing.T, w *httptest.ResponseRecorder) a2aRPCError {
	t.Helper()
	var answer struct {
		ID    json.RawMessage `json:"id"`
		Error *a2aRPCError    `json:"error"`
	}
	if json.Unmarshal(w.Body.Bytes(), &answer) != nil || answer.Error == nil || string(answer.ID) == "" {
		t.Fatal("not a JSON-RPC error", w.Code, w.Body.String())
	}
	return *answer.Error
}

const a2aGuardedMessage = `{"jsonrpc":"2.0","id":5,"method":"message/send","params":{"message":{"kind":"message","role":"user","messageId":"m1","parts":[{"kind":"text","text":"write to ana@example.com"},{"kind":"data","data":{"to":"bob@example.com","n":2,"none":null}},{"kind":"file","file":{"uri":"https://files.example/a","name":"ana@example.com.txt"}}]}}}`

func a2aGuardrailFixture(t *testing.T) (*Server, *config.Config, *guardedAgent) {
	t.Helper()
	agent := &guardedAgent{reply: "fine"}
	url := agent.serve(t)
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	c.Features["a2a_agents"], c.Features["guardrails"] = true, true
	c.Agents = []config.Agent{
		{ID: "echo", Name: "Echo", URL: url + "/rpc", Teams: []string{"platform", "research"}},
		{ID: "other", Name: "Other", URL: url + "/rpc", Teams: []string{"platform"}},
	}
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "agents:invoke")
	return s, c, agent
}

// An agent's input guardrails read the message parts of a call: a mask
// rewrites exactly what the agent receives, a block refuses before the agent
// is called, and a guardrail scoped to agent:echo leaves another agent alone.
func TestA2AInputGuardrails(t *testing.T) {
	s, c, agent := a2aGuardrailFixture(t)
	c.Guardrails = []config.Guardrail{
		{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Models: []string{"agent:echo"}},
		// No models: every model, agent and MCP server.
		{ID: "blk", Name: "Codeword", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "codeword", Regex: "forbidden-codeword"}}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	masked := call(s, "POST", "/a2a/echo", testToken, a2aGuardedMessage)
	if masked.Code != 200 || masked.Header().Get("X-Gateway-Guardrails") != "pii=2" {
		t.Fatal(masked.Code, masked.Header(), masked.Body.String())
	}
	parts := agent.last()["params"].(map[string]any)["message"].(map[string]any)["parts"].([]any)
	text, data, file := parts[0].(map[string]any), parts[1].(map[string]any)["data"].(map[string]any), parts[2].(map[string]any)["file"].(map[string]any)
	if text["text"] != "write to [REDACTED:email]" || data["to"] != "[REDACTED:email]" || data["n"] != 2.0 || data["none"] != nil || file["name"] != "ana@example.com.txt" {
		t.Fatal("agent received", parts)
	}
	if _, kept := data["none"]; !kept {
		t.Fatal("a null member was dropped", data)
	}
	// Not covered by pii: the other agent gets the message as sent.
	if got := call(s, "POST", "/a2a/other", testToken, a2aGuardedMessage); got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "" {
		t.Fatal(got.Code, got.Header())
	}
	if !strings.Contains(fmt.Sprint(agent.last()), "write to ana@example.com") {
		t.Fatal("other agent's call was rewritten", agent.last())
	}
	before := agent.calls()
	blocked := call(s, "POST", "/a2a/other", testToken, `{"jsonrpc":"2.0","id":"b","method":"SendMessage","params":{"message":{"role":"ROLE_USER","messageId":"m2","parts":[{"text":"say forbidden-codeword"}]}}}`)
	e := a2aErrorOf(t, blocked)
	if blocked.Code != 400 || e.Code != rpcGuardrailBlocked || e.Data["guardrail"] != "blk" || e.Data["stage"] != "input" || e.Data["code"] != "guardrail_blocked" || agent.calls() != before {
		t.Fatal(blocked.Code, blocked.Body.String(), agent.calls()-before)
	}
	// A member the guardrails read, named in another spelling, is refused:
	// an agent that matches names without case would read it unchecked.
	misnamed := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":6,"method":"message/send","params":{"Message":{"role":"user","messageId":"m3","parts":[{"kind":"text","text":"say forbidden-codeword"}]}}}`)
	if e := a2aErrorOf(t, misnamed); e.Code != -32600 || agent.calls() != before {
		t.Fatal(misnamed.Code, misnamed.Body.String())
	}
	// A call without a message carries no text and is forwarded.
	if got := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":7,"method":"tasks/get","params":{"id":"t1"}}`); got.Code != 200 || agent.calls() != before+1 {
		t.Fatal(got.Code, got.Body.String())
	}
}

// An agent's output guardrails read the result of a call that is not
// streamed; a stream is refused before the agent is called while an
// enforcing output guardrail covers the agent, and passes with monitors.
func TestA2AOutputGuardrails(t *testing.T) {
	s, c, agent := a2aGuardrailFixture(t)
	agent.reply = "contact ana@example.com"
	c.Guardrails = []config.Guardrail{{ID: "out-pii", Name: "PII out", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}, Models: []string{"agent:echo"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	task := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"t1"}}`)
	var got struct {
		Result struct {
			Status struct {
				Message struct{ Parts []map[string]any } `json:"message"`
			} `json:"status"`
			Artifacts []struct{ Parts []map[string]any } `json:"artifacts"`
			History   []struct{ Parts []map[string]any } `json:"history"`
			Metadata  map[string]any                     `json:"metadata"`
		} `json:"result"`
	}
	if task.Code != 200 || json.Unmarshal(task.Body.Bytes(), &got) != nil || task.Header().Get("X-Gateway-Guardrails-Output") != "out-pii=4" {
		t.Fatal(task.Code, task.Header(), task.Body.String())
	}
	const want = "contact [REDACTED:email]"
	artifact := got.Result.Artifacts[0].Parts
	if got.Result.Status.Message.Parts[0]["text"] != want || artifact[0]["text"] != want || artifact[1]["data"].(map[string]any)["note"] != want || got.Result.History[0].Parts[0]["text"] != want {
		t.Fatal("task not masked", task.Body.String())
	}
	// Metadata and a file's name are not read (guardrail_agents.go).
	if got.Result.Metadata["trace"] != agent.reply || artifact[2]["file"].(map[string]any)["name"] != agent.reply {
		t.Fatal(task.Body.String())
	}
	if sent := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":2,"method":"message/send","params":{"message":{"role":"user","messageId":"m1","parts":[{"kind":"text","text":"hi"}]}}}`); !strings.Contains(sent.Body.String(), want) || strings.Contains(sent.Body.String(), "ana@") {
		t.Fatal(sent.Body.String())
	}

	// A stream under an enforcing output guardrail: refused, the agent is
	// never called.
	before := agent.calls()
	stream := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":3,"method":"message/stream","params":{"message":{"role":"user","messageId":"m2","parts":[{"kind":"text","text":"hi"}]}}}`)
	if e := a2aErrorOf(t, stream); stream.Code != 400 || e.Code != a2aUnsupportedOperation || e.Data["code"] != "guardrail_output_unsupported" || agent.calls() != before {
		t.Fatal(stream.Code, stream.Body.String())
	}
	// Another agent is not covered and streams.
	if other := call(s, "POST", "/a2a/other", testToken, `{"jsonrpc":"2.0","id":3,"method":"message/stream","params":{}}`); other.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatal(other.Code, other.Body.String())
	}
	// Monitors alone never refuse: the stream goes.
	c.Guardrails = []config.Guardrail{{ID: "watch", Name: "Watch", Mode: "monitor", Detectors: []string{"email"}, Stages: []string{"output"}}}
	if watched := call(s, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":4,"method":"message/stream","params":{}}`); watched.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(watched.Body.String(), `"final":true`) {
		t.Fatal(watched.Code, watched.Body.String())
	}

	// A block: without a refusal, 502 and a JSON-RPC error naming the
	// guardrail; with one, the refusal is the error's message.
	agent.reply = "the forbidden-codeword"
	block := config.Guardrail{ID: "out-block", Name: "Block out", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "codeword", Regex: "forbidden-codeword"}}, Stages: []string{"output"}}
	c.Guardrails = []config.Guardrail{block}
	send := `{"jsonrpc":"2.0","id":9,"method":"message/send","params":{"message":{"role":"user","messageId":"m4","parts":[{"kind":"text","text":"hi"}]}}}`
	blocked := call(s, "POST", "/a2a/other", testToken, send)
	if e := a2aErrorOf(t, blocked); blocked.Code != 502 || e.Code != rpcGuardrailBlocked || e.Data["guardrail"] != "out-block" || e.Data["stage"] != "output" || strings.Contains(blocked.Body.String(), "forbidden") {
		t.Fatal(blocked.Code, blocked.Body.String())
	}
	block.Refusal = "Withheld by policy."
	c.Guardrails = []config.Guardrail{block}
	refused := call(s, "POST", "/a2a/other", testToken, send)
	if e := a2aErrorOf(t, refused); refused.Code != 200 || e.Code != rpcGuardrailBlocked || e.Message != "Withheld by policy." || e.Data["guardrail"] != "out-block" || strings.Contains(refused.Body.String(), "forbidden") {
		t.Fatal(refused.Code, refused.Body.String())
	}
}

// Guardrail policies decide per team on agents as on models: a guardrail off
// by default runs for the team a policy attaches it to, not for another.
func TestA2AGuardrailPoliciesPerTeam(t *testing.T) {
	s, c, agent := a2aGuardrailFixture(t)
	const researchToken = "research-team-agent-token-01"
	sum := sha256.Sum256([]byte(researchToken))
	c.Keys = append(c.Keys, config.Key{ID: "research", Principal: "research", Kind: "service_account", Team: "research", SHA256: hex.EncodeToString(sum[:]), AllowedModels: []string{"public"}, Scopes: []string{"agents:invoke"}})
	off := false
	c.Features["guardrail_policies"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Models: []string{"agent:echo"}, DefaultOn: &off}}
	c.GuardrailPolicies = []config.GuardrailPolicy{{ID: "agents-pii", Name: "Agents PII", Guardrails: []string{"pii"}, Teams: []string{"platform"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := call(s, "POST", "/a2a/echo", testToken, a2aGuardedMessage); got.Code != 200 || !strings.Contains(fmt.Sprint(agent.last()), "[REDACTED:email]") {
		t.Fatal("attached team", got.Code, agent.last())
	}
	if got := call(s, "POST", "/a2a/echo", researchToken, a2aGuardedMessage); got.Code != 200 || strings.Contains(fmt.Sprint(agent.last()), "REDACTED") {
		t.Fatal("another team", got.Code, agent.last())
	}
}

// With guardrails off, the agent and tool paths add no allocation.
func TestAgentGuardrailsOffAllocateNothing(t *testing.T) {
	s, c, _ := a2aGuardrailFixture(t)
	c.Features["guardrails"] = false
	r := httptest.NewRequest("POST", "/a2a/echo", nil)
	w := httptest.NewRecorder()
	raw := []byte(a2aGuardedMessage)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"city":"x"}`)
	if n := testing.AllocsPerRun(50, func() {
		s.a2aGuardCall(w, r, &c.Agents[0], "message/send", body, raw)
		s.aguiGuardRun(w, r, &c.Agents[0], raw)
		s.mcpGuardArguments(w, r, "internal", args)
		s.targetAnswerGuardrails(r, config.GuardrailMCPPrefix, "internal")
		s.targetAnswerGuardrails(r, config.GuardrailAgentPrefix, "echo")
	}); n != 0 {
		t.Fatal("allocations with guardrails off:", n)
	}
}

// A guardrail's models list names agents and MCP servers that exist.
func TestGuardrailTargetsValidation(t *testing.T) {
	s, c, _ := a2aGuardrailFixture(t)
	_ = s
	for _, tc := range []struct {
		target, err string
	}{
		{"agent:echo", ""},
		{"mcp:open", ""},
		{"public", ""},
		{"agent:missing", `unknown agent "agent:missing"`},
		{"mcp:missing", `unknown MCP server "mcp:missing"`},
		{"missing", `unknown model "missing"`},
	} {
		c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Models: []string{tc.target}}}
		err := c.Validate()
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Fatal(tc.target, err)
		}
	}
}
