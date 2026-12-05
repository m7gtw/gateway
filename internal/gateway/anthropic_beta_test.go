package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Claude Code sends anthropic-beta with the features its request body uses
// (context_management, thinking modes); without the header Anthropic
// refuses those fields. Found by running Claude Code through the gateway.
func TestAnthropicBetaReachesAnthropicTargets(t *testing.T) {
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("anthropic-beta"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
	c.Models[0].Capabilities = []string{"messages"}
	send := func(path, beta string) int {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{"model":"public","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		if beta != "" {
			r.Header.Set("anthropic-beta", beta)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	beta := "claude-code-20250219,interleaved-thinking-2025-05-14,context-management-2025-06-27"
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		if code := send(path, beta); code != 200 || seen[len(seen)-1] != beta {
			t.Fatalf("%s: %d, upstream beta %q", path, code, seen[len(seen)-1])
		}
	}
	// A malformed value (header injection, spaces inside names) is dropped.
	if code := send("/v1/messages", "x\r\nAuthorization: Bearer y"); code != 200 && code != 400 {
		t.Fatalf("malformed beta: %d", code)
	}
	if code := send("/v1/messages", "feature one"); code != 200 || seen[len(seen)-1] != "" {
		t.Fatalf("invalid beta forwarded: %q", seen[len(seen)-1])
	}
}
