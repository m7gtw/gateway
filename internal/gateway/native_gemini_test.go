package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/corekit"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGeminiContentManagementWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("x-goog-api-key") != "gemini-provider-secret" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Request-Id") != "gemini-request-1" || r.Header.Get("traceparent") == "" {
			t.Errorf("Gemini upstream headers: key=%q auth=%q request=%q trace=%q", r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization"), r.Header.Get("X-Request-Id"), r.Header.Get("traceparent"))
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if _, ok := body["model"]; ok || string(body["generationConfig"]) != `{"temperature":0.25}` {
			t.Errorf("native body changed: %+v", body)
		}
		switch r.URL.Path {
		case "/v1beta/models/gemini-2.5-flash:generateContent":
			if r.URL.RawQuery != "" {
				t.Errorf("unexpected query: %s", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":4}}`))
		case "/v1beta/models/gemini-2.5-flash:streamGenerateContent":
			if r.URL.RawQuery != "alt=sse" {
				t.Errorf("stream query: %s", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello\"}]}}]}\n\n"))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	t.Setenv("TEST_GEMINI_DATABASE_URL", databaseURL)
	t.Setenv("TEST_GEMINI_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	s.base.Storage.DatabaseURLEnv = "TEST_GEMINI_DATABASE_URL"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_GEMINI_ENCRYPTION_KEY"
	s.base.Features["provider_management"] = true
	s.base.Features["admin_model_editor"] = true
	s.base.Features["gemini_generate_content"] = true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	providerID := "gemini_" + corekit.RandomHex(4)
	// The alias needs a usable price before traffic (model_price_required).
	addTestTextPrices(s.base, providerID, "gemini-2.5-flash")
	addTestTextPrices(s.config.Load(), providerID, "gemini-2.5-flash")
	providerBody, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": map[string]string{"id": providerID, "protocol": "gemini", "base_url": upstream.URL + "/v1beta"}, "secret": "gemini-provider-secret"})
	if got := adminProviderRequest(s, "PUT", "/api/admin/providers/"+providerID, cookie, csrf, string(providerBody)); got.Code != 201 {
		t.Fatalf("provider = %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"protocol":"gemini"`) || strings.Contains(got.Body.String(), "gemini-provider-secret") {
		t.Fatalf("inventory = %d %s", got.Code, got.Body.String())
	}
	modelBody, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": map[string]any{"id": "public", "capabilities": []string{"generate_content"}, "targets": []map[string]string{{"provider": providerID, "model": "gemini-2.5-flash"}}}})
	if got := adminProviderRequest(s, "PUT", "/api/admin/models/public", cookie, csrf, string(modelBody)); got.Code != 200 {
		t.Fatalf("model = %d %s", got.Code, got.Body.String())
	}
	request := func(path, body, scope string) *httptest.ResponseRecorder {
		if scope == "" {
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"route:*"} })
		} else {
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{scope} })
		}
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", "gemini-request-1")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	path := "/v1beta/models/public:generateContent"
	body := `{"contents":[{"parts":[{"text":"hello"}]}],"generationConfig":{"temperature":0.25}}`
	if got := request(path, body, "route:models"); got.Code != 403 {
		t.Fatalf("scope denied = %d", got.Code)
	}
	for _, malformed := range []string{`{}`, `{"contents":[]}`, `{"contents":[null]}`, `{"contents":"x"}`} {
		if got := request(path, malformed, ""); got.Code != 400 {
			t.Fatalf("malformed body = %d %s", got.Code, malformed)
		}
	}
	// A framing the route does not serve is a 400 that says what to send (F-007).
	if got := request(path+"?alt=sse", body, ""); got.Code != 400 {
		t.Fatalf("unary query = %d", got.Code)
	}
	if got := request("/v1beta/models/public:streamGenerateContent", body, ""); got.Code != 400 {
		t.Fatalf("missing stream query = %d", got.Code)
	}
	if got := request(path, body, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"text":"hello"`) || got.Header().Get("X-Gateway-Provider") != providerID {
		t.Fatalf("native response = %d %s", got.Code, got.Body.String())
	}
	usage, err := db.Request(ctx, "gemini-request-1")
	if err != nil || usage.InputTokens == nil || *usage.InputTokens != 9 || usage.OutputTokens == nil || *usage.OutputTokens != 4 || usage.Operation != "generate_content" {
		t.Fatalf("native usage = %+v %v", usage, err)
	}
	if got := request("/v1beta/models/public:streamGenerateContent?alt=sse", body, ""); got.Code != 200 || got.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(got.Body.String(), `"text":"hello"`) {
		t.Fatalf("SSE = %d %s", got.Code, got.Body.String())
	}
	previous := calls.Load()
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["gemini_generate_content"] = false })
	if got := request(path, body, ""); got.Code != 404 || calls.Load() != previous {
		t.Fatalf("flag denied = %d calls=%d", got.Code, calls.Load())
	}
}

func TestGeminiFallbackBeforeResponse(t *testing.T) {
	var firstCalls, secondCalls atomic.Int64
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { firstCalls.Add(1); w.WriteHeader(429) }))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalls.Add(1)
		if r.URL.Path != "/v1beta/models/gemini-test:generateContent" || r.Header.Get("x-goog-api-key") != "upstream-secret" {
			t.Errorf("fallback target: %s %q", r.URL.Path, r.Header.Get("x-goog-api-key"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[]}`))
	}))
	defer second.Close()
	s := fixture(t, first.URL+"/v1beta", second.URL+"/v1beta")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["gemini_generate_content"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"generate_content"} })
	for i := range s.config.Load().Providers {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[i].Protocol = "gemini" })
	}
	c := s.config.Load()
	for i := range c.Models[0].Targets {
		c.Models[0].Targets[i].Model = "gemini-test"
		c.PriceBook[i].ModelID = c.Models[0].Targets[i].Model
	}
	r := httptest.NewRequest("POST", "/v1beta/models/public:generateContent", strings.NewReader(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || firstCalls.Load() != 1 || secondCalls.Load() != 1 || w.Header().Get("X-Gateway-Provider") != "b" {
		t.Fatalf("fallback = %d calls=%d/%d provider=%q", w.Code, firstCalls.Load(), secondCalls.Load(), w.Header().Get("X-Gateway-Provider"))
	}
}
