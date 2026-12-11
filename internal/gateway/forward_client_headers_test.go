package gateway

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Review follow-ups: shared catalog listings never carry one client's
// forwarded headers, answer cache keys include them only when present, the
// total forwarded size is bounded, and the realtime handshake drops every
// credential, cookie, gateway and AWS signing header.
func TestForwardClientHeadersBoundaries(t *testing.T) {
	c := &config.Config{Providers: []config.Provider{{ID: "p", ForwardClientHeaders: []string{"X-A", "X-B", "X-C"}}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.Header.Set("X-A", strings.Repeat("a", 5000))
	r.Header.Set("X-B", strings.Repeat("b", 5000))
	r.Header.Set("X-C", "small")
	r = withForwardedClientHeaders(r, c)
	picked, _ := r.Context().Value(clientHeadersKey{}).(http.Header)
	if picked.Get("X-A") == "" || picked.Get("X-B") != "" || picked.Get("X-C") != "small" {
		t.Fatalf("total bound not applied: %v", len(picked))
	}
	stripped := withoutClientHeaders(r.Context())
	if h, _ := stripped.Value(clientHeadersKey{}).(http.Header); h != nil {
		t.Fatal("discovery context keeps client headers")
	}
	req, _ := http.NewRequestWithContext(stripped, "GET", "https://provider.example/v1/models", nil)
	forwardClientHeaders(req.Context(), req, &c.Providers[0])
	if req.Header.Get("X-C") != "" {
		t.Fatal("a stripped context forwarded a client header")
	}
	if withoutClientHeaders(context.Background()) != context.Background() {
		t.Fatal("a context without client headers was wrapped")
	}
	plain := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if forwardedCacheKey(plain) != nil {
		t.Fatal("a request without forwarded headers changed its cache key")
	}
	other := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	other.Header.Set("X-A", strings.Repeat("a", 5000))
	other.Header.Set("X-C", "different")
	other = withForwardedClientHeaders(other, c)
	if key := forwardedCacheKey(r); key == nil || bytes.Equal(key, forwardedCacheKey(other)) {
		t.Fatal("different forwarded values share a cache key")
	}
	if !strings.HasPrefix(withForwardedClientHeaders(httptest.NewRequest("POST", "/v1beta/models/x:generateContent", nil), c).URL.Path, "/v1beta/") {
		t.Fatal("native Gemini path")
	}
	h := http.Header{}
	for _, name := range []string{"Authorization", "X-Goog-Api-Key", "Ocp-Apim-Subscription-Key", "X-Key", "Cookie", "X-Gateway-End-User", "X-Amz-Date", "Proxy-Anything", "X-Tenant-Key", "OpenAI-Beta", "Sec-WebSocket-Key"} {
		h.Set(name, "v")
	}
	stripRealtimeClientHeaders(h, &config.Provider{Auth: &config.ProviderAuth{Type: "header", Header: "x-tenant-key"}})
	if len(h) != 2 || h.Get("OpenAI-Beta") == "" || h.Get("Sec-WebSocket-Key") == "" {
		t.Fatalf("realtime handshake headers %v", h)
	}
}

// Each provider receives exactly the client headers its
// forward_client_headers names, on every attempt (fallbacks included), and
// never anything else the client sent, its credential or cookies included.
func TestForwardClientHeadersPerProvider(t *testing.T) {
	type seen struct{ header http.Header }
	var first, second []seen
	answer := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first = append(first, seen{r.Header.Clone()})
		w.WriteHeader(429)
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		second = append(second, seen{r.Header.Clone()})
		answer(w)
	}))
	defer b.Close()
	s := fixture(t, a.URL, b.URL)
	c := s.config.Load()
	c.Providers[0].ForwardClientHeaders = []string{"x-tenant-route", "OpenAI-Beta"}
	c.Providers[1].ForwardClientHeaders = []string{"openai-beta"}
	send := func(set func(http.Header)) int {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"x"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		set(r.Header)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	code := send(func(h http.Header) {
		h.Add("X-Tenant-Route", "blue")
		h.Add("X-Tenant-Route", "green")
		h.Set("OpenAI-Beta", "assistants=v2")
		h.Set("X-Not-Listed", "secret-ish")
		h.Set("Cookie", "session=abc")
	})
	if code != 200 || len(first) != 1 || len(second) != 1 {
		t.Fatalf("code %d, attempts %d/%d", code, len(first), len(second))
	}
	if got := first[0].header.Values("X-Tenant-Route"); strings.Join(got, ",") != "blue,green" {
		t.Fatalf("first provider X-Tenant-Route = %q", got)
	}
	for _, h := range []http.Header{first[0].header, second[0].header} {
		if h.Get("OpenAI-Beta") != "assistants=v2" {
			t.Fatalf("OpenAI-Beta = %q", h.Get("OpenAI-Beta"))
		}
		if h.Get("X-Not-Listed") != "" || h.Get("Cookie") != "" {
			t.Fatal("an unlisted client header reached the provider")
		}
		if h.Get("Authorization") != "Bearer upstream-secret" {
			t.Fatalf("provider credential replaced: %q", h.Get("Authorization"))
		}
	}
	if second[0].header.Get("X-Tenant-Route") != "" {
		t.Fatal("a header listed only for the first provider reached the second")
	}
	// Absent headers stay absent, and an oversized value is not relayed.
	first, second = nil, nil
	if code := send(func(h http.Header) { h.Set("X-Tenant-Route", strings.Repeat("a", maxForwardedHeaderBytes+1)) }); code != 200 {
		t.Fatalf("code %d", code)
	}
	if first[0].header.Get("X-Tenant-Route") != "" || first[0].header.Get("OpenAI-Beta") != "" {
		t.Fatal("oversized or absent header forwarded")
	}
}

// A provider without the list receives none of the client's headers: the
// default is unchanged.
func TestForwardClientHeadersOffByDefault(t *testing.T) {
	var got http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"x"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("OpenAI-Beta", "assistants=v2")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || got.Get("OpenAI-Beta") != "" {
		t.Fatalf("code %d, OpenAI-Beta %q", w.Code, got.Get("OpenAI-Beta"))
	}
}

// A credential the client sends next to its gateway key (its own provider
// key in x-api-key, api-key, x-goog-api-key and the like, a proxy
// credential, a cookie) never reaches any target: not the first, and not a
// fallback on another provider, which receives its own connection's
// credential only. It holds on the Chat route and on the Messages route,
// and with forward_client_headers set on both connections.
func TestClientCredentialsNeverReachAFallbackTarget(t *testing.T) {
	t.Setenv("TEST_FALLBACK_KEY", "fallback-"+"secret")
	clientValue := func(name string) string { return "client-" + strings.ToLower(name) + "-value" }
	credentials := []string{"X-Api-Key", "Api-Key", "X-Goog-Api-Key", "X-Key", "Ocp-Apim-Subscription-Key", "Proxy-Authorization", "X-Forwarded-Authorization", "X-Amz-Security-Token", "Cookie"}
	type attempt struct {
		target string
		header http.Header
	}
	var attempts []attempt
	record := func(target string, status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			attempts = append(attempts, attempt{target, r.Header.Clone()})
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	chatOK := `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	messagesOK := `{"id":"msg_1","type":"message","role":"assistant","model":"upstream-model","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	for _, route := range []struct{ name, path, body, protocol, capability, ok string }{
		{"chat", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`, "openai", "", chatOK},
		{"messages", "/v1/messages", `{"model":"public","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`, "anthropic", "messages", messagesOK},
	} {
		attempts = nil
		a := httptest.NewServer(record("a", 429, `{"error":{"message":"slow down"}}`))
		b := httptest.NewServer(record("b", 200, route.ok))
		s := fixture(t, a.URL, b.URL)
		c := s.config.Load()
		c.Providers[1].APIKeyEnv = "TEST_FALLBACK_KEY"
		for i := range c.Providers {
			c.Providers[i].ForwardClientHeaders = []string{"X-Tenant-Route"}
			if route.protocol == "anthropic" {
				c.Providers[i].Protocol, c.Providers[i].APIVersion = "anthropic", "2023-06-01"
			}
		}
		if route.capability != "" {
			c.Features["anthropic_messages"] = true
			c.Models[0].Capabilities = []string{route.capability}
		}
		if err := c.Validate(); err != nil {
			t.Fatal(route.name, err)
		}
		r := httptest.NewRequest("POST", route.path, strings.NewReader(route.body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("anthropic-version", "2023-06-01")
		r.Header.Set("X-Tenant-Route", "blue")
		for _, name := range credentials {
			r.Header.Set(name, clientValue(name))
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		a.Close()
		b.Close()
		if w.Code != 200 || len(attempts) != 2 || attempts[0].target != "a" || attempts[1].target != "b" {
			t.Fatalf("%s: %d %s, attempts %v", route.name, w.Code, w.Body.String(), attempts)
		}
		for _, at := range attempts {
			for name, values := range at.header {
				joined := strings.Join(values, " ")
				for _, credential := range credentials {
					if strings.Contains(joined, clientValue(credential)) {
						t.Errorf("%s: target %s received the client's %s in %s", route.name, at.target, credential, name)
					}
				}
				if strings.Contains(joined, testToken) {
					t.Errorf("%s: target %s received the gateway key in %s", route.name, at.target, name)
				}
			}
			if at.header.Get("X-Tenant-Route") != "blue" {
				t.Errorf("%s: target %s lost the forwarded header", route.name, at.target)
			}
		}
		own := map[string]string{"a": "upstream-secret", "b": "fallback-secret"}
		for _, at := range attempts {
			got := at.header.Get("Authorization")
			if route.protocol == "anthropic" {
				got = at.header.Get("X-Api-Key")
			}
			if !strings.HasSuffix(got, own[at.target]) || (at.target == "b" && strings.Contains(got, own["a"])) {
				t.Errorf("%s: target %s credential %q", route.name, at.target, got)
			}
		}
	}
}
