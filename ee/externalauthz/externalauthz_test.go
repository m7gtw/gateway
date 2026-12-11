package externalauthz

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/testwait"
)

func TestHookRegistered(t *testing.T) {
	hooks := eehooks.ExternalAuthorization
	if hooks == nil || hooks.Enabled == nil || hooks.Authorize == nil {
		t.Fatal("the externalauthz module did not register its hooks")
	}
	c := &config.Config{Features: map[string]bool{}}
	if hooks.Enabled(c) {
		t.Fatal("enabled without the flag")
	}
	c.Features[flag] = true
	if !hooks.Enabled(c) {
		t.Fatal("not enabled with the flag")
	}
}

// Only an explicit true allows. Everything else a service can answer with
// status 200 and a JSON object refuses, without being an error.
func TestOnlyAnExplicitTrueAllows(t *testing.T) {
	for answer, want := range map[string]bool{
		`{"result":true}`:                           true,
		`{"result":{"allow":true}}`:                 true,
		`{"result":{"allow":true,"reason":"ok"}}`:   true,
		`{"result":false}`:                          false,
		`{"result":{"allow":false}}`:                false,
		`{}`:                                        false,
		`{"result":null}`:                           false,
		`{"result":{}}`:                             false,
		`{"result":{"allow":null}}`:                 false,
		`{"result":{"allow":"true"}}`:               false,
		`{"result":{"allow":1}}`:                    false,
		`{"result":"true"}`:                         false,
		`{"result":1}`:                              false,
		`{"result":[true]}`:                         false,
		`{"result":{"Allow":true,"allowed":true}}`:  false,
		`{"result":{"decision":{"allow":true}}}`:    false,
		`{"allow":true}`:                            false,
		`{"result":{"allow":true},"result2":false}`: true,
	} {
		service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, answer) }))
		allowed, err := authorize(context.Background(), service.Client(), config.ExternalAuthorization{Endpoint: service.URL}, eehooks.ExternalAuthorizationInput{})
		service.Close()
		if err != nil || allowed != want {
			t.Errorf("%s: allowed %v (error %v), want %v", answer, allowed, err, want)
		}
	}
}

// A service that gives no decision is an error, which the gateway treats
// as a refusal, and the error never carries what the service sent.
func TestNoDecisionIsAnError(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"status 500":    func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "private-service-detail", 500) },
		"status 403":    func(w http.ResponseWriter, _ *http.Request) { http.Error(w, `{"result":true}`, 403) },
		"status 204":    func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) },
		"not JSON":      func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "private-service-detail") },
		"a JSON list":   func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `[{"result":true}]`) },
		"an empty body": func(http.ResponseWriter, *http.Request) {},
		"an answer too large to be a decision": func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"result":true,"pad":"`+strings.Repeat("x", maxDecisionBytes)+`"}`)
		},
	} {
		service := httptest.NewServer(handler)
		allowed, err := authorize(context.Background(), service.Client(), config.ExternalAuthorization{Endpoint: service.URL}, eehooks.ExternalAuthorizationInput{})
		service.Close()
		if err == nil || allowed {
			t.Errorf("%s: allowed %v, error %v", name, allowed, err)
		} else if strings.Contains(err.Error(), "private-service-detail") || strings.Contains(err.Error(), service.URL) {
			t.Errorf("%s: the error carries service text or the endpoint: %v", name, err)
		}
	}
	// A service that is not there.
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	if allowed, err := authorize(context.Background(), gone.Client(), config.ExternalAuthorization{Endpoint: gone.URL}, eehooks.ExternalAuthorizationInput{}); err == nil || allowed {
		t.Fatal("an unreachable service allowed", allowed, err)
	}
}

// A decision that does not arrive within the timeout refuses.
func TestTimeoutRefuses(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// The body is read first: the server only notices that the client
		// went away once it has nothing left to read of the request.
		io.Copy(io.Discard, r.Body)
		testwait.Gone(t, r)
	}))
	defer service.Close()
	allowed, err := authorize(context.Background(), service.Client(), config.ExternalAuthorization{Endpoint: service.URL, Timeout: "20ms"}, eehooks.ExternalAuthorizationInput{})
	if err == nil || allowed {
		t.Fatal("a decision that never came allowed", allowed, err)
	}
}

// The request is the Open Policy Agent Data API call: POST {"input": ...}
// with exactly the typed members, the bearer token when one is configured,
// and no redirect is followed.
func TestRequestShape(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		io.WriteString(w, `{"result":true}`)
	}))
	defer other.Close()
	var got struct {
		method, contentType, authorization string
		body                               map[string]map[string]any
	}
	redirect := false
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if redirect {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
			return
		}
		got.method, got.contentType, got.authorization = r.Method, r.Header.Get("Content-Type"), r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&got.body)
		io.WriteString(w, `{"result":true}`)
	}))
	defer service.Close()
	token := "decision-" + strings.Repeat("t", 12)
	t.Setenv("TEST_EXTERNAL_AUTHORIZATION_TOKEN", token)
	in := eehooks.ExternalAuthorizationInput{RequestID: "req_1", KeyID: "key_1", KeyKind: "service_account", Principal: "svc", Team: "team_a", Organization: "org_a", Operation: "chat", Method: "POST", Route: "POST /v1/chat/completions", Tags: map[string]string{"env": "prod"}}
	policy := config.ExternalAuthorization{Endpoint: service.URL + "/v1/data/m7gtw/authz/allow", BearerTokenEnv: "TEST_EXTERNAL_AUTHORIZATION_TOKEN"}
	if allowed, err := authorize(context.Background(), service.Client(), policy, in); err != nil || !allowed {
		t.Fatal(allowed, err)
	}
	if got.method != "POST" || got.contentType != "application/json" || got.authorization != "Bearer "+token {
		t.Fatalf("%+v", got)
	}
	input := got.body["input"]
	want := map[string]any{"request_id": "req_1", "key_id": "key_1", "key_kind": "service_account", "principal": "svc", "team": "team_a", "organization": "org_a", "operation": "chat", "method": "POST", "route": "POST /v1/chat/completions"}
	if len(got.body) != 1 || len(input) != len(want)+1 {
		t.Fatalf("the input has other members: %v", got.body)
	}
	for name, value := range want {
		if input[name] != value {
			t.Fatalf("%s: %v", name, input[name])
		}
	}
	if tags, _ := input["tags"].(map[string]any); len(tags) != 1 || tags["env"] != "prod" {
		t.Fatalf("tags: %v", input["tags"])
	}
	// Without tags the member is an empty object, so a policy can always
	// index it; without a token no Authorization header is sent.
	policy.BearerTokenEnv = ""
	in.Tags = nil
	if allowed, err := authorize(context.Background(), service.Client(), policy, in); err != nil || !allowed {
		t.Fatal(allowed, err)
	}
	if tags, ok := got.body["input"]["tags"].(map[string]any); !ok || len(tags) != 0 || got.authorization != "" {
		t.Fatalf("%v %q", got.body["input"]["tags"], got.authorization)
	}
	redirect = true
	if allowed, err := authorize(context.Background(), service.Client(), policy, in); err == nil || allowed || elsewhere.Load() != 0 {
		t.Fatal("a redirect was followed or allowed", allowed, err, elsewhere.Load())
	}
}
