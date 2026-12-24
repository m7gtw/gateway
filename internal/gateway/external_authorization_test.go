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
