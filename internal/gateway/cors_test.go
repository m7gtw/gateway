package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func corsRequest(s *Server, method, path, origin, token string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

const appOrigin = "https://app.example.com"

// Off by default: no CORS header anywhere, and a preflight is not answered.
func TestCORSIsOffByDefault(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	pre := corsRequest(s, "OPTIONS", "/v1/chat/completions", appOrigin, "", "Access-Control-Request-Method", "POST")
	if pre.Code == 204 || pre.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("preflight answered while off", pre.Code, pre.Header())
	}
	got := corsRequest(s, "POST", "/v1/chat/completions", appOrigin, testToken)
	if got.Code != 200 || got.Header().Get("Access-Control-Allow-Origin") != "" || got.Header().Get("Vary") != "" {
		t.Fatal("CORS headers while off", got.Code, got.Header())
	}
}

// A preflight from a listed origin is answered before authentication and
// never reaches the provider; the answer of an allowed origin carries the
// CORS headers; an origin, method or header that is not allowed is refused.
func TestCORSPreflightAndAnswersOnTheInferenceAPI(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	c := s.config.Load()
	c.Features["gemini_generate_content"] = true
	c.Server.CORS = config.CORS{AllowedOrigins: []string{appOrigin, "http://localhost:5173"}, MaxAge: "2m"}
	if err := c.Server.CORS.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/embeddings", "/v1beta/models/public:generateContent"} {
		pre := corsRequest(s, "OPTIONS", path, appOrigin, "", "Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", "authorization, content-type,X-Gateway-End-User")
		h := pre.Header()
		if pre.Code != 204 || h.Get("Access-Control-Allow-Origin") != appOrigin || h.Get("Access-Control-Allow-Methods") != "GET, POST, DELETE" || h.Get("Access-Control-Max-Age") != "120" || !strings.Contains(h.Get("Access-Control-Allow-Headers"), "X-Gateway-End-User") || h.Get("Access-Control-Allow-Credentials") != "" || !strings.Contains(strings.Join(h.Values("Vary"), ","), "Origin") {
			t.Fatalf("%s preflight: %d %v", path, pre.Code, h)
		}
	}
	if rec.n != 0 {
		t.Fatal("a preflight reached the provider")
	}
	// What the official OpenAI and Anthropic browser SDKs send.
	sdk := "authorization, content-type, x-stainless-arch, x-stainless-lang, x-stainless-os, x-stainless-package-version, x-stainless-retry-count, x-stainless-runtime, x-stainless-runtime-version, x-stainless-timeout, anthropic-version, anthropic-dangerous-direct-browser-access, x-api-key"
	pre := corsRequest(s, "OPTIONS", "/v1/messages", appOrigin, "", "Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", sdk)
	if pre.Code != 204 || pre.Header().Get("Access-Control-Allow-Headers") != sdk {
		t.Fatalf("SDK preflight: %d %v", pre.Code, pre.Header())
	}
	for name, headers := range map[string][]string{
		"origin":  {"Origin", "https://evil.example.com", "Access-Control-Request-Method", "POST"},
		"method":  {"Origin", appOrigin, "Access-Control-Request-Method", "PUT"},
		"header":  {"Origin", appOrigin, "Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", "authorization, x-secret-header"},
		"null":    {"Origin", "null", "Access-Control-Request-Method", "POST"},
		"subpath": {"Origin", appOrigin + ".evil.example", "Access-Control-Request-Method", "POST"},
	} {
		pre := corsRequest(s, "OPTIONS", "/v1/chat/completions", "", "", headers...)
		if pre.Code != 403 || pre.Header().Get("Access-Control-Allow-Origin") != "" || !strings.Contains(pre.Body.String(), "cors_preflight_refused") {
			t.Fatalf("refused %s: %d %v", name, pre.Code, pre.Header())
		}
	}
	// The answer to an allowed origin; the key is still required.
	got := corsRequest(s, "POST", "/v1/chat/completions", appOrigin, testToken)
	h := got.Header()
	if got.Code != 200 || h.Get("Access-Control-Allow-Origin") != appOrigin || !strings.Contains(h.Get("Access-Control-Expose-Headers"), "X-Request-Id") || !strings.Contains(h.Get("Access-Control-Expose-Headers"), "X-Ratelimit-Remaining-Tokens") || !strings.Contains(h.Get("Access-Control-Expose-Headers"), "X-Gateway-Quota-Remaining-USD-Lifetime") {
		t.Fatalf("allowed answer: %d %v", got.Code, h)
	}
	if !strings.Contains(h.Get("Access-Control-Expose-Headers"), "X-Gateway-Cost-State") {
		t.Fatal("browser clients cannot distinguish estimated costs")
	}
	if got := corsRequest(s, "POST", "/v1/chat/completions", appOrigin, ""); got.Code != 401 || got.Header().Get("Access-Control-Allow-Origin") != appOrigin {
		t.Fatal("CORS must not replace the key, and the refusal must be readable", got.Code)
	}
	// Another origin is served without CORS headers: its page cannot read it.
	if got := corsRequest(s, "POST", "/v1/chat/completions", "https://evil.example.com", testToken); got.Code != 200 || got.Header().Get("Access-Control-Allow-Origin") != "" || got.Header().Get("Access-Control-Expose-Headers") != "" {
		t.Fatal("unlisted origin got CORS headers", got.Header())
	}
	// Never on the console, the admin API, health or metrics.
	for _, path := range []string{"/api/v1/admin/config", "/api/admin/session", "/ui/", "/health/ready", "/metrics", "/docs/"} {
		for _, method := range []string{"GET", "OPTIONS"} {
			got := corsRequest(s, method, path, appOrigin, "", "Access-Control-Request-Method", "GET")
			if got.Header().Get("Access-Control-Allow-Origin") != "" || got.Code == 204 {
				t.Fatalf("CORS on %s %s: %d %v", method, path, got.Code, got.Header())
			}
		}
	}
	// Credentials, for listed origins only.
	c.Server.CORS.AllowCredentials = true
	if got := corsRequest(s, "POST", "/v1/chat/completions", appOrigin, testToken); got.Header().Get("Access-Control-Allow-Credentials") != "true" || got.Header().Get("Access-Control-Allow-Origin") != appOrigin {
		t.Fatal("credentials", got.Header())
	}
	// Any origin, without credentials and without Vary.
	c.Server.CORS = config.CORS{AllowedOrigins: []string{"*"}}
	pre = corsRequest(s, "OPTIONS", "/v1/chat/completions", "https://other.example.org", "", "Access-Control-Request-Method", "POST")
	if pre.Code != 204 || pre.Header().Get("Access-Control-Allow-Origin") != "*" || pre.Header().Get("Access-Control-Allow-Credentials") != "" || pre.Header().Get("Access-Control-Max-Age") != "600" {
		t.Fatal("wildcard preflight", pre.Code, pre.Header())
	}
	got = corsRequest(s, "POST", "/v1/chat/completions", "https://other.example.org", testToken)
	if got.Header().Get("Access-Control-Allow-Origin") != "*" || strings.Contains(strings.Join(got.Header().Values("Vary"), ","), "Origin") {
		t.Fatal("wildcard answer", got.Header())
	}
}

func TestCORSValidation(t *testing.T) {
	for _, tc := range []struct {
		cors config.CORS
		ok   bool
	}{
		{config.CORS{}, true},
		{config.CORS{AllowedOrigins: []string{"https://app.example.com", "http://localhost:5173", "https://a.example.com:8443"}, AllowCredentials: true, MaxAge: "1h"}, true},
		{config.CORS{AllowedOrigins: []string{"*"}}, true},
		{config.CORS{AllowedOrigins: []string{"*"}, AllowCredentials: true}, false},
		{config.CORS{AllowedOrigins: []string{"*", "https://app.example.com"}}, false},
		{config.CORS{AllowedOrigins: []string{"https://app.example.com/path"}}, false},
		{config.CORS{AllowedOrigins: []string{"https://app.example.com/"}}, false},
		{config.CORS{AllowedOrigins: []string{"https://*.example.com"}}, false},
		{config.CORS{AllowedOrigins: []string{"app.example.com"}}, false},
		{config.CORS{AllowedOrigins: []string{"ftp://app.example.com"}}, false},
		{config.CORS{AllowedOrigins: []string{"https://user@app.example.com"}}, false},
		{config.CORS{AllowedOrigins: []string{"null"}}, false},
		{config.CORS{AllowedHeaders: []string{"Authorization", "X-Custom_1"}}, true},
		{config.CORS{AllowedHeaders: []string{"bad header"}}, false},
		{config.CORS{AllowedHeaders: []string{"X-Custom-*"}}, true},
		{config.CORS{AllowedHeaders: []string{"*"}}, false},
		{config.CORS{AllowedHeaders: []string{"X*"}}, false},
		{config.CORS{MaxAge: "25h"}, false},
		{config.CORS{MaxAge: "-1s"}, false},
		{config.CORS{MaxAge: "soon"}, false},
	} {
		if err := tc.cors.Validate(); (err == nil) != tc.ok {
			t.Fatalf("%+v: %v", tc.cors, err)
		}
	}
	if !(config.CORS{AllowedHeaders: []string{"X-Custom-*"}}).AllowsHeader("x-custom-a") || (config.CORS{AllowedHeaders: []string{"X-Custom-*"}}).AllowsHeader("x-custom-") || (config.CORS{AllowedHeaders: []string{"X-Custom-*"}}).AllowsHeader("x-customer") {
		t.Fatal("prefix entries")
	}
	if (config.CORS{AllowedHeaders: []string{"X-One"}}).AllowsHeader("authorization") {
		t.Fatal("allowed_headers replaces the defaults")
	}
	if !(config.CORS{}).AllowsHeader("x-gateway-tags") || (config.CORS{}).MaxAgeDuration().Seconds() != 600 {
		t.Fatal("defaults")
	}
}
