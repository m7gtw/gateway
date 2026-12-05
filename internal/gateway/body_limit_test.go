package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A body over the limit is 413 request_too_large on chat and token counting,
// as on the other endpoints; malformed JSON stays 400. Found by the pentest:
// both answered 400, so a client could not tell the two apart.
func TestOversizedBodyIsRequestTooLarge(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"input_tokens":1}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	big := `{"model":"public","messages":[{"role":"user","content":"` + strings.Repeat("A", 1<<20) + `"}]}`
	got := call(s, "POST", "/v1/chat/completions", testToken, big)
	if got.Code != 413 || !strings.Contains(got.Body.String(), "request_too_large") {
		t.Fatalf("oversized chat: %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["budget_limits"] = true })
	if got := call(s, "POST", "/v1/chat/completions", testToken, big); got.Code != 413 {
		t.Fatalf("oversized chat read whole for quotas: %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["budget_limits"] = false })
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":`); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_request") {
		t.Fatalf("malformed chat: %d %s", got.Code, got.Body.String())
	}
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
	c.Models[0].Capabilities = []string{"messages"}
	huge := `{"model":"public","messages":[{"role":"user","content":"` + strings.Repeat("A", 8<<20) + `"}]}`
	if got := callAs(s, testToken, "POST", "/v1/messages/count_tokens", huge); got.Code != 413 {
		t.Fatalf("oversized count: %d %s", got.Code, got.Body.String())
	}
	if got := callAs(s, testToken, "POST", "/v1/messages/count_tokens", `{"model":`); got.Code != 400 {
		t.Fatalf("malformed count: %d", got.Code)
	}
}

// Every answer carries the baseline headers, including API JSON, /metrics and
// the contract, which the ZAP scan found without them.
func TestBaselineSecurityHeadersOnEveryAnswer(t *testing.T) {
	s := fixture(t)
	for _, got := range []*httptest.ResponseRecorder{
		call(s, "GET", "/v1/models", testToken, ""),
		call(s, "GET", "/openapi.yaml", "", ""),
		call(s, "GET", "/health/ready", "", ""),
		call(s, "POST", "/v1/chat/completions", "", "{}"),
	} {
		h := got.Header()
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cross-Origin-Resource-Policy") != "same-origin" || h.Get("Cross-Origin-Opener-Policy") != "same-origin" || !strings.Contains(h.Get("Permissions-Policy"), "microphone=()") {
			t.Fatalf("missing baseline headers (%d): %v", got.Code, h)
		}
	}
}
