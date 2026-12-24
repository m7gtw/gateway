package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Fixed headers reach the provider through the real admin API and the
// stored override, and the credential still wins over anything configured.
func TestProviderHeadersThroughAdminAPIWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	var mu sync.Mutex
	var seen http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	t.Setenv("TEST_HEADERS_DATABASE_URL", databaseURL)
	t.Setenv("TEST_HEADERS_ENCRYPTION_KEY", strings.Repeat("cd", 32))
	s.base.Storage.DatabaseURLEnv = "TEST_HEADERS_DATABASE_URL"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_HEADERS_ENCRYPTION_KEY"
	s.base.Features["provider_management"] = true
	s.base.Features["admin_model_editor"] = true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	put := func(headers map[string]string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": map[string]any{"id": "hdr", "protocol": "openai", "base_url": upstream.URL + "/v1", "headers": headers, "http_version": "http1"}, "secret": "provider-secret"})
		return adminProviderRequest(s, "PUT", "/api/admin/providers/hdr", cookie, csrf, string(body))
	}
	if got := put(map[string]string{"Authorization": "Bearer stolen"}); got.Code != 422 {
		t.Fatalf("reserved header accepted: %d %s", got.Code, got.Body.String())
	}
	if got := put(map[string]string{"OpenAI-Project": "proj_123"}); got.Code != 201 {
		t.Fatalf("provider = %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", cookie); !strings.Contains(got.Body.String(), `"headers":{"OpenAI-Project":"proj_123"}`) || !strings.Contains(got.Body.String(), `"effective_http":"http1"`) || !strings.Contains(got.Body.String(), `"http_version":"http1"`) {
		t.Fatalf("config view lacks headers: %s", got.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) { addTestTextPrices(c, "hdr", "m") })
	modelBody, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": map[string]any{"id": "public", "targets": []map[string]string{{"provider": "hdr", "model": "m"}}}})
	if got := adminProviderRequest(s, "PUT", "/api/admin/models/public", cookie, csrf, string(modelBody)); got.Code != 200 {
		t.Fatalf("model = %d %s", got.Code, got.Body.String())
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"x"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("chat = %d %s", w.Code, w.Body.String())
	}
	mu.Lock()
	if seen.Get("OpenAI-Project") != "proj_123" || seen.Get("Authorization") != "Bearer provider-secret" {
		t.Fatalf("upstream headers: project %q auth %q", seen.Get("OpenAI-Project"), seen.Get("Authorization"))
	}
	mu.Unlock()
	// The console omits headers when the field is emptied; that must clear
	// them, not keep the stored ones.
	body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": map[string]any{"id": "hdr", "protocol": "openai", "base_url": upstream.URL + "/v1"}})
	if got := adminProviderRequest(s, "PUT", "/api/admin/providers/hdr", cookie, csrf, string(body)); got.Code != 200 {
		t.Fatalf("edit = %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", cookie); strings.Contains(got.Body.String(), "OpenAI-Project") {
		t.Fatal("emptied headers survived the edit")
	}
}
