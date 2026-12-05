package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// chatOfSize is a Chat Completions body of about n bytes for alias.
func chatOfSize(alias string, n int) string {
	return `{"model":"` + alias + `","messages":[{"role":"user","content":"` + strings.Repeat("a", n) + `"}]}`
}

func bodyCall(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// The route defaults stay 1 MiB (chat) and 8 MiB (other routes);
// network.max_request_body_mib replaces them and models[].max_request_body_mib
// replaces it for one alias. A refused body never reaches the provider.
func TestRequestBodyLimitsPerRouteAndAlias(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	c := s.config.Load()
	c.Models = append(c.Models, config.Model{ID: "vision", Targets: c.Models[0].Targets, MaxRequestBodyMiB: 4})
	c.Keys[0].AllowedModels = []string{"public", "vision"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	refused := func(label string, got *httptest.ResponseRecorder, message string) {
		t.Helper()
		if got.Code != 413 || !strings.Contains(got.Body.String(), "request_too_large") || !strings.Contains(got.Body.String(), message) {
			t.Fatalf("%s: %d %s", label, got.Code, got.Body.String())
		}
	}
	served := func(label string, got *httptest.ResponseRecorder) {
		t.Helper()
		if got.Code != 200 {
			t.Fatalf("%s: %d %.200s", label, got.Code, got.Body.String())
		}
	}
	// The alias without an override keeps the 1 MiB chat default, even
	// though the route now reads up to the 4 MiB override.
	served("public under 1 MiB", bodyCall(s, "/v1/chat/completions", chatOfSize("public", 900<<10)))
	refused("public over 1 MiB", bodyCall(s, "/v1/chat/completions", chatOfSize("public", 2<<20)), "1 MiB limit of this model")
	served("vision over 1 MiB", bodyCall(s, "/v1/chat/completions", chatOfSize("vision", 3<<20)))
	refused("vision over its 4 MiB", bodyCall(s, "/v1/chat/completions", chatOfSize("vision", 5<<20)), "limited to 4 MiB")
	// Other routes: 8 MiB by default, the override for the alias.
	embed := func(alias string, n int) string {
		return `{"model":"` + alias + `","input":"` + strings.Repeat("a", n) + `"}`
	}
	c.Models[0].Capabilities = []string{"chat", "embeddings"}
	c.Models[1].Capabilities = []string{"chat", "embeddings"}
	calls := rec.n
	refused("vision embeddings over 4 MiB", bodyCall(s, "/v1/embeddings", embed("vision", 5<<20)), "4 MiB limit of this model")
	if got := bodyCall(s, "/v1/embeddings", embed("public", 5<<20)); got.Code == 413 {
		t.Fatal("public embeddings keep the 8 MiB route default", got.Body.String())
	}
	refused("public embeddings over 8 MiB", bodyCall(s, "/v1/embeddings", embed("public", 9<<20)), "Request exceeds 8 MiB")
	if rec.n != calls+1 {
		t.Fatal("a refused body reached the provider", rec.n-calls)
	}
	// network.max_request_body_mib replaces both route defaults.
	c.Network.MaxRequestBodyMiB = 2
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	served("public chat under 2 MiB", bodyCall(s, "/v1/chat/completions", chatOfSize("public", 1500<<10)))
	refused("public embeddings over 2 MiB", bodyCall(s, "/v1/embeddings", embed("public", 3<<20)), "2 MiB limit of this model")
	served("vision keeps its own 4 MiB", bodyCall(s, "/v1/chat/completions", chatOfSize("vision", 3<<20)))
	// Without overrides the route reads no more than its limit.
	c.Models[1].MaxRequestBodyMiB = 0
	refused("ceiling is the network limit", bodyCall(s, "/v1/chat/completions", chatOfSize("vision", 3<<20)), "limited to 2 MiB")
}

// Gemini names the alias in the path, so the alias limit bounds the read.
func TestRequestBodyLimitOnGeminiPath(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	c := s.config.Load()
	c.Features["gemini_generate_content"] = true
	c.Models = append(c.Models, config.Model{ID: "vision", Targets: c.Models[0].Targets, MaxRequestBodyMiB: 2})
	c.Keys[0].AllowedModels = []string{"public", "vision"}
	body := func(n int) string {
		return `{"contents":[{"role":"user","parts":[{"text":"` + strings.Repeat("a", n) + `"}]}]}`
	}
	if got := bodyCall(s, "/v1beta/models/vision:generateContent", body(3<<20)); got.Code != 413 || !strings.Contains(got.Body.String(), "Request exceeds 2 MiB") {
		t.Fatal("vision over its limit", got.Code, got.Body.String())
	}
	if got := bodyCall(s, "/v1beta/models/public:generateContent", body(3<<20)); got.Code == 413 {
		t.Fatal("public keeps the 8 MiB route default", got.Body.String())
	}
	if got := bodyCall(s, "/v1beta/models/vision:generateContent", body(1<<20)); got.Code == 413 {
		t.Fatal("vision under its limit", got.Body.String())
	}
}
