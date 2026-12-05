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
