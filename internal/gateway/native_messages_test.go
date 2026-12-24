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

func TestAnthropicMessagesManagementWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "anthropic-provider-secret" || r.Header.Get("Authorization") != "" || r.Header.Get("Anthropic-Version") != "2023-06-01" || r.Header.Get("X-Request-Id") != "native-request-1" || r.Header.Get("traceparent") == "" {
			t.Errorf("native upstream headers/path: %s %q %q %q", r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Anthropic-Version"), r.Header.Get("X-Request-Id"))
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body["model"]) != `"claude-test"` || string(body["system"]) != `"preserve-native-system"` {
			t.Errorf("native body was changed: %s %s", body["model"], body["system"])
		}
		if isStream(body) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":7,"output_tokens":3}}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	t.Setenv("TEST_ANTHROPIC_DATABASE_URL", databaseURL)
	t.Setenv("TEST_ANTHROPIC_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	s.base.Storage.DatabaseURLEnv = "TEST_ANTHROPIC_DATABASE_URL"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_ANTHROPIC_ENCRYPTION_KEY"
	s.base.Features["provider_management"] = true
	s.base.Features["admin_model_editor"] = true
	s.base.Features["anthropic_messages"] = true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	providerID := "anthropic_" + corekit.RandomHex(4)
	// The alias needs a usable price before traffic (model_price_required).
	addTestTextPrices(s.base, providerID, "claude-test")
	addTestTextPrices(s.config.Load(), providerID, "claude-test")
	providerBody, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": map[string]string{"id": providerID, "protocol": "anthropic", "base_url": upstream.URL + "/v1", "api_version": "2023-06-01"}, "secret": "anthropic-provider-secret"})
	if got := adminProviderRequest(s, "PUT", "/api/admin/providers/"+providerID, cookie, csrf, string(providerBody)); got.Code != 201 {
		t.Fatalf("provider = %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"protocol":"anthropic"`) || strings.Contains(got.Body.String(), "anthropic-provider-secret") {
		t.Fatalf("provider inventory = %d %s", got.Code, got.Body.String())
	}
	modelBody, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": map[string]any{"id": "public", "capabilities": []string{"messages"}, "targets": []map[string]string{{"provider": providerID, "model": "claude-test"}}}})
	if got := adminProviderRequest(s, "PUT", "/api/admin/models/public", cookie, csrf, string(modelBody)); got.Code != 200 {
		t.Fatalf("model = %d %s", got.Code, got.Body.String())
	}
	request := func(body string, scope string) *httptest.ResponseRecorder {
		if scope != "" {
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{scope} })
		} else {
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"route:*"} })
		}
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", "native-request-1")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	body := `{"model":"public","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"system":"preserve-native-system"}`
	if got := request(body, "route:models"); got.Code != 403 {
		t.Fatalf("scope denied = %d", got.Code)
	}
	if got := request(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`, ""); got.Code != 400 {
		t.Fatalf("missing max_tokens = %d", got.Code)
	}
	for _, malformed := range []string{
		`{"model":"public","max_tokens":null,"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"public","max_tokens":-1,"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"public","max_tokens":32,"messages":[]}`,
		`{"model":"public","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"stream":"true"}`,
	} {
		if got := request(malformed, ""); got.Code != 400 {
			t.Fatalf("malformed native request = %d %s", got.Code, malformed)
		}
	}
	if got := request(body, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"text":"hello"`) || got.Header().Get("X-Gateway-Provider") != providerID {
		t.Fatalf("native response = %d %s", got.Code, got.Body.String())
	}
	usage, err := db.Request(ctx, "native-request-1")
	if err != nil || usage.InputTokens == nil || *usage.InputTokens != 7 || usage.OutputTokens == nil || *usage.OutputTokens != 3 || usage.Operation != "messages" {
		t.Fatalf("native usage = %+v %v", usage, err)
	}
	if got := request(strings.TrimSuffix(body, "}")+`,"stream":true}`, ""); got.Code != 200 || got.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(got.Body.String(), "event: message_start") {
		t.Fatalf("SSE = %d %s", got.Code, got.Body.String())
	}
	previous := calls.Load()
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["anthropic_messages"] = false })
	if got := request(body, ""); got.Code != 404 || calls.Load() != previous {
		t.Fatalf("flag denied = %d calls=%d", got.Code, calls.Load())
	}
}

func TestAnthropicMessagesFallbackBeforeResponse(t *testing.T) {
	var firstCalls, secondCalls atomic.Int64
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		firstCalls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalls.Add(1)
		if r.URL.Path != "/v1/messages" || r.Header.Get("Anthropic-Version") != "2023-06-01" {
			t.Errorf("fallback target request: %s %s", r.URL.Path, r.Header.Get("Anthropic-Version"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer second.Close()
	s := fixture(t, first.URL+"/v1", second.URL+"/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["anthropic_messages"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"messages"} })
	for i := range s.config.Load().Providers {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[i].Protocol = "anthropic" })
	}
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || firstCalls.Load() != 1 || secondCalls.Load() != 1 || w.Header().Get("X-Gateway-Provider") != "b" {
		t.Fatalf("fallback = %d calls=%d/%d provider=%q", w.Code, firstCalls.Load(), secondCalls.Load(), w.Header().Get("X-Gateway-Provider"))
	}
}
