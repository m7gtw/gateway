package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Found against the real API: the anthropic preset declared the bare host,
// so /v1/messages went out as /messages and Anthropic answered 404.
func TestAnthropicBaseURLWithAndWithoutV1(t *testing.T) {
	if p, ok := config.LookupProviderPreset("anthropic"); !ok || p.BaseURL != "https://api.anthropic.com/v1" {
		t.Fatalf("anthropic preset base = %q", p.BaseURL)
	}
	var paths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer upstream.Close()
	for _, base := range []string{upstream.URL, upstream.URL + "/v1", upstream.URL + "/v1/"} {
		s := fixture(t, base)
		c := s.config.Load()
		c.Features["anthropic_messages"] = true
		c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
		c.Models[0].Capabilities = []string{"messages"}
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"public","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 || paths[len(paths)-1] != "/v1/messages" {
			t.Fatalf("base %q: status %d path %v", base, w.Code, paths)
		}
	}
}
