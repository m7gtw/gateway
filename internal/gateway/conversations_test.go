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
	"github.com/m7gtw/gateway/internal/corekit"
)

// fakeConversations is an OpenAI provider storing conversations under IDs
// prefixed with its name, so a test can tell which provider served a call.
// conv_missing answers like OpenAI does for an unknown conversation.
func fakeConversations(t *testing.T, name string, calls *[]string, mu *sync.Mutex) *httptest.Server {
	t.Helper()
	conv := "conv_" + name + "_1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		*calls = append(*calls, name+" "+r.Method+" "+r.URL.RequestURI()+" "+string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		conversation := `{"id":"` + conv + `","object":"conversation","created_at":1,"metadata":{"topic":"demo"}}`
		switch {
		case strings.Contains(path, "conv_missing"):
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"message":"Conversation with id 'conv_missing' not found.","type":"invalid_request_error","param":null,"code":null}}`)
		case r.Method == http.MethodPost && path == "/responses" && strings.Contains(string(body), `"stream":true`):
			var req struct {
				Conversation json.RawMessage `json:"conversation"`
			}
			json.Unmarshal(body, &req)
			id := conversationIDIn(req.Conversation)
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_"+name+"_1\",\"object\":\"response\",\"status\":\"in_progress\",\"conversation\":{\"id\":\""+id+"\"}}}\n\n")
			io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_9\",\"delta\":\"hi\"}\n\n")
			io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_"+name+"_1\",\"object\":\"response\",\"status\":\"completed\",\"conversation\":{\"id\":\""+id+"\"},\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n")
		case r.Method == http.MethodPost && path == "/responses":
			var req struct {
				Conversation json.RawMessage `json:"conversation"`
			}
			json.Unmarshal(body, &req)
			io.WriteString(w, `{"id":"resp_`+name+`_1","object":"response","status":"completed","conversation":{"id":"`+conversationIDIn(req.Conversation)+`"},"output":[{"id":"msg_9","type":"message"}],"usage":{"input_tokens":3,"output_tokens":1}}`)
		case path == "/responses/input_tokens":
			io.WriteString(w, `{"object":"response.input_tokens","input_tokens":7}`)
		case r.Method == http.MethodPost && path == "/conversations":
			io.WriteString(w, conversation)
		case path == "/conversations/"+conv && r.Method == http.MethodDelete:
			io.WriteString(w, `{"id":"`+conv+`","object":"conversation.deleted","deleted":true}`)
		case path == "/conversations/"+conv:
			io.WriteString(w, conversation)
		case path == "/conversations/"+conv+"/items":
			io.WriteString(w, `{"object":"list","data":[{"id":"msg_1","type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"first_id":"msg_1","last_id":"msg_1","has_more":false}`)
		case path == "/conversations/"+conv+"/items/msg_1" && r.Method == http.MethodDelete:
			io.WriteString(w, conversation)
		case path == "/conversations/"+conv+"/items/msg_1":
			io.WriteString(w, `{"id":"msg_1","type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}`)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"message":"not found"}}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func conversationIDIn(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) == nil {
		return id
	}
	var object struct {
		ID string `json:"id"`
	}
	json.Unmarshal(raw, &object)
	return object.ID
}

// Keys of the conversation tests: alpha1 and alpha2 share team alpha, beta
// is another team, and testToken and otherToken have separate teams.
const (
	alpha1Token = "gw_alpha_one_token_with_enough_entropy_1"
	alpha2Token = "gw_alpha_two_token_with_enough_entropy_2"
	betaToken   = "gw_beta_token_with_enough_entropy_for_it"
)

func conversationsServer(t *testing.T, urls ...string) *Server {
	t.Helper()
	s := responsesServer(t, urls...)
	c := s.config.Load()
	c.Features["conversations"] = true
	for _, k := range []struct{ id, team, token string }{{"alpha1", "alpha", alpha1Token}, {"alpha2", "alpha", alpha2Token}, {"beta", "beta", betaToken}} {
		h := sha256.Sum256([]byte(k.token))
		c.Keys = append(c.Keys, config.Key{ID: k.id, Principal: k.id, Team: k.team, Kind: "service_account", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:responses"}})
	}
	return s
}

func lastCall(calls *[]string, mu *sync.Mutex) (string, int) {
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) == 0 {
		return "", 0
	}
	return (*calls)[len(*calls)-1], len(*calls)
}

func createdConversation(t *testing.T, s *Server, token, body string) string {
	t.Helper()
	got := callAs(s, token, "POST", "/v1/conversations", body)
	var conv struct {
		ID     string `json:"id"`
		Object string `json:"object"`
	}
	json.Unmarshal(got.Body.Bytes(), &conv)
	if got.Code != 200 || conv.Object != "conversation" || !strings.HasPrefix(conv.ID, wrappedConversationPrefix) {
		t.Fatalf("create: %d %s", got.Code, got.Body.String())
	}
	return conv.ID
}

func TestConversationsRoutesUseSignedIDs(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := fakeConversations(t, "a", &calls, &mu)
	s := conversationsServer(t, a.URL)
	id := createdConversation(t, s, alpha1Token, `{"items":[{"type":"message","role":"user","content":"hi"}],"metadata":{"topic":"demo"}}`)
	last, _ := lastCall(&calls, &mu)
	// The only provider the key reaches is chosen without a model, and
	// the gateway fields never reach it.
	if !strings.HasPrefix(last, "a POST /conversations {") || strings.Contains(last, "model") || !strings.Contains(last, `"metadata":{"topic":"demo"}`) {
		t.Fatalf("create upstream: %q", last)
	}
	if strings.Contains(id, "conv_a_1") {
		t.Fatalf("raw ID visible: %s", id)
	}
	for _, tc := range []struct{ method, path, body, upstream string }{
		{"GET", "/v1/conversations/" + id, "", "a GET /conversations/conv_a_1 "},
		{"POST", "/v1/conversations/" + id, `{"metadata":{"topic":"x"}}`, `a POST /conversations/conv_a_1 {"metadata":{"topic":"x"}}`},
		{"GET", "/v1/conversations/" + id + "/items?limit=5&order=asc&after=msg_0&include[]=message.input_image.image_url", "", "a GET /conversations/conv_a_1/items?after=msg_0&include%5B%5D=message.input_image.image_url&limit=5&order=asc "},
		{"POST", "/v1/conversations/" + id + "/items?include=web_search_call.action.sources", `{"items":[{"type":"message","role":"user","content":"more"}]}`, `a POST /conversations/conv_a_1/items?include=web_search_call.action.sources {"items":`},
		{"GET", "/v1/conversations/" + id + "/items/msg_1", "", "a GET /conversations/conv_a_1/items/msg_1 "},
		{"DELETE", "/v1/conversations/" + id + "/items/msg_1", "", "a DELETE /conversations/conv_a_1/items/msg_1 "},
		{"DELETE", "/v1/conversations/" + id, "", "a DELETE /conversations/conv_a_1 "},
	} {
		got := callAs(s, alpha1Token, tc.method, tc.path, tc.body)
		last, _ := lastCall(&calls, &mu)
		if got.Code != 200 || !strings.HasPrefix(last, tc.upstream) {
			t.Fatalf("%s %s: %d %s / upstream %q", tc.method, tc.path, got.Code, got.Body.String(), last)
		}
		// Conversation objects (also the one DELETE item returns) and the
		// deleted object carry the gateway ID; item IDs stay the provider's.
		if strings.Contains(got.Body.String(), "conv_a_1") {
			t.Fatalf("%s %s leaked the provider ID: %s", tc.method, tc.path, got.Body.String())
		}
		if strings.Contains(got.Body.String(), `"object":"conversation`) && !strings.Contains(got.Body.String(), id) {
			t.Fatalf("%s %s: conversation without the gateway ID: %s", tc.method, tc.path, got.Body.String())
		}
	}
	// The provider's own errors pass through with their status.
	missing := s.wrapConversationID(conversationRef{Provider: "a", Upstream: "conv_missing", Owner: "team:alpha"})
	if got := callAs(s, alpha2Token, "GET", "/v1/conversations/"+missing, ""); got.Code != 404 || !strings.Contains(got.Body.String(), "invalid_request_error") {
		t.Fatalf("provider error: %d %s", got.Code, got.Body.String())
	}
}

func TestConversationsBelongToTheTeam(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := fakeConversations(t, "a", &calls, &mu)
	s := conversationsServer(t, a.URL)
	id := createdConversation(t, s, alpha1Token, `{}`)
	// Another key of the same team continues the conversation.
	if got := callAs(s, alpha2Token, "GET", "/v1/conversations/"+id+"/items", ""); got.Code != 200 {
		t.Fatalf("same team: %d %s", got.Code, got.Body.String())
	}
	// From here on the IDs are signed with a deployment secret; id, signed
	// with the per-process key, stops being valid.
	t.Setenv("CONV_SECRET_A", strings.Repeat("a", 40))
	t.Setenv("CONV_SECRET_B", strings.Repeat("b", 40))
	foreign := conversationsServer(t, a.URL)
	editLiveConfig(foreign, func(cfg *liveConfig) { cfg.Admin.SessionKeyEnv = "CONV_SECRET_B" })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.SessionKeyEnv = "CONV_SECRET_A" })
	fromOtherDeployment := createdConversation(t, foreign, alpha1Token, `{}`)
	signed := createdConversation(t, s, alpha1Token, `{}`)
	// Conversations created by the platform key are scoped to its team.
	own := createdConversation(t, s, testToken, `{}`)
	if got := callAs(s, testToken, "GET", "/v1/conversations/"+own, ""); got.Code != 200 {
		t.Fatalf("owner key: %d", got.Code)
	}
	response := s.wrapResponseID(responseRef{Provider: "a", Upstream: "conv_a_1", Key: "alpha1"})
	_, before := lastCall(&calls, &mu)
	for _, tc := range []struct{ name, token, id string }{
		{"other team", betaToken, signed},
		{"key from another team", otherToken, own},
		{"alpha key on a platform conversation", alpha1Token, own},
		{"tampered signature", alpha1Token, signed[:len(signed)-2] + "xx"},
		{"tampered payload", alpha1Token, strings.Replace(signed, wrappedConversationPrefix+"e", wrappedConversationPrefix+"f", 1)},
		{"raw provider ID", alpha1Token, "conv_a_1"},
		{"another deployment's secret", alpha1Token, fromOtherDeployment},
		{"a response ID", alpha1Token, response},
		{"signed with the response ID key", alpha1Token, signedID(s.responseIDKey(), wrappedConversationPrefix, conversationRef{Provider: "a", Upstream: "conv_a_1", Owner: "team:alpha"})},
		{"no provider ID", alpha1Token, s.wrapConversationID(conversationRef{Provider: "a", Owner: "team:alpha"})},
		{"signed before the secret changed", alpha1Token, id},
	} {
		for _, route := range []struct{ method, suffix, body string }{{"GET", "", ""}, {"POST", "", `{"metadata":{}}`}, {"DELETE", "", ""}, {"GET", "/items", ""}, {"POST", "/items", `{"items":[{"type":"message","role":"user","content":"x"}]}`}, {"GET", "/items/msg_1", ""}, {"DELETE", "/items/msg_1", ""}} {
			if got := callAs(s, tc.token, route.method, "/v1/conversations/"+tc.id+route.suffix, route.body); got.Code != 404 || !strings.Contains(got.Body.String(), "conversation_not_found") {
				t.Fatalf("%s: %s %s answered %d %s", tc.name, route.method, route.suffix, got.Code, got.Body.String())
			}
		}
		for _, conversation := range []string{`"` + tc.id + `"`, `{"id":"` + tc.id + `"}`} {
			if got := callAs(s, tc.token, "POST", "/v1/responses", `{"model":"public","input":"x","conversation":`+conversation+`}`); got.Code != 404 {
				t.Fatalf("%s: responses with %s answered %d", tc.name, conversation, got.Code)
			}
			if got := callAs(s, tc.token, "POST", "/v1/responses/input_tokens", `{"model":"public","input":"x","conversation":`+conversation+`}`); got.Code != 404 {
				t.Fatalf("%s: input_tokens with %s answered %d", tc.name, conversation, got.Code)
			}
		}
	}
	if _, after := lastCall(&calls, &mu); after != before {
		t.Fatalf("refused calls reached the provider: %v", calls[before:])
	}
}

func TestConversationsPinTheirProvider(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := fakeConversations(t, "a", &calls, &mu)
	b := fakeConversations(t, "b", &calls, &mu)
	s := conversationsServer(t, a.URL, b.URL)
	c := s.config.Load()
	c.Models = append(c.Models, config.Model{ID: "only-b", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "b", Model: "b-model"}}}, config.Model{ID: "only-a", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "a", Model: "a-model"}}})
	addTestTextPrices(c, "a", "a-model")
	addTestTextPrices(c, "b", "b-model")
	c.Keys[0].AllowedModels = []string{"public", "only-b", "only-a"}
	// The key reaches two providers: without model the choice is refused.
	if got := callAs(s, testToken, "POST", "/v1/conversations", `{}`); got.Code != 422 || !strings.Contains(got.Body.String(), "model_required") {
		t.Fatalf("ambiguous create: %d %s", got.Code, got.Body.String())
	}
	id := createdConversation(t, s, testToken, `{"model":"only-b"}`)
	if last, _ := lastCall(&calls, &mu); !strings.HasPrefix(last, "b POST /conversations {}") {
		t.Fatalf("create went to %q", last)
	}
	// public targets a first; the conversation still goes to b, with b's ID,
	// in both shapes the parameter takes.
	for _, conversation := range []string{`"` + id + `"`, `{"id":"` + id + `"}`} {
		got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi","conversation":`+conversation+`}`)
		last, _ := lastCall(&calls, &mu)
		if got.Code != 200 || !strings.HasPrefix(last, "b POST /responses") || !strings.Contains(last, "conv_b_1") {
			t.Fatalf("pinned call: %d %s / upstream %q", got.Code, got.Body.String(), last)
		}
		var resp struct {
			Conversation struct{ ID string } `json:"conversation"`
		}
		json.Unmarshal(got.Body.Bytes(), &resp)
		if resp.Conversation.ID != id || strings.Contains(got.Body.String(), "conv_b_1") {
			t.Fatalf("response conversation: %s", got.Body.String())
		}
	}
	stream := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi","stream":true,"conversation":"`+id+`"}`)
	if out := stream.Body.String(); stream.Code != 200 || strings.Contains(out, "conv_b_1") || strings.Count(out, id) != 2 || !strings.Contains(out, `"delta":"hi"`) {
		t.Fatalf("stream: %d %s", stream.Code, out)
	}
	tokens := callAs(s, testToken, "POST", "/v1/responses/input_tokens", `{"model":"public","input":"hi","conversation":"`+id+`"}`)
	if last, _ := lastCall(&calls, &mu); tokens.Code != 200 || !strings.HasPrefix(last, "b POST /responses/input_tokens") || !strings.Contains(last, `"conversation":"conv_b_1"`) {
		t.Fatalf("input_tokens: %d / upstream %q", tokens.Code, last)
	}
	_, before := lastCall(&calls, &mu)
	// An alias with no target at the conversation's provider cannot use it.
	if got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"only-a","input":"hi","conversation":"`+id+`"}`); got.Code != 404 {
		t.Fatalf("alias without the provider: %d", got.Code)
	}
	// previous_response_id from a and the conversation at b cannot both win.
	prev := s.wrapResponseID(responseRef{Provider: "a", Upstream: "resp_a_1", Key: "test"})
	if got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi","previous_response_id":"`+prev+`","conversation":"`+id+`"}`); got.Code != 422 || !strings.Contains(got.Body.String(), "conflicting_state") {
		t.Fatalf("conflicting state: %d %s", got.Code, got.Body.String())
	}
	if _, after := lastCall(&calls, &mu); after != before {
		t.Fatalf("refused calls reached a provider: %v", calls[before:])
	}
	// Without the flag rule is back: a raw conversation needs
	// a single-target alias, and the routes are gone.
	c.Features["conversations"] = false
	if got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi","conversation":"conv_b_1"}`); got.Code != 422 {
		t.Fatalf("raw conversation on two targets without the flag: %d", got.Code)
	}
	if got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"only-b","input":"hi","conversation":"conv_b_1"}`); got.Code != 200 {
		t.Fatalf("raw conversation on one target without the flag: %d %s", got.Code, got.Body.String())
	}
	if got := callAs(s, testToken, "GET", "/v1/conversations/"+id, ""); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatalf("route while disabled: %d %s", got.Code, got.Body.String())
	}
}

func TestConversationsRefuseBeforeTheProvider(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := fakeConversations(t, "a", &calls, &mu)
	s := conversationsServer(t, a.URL)
	c := s.config.Load()
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: a.URL, APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models = append(c.Models,
		config.Model{ID: "chat-only", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "m"}}},
		config.Model{ID: "anthropic", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "claude", Model: "m"}}},
		config.Model{ID: "off", Disabled: true, Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "a", Model: "m"}}})
	c.Keys[0].AllowedModels = []string{"public", "chat-only", "anthropic", "off"}
	id := createdConversation(t, s, testToken, `{}`)
	_, before := lastCall(&calls, &mu)
	big := `{"items":[` + strings.TrimSuffix(strings.Repeat(`{"type":"message","role":"user","content":"x"},`, 21), ",") + `]}`
	noTeamScope := "gw_no_scope_token_with_enough_entropy_99"
	h := sha256.Sum256([]byte(noTeamScope))
	c.Keys = append(c.Keys, config.Key{ID: "noscope", Team: "platform", Principal: "noscope", Kind: "service_account", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}})
	for _, tc := range []struct {
		name, token, method, path, body string
		status                          int
	}{
		{"model not allowed", testToken, "POST", "/v1/conversations", `{"model":"secret"}`, 403},
		{"model not a string", testToken, "POST", "/v1/conversations", `{"model":7}`, 400},
		{"disabled model", testToken, "POST", "/v1/conversations", `{"model":"off"}`, 404},
		{"model without responses", testToken, "POST", "/v1/conversations", `{"model":"chat-only"}`, 422},
		{"provider that is not OpenAI", testToken, "POST", "/v1/conversations", `{"model":"anthropic"}`, 422},
		{"query on create", testToken, "POST", "/v1/conversations?x=1", `{}`, 400},
		{"not JSON", testToken, "POST", "/v1/conversations", `[]`, 400},
		{"items not an array", testToken, "POST", "/v1/conversations", `{"items":{}}`, 400},
		{"too many items", testToken, "POST", "/v1/conversations", big, 400},
		{"too many items added", testToken, "POST", "/v1/conversations/" + id + "/items", big, 400},
		{"no items added", testToken, "POST", "/v1/conversations/" + id + "/items", `{"items":[]}`, 400},
		{"null item", testToken, "POST", "/v1/conversations/" + id + "/items", `{"items":[null]}`, 400},
		{"update without metadata", testToken, "POST", "/v1/conversations/" + id, `{}`, 400},
		{"limit zero", testToken, "GET", "/v1/conversations/" + id + "/items?limit=0", "", 400},
		{"limit above 100", testToken, "GET", "/v1/conversations/" + id + "/items?limit=101", "", 400},
		{"limit not a number", testToken, "GET", "/v1/conversations/" + id + "/items?limit=ten", "", 400},
		{"limit twice", testToken, "GET", "/v1/conversations/" + id + "/items?limit=1&limit=2", "", 400},
		{"bad order", testToken, "GET", "/v1/conversations/" + id + "/items?order=up", "", 400},
		{"bad cursor", testToken, "GET", "/v1/conversations/" + id + "/items?after=a/b", "", 400},
		{"unknown parameter", testToken, "GET", "/v1/conversations/" + id + "/items?api-version=1", "", 400},
		{"pagination on an item", testToken, "GET", "/v1/conversations/" + id + "/items/msg_1?limit=1", "", 400},
		{"query on the conversation", testToken, "GET", "/v1/conversations/" + id + "?include=x", "", 400},
		{"item ID with a dot", testToken, "GET", "/v1/conversations/" + id + "/items/msg.1", "", 404},
		{"key without route:responses", noTeamScope, "GET", "/v1/conversations/" + id, "", 403},
	} {
		if got := callAs(s, tc.token, tc.method, tc.path, tc.body); got.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.name, got.Code, got.Body.String())
		}
	}
	r := httptest.NewRequest("POST", "/v1/conversations", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 415 {
		t.Fatalf("content type: %d", w.Code)
	}
	// A key whose aliases no longer reach the provider reads but cannot add.
	c.Keys[0].AllowedModels = []string{"chat-only"}
	if got := callAs(s, testToken, "POST", "/v1/conversations/"+id+"/items", `{"items":[{"type":"message","role":"user","content":"x"}]}`); got.Code != 403 {
		t.Fatalf("add without a model at the provider: %d", got.Code)
	}
	if _, after := lastCall(&calls, &mu); after != before {
		t.Fatalf("refused calls reached the provider: %v", calls[before:])
	}
	if got := callAs(s, testToken, "GET", "/v1/conversations/"+id, ""); got.Code != 200 {
		t.Fatalf("read without a model at the provider: %d", got.Code)
	}
}

func TestConversationItemsPassInputGuardrails(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := fakeConversations(t, "a", &calls, &mu)
	s := conversationsServer(t, a.URL)
	c := s.config.Load()
	c.Features["guardrails"] = true
	// The rule names only the alias; items stored now reach it later.
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "block", Detectors: []string{"email"}, Models: []string{"public"}}}
	id := createdConversation(t, s, testToken, `{}`)
	_, before := lastCall(&calls, &mu)
	leak := `{"items":[{"type":"message","role":"user","content":[{"type":"input_text","text":"mail ana@example.com"}]}]}`
	for _, path := range []string{"/v1/conversations", "/v1/conversations/" + id + "/items"} {
		if got := callAs(s, testToken, "POST", path, leak); got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") {
			t.Fatalf("%s: %d %s", path, got.Code, got.Body.String())
		}
	}
	if _, after := lastCall(&calls, &mu); after != before {
		t.Fatalf("blocked items reached the provider: %v", calls[before:])
	}
	c.Guardrails[0].Mode = "mask"
	if got := callAs(s, testToken, "POST", "/v1/conversations/"+id+"/items", leak); got.Code != 200 {
		t.Fatalf("masked add: %d %s", got.Code, got.Body.String())
	}
	if last, _ := lastCall(&calls, &mu); strings.Contains(last, "ana@example.com") || !strings.Contains(last, "REDACTED") {
		t.Fatalf("masked items upstream: %q", last)
	}
}

// With neither signed-ID flag on, a Responses stream is copied byte for
// byte: the line rewriter (which normalizes CRLF) only runs when it has an
// ID to replace.
func TestResponsesStreamUntouchedWithoutIDFlags(t *testing.T) {
	stream := "event: response.created\r\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"conversation\":{\"id\":\"conv_1\"}}}\r\n\r\n"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, stream)
	}))
	t.Cleanup(upstream.Close)
	s := conversationsServer(t, upstream.URL)
	c := s.config.Load()
	c.Features["conversations"], c.Features["responses_lifecycle"] = false, false
	got := callAs(s, testToken, "POST", "/v1/responses", `{"model":"public","input":"hi","stream":true}`)
	if got.Code != 200 || got.Body.String() != stream {
		t.Fatalf("stream changed: %d %q", got.Code, got.Body.String())
	}
}

func TestConversationsFlagRequiresResponses(t *testing.T) {
	c := &config.Config{Version: 1, Features: map[string]bool{"conversations": true}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "conversations requires openai_responses") {
		t.Fatalf("validate: %v", err)
	}
}

// Managed keys get their team from PostgreSQL on every request; ownership
// must follow that team, and survive the revocation of the creating key.
func TestConversationsManagedKeysPostgres(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := fakeConversations(t, "a", &calls, &mu)
	s, _, admin := ownershipFixture(t, a.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Features["openai_responses"], c.Features["conversations"] = true, true
	c.Models[0].Capabilities = []string{"responses"}
	type created struct {
		Key    struct{ ID string } `json:"key"`
		Secret string              `json:"secret"`
	}
	key := func(teamID string) created {
		w := write("POST", "/api/admin/keys", `{"alias":"k`+corekit.RandomHex(4)+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["public"],"scopes":["route:responses"]}`)
		var k created
		if json.Unmarshal(w.Body.Bytes(), &k) != nil || k.Secret == "" {
			t.Fatal("key", w.Code, w.Body.String())
		}
		return k
	}
	var support, sales struct{ ID string }
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Support"}`).Body.Bytes(), &support)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Sales"}`).Body.Bytes(), &sales)
	creator, colleague, outsider := key(support.ID), key(support.ID), key(sales.ID)
	id := createdConversation(t, s, creator.Secret, `{"items":[{"type":"message","role":"user","content":"hi"}]}`)
	if got := callAs(s, colleague.Secret, "POST", "/v1/responses", `{"model":"public","input":"next","conversation":"`+id+`"}`); got.Code != 200 || strings.Contains(got.Body.String(), "conv_a_1") {
		t.Fatalf("same team continues: %d %s", got.Code, got.Body.String())
	}
	_, before := lastCall(&calls, &mu)
	if got := callAs(s, outsider.Secret, "GET", "/v1/conversations/"+id+"/items", ""); got.Code != 404 {
		t.Fatalf("other team listed items: %d", got.Code)
	}
	if got := callAs(s, outsider.Secret, "DELETE", "/v1/conversations/"+id, ""); got.Code != 404 {
		t.Fatalf("other team deleted: %d", got.Code)
	}
	if _, after := lastCall(&calls, &mu); after != before {
		t.Fatalf("other team reached the provider: %v", calls[before:])
	}
	if got := write("POST", "/api/admin/keys/"+creator.Key.ID+"/revoke", ""); got.Code != 204 {
		t.Fatal("revoke", got.Code, got.Body.String())
	}
	if got := callAs(s, creator.Secret, "GET", "/v1/conversations/"+id, ""); got.Code != 401 {
		t.Fatalf("revoked key: %d", got.Code)
	}
	if got := callAs(s, colleague.Secret, "GET", "/v1/conversations/"+id, ""); got.Code != 200 {
		t.Fatalf("history stranded with the revoked key: %d %s", got.Code, got.Body.String())
	}
}
