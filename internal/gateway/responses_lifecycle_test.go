package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// fakeResponses is a provider storing Responses under its own IDs, prefixed
// with its name so a test can tell which provider served a call.
func fakeResponses(t *testing.T, name string, calls *[]string, mu *sync.Mutex) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		*calls = append(*calls, name+" "+r.Method+" "+r.URL.RequestURI()+" "+string(body))
		mu.Unlock()
		id := "resp_" + name + "_1"
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/responses" && strings.Contains(string(body), `"stream":true`):
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\""+id+"\",\"object\":\"response\",\"status\":\"in_progress\"}}\n\n")
			io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"delta\":\"hi\"}\n\n")
			io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\""+id+"\",\"object\":\"response\",\"status\":\"completed\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n")
		case r.Method == http.MethodPost && r.URL.Path == "/responses":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"`+id+`","object":"response","status":"completed","output":[{"id":"msg_1","type":"message"}],"usage":{"input_tokens":3,"output_tokens":1}}`)
		case r.Method == http.MethodDelete:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"`+strings.TrimPrefix(r.URL.Path, "/responses/")+`","object":"response.deleted","deleted":true}`)
		case strings.HasSuffix(r.URL.Path, "/input_items"):
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"object":"list","data":[{"id":"msg_1","type":"message"}]}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"`+strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/responses/"), "/cancel")+`","object":"response","status":"cancelled"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const otherToken = "gw_other_token_with_enough_entropy_for_auth"

func responsesServer(t *testing.T, urls ...string) *Server {
	t.Helper()
	s := fixture(t, urls...)
	c := s.config.Load()
	c.Features["openai_responses"], c.Features["responses_lifecycle"] = true, true
	c.Models[0].Capabilities = []string{"responses"}
	h := sha256.Sum256([]byte(otherToken))
	c.Keys = append(c.Keys, config.Key{ID: "other", Team: "other-team", Principal: "other", Kind: "service_account", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	return s
}

func callAs(s *Server, token, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestResponsesLifecycleSignedIDs(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := fakeResponses(t, "a", &calls, &mu)
	s := responsesServer(t, a.URL)
	created := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi"}`)
	var resp struct {
		ID string `json:"id"`
	}
	json.Unmarshal(created.Body.Bytes(), &resp)
	if created.Code != 200 || !strings.HasPrefix(resp.ID, wrappedResponsePrefix) || strings.Contains(resp.ID, "resp_a_1") {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	// Output item IDs are the provider's and stay as they are.
	if !strings.Contains(created.Body.String(), `"id":"msg_1"`) {
		t.Fatalf("item ids rewritten: %s", created.Body.String())
	}
	for _, tc := range []struct{ method, path, upstream string }{
		{"GET", "/v1/responses/" + resp.ID + "?include[]=output_text", "a GET /responses/resp_a_1?include[]=output_text"},
		{"GET", "/v1/responses/" + resp.ID + "/input_items", "a GET /responses/resp_a_1/input_items"},
		{"POST", "/v1/responses/" + resp.ID + "/cancel", "a POST /responses/resp_a_1/cancel"},
		{"DELETE", "/v1/responses/" + resp.ID, "a DELETE /responses/resp_a_1"},
	} {
		got := callAs(s, testToken, tc.method, tc.path, "")
		mu.Lock()
		last := calls[len(calls)-1]
		mu.Unlock()
		if got.Code != 200 || !strings.HasPrefix(last, tc.upstream) {
			t.Fatalf("%s %s: %d %s / upstream %q", tc.method, tc.path, got.Code, got.Body.String(), last)
		}
		if tc.method != "GET" || !strings.HasSuffix(tc.path, "input_items") {
			if strings.Contains(got.Body.String(), "resp_a_1") {
				t.Fatalf("%s leaked the provider ID: %s", tc.path, got.Body.String())
			}
		}
	}
	before := len(calls)
	// Another key, a tampered signature and a raw provider ID never reach
	// the provider and look like missing responses.
	tampered := resp.ID[:len(resp.ID)-2] + "xx"
	for _, tc := range []struct{ token, id string }{{otherToken, resp.ID}, {testToken, tampered}, {testToken, "resp_a_1"}} {
		if got := callAs(s, tc.token, "GET", "/v1/responses/"+tc.id, ""); got.Code != 404 {
			t.Fatalf("id %q as %s: %d", tc.id, tc.token[:8], got.Code)
		}
	}
	if len(calls) != before {
		t.Fatalf("refused lookups reached the provider: %v", calls[before:])
	}
}

func TestResponsesContinuationPinsTheOriginProvider(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := fakeResponses(t, "a", &calls, &mu)
	b := fakeResponses(t, "b", &calls, &mu)
	s := responsesServer(t, a.URL, b.URL)
	// Force the first response onto provider b.
	s.config.Load().Models[0].Targets[0].Weight = new(int)
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Models[0].Targets = []config.Target{s.config.Load().Models[0].Targets[1]}
	})
	created := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi"}`)
	var resp struct {
		ID string `json:"id"`
	}
	json.Unmarshal(created.Body.Bytes(), &resp)
	// Back to two targets, a first: before this was refused with
	// stateful_route_requires_one_target.
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Models[0].Targets = []config.Target{{Provider: "a", Model: "upstream-model"}, {Provider: "b", Model: "upstream-model"}}
	})
	next := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"more","previous_response_id":"`+resp.ID+`"}`)
	mu.Lock()
	last := calls[len(calls)-1]
	mu.Unlock()
	if next.Code != 200 || !strings.HasPrefix(last, "b POST /responses") || !strings.Contains(last, `"previous_response_id":"resp_b_1"`) {
		t.Fatalf("continuation: %d %s / upstream %q", next.Code, next.Body.String(), last)
	}
	if got := callAs(s, otherToken, "POST", "/v1/responses", `{"model":"public","input":"x","previous_response_id":"`+resp.ID+`"}`); got.Code != 404 {
		t.Fatalf("another key continued the conversation: %d", got.Code)
	}
}

func TestResponsesStreamIDsAndBackgroundGate(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := fakeResponses(t, "a", &calls, &mu)
	s := responsesServer(t, a.URL)
	got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi","stream":true}`)
	out := got.Body.String()
	if got.Code != 200 || strings.Contains(out, "resp_a_1") || strings.Count(out, wrappedResponsePrefix) != 2 || !strings.Contains(out, `"delta":"hi"`) {
		t.Fatalf("stream: %d %s", got.Code, out)
	}
	if got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi","background":true}`); got.Code != 200 {
		t.Fatalf("background with lifecycle: %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["responses_lifecycle"] = false })
	if got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi","background":true}`); got.Code != 422 {
		t.Fatalf("background without lifecycle: %d", got.Code)
	}
	if got := callAs(s, testToken, "GET", "/v1/responses/anything", ""); got.Code != 404 {
		t.Fatalf("lifecycle route while disabled: %d", got.Code)
	}
}
