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

// decisionService is a stand-in for the operator's decision service, in the
// Open Policy Agent Data API shape. It answers from answer and keeps every
// request body it got.
type decisionService struct {
	*httptest.Server
	mu     sync.Mutex
	answer string
	status int
	bodies []string
}

func newDecisionService(t *testing.T) *decisionService {
	d := &decisionService{answer: `{"result":true}`, status: 200}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		d.bodies = append(d.bodies, string(body))
		answer, status := d.answer, d.status
		d.mu.Unlock()
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	t.Cleanup(d.Close)
	return d
}

func (d *decisionService) set(status int, answer string) {
	d.mu.Lock()
	d.status, d.answer = status, answer
	d.mu.Unlock()
}

func (d *decisionService) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.bodies...)
}

// externalAuthorizationFixture is a gateway with one chat alias, the flag
// on and the decision service configured; it returns how many requests
// reached the provider.
func externalAuthorizationFixture(t *testing.T) (*Server, *decisionService, *atomic.Int32) {
	t.Helper()
	var provider atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		provider.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": "answer"}}}, "usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1}})
	}))
	t.Cleanup(upstream.Close)
	decisions := newDecisionService(t)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["external_authorization"] = true
	c.ExternalAuthorization = config.ExternalAuthorization{Endpoint: decisions.URL + "/v1/data/m7gtw/authz/allow"}
	c.Keys[0].Team = "platform"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return s, decisions, &provider
}

func chatWithSecret(s *Server, model string) *httptest.ResponseRecorder {
	return call(s, "POST", "/v1/chat/completions", testToken, `{"model":"`+model+`","messages":[{"role":"user","content":"private-prompt-text"}]}`)
}

// An admitted request is asked about once, with a typed input that holds no
// content; an allow lets it through and is recorded in the request event.
func TestExternalAuthorizationAllowsWithAContentFreeInput(t *testing.T) {
	s, decisions, provider := externalAuthorizationFixture(t)
	events := attachEvents(t, s)
	if got := chatWithSecret(s, "public"); got.Code != 200 || provider.Load() != 1 {
		t.Fatal(got.Code, got.Body.String(), provider.Load())
	}
	asked := decisions.asked()
	if len(asked) != 1 {
		t.Fatalf("asked %d times for one request", len(asked))
	}
	var body map[string]map[string]any
	if err := json.Unmarshal([]byte(asked[0]), &body); err != nil || len(body) != 1 {
		t.Fatal(err, asked[0])
	}
	in := body["input"]
	for name, want := range map[string]any{"key_id": "test", "key_kind": "service_account", "principal": "app", "team": "platform", "operation": "chat", "method": "POST", "route": "POST /v1/chat/completions"} {
		if in[name] != want {
			t.Fatalf("input.%s = %v, want %v (%s)", name, in[name], want, asked[0])
		}
	}
	if id, _ := in["request_id"].(string); id == "" {
		t.Fatal("no request_id", asked[0])
	}
	for _, private := range []string{"private-prompt-text", testToken, "messages", "Authorization"} {
		if strings.Contains(asked[0], private) {
			t.Fatalf("the input carries %q: %s", private, asked[0])
		}
	}
	e := oneEvent(t, events())
	decision, _ := e["external_authorization"].(map[string]any)
	if decision["decision"] != "allowed" || decision["duration_ms"] == nil {
		t.Fatalf("the request event does not record the decision: %v", e["external_authorization"])
	}
}

// A refusal, and a service that gives no decision, stop the request before
// any provider call; each has its own code and is in the request event.
func TestExternalAuthorizationFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		status       int
		answer       string
		code         int
		problem      string
		recorded     string
		keepsService bool
	}{
		"a refusal":                  {200, `{"result":false}`, 403, "external_authorization_denied", "denied", true},
		"an undefined decision":      {200, `{}`, 403, "external_authorization_denied", "denied", true},
		"a string for a boolean":     {200, `{"result":"true"}`, 403, "external_authorization_denied", "denied", true},
		"a failing service":          {500, `{"result":true}`, 503, "external_authorization_unavailable", "unavailable", true},
		"an answer that is not JSON": {200, `private-service-detail`, 503, "external_authorization_unavailable", "unavailable", true},
		"a service that is gone":     {200, `{"result":true}`, 503, "external_authorization_unavailable", "unavailable", false},
	} {
		s, decisions, provider := externalAuthorizationFixture(t)
		events := attachEvents(t, s)
		decisions.set(tc.status, tc.answer)
		if !tc.keepsService {
			decisions.Close()
		}
		var counted string
		s.finishedUsageHook = func(u *usageState) { counted = u.countedKey }
		got := chatWithSecret(s, "public")
		if got.Code != tc.code || !strings.Contains(got.Body.String(), tc.problem) || provider.Load() != 0 {
			t.Fatalf("%s: %d %s, provider calls %d", name, got.Code, got.Body.String(), provider.Load())
		}
		if strings.Contains(got.Body.String(), "private-service-detail") || strings.Contains(got.Body.String(), decisions.URL) {
			t.Fatalf("%s: the refusal carries service text or the endpoint: %s", name, got.Body.String())
		}
		// The request was counted in the key's limits before it was asked
		// about, like any other request.
		if counted != "test" {
			t.Fatalf("%s: the refused request was not counted (%q)", name, counted)
		}
		e := oneEvent(t, events())
		decision, _ := e["external_authorization"].(map[string]any)
		if decision["decision"] != tc.recorded || e["error_code"] != tc.problem {
			t.Fatalf("%s: event %v %v", name, e["external_authorization"], e["error_code"])
		}
	}
}

// The service can only narrow. A request the gateway refuses on its own is
// never sent to it, and its allow grants nothing the gateway's policies do
// not: a model outside the key's list stays forbidden.
func TestExternalAuthorizationOnlyNarrows(t *testing.T) {
	s, decisions, provider := externalAuthorizationFixture(t)
	if got := call(s, "POST", "/v1/chat/completions", "gw_unknown_key_with_enough_entropy_000", `{"model":"public","messages":[]}`); got.Code != 401 {
		t.Fatal(got.Code)
	}
	c := s.config.Load()
	c.Keys[0].Scopes = []string{"mcp:read"}
	if got := chatWithSecret(s, "public"); got.Code != 403 || !strings.Contains(got.Body.String(), "scope_forbidden") {
		t.Fatal(got.Code, got.Body.String())
	}
	if n := len(decisions.asked()); n != 0 {
		t.Fatalf("the service was asked %d times about requests the gateway refused", n)
	}
	c.Keys[0].Scopes = []string{"mcp:read", "route:*"}
	c.Keys[0].AllowedModels = []string{"another-alias"}
	if got := chatWithSecret(s, "public"); got.Code != 403 || !strings.Contains(got.Body.String(), "model_forbidden") || provider.Load() != 0 {
		t.Fatal("an allow granted a model outside the key's list", got.Code, got.Body.String(), provider.Load())
	}
	if n := len(decisions.asked()); n != 1 {
		t.Fatalf("the counted request was asked about %d times", n)
	}
	c.Keys[0].AllowedModels = []string{"public"}
	// With the flag off nothing is asked and nothing is recorded.
	before := len(decisions.asked())
	c.Features["external_authorization"] = false
	events := attachEvents(t, s)
	if got := chatWithSecret(s, "public"); got.Code != 200 || len(decisions.asked()) != before {
		t.Fatal(got.Code, len(decisions.asked())-before)
	}
	if e := oneEvent(t, events()); e["external_authorization"] != nil {
		t.Fatalf("a decision recorded with the flag off: %v", e["external_authorization"])
	}
}

// The block is boot trust: required with the flag, https or a loopback
// sidecar, a bounded timeout, and the flag cannot change at run time.
func TestExternalAuthorizationValidation(t *testing.T) {
	for name, block := range map[string]config.ExternalAuthorization{
		"http across a network":    {Endpoint: "http://opa.internal:8181/v1/data/m7gtw/authz/allow"},
		"credentials in the URL":   {Endpoint: "https://user:secret@opa.internal/v1/data/x"},
		"a fragment":               {Endpoint: "https://opa.internal/v1/data/x#y"},
		"not a URL":                {Endpoint: "opa.internal:8181"},
		"a timeout under 10ms":     {Endpoint: "https://opa.internal/v1/data/x", Timeout: "5ms"},
		"a timeout over 5s":        {Endpoint: "https://opa.internal/v1/data/x", Timeout: "6s"},
		"a timeout that is a word": {Endpoint: "https://opa.internal/v1/data/x", Timeout: "fast"},
		"a token that is a value":  {Endpoint: "https://opa.internal/v1/data/x", BearerTokenEnv: "not a variable"},
	} {
		s, _, _ := externalAuthorizationFixture(t)
		c := s.config.Load()
		c.ExternalAuthorization = block
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s, _, _ := externalAuthorizationFixture(t)
	c := s.config.Load()
	c.ExternalAuthorization = config.ExternalAuthorization{}
	if err := c.Validate(); err != nil || c.FeatureOn("external_authorization") || c.FeatureRequirements()["external_authorization"].Detail == "" {
		t.Fatalf("unconfigured external authorization must be inactive with a requirement: %v", err)
	}
	for _, endpoint := range []string{"https://opa.internal:8181/v1/data/m7gtw/authz/allow", "http://localhost:8181/v1/data/m7gtw/authz", "http://127.0.0.1:8181/v1/data/x", "http://[::1]:8181/v1/data/x"} {
		c.ExternalAuthorization = config.ExternalAuthorization{Endpoint: endpoint, Timeout: "50ms", BearerTokenEnv: "OPA_TOKEN"}
		if err := c.Validate(); err != nil {
			t.Errorf("%s: %v", endpoint, err)
		}
	}
	if got := c.ExternalAuthorization.TimeoutDuration().Milliseconds(); got != 50 {
		t.Fatal(got)
	}
	if got := (config.ExternalAuthorization{}).TimeoutDuration(); got != config.DefaultExternalAuthorizationTimeout {
		t.Fatal(got)
	}
	// A block without the flag is validated all the same, and off.
	c.Features["external_authorization"] = false
	c.ExternalAuthorization = config.ExternalAuthorization{Endpoint: "ftp://opa.internal/x"}
	if err := c.Validate(); err == nil {
		t.Fatal("a malformed block accepted while the flag is off")
	}
	if config.RuntimeMutableFeature("external_authorization") {
		t.Fatal("the flag can change at run time: an administrator could turn the check off without a rollout")
	}
}
