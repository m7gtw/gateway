package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
