package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Subscription passthrough. The plan credentials below are made up:
// no test signs in anywhere or calls a provider.
const (
	planTokenAlex = "sk-ant-oat01-ALEX-made-up-plan-credential-0001"
	planTokenSam  = "sk-ant-oat01-SAM-made-up-plan-credential-0002"
	planBeta      = "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14"
	claudeCodeUA  = "claude-cli/2.1.300 (external, cli)"
	// metadata.user_id is what Claude Code sends: a JSON text naming the
	// device, the account and the session.
	planBody = `{"model":"claude-plan","max_tokens":5,"metadata":{"user_id":"{\"device_id\":\"DEVICE-made-up-0001\",\"account_uuid\":\"ACCOUNT-made-up-0001\",\"session_id\":\"sess-made-up-0001\"}"},"messages":[{"role":"user","content":"x"}]}`
)

// seenUpstream is one request the fake provider received.
type seenUpstream struct {
	path          string
	header        http.Header
	authorization string
	body          []byte
}

// planTransport is the only way out of a test gateway: every provider
// request, whatever host it names, goes to the fake provider, and the host
// it named is kept. No test of this feature can reach a real provider.
type planTransport struct {
	target *url.URL
	mu     sync.Mutex
	dialed []string
}

func (p *planTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.mu.Lock()
	p.dialed = append(p.dialed, req.URL.Scheme+"://"+req.URL.Host)
	p.mu.Unlock()
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host = p.target.Scheme, p.target.Host
	return http.DefaultTransport.RoundTrip(out)
}

func (p *planTransport) hosts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.dialed)
}

// pinToFake makes upstream the destination of every provider request of s.
func pinToFake(s *Server, upstream *planUpstream) *planTransport {
	target, _ := url.Parse(upstream.server.URL)
	transport := &planTransport{target: target}
	s.client = &http.Client{Transport: transport}
	return transport
}

type planUpstream struct {
	mu      sync.Mutex
	seen    []seenUpstream
	status  int
	body    string
	headers map[string]string
	server  *httptest.Server
}

func (p *planUpstream) answer(status int, body string, headers map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status, p.body, p.headers = status, body, headers
}

func (p *planUpstream) last(t *testing.T) seenUpstream {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.seen) == 0 {
		t.Fatal("the provider received nothing")
	}
	return p.seen[len(p.seen)-1]
}

func (p *planUpstream) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.seen)
}

func newPlanUpstream(t *testing.T) *planUpstream {
	p := &planUpstream{status: 200, body: `{"id":"msg_1","type":"message","role":"assistant","model":"claude-plan","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"cache_read_input_tokens":40,"cache_creation_input_tokens":6,"cache_creation":{"ephemeral_5m_input_tokens":6,"ephemeral_1h_input_tokens":0},"output_tokens":7}}`}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.seen = append(p.seen, seenUpstream{path: r.URL.RequestURI(), header: r.Header.Clone(), authorization: r.Header.Get("Authorization"), body: sent})
		status, body := p.status, p.body
		w.Header().Set("Content-Type", "application/json")
		for name, value := range p.headers {
			w.Header().Set(name, value)
		}
		p.mu.Unlock()
		w.WriteHeader(status)
		if strings.Contains(r.URL.Path, "/count_tokens") && status == 200 {
			body = `{"input_tokens":11}`
		}
		if r.Header.Get("X-Api-Key") != "" || strings.Contains(r.URL.RawQuery, "plain-usage=1") {
			// Plain counters, which the tests' price book can price: for a
			// connection with a key, and when a test asks (in the query,
			// which a plan request relays as sent).
			body = strings.Replace(body, `"cache_read_input_tokens":40,"cache_creation_input_tokens":6,"cache_creation":{"ephemeral_5m_input_tokens":6,"ephemeral_1h_input_tokens":0},`, "", 1)
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(p.server.Close)
	return p
}

// planConfig adds to a fixture's configuration a client_subscription
// connection at the provider's official host and the alias it serves, next
// to the fixture's own alias, turned into a Messages alias with a key.
func planConfig(c *config.Config) {
	c.Features["anthropic_messages"] = true
	c.Features[config.SubscriptionPassthroughFlag] = true
	c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
	c.Models[0].Capabilities = []string{"messages"}
	c.Providers = append(c.Providers, config.Provider{ID: "plan", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}})
	for i := range c.Keys {
		c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "claude-plan")
	}
	// The alias is named as the provider names the model, which is how the
	// client's body reaches the provider byte for byte.
	c.Models = append(c.Models, config.Model{ID: "claude-plan", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "plan", Model: "claude-plan"}}})
}

// planFixture is a gateway with planConfig whose provider calls, whatever
// host they name, arrive at the fake provider; logs holds every log line at
// debug level.
func planFixture(t *testing.T) (*Server, *planUpstream, *lockedBuffer) {
	t.Helper()
	upstream := newPlanUpstream(t)
	s := fixture(t, upstream.server.URL+"/v1")
	pinToFake(s, upstream)
	planConfig(s.config.Load())
	if err := s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	s.log = newDebugLogger(logs)
	return s, upstream, logs
}

// newDebugLogger logs every level as JSON into w.
func newDebugLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// planRequest is a request as Claude Code signed in with a plan sends it
// through a gateway: its own credential in Authorization, the gateway key in
// X-Gateway-Key (set through ANTHROPIC_CUSTOM_HEADERS).
func planRequest(path, body, gatewayKey, planToken string) *http.Request {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", claudeCodeUA)
	r.Header.Set("anthropic-version", "2023-06-01")
	r.Header.Set("anthropic-beta", planBeta)
	if gatewayKey != "" {
		r.Header.Set(config.GatewayKeyHeader, gatewayKey)
	}
	if planToken != "" {
		r.Header.Set("Authorization", "Bearer "+planToken)
	}
	return r
}

func serve(s *Server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func problemCode(w *httptest.ResponseRecorder) string {
	var body struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	for _, code := range []string{body.Code, body.Error.Code, body.Error.Type} {
		if code != "" {
			return code
		}
	}
	return w.Body.String()
}

// clientHeaders are headers Claude Code 2.1.332 sends besides its
// credential, anthropic-beta and anthropic-version.
var clientHeaders = map[string]string{
	"X-App":                                     "cli",
	"X-Stainless-Lang":                          "js",
	"X-Stainless-Runtime-Version":               "v24.3.0",
	"X-Stainless-Retry-Count":                   "0",
	"X-Stainless-Timeout":                       "600",
	"X-Claude-Code-Session-Id":                  "sess-made-up-0001",
	"Anthropic-Dangerous-Direct-Browser-Access": "true",
	"Accept": "application/json",
}

// frontProxyHeaders are what a proxy in front of the gateway, or anything
// else between the client and the gateway, may add about the person: none
// of it reaches the provider.
var frontProxyHeaders = map[string]string{
	"X-Amzn-Oidc-Accesstoken":       "ALB-ACCESS-made-up",
	"X-Amzn-Oidc-Data":              "ALB-DATA-made-up",
	"X-Auth-Request-Access-Token":   "OAUTH2PROXY-made-up",
	"X-Auth-Request-Email":          "person@example.com",
	"X-Goog-Iap-Jwt-Assertion":      "IAP-made-up",
	"X-Ms-Token-Aad-Access-Token":   "EASYAUTH-made-up",
	"X-Ms-Client-Principal":         "EASYAUTH-PRINCIPAL-made-up",
	"True-Client-Ip":                "203.0.113.9",
	"X-Client-Ip":                   "203.0.113.10",
	"Forwarded":                     "for=203.0.113.11",
	"X-Forwarded-For":               "203.0.113.9",
	"X-Real-Ip":                     "203.0.113.12",
	"Cf-Connecting-Ip":              "203.0.113.13",
	"Proxy-Authorization":           "Basic PROXYAUTH-made-up",
	"X-A-Header-Of-A-Later-Release": "stays",
}

// The provider receives the official client's request whole: its
// credential, every header it sent but the ones that stay at the gateway,
// the whole anthropic-beta list in its order with a value nobody knows, its
// query string and its body, byte for byte. The gateway adds its tracing
// headers and nothing of its key.
func TestSubscriptionPassthroughRelaysTheClientRequestWhole(t *testing.T) {
	s, upstream, _ := planFixture(t)
	beta := "zz-unknown-2027-01-01,oauth-2025-04-20,  claude-code-20250219,interleaved-thinking-2025-05-14"
	// Key order, spacing and number spelling a re-encoding would change.
	body := "{ \"model\":\"claude-plan\",\n  \"max_tokens\": 5,\"temperature\":1.0,\"metadata\":{\"user_id\":\"u\"},\n\"messages\":[{\"role\":\"user\",\"content\":\"z\\u00e9\"}] }"
	stream := strings.Replace(body, `"max_tokens": 5,`, `"max_tokens": 5,"stream":true,`, 1)
	for name, tc := range map[string]struct{ path, body string }{
		"json":         {"/v1/messages?beta=true", body},
		"stream":       {"/v1/messages?beta=true&x=%20y", stream},
		"count_tokens": {"/v1/messages/count_tokens?beta=true", body},
	} {
		if name == "stream" {
			upstream.answer(200, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-plan\",\"content\":[],\"usage\":{\"input_tokens\":11,\"output_tokens\":1}}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", nil)
		}
		r := planRequest(tc.path, tc.body, testToken, planTokenAlex)
		r.Header.Set("anthropic-beta", beta)
		r.Header.Set("anthropic-version", "2023-06-01")
		for k, v := range clientHeaders {
			r.Header.Set(k, v)
		}
		// What must stay at the gateway.
		for k, v := range frontProxyHeaders {
			r.Header.Set(k, v)
		}
		r.Header.Set("Cookie", "session=made-up-cookie")
		r.Header.Set("X-Gateway-Session-Id", "gw-session")
		r.Header.Set("Accept-Encoding", "br")
		w := serve(s, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		got := upstream.last(t)
		if got.authorization != "Bearer "+planTokenAlex {
			t.Errorf("%s: the provider received Authorization %q", name, got.authorization)
		}
		if got.path != tc.path {
			t.Errorf("%s: the provider was called at %q, want %q", name, got.path, tc.path)
		}
		if sha256.Sum256(got.body) != sha256.Sum256([]byte(tc.body)) {
			t.Errorf("%s: the body changed on the way:\n%s", name, got.body)
		}
		want := map[string]string{"Anthropic-Beta": beta, "Anthropic-Version": "2023-06-01", "User-Agent": claudeCodeUA, "Content-Type": "application/json", "Authorization": "Bearer " + planTokenAlex}
		for k, v := range clientHeaders {
			want[http.CanonicalHeaderKey(k)] = v
		}
		for k, v := range want {
			if values := got.header.Values(k); len(values) != 1 || values[0] != v {
				t.Errorf("%s: %s = %q, want %q", name, k, values, v)
			}
		}
		// Besides the client's headers: what the gateway's own request
		// needs and its tracing headers, nothing else.
		own := map[string]bool{"Content-Length": true, "Accept-Encoding": true, "Traceparent": true, "X-Request-Id": true}
		for k, values := range got.header {
			if _, client := want[k]; !client && !own[k] {
				t.Errorf("%s: the provider received %s: %q", name, k, values)
			}
			if strings.Contains(strings.Join(values, " "), testToken) {
				t.Errorf("%s: the gateway key reached the provider in %s", name, k)
			}
		}
		if got.header.Get("Accept-Encoding") == "br" {
			t.Errorf("%s: the client's Accept-Encoding was relayed", name)
		}
		if strings.Contains(w.Body.String(), planTokenAlex) || strings.Contains(fmt.Sprint(w.Header()), planTokenAlex) {
			t.Errorf("%s: the answer carries the plan credential", name)
		}
	}
	// The client's name decides nothing: a release that renames itself,
	// or sends no name, is relayed the same way.
	for _, agent := range []string{"claude-code-next/9.0.0", ""} {
		r := planRequest("/v1/messages", planBody, testToken, planTokenAlex)
		r.Header.Set("User-Agent", agent)
		if w := serve(s, r); w.Code != 200 {
			t.Fatalf("User-Agent %q: %d %s", agent, w.Code, w.Body.String())
		}
	}
	// "Bearer " before the gateway key is accepted too.
	upstream.answer(200, newPlanUpstream(t).body, nil)
	if w := serve(s, planRequest("/v1/messages", planBody, "Bearer "+testToken, planTokenAlex)); w.Code != 200 {
		t.Fatalf("Bearer gateway key: %d %s", w.Code, w.Body.String())
	}
	// An alias named differently from the provider's model: the model name
	// is the one thing rewritten.
	editLiveConfig(s, func(c *config.Config) { c.Models[1].Targets[0].Model = "claude-sonnet-4-5" })
	if w := serve(s, planRequest("/v1/messages", body, testToken, planTokenAlex)); w.Code != 200 {
		t.Fatalf("renamed alias: %d %s", w.Code, w.Body.String())
	}
	var sent, original map[string]any
	if json.Unmarshal(upstream.last(t).body, &sent) != nil || json.Unmarshal([]byte(body), &original) != nil {
		t.Fatal("body")
	}
	original["model"] = "claude-sonnet-4-5"
	if !reflect.DeepEqual(sent, original) {
		t.Errorf("renamed alias sent %v", sent)
	}
}

// Every provider request of these tests named the official host and was
// delivered to the fake: the destination is the profile's, and no test can
// reach it.
func TestSubscriptionPassthroughDialsOnlyTheOfficialHost(t *testing.T) {
	upstream := newPlanUpstream(t)
	s := fixture(t, upstream.server.URL+"/v1")
	transport := pinToFake(s, upstream)
	planConfig(s.config.Load())
	if err := s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/messages?beta=true", "/v1/messages/count_tokens"} {
		if w := serve(s, planRequest(path, planBody, testToken, planTokenAlex)); w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if hosts := transport.hosts(); len(hosts) != 2 || hosts[0] != "https://api.anthropic.com" || hosts[1] != "https://api.anthropic.com" {
		t.Fatalf("provider requests named %v", hosts)
	}
	// A redirect from the provider is not followed: the credential goes to
	// no second place.
	upstream.answer(307, "", map[string]string{"Location": "https://elsewhere.example.net/v1/messages"})
	before := upstream.count()
	w := serve(s, planRequest("/v1/messages", planBody, testToken, planTokenAlex))
	if upstream.count() != before+1 || len(transport.hosts()) != 3 || w.Code < 400 {
		t.Fatalf("redirect: %d, %d provider requests, hosts %v", w.Code, upstream.count()-before, transport.hosts())
	}
}

// Two people, two credentials: each request reaches the provider with the
// credential of the client that sent it, also when they run at once.
func TestSubscriptionPassthroughNeverMixesCredentials(t *testing.T) {
	s, upstream, _ := planFixture(t)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		token := planTokenAlex
		if i%2 == 1 {
			token = planTokenSam
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := serve(s, planRequest("/v1/messages", planBody, testToken, token)); w.Code != 200 {
				t.Errorf("%d %s", w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	seen := map[string]int{}
	for _, got := range upstream.seen {
		seen[got.authorization]++
	}
	if seen["Bearer "+planTokenAlex] != 20 || seen["Bearer "+planTokenSam] != 20 || len(seen) != 2 {
		t.Fatalf("credentials at the provider: %v", seen)
	}
}

// With every cache feature on, two people sending the same prompt each get
// an answer made with their own credential: two provider requests, and the
// second person never receives the first one's answer.
func TestSubscriptionPassthroughIsNeverCached(t *testing.T) {
	s, upstream, _ := planFixture(t)
	editLiveConfig(s, func(c *config.Config) {
		for _, flag := range []string{"exact_cache", "semantic_cache", "exact_chat_cache"} {
			c.Features[flag] = true
		}
	})
	answers := map[string]string{}
	for i, token := range []string{planTokenAlex, planTokenSam, planTokenAlex} {
		upstream.answer(200, strings.Replace(newPlanUpstream(t).body, `"text":"ok"`, fmt.Sprintf(`"text":"answer %d"`, i), 1), nil)
		w := serve(s, planRequest("/v1/messages", planBody, testToken, token))
		if w.Code != 200 || !strings.Contains(w.Body.String(), fmt.Sprintf("answer %d", i)) {
			t.Fatalf("request %d: %d %s", i, w.Code, w.Body.String())
		}
		if cache := w.Header().Get("X-Gateway-Cache"); cache != "" && cache != "bypass" {
			t.Errorf("request %d: X-Gateway-Cache %q", i, cache)
		}
		answers[w.Body.String()] = token
	}
	if upstream.count() != 3 || len(answers) != 3 {
		t.Fatalf("%d provider requests, %d distinct answers", upstream.count(), len(answers))
	}
}

// A provider error goes back as the provider sent it, after exactly one
// provider request, and leaves the next person's request untouched: the
// client runs its own refresh and backoff, and one person's 401 or 429 is
// not the destination's health.
func TestSubscriptionPassthroughRelaysErrorsOnceAndVerbatim(t *testing.T) {
	s, upstream, _ := planFixture(t)
	editLiveConfig(s, func(c *config.Config) { c.Features["circuit_breaker"] = true })
	for _, status := range []int{401, 403, 429, 500, 529} {
		body := fmt.Sprintf(`{"type":"error","error":{"type":"some_error","message":"provider says %d"},"request_id":"req_made_up_%d"}`, status, status)
		upstream.answer(status, body, map[string]string{
			"Retry-After": "17", "Request-Id": fmt.Sprintf("req_made_up_%d", status),
			"Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Reset": "1796400000",
			"Set-Cookie": "provider=made-up-cookie", "X-Should-Retry": "true",
		})
		for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
			for i := 0; i < 8; i++ {
				before := upstream.count()
				w := serve(s, planRequest(path, planBody, testToken, planTokenAlex))
				if w.Code != status || w.Body.String() != body {
					t.Fatalf("%s %d: %d %s", path, status, w.Code, w.Body.String())
				}
				if n := upstream.count() - before; n != 1 {
					t.Fatalf("%s %d: %d provider requests", path, status, n)
				}
				for name, want := range map[string]string{"Retry-After": "17", "Request-Id": fmt.Sprintf("req_made_up_%d", status), "Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Reset": "1796400000", "X-Should-Retry": "true"} {
					if got := w.Header().Get(name); got != want {
						t.Errorf("%s %d: %s = %q, want %q", path, status, name, got, want)
					}
				}
				if w.Header().Get("Set-Cookie") != "" {
					t.Errorf("%s %d: the provider's cookie reached the client", path, status)
				}
			}
		}
	}
	// Eighty failures later the next person is still served: no circuit
	// opened on them.
	upstream.answer(200, newPlanUpstream(t).body, nil)
	if w := serve(s, planRequest("/v1/messages", planBody, testToken, planTokenSam)); w.Code != 200 {
		t.Fatalf("after another person's errors: %d %s", w.Code, w.Body.String())
	}
}

// What is refused, and that a refused request sends nothing.
func TestSubscriptionPassthroughRefusals(t *testing.T) {
	s, upstream, _ := planFixture(t)
	cases := []struct {
		name   string
		edit   func(*http.Request)
		status int
		code   string
	}{
		{"no gateway key: the plan credential is not a gateway key", func(r *http.Request) { r.Header.Del(config.GatewayKeyHeader) }, 401, ""},
		{"an unknown gateway key", func(r *http.Request) { r.Header.Set(config.GatewayKeyHeader, "gw_not_a_key_of_this_gateway_0000") }, 401, ""},
		{"the gateway key alone, no plan credential", func(r *http.Request) {
			r.Header.Del(config.GatewayKeyHeader)
			r.Header.Set("Authorization", "Bearer "+testToken)
		}, 401, "subscription_credential_required"},
		{"the gateway key in X-Gateway-Key and no plan credential", func(r *http.Request) { r.Header.Del("Authorization") }, 401, "subscription_credential_required"},
		{"a credential that is not a bearer", func(r *http.Request) { r.Header.Set("Authorization", "Basic "+planTokenAlex) }, 401, "subscription_credential_required"},
		{"a credential with a control character", func(r *http.Request) { r.Header["Authorization"] = []string{"Bearer abc\tdef"} }, 401, "subscription_credential_required"},
		{"the person's API key in x-api-key", func(r *http.Request) {
			r.Header.Del("Authorization")
			r.Header.Set("X-Api-Key", "sk-ant-api03-made-up-personal-key")
		}, 401, "subscription_credential_required"},
		{"an API key of the person, not a plan", func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer sk-ant-api03-made-up-personal-key")
			r.Header.Set("anthropic-beta", "claude-code-20250219,interleaved-thinking-2025-05-14")
		}, 403, "subscription_sign_in_required"},
	}
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		for _, tc := range cases {
			before := upstream.count()
			r := planRequest(path, planBody, testToken, planTokenAlex)
			tc.edit(r)
			w := serve(s, r)
			if w.Code != tc.status || tc.code != "" && problemCode(w) != tc.code {
				t.Errorf("%s, %s: %d %s, want %d %s", path, tc.name, w.Code, w.Body.String(), tc.status, tc.code)
			}
			if upstream.count() != before {
				t.Errorf("%s, %s: a refused request reached the provider", path, tc.name)
			}
			if strings.Contains(w.Body.String(), planTokenAlex) || strings.Contains(w.Body.String(), "made-up-personal-key") {
				t.Errorf("%s, %s: the refusal quotes a credential", path, tc.name)
			}
		}
	}
	// The flag off: X-Gateway-Key means nothing, the alias is not served.
	editLiveConfig(s, func(c *config.Config) { c.Features[config.SubscriptionPassthroughFlag] = false })
	before := upstream.count()
	if w := serve(s, planRequest("/v1/messages", planBody, testToken, planTokenAlex)); w.Code != 401 {
		t.Errorf("flag off, plan credential as bearer: %d %s", w.Code, w.Body.String())
	}
	r := planRequest("/v1/messages", planBody, "", "")
	r.Header.Set("Authorization", "Bearer "+testToken)
	if w := serve(s, r); w.Code != 404 || problemCode(w) != "feature_disabled" {
		t.Errorf("flag off, gateway key: %d %s", w.Code, w.Body.String())
	}
	if upstream.count() != before {
		t.Error("with the flag off a request reached the provider")
	}
}

// The reverse rule: a client's own provider credential next to the gateway
// key, on an alias the gateway's connection pays for, is refused. It is
// never served with the connection's key and the credential dropped.
// Without X-Gateway-Key nothing changed for anyone.
func TestSubscriptionCredentialOnAKeyedAliasIsRefused(t *testing.T) {
	s, upstream, _ := planFixture(t)
	body := strings.Replace(planBody, "claude-plan", "public", 1)
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		for name, edit := range map[string]func(*http.Request){
			"a plan credential":    func(*http.Request) {},
			"an API key as bearer": func(r *http.Request) { r.Header.Set("Authorization", "Bearer sk-ant-api03-made-up-personal-key") },
			"an API key in x-api-key": func(r *http.Request) {
				r.Header.Del("Authorization")
				r.Header.Set("X-Api-Key", "sk-ant-api03-made-up-personal-key")
			},
		} {
			r := planRequest(path, body, testToken, planTokenAlex)
			edit(r)
			if w := serve(s, r); w.Code != 422 || problemCode(w) != "subscription_credential_unexpected" {
				t.Errorf("%s, %s: %d %s", path, name, w.Code, w.Body.String())
			}
		}
		if upstream.count() != 0 {
			t.Fatalf("%s: the connection's key was spent on a request that carried a person's credential", path)
		}
		// The gateway key alone, in X-Gateway-Key, x-api-key or Authorization.
		for name, set := range map[string]func(*http.Request){
			"X-Gateway-Key": func(r *http.Request) { r.Header.Set(config.GatewayKeyHeader, testToken) },
			"x-api-key":     func(r *http.Request) { r.Header.Set("X-Api-Key", testToken) },
			"Authorization": func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testToken) },
		} {
			r := planRequest(path, body, "", "")
			set(r)
			before := upstream.count()
			if w := serve(s, r); w.Code != 200 {
				t.Fatalf("%s, gateway key in %s: %d %s", path, name, w.Code, w.Body.String())
			}
			got := upstream.last(t)
			if upstream.count() != before+1 || got.header.Get("X-Api-Key") != "upstream-secret" || got.authorization != "" || got.header.Get("User-Agent") == claudeCodeUA {
				t.Fatalf("%s, gateway key in %s: x-api-key %q, Authorization %q, User-Agent %q", path, name, got.header.Get("X-Api-Key"), got.authorization, got.header.Get("User-Agent"))
			}
		}
		upstream.mu.Lock()
		upstream.seen = nil
		upstream.mu.Unlock()
	}
}

// The credential appears in no log line, at debug level, on success, on a
// provider error that echoes it, and on a refusal; a cookie neither.
func TestSubscriptionPassthroughCredentialIsNeverLogged(t *testing.T) {
	s, upstream, logs := planFixture(t)
	r := planRequest("/v1/messages", planBody, testToken, planTokenAlex)
	r.Header.Set("Cookie", "session=COOKIE-made-up-0001")
	if w := serve(s, r); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// A provider that quotes the credential in its error.
	upstream.answer(401, `{"type":"error","error":{"type":"authentication_error","message":"invalid bearer token `+planTokenAlex+`"}}`, nil)
	w := serve(s, planRequest("/v1/messages", planBody, testToken, planTokenAlex))
	if w.Code != 401 {
		t.Fatalf("provider 401: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), planTokenAlex) {
		t.Errorf("the relayed provider error quotes the credential: %s", w.Body.String())
	}
	r = planRequest("/v1/messages", planBody, testToken, planTokenAlex)
	r.Header.Set("anthropic-beta", "claude-code-20250219")
	serve(s, r)
	text := logs.text()
	if text == "" {
		t.Fatal("no log line was captured: the check would prove nothing")
	}
	for _, secret := range []string{planTokenAlex, "ALEX-made-up", "Bearer sk-ant", "COOKIE-made-up", testToken} {
		if strings.Contains(text, secret) {
			t.Errorf("a log line carries %q", secret)
		}
	}
	// The context value prints as the one mask whatever the verb.
	credential := subscriptionCredential{value: "Bearer " + planTokenAlex, headers: http.Header{"Authorization": {"Bearer " + planTokenAlex}}}
	encoded, _ := json.Marshal(map[string]any{"c": credential, "p": &credential})
	for _, shown := range []string{fmt.Sprint(credential), fmt.Sprintf("%v %+v %#v %s", credential, credential, &credential, credential), string(encoded), slog.AnyValue(credential).Resolve().String()} {
		if strings.Contains(shown, "sk-ant") || !strings.Contains(shown, redactedCredential) {
			t.Errorf("the credential prints as %q", shown)
		}
	}
}

// The gateway never calls a subscription alias by itself, and the last
// check before the send refuses any host but the profile's.
func TestSubscriptionCredentialIsSetOnlyForItsRequestAndHost(t *testing.T) {
	s, upstream, _ := planFixture(t)
	c := s.config.Load()
	provider := &c.Providers[1]
	profile, ok := provider.SubscriptionProfile()
	if !ok {
		t.Fatal("no profile")
	}
	granted := subscriptionCredential{profile: profile, value: "Bearer " + planTokenAlex, valid: true, marked: true, headers: http.Header{"User-Agent": {claudeCodeUA}}, query: "beta=true"}
	request := func(rawURL string) *http.Request {
		req, _ := http.NewRequest("POST", rawURL, nil)
		req.Header.Set("X-Api-Key", "left-over")
		return req
	}
	ctx := context.WithValue(context.Background(), subscriptionGrantKey{}, granted)
	req := request("https://api.anthropic.com/v1/messages")
	if err := setSubscriptionCredential(ctx, req, provider); err != nil || req.Header.Get("Authorization") != "Bearer "+planTokenAlex || req.Header.Get("X-Api-Key") != "" || req.URL.RawQuery != "beta=true" || req.Header.Get("User-Agent") != claudeCodeUA {
		t.Fatalf("granted: %v %v %s", err, req.Header, req.URL)
	}
	invalid := granted
	invalid.valid = false
	for name, tc := range map[string]struct {
		ctx context.Context
		url string
	}{
		"no grant":             {context.Background(), "https://api.anthropic.com/v1/messages"},
		"an offer is no grant": {context.WithValue(context.Background(), subscriptionOfferKey{}, granted), "https://api.anthropic.com/v1/messages"},
		"a malformed value":    {context.WithValue(context.Background(), subscriptionGrantKey{}, invalid), "https://api.anthropic.com/v1/messages"},
		"another host":         {ctx, "https://api.anthropic.com.example.net/v1/messages"},
		"plain http":           {ctx, "http://api.anthropic.com/v1/messages"},
		"another port":         {ctx, "https://api.anthropic.com:8443/v1/messages"},
		"a gateway's own call": {context.WithValue(ctx, internalCallerKey{}, &c.Keys[0]), "https://api.anthropic.com/v1/messages"},
	} {
		req := request(tc.url)
		if err := setSubscriptionCredential(tc.ctx, req, provider); err == nil || req.Header.Get("Authorization") != "" {
			t.Errorf("%s: err %v, Authorization %q", name, err, req.Header.Get("Authorization"))
		}
	}
	// A call the gateway makes by itself (an evaluation run, a helper, a
	// replay of a stored request) is refused at admission, before anything
	// is sent: there is no person's credential to make it with.
	before := upstream.count()
	r := planRequest("/v1/messages", planBody, testToken, planTokenAlex)
	r = r.WithContext(context.WithValue(r.Context(), internalCallerKey{}, &c.Keys[0]))
	if w := serve(s, r); w.Code != 422 || problemCode(w) != "subscription_client_required" || upstream.count() != before {
		t.Fatalf("internal caller: %d %s", w.Code, w.Body.String())
	}
}

// The provider's plan usage headers reach the client like every header and
// one log line for the operator; nothing appears when it sends none.
func TestSubscriptionPassthroughLogsPlanUsage(t *testing.T) {
	s, upstream, logs := planFixture(t)
	upstream.answer(200, newPlanUpstream(t).body, map[string]string{
		"Anthropic-Ratelimit-Unified-5h-Utilization": "0.42", "Anthropic-Ratelimit-Unified-Reset": "1796400000", "Anthropic-Ratelimit-Unified-Status": "allowed",
		"Anthropic-Ratelimit-Unified-Note": "not a value; not logged", "Request-Id": "req_made_up_1",
	})
	w := serve(s, planRequest("/v1/messages?beta=true", planBody, testToken, planTokenAlex))
	if w.Code != 200 || w.Header().Get("Anthropic-Ratelimit-Unified-5h-Utilization") != "0.42" || w.Header().Get("Request-Id") != "req_made_up_1" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	text := logs.text()
	if strings.Count(text, `"subscription_plan_usage"`) != 1 || !strings.Contains(text, `"anthropic_ratelimit_unified_5h_utilization":"0.42"`) || !strings.Contains(text, `"anthropic_ratelimit_unified_status":"allowed"`) || !strings.Contains(text, `"client":"claude_code"`) || strings.Contains(text, "not logged") {
		t.Errorf("plan usage log: %s", text)
	}
	upstream.answer(200, newPlanUpstream(t).body, nil)
	w = serve(s, planRequest("/v1/messages", planBody, testToken, planTokenAlex))
	if w.Code != 200 || strings.Count(logs.text(), `"subscription_plan_usage"`) != 1 {
		t.Fatalf("second answer: %d, log %s", w.Code, logs.text())
	}
	for name := range w.Header() {
		if strings.HasPrefix(strings.ToLower(name), "anthropic-ratelimit") {
			t.Errorf("%s without a provider value", name)
		}
	}
	// A keyed alias relays none of the provider's own headers.
	upstream.answer(200, newPlanUpstream(t).body, map[string]string{"Anthropic-Ratelimit-Unified-Status": "allowed", "Request-Id": "req_made_up_2"})
	r := planRequest("/v1/messages", strings.Replace(planBody, "claude-plan", "public", 1), "", "")
	r.Header.Set("Authorization", "Bearer "+testToken)
	w = serve(s, r)
	if w.Code != 200 || w.Header().Get("Anthropic-Ratelimit-Unified-Status") != "" || w.Header().Get("Request-Id") != "" {
		t.Fatalf("keyed alias: %d %v", w.Code, w.Header())
	}
}

// What the client calls besides inference: the probe is answered here, the
// undocumented account path is refused with its reason, and neither sends
// anything or needs the flag to stay harmless.
func TestSubscriptionPassthroughStartupPaths(t *testing.T) {
	s, upstream, _ := planFixture(t)
	call := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("User-Agent", claudeCodeUA)
		r.Header.Set("Authorization", "Bearer "+planTokenAlex)
		r.Header.Set(config.GatewayKeyHeader, testToken)
		return serve(s, r)
	}
	if w := call("HEAD", "/api/hello"); w.Code != 200 || w.Body.Len() != 0 {
		t.Errorf("probe: %d %q", w.Code, w.Body.String())
	}
	w := call("GET", "/api/claude_cli/bootstrap?entrypoint=cli&model=claude-plan")
	if w.Code != 404 || problemCode(w) != "subscription_path_not_forwarded" || !strings.Contains(w.Body.String(), "managed settings") || strings.Contains(w.Body.String(), planTokenAlex) {
		t.Errorf("bootstrap: %d %s", w.Code, w.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) { c.Features[config.SubscriptionPassthroughFlag] = false })
	if w := call("HEAD", "/api/hello"); w.Code != 404 {
		t.Errorf("probe with the flag off: %d", w.Code)
	}
	if w := call("GET", "/api/claude_cli/bootstrap"); w.Code != 404 || strings.Contains(w.Body.String(), "subscription") {
		t.Errorf("bootstrap with the flag off: %d %s", w.Code, w.Body.String())
	}
	if upstream.count() != 0 {
		t.Error("a startup path reached the provider")
	}
}

// The method-override headers stay at the gateway on a subscription
// request too: the provider receives the client's method and none of them.
func TestSubscriptionPassthroughNeverForwardsMethodOverrideHeaders(t *testing.T) {
	s, upstream, _ := planFixture(t)
	for _, path := range []string{"/v1/messages?beta=true", "/v1/messages/count_tokens"} {
		r := planRequest(path, planBody, testToken, planTokenAlex)
		for _, name := range methodOverrideHeaders {
			r.Header.Set(name, "DELETE")
		}
		if w := serve(s, r); w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		got := upstream.last(t)
		for _, name := range methodOverrideHeaders {
			if values := got.header.Values(name); len(values) > 0 {
				t.Errorf("%s: the provider received %s: %q", path, name, values)
			}
		}
	}
}
