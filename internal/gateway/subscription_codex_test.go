package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The Codex profile of subscription passthrough: the same request
// path as Claude Code's, with the data of another client. The credential
// below is made up, in the shape of a ChatGPT access token.
const (
	codexToken   = "eyJhbGciOiJSUzI1NiJ9.CODEX-made-up-claims-0001.CODEX-made-up-signature"
	codexAccount = "acct-made-up-0001"
	codexUA      = "codex-tui/0.163.0 (Mac OS 15.5.0; arm64) Terminal"
	// Spacing and key order a re-encoding would change; the fields Codex
	// sends on the plan's endpoint.
	codexBody   = "{\"model\":\"gpt-plan\", \"instructions\":\"You are Codex.\",\n \"input\":[{\"type\":\"message\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"hi\"}]}],\"tools\":[],\"tool_choice\":\"auto\",\"parallel_tool_calls\":false,\"store\":false,\"stream\":true,\"include\":[],\"prompt_cache_key\":\"thread-made-up\"}"
	codexAnswer = "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":1,\"model\":\"gpt-plan\",\"status\":\"in_progress\",\"output\":[],\"usage\":null,\"store\":false}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":1,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":1,\"model\":\"gpt-plan\",\"status\":\"completed\",\"store\":false,\"output\":[{\"id\":\"msg_1\",\"type\":\"message\",\"status\":\"completed\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":13,\"input_tokens_details\":{\"cached_tokens\":0},\"output_tokens\":5,\"output_tokens_details\":{\"reasoning_tokens\":0},\"total_tokens\":18}}}\n\n"
)

// codexHeaders are what Codex sends about itself and its session.
var codexHeaders = map[string]string{
	"Chatgpt-Account-Id":    codexAccount,
	"Originator":            "codex_cli_rs",
	"Session-Id":            "sess-made-up-0002",
	"Thread-Id":             "thread-made-up-0002",
	"X-Codex-Turn-Metadata": "{\"turn\":1}",
	"X-Codex-Window-Id":     "window-made-up",
	"X-Codex-Beta-Features": "feature-made-up",
	"X-Codex-Turn-State":    "turn-state-made-up",
	"X-Client-Request-Id":   "req-made-up-0002",
	"Accept":                "text/event-stream",
}

// codexConfig adds a Codex plan connection and its alias beside the
// fixture's own alias, turned into a Responses alias with a key.
func codexConfig(c *config.Config) {
	c.Features["openai_responses"] = true
	c.Features[config.SubscriptionPassthroughFlag] = true
	c.Models[0].Capabilities = []string{"responses"}
	c.Providers = append(c.Providers, config.Provider{ID: "chatgpt-plan", Protocol: "openai", BaseURL: "https://chatgpt.com/backend-api/codex", Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}})
	for i := range c.Keys {
		c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "gpt-plan")
	}
	c.Models = append(c.Models, config.Model{ID: "gpt-plan", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "chatgpt-plan", Model: "gpt-plan"}}})
}

func codexPlanFixture(t *testing.T) (*Server, *planUpstream, *planTransport, *lockedBuffer) {
	t.Helper()
	upstream := newPlanUpstream(t)
	upstream.answer(200, codexAnswer, map[string]string{"Content-Type": "text/event-stream", "X-Codex-Turn-State": "turn-state-from-the-provider", "X-Codex-Primary-Used-Percent": "37", "X-Request-Id": "provider-request-id"})
	s := fixture(t, upstream.server.URL+"/v1")
	transport := pinToFake(s, upstream)
	codexConfig(s.config.Load())
	if err := s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	s.log = newDebugLogger(logs)
	return s, upstream, transport, logs
}

func codexRequest(body, gatewayKey, token string) *http.Request {
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", codexUA)
	for k, v := range codexHeaders {
		r.Header.Set(k, v)
	}
	if gatewayKey != "" {
		r.Header.Set(config.GatewayKeyHeader, gatewayKey)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

// The plan's endpoint receives Codex's request whole, at the official host
// and path, and Codex receives the provider's answer and headers.
func TestCodexSubscriptionRelaysTheClientRequestWhole(t *testing.T) {
	s, upstream, transport, logs := codexPlanFixture(t)
	r := codexRequest(codexBody, testToken, codexToken)
	r.Header.Set("Cookie", "session=COOKIE-made-up-0002")
	for k, v := range frontProxyHeaders {
		r.Header.Set(k, v)
	}
	w := serve(s, r)
	if w.Code != 200 || w.Body.String() != codexAnswer {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	got := upstream.last(t)
	if hosts := transport.hosts(); len(hosts) != 1 || hosts[0] != "https://chatgpt.com" || got.path != "/backend-api/codex/responses" {
		t.Fatalf("the provider was called at %v%s", hosts, got.path)
	}
	if got.authorization != "Bearer "+codexToken {
		t.Errorf("Authorization %q", got.authorization)
	}
	if sha256.Sum256(got.body) != sha256.Sum256([]byte(codexBody)) {
		t.Errorf("the body changed on the way:\n%s", got.body)
	}
	want := map[string]string{"User-Agent": codexUA, "Content-Type": "application/json", "Authorization": "Bearer " + codexToken}
	for k, v := range codexHeaders {
		want[http.CanonicalHeaderKey(k)] = v
	}
	for k, v := range want {
		if values := got.header.Values(k); len(values) != 1 || values[0] != v {
			t.Errorf("%s = %q, want %q", k, values, v)
		}
	}
	own := map[string]bool{"Content-Length": true, "Accept-Encoding": true, "Traceparent": true, "X-Request-Id": true}
	for k, values := range got.header {
		if _, client := want[k]; !client && !own[k] {
			t.Errorf("the provider received %s: %q", k, values)
		}
		if strings.Contains(strings.Join(values, " "), testToken) {
			t.Errorf("the gateway key reached the provider in %s", k)
		}
	}
	// The plan's usage windows reach one log line; the session state the
	// client echoes does not.
	if text := logs.text(); !strings.Contains(text, `"x_codex_primary_used_percent":"37"`) || strings.Contains(text, "turn-state") {
		t.Errorf("plan usage log: %s", text)
	}
	// The header the client must echo on its next request comes back.
	if state := w.Header().Get("X-Codex-Turn-State"); state != "turn-state-from-the-provider" {
		t.Errorf("X-Codex-Turn-State at the client: %q", state)
	}
	if w.Header().Get("X-Request-Id") == "provider-request-id" {
		t.Error("the provider's X-Request-Id replaced the gateway's")
	}
	if u := upstream.last(t); u.header.Get("X-Api-Key") != "" {
		t.Error("a key header reached the plan's endpoint")
	}
	for _, secret := range []string{codexToken, "CODEX-made-up", "COOKIE-made-up", codexAccount} {
		if strings.Contains(logs.text(), secret) {
			t.Errorf("a log line carries %q", secret)
		}
	}
	if logs.text() == "" {
		t.Fatal("no log line was captured")
	}
}

// Refusals, the reverse rule, and one provider request per error, relayed
// as sent: the rules of the request path hold for this profile too.
func TestCodexSubscriptionRules(t *testing.T) {
	s, upstream, _, _ := codexPlanFixture(t)
	for name, tc := range map[string]struct {
		edit   func(*http.Request)
		status int
		code   string
	}{
		// Codex reads every 401 as its ChatGPT sign-in expiring and starts
		// a refresh, so the gateway key is never refused with one.
		"no gateway key":         {func(r *http.Request) { r.Header.Del(config.GatewayKeyHeader) }, 403, "gateway_key_required"},
		"an unknown gateway key": {func(r *http.Request) { r.Header.Set(config.GatewayKeyHeader, "gw_not_a_key_of_this_gateway_0000") }, 403, "gateway_key_required"},
		"no plan credential":     {func(r *http.Request) { r.Header.Del("Authorization") }, 401, "subscription_credential_required"},
		"an API key sign-in":     {func(r *http.Request) { r.Header.Set("Authorization", "Bearer sk-proj-made-up-personal-key") }, 403, "subscription_sign_in_required"},
	} {
		r := codexRequest(codexBody, testToken, codexToken)
		tc.edit(r)
		w := serve(s, r)
		if w.Code != tc.status || tc.code != "" && problemCode(w) != tc.code {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	// The account header is sent only when the client has one.
	noAccount := codexRequest(codexBody, testToken, codexToken)
	noAccount.Header.Del("Chatgpt-Account-Id")
	if w := serve(s, noAccount); w.Code != 200 {
		t.Errorf("no ChatGPT account header: %d %s", w.Code, w.Body.String())
	}
	upstream.mu.Lock()
	upstream.seen = nil
	upstream.mu.Unlock()
	// The plan's credential on the alias the gateway's key pays for.
	r := codexRequest(strings.Replace(codexBody, "gpt-plan", "public", 1), testToken, codexToken)
	if w := serve(s, r); w.Code != 422 || problemCode(w) != "subscription_credential_unexpected" {
		t.Errorf("reverse rule: %d %s", w.Code, w.Body.String())
	}
	if upstream.count() != 0 {
		t.Fatal("a refused request reached a provider")
	}
	// Another client name, or none, changes nothing: the name is not a
	// condition (a real run sent codex-tui, another mode codex_exec).
	for _, agent := range []string{"codex_exec/0.163.0", "codex-next/1.0", ""} {
		r := codexRequest(codexBody, testToken, codexToken)
		r.Header.Set("User-Agent", agent)
		if w := serve(s, r); w.Code != 200 {
			t.Errorf("User-Agent %q: %d %s", agent, w.Code, w.Body.String())
		}
	}
	for _, status := range []int{401, 429, 500} {
		body := `{"error":{"message":"the plan says no","type":"usage_limit_reached","resets_in_seconds":600}}`
		upstream.answer(status, body, map[string]string{"Retry-After": "600", "X-Codex-Primary-Used-Percent": "100", "Set-Cookie": "provider=made-up"})
		before := upstream.count()
		w := serve(s, codexRequest(codexBody, testToken, codexToken))
		if w.Code != status || w.Body.String() != body || upstream.count() != before+1 || w.Header().Get("Retry-After") != "600" || w.Header().Get("X-Codex-Primary-Used-Percent") != "100" || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("%d: %d %s, %d provider requests, headers %v", status, w.Code, w.Body.String(), upstream.count()-before, w.Header())
		}
	}
	// The model list (Codex asks for it at start) reads the gateway key
	// from X-Gateway-Key and refuses a bad one without a 401, before
	// anything is sent (TestCodexSubscriptionModelCatalog has the rest).
	before := upstream.count()
	for name, key := range map[string]string{"no key": "", "an unknown key": "gw_not_a_key_of_this_gateway_0000"} {
		if w := serve(s, codexModelsRequest(key, codexToken)); w.Code != 403 || problemCode(w) != "gateway_key_required" {
			t.Errorf("models, %s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if upstream.count() != before {
		t.Error("a refused model list reached a provider")
	}
	// Codex with a gateway key in Authorization (no plan, no X-Gateway-Key)
	// is today's setup and keeps working on the alias a key pays for.
	keyed := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(strings.Replace(codexBody, "gpt-plan", "public", 1)))
	keyed.Header.Set("Content-Type", "application/json")
	keyed.Header.Set("User-Agent", codexUA)
	keyed.Header.Set("Authorization", "Bearer "+testToken)
	upstream.answer(200, codexAnswer, map[string]string{"Content-Type": "text/event-stream"})
	if w := serve(s, keyed); w.Code != 200 || upstream.last(t).authorization != "Bearer upstream-secret" {
		t.Errorf("keyed Codex: %d %s, provider Authorization %q", w.Code, w.Body.String(), upstream.last(t).authorization)
	}
	// Another client keeps the gateway's 401.
	plain := httptest.NewRequest("GET", "/v1/models", nil)
	plain.Header.Set("Authorization", "Bearer gw_not_a_key_of_this_gateway_0000")
	if w := serve(s, plain); w.Code != 401 {
		t.Errorf("models, another client with a bad key: %d", w.Code)
	}
}

// The plan's endpoint and nothing else: any other base URL is refused when
// the configuration loads.
func TestCodexSubscriptionDestination(t *testing.T) {
	base := config.Provider{ID: "chatgpt-plan", Protocol: "openai", BaseURL: "https://chatgpt.com/backend-api/codex", Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}}
	if err := config.ValidateProviderAuth(base); err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"https://chatgpt.com", "https://chatgpt.com/backend-api", "https://chatgpt.com/backend-api/codex/v2", "https://api.openai.com/v1", "https://chatgpt.com.example.net/backend-api/codex", "http://chatgpt.com/backend-api/codex", "https://chatgpt.com:8443/backend-api/codex", "https://api.anthropic.com"} {
		p := base
		p.BaseURL = url
		if err := config.ValidateProviderAuth(p); err == nil {
			t.Errorf("%s: accepted", url)
		}
	}
	// And Claude Code's connection cannot name Codex's endpoint.
	claude := config.Provider{ID: "plan", Protocol: "anthropic", BaseURL: "https://chatgpt.com/backend-api/codex", Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}}
	if err := config.ValidateProviderAuth(claude); err == nil {
		t.Error("an anthropic connection at the ChatGPT host: accepted")
	}
}

func codexModelsRequest(gatewayKey, token string) *http.Request {
	r := httptest.NewRequest("GET", "/v1/models?client_version=0.163.0", nil)
	r.Header.Set("User-Agent", codexUA)
	r.Header.Set("Originator", "codex_cli_rs")
	r.Header.Set("Chatgpt-Account-Id", codexAccount)
	r.Header.Set("Cookie", "session=COOKIE-made-up-0003")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if gatewayKey != "" {
		r.Header.Set(config.GatewayKeyHeader, gatewayKey)
	}
	return r
}

// The model list of Codex signed in to its plan is the plan's own catalog,
// as the provider's gateway guide says: one request to the plan's endpoint
// with the client's credential, never cached, holding only the aliases the
// key may call on that plan, each under the alias's name.
func TestCodexSubscriptionModelCatalog(t *testing.T) {
	s, upstream, transport, logs := codexPlanFixture(t)
	c := s.config.Load()
	// A second plan alias under a name of the operator's, and one the
	// plan's catalog does not list.
	c.Models = append(c.Models,
		config.Model{ID: "team-codex", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "chatgpt-plan", Model: "gpt-plan"}}},
		config.Model{ID: "codex-unlisted", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "chatgpt-plan", Model: "gpt-made-up-unlisted"}}},
		config.Model{ID: "codex-not-allowed", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "chatgpt-plan", Model: "gpt-plan"}}},
	)
	for i := range c.Keys {
		c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "team-codex", "codex-unlisted")
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	catalog := `{"models":[{"slug":"gpt-plan","display_name":"GPT plan","priority":1,"visibility":"list","supported_in_api":false,"a_field_of_a_later_release":"kept"},{"slug":"gpt-other","display_name":"Another plan model","priority":2}]}`
	upstream.answer(200, catalog, map[string]string{"Content-Type": "application/json", "Etag": "\"catalog-made-up\"", "Set-Cookie": "provider=made-up"})
	for round := 1; round <= 2; round++ {
		w := serve(s, codexModelsRequest(testToken, codexToken))
		if w.Code != 200 {
			t.Fatalf("models: %d %s", w.Code, w.Body.String())
		}
		// Never cached: every list is a request of its own.
		if upstream.count() != round {
			t.Fatalf("round %d: %d provider requests", round, upstream.count())
		}
		got := upstream.last(t)
		if hosts := transport.hosts(); hosts[len(hosts)-1] != "https://chatgpt.com" || got.path != "/backend-api/codex/models?client_version=0.163.0" {
			t.Fatalf("the catalog was asked at %v%s", hosts, got.path)
		}
		if got.authorization != "Bearer "+codexToken || got.header.Get("Chatgpt-Account-Id") != codexAccount || got.header.Get("Originator") != "codex_cli_rs" {
			t.Errorf("the provider received %v", got.header)
		}
		for _, name := range []string{config.GatewayKeyHeader, "Cookie", "X-Api-Key"} {
			if got.header.Get(name) != "" {
				t.Errorf("%s reached the provider", name)
			}
		}
		var listed struct {
			Models []map[string]any `json:"models"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
			t.Fatal(err)
		}
		var slugs []string
		for _, m := range listed.Models {
			slugs = append(slugs, m["slug"].(string))
		}
		if !slices.Equal(slugs, []string{"gpt-plan", "team-codex", "codex-unlisted"}) {
			t.Fatalf("listed %v: %s", slugs, w.Body.String())
		}
		// The provider's entry, fields of a later release included, under
		// the alias's name.
		if listed.Models[0]["a_field_of_a_later_release"] != "kept" || listed.Models[1]["a_field_of_a_later_release"] != "kept" || listed.Models[1]["display_name"] != "team-codex" {
			t.Errorf("entries %v", listed.Models)
		}
		if w.Header().Get("Set-Cookie") != "" || w.Header().Get("Etag") != "\"catalog-made-up\"" {
			t.Errorf("headers at the client: %v", w.Header())
		}
	}
	// The provider's refusal goes back as sent: a 401 is the client's own
	// sign-in expiring, which it refreshes by itself.
	expired := `{"error":{"message":"token expired","code":"token_expired"}}`
	upstream.answer(401, expired, map[string]string{"Content-Type": "application/json"})
	if w := serve(s, codexModelsRequest(testToken, codexToken)); w.Code != 401 || w.Body.String() != expired {
		t.Errorf("provider 401: %d %s", w.Code, w.Body.String())
	}
	// A key with no alias on the plan, or a sign-in that is not a plan's,
	// keeps the gateway's own list and sends nothing.
	before := upstream.count()
	if w := serve(s, codexModelsRequest(testToken, "sk-proj-made-up-personal-key")); w.Code != 200 || strings.Contains(w.Body.String(), "gpt-other") {
		t.Errorf("an API key sign-in: %d %s", w.Code, w.Body.String())
	}
	for i := range c.Keys {
		c.Keys[i].AllowedModels = slices.DeleteFunc(c.Keys[i].AllowedModels, func(m string) bool { return m != "public" })
	}
	if w := serve(s, codexModelsRequest(testToken, codexToken)); w.Code != 200 || strings.Contains(w.Body.String(), "gpt-plan") {
		t.Errorf("a key with no plan alias: %d %s", w.Code, w.Body.String())
	}
	if upstream.count() != before {
		t.Error("the gateway's own list reached a provider")
	}
	for _, secret := range []string{codexToken, "CODEX-made-up", "COOKIE-made-up", codexAccount} {
		if strings.Contains(logs.text(), secret) {
			t.Errorf("a log line carries %q", secret)
		}
	}
}
