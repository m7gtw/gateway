package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenAIResponsesAdminModelAndUsage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer upstream-secret" || r.Header.Get("X-Request-Id") != "responses-request-1" || r.Header.Get("traceparent") == "" {
			t.Errorf("upstream path/auth/correlation = %q %q %q %q", r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Request-Id"), r.Header.Get("traceparent"))
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body["model"]) != `"gpt-test"` || string(body["input"]) != `[{"role":"user","content":[{"type":"input_text","text":"hello"}]}]` || string(body["store"]) != "false" {
			t.Errorf("native response body changed: %+v", body)
		}
		if isStream(body) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_test","object":"response","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":8,"output_tokens":3}}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	t.Setenv("TEST_RESPONSES_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_RESPONSES_DATABASE_URL"
	s.base.Features["admin_model_editor"] = true
	s.base.Features["openai_responses"] = true
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	addTestTextPrices(s.base, "a", "gpt-test")
	addTestTextPrices(s.config.Load(), "a", "gpt-test")
	modelBody, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": map[string]any{"id": "public", "capabilities": []string{"chat", "responses"}, "targets": []map[string]string{{"provider": "a", "model": "gpt-test"}}}})
	if got := adminProviderRequest(s, "PUT", "/api/admin/models/public", cookie, csrf, string(modelBody)); got.Code != 200 {
		t.Fatalf("model override = %d %s", got.Code, got.Body.String())
	}
	request := func(body, scope string) *httptest.ResponseRecorder {
		if scope == "" {
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"route:*"} })
		} else {
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{scope} })
		}
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", "responses-request-1")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	body := `{"model":"public","input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}],"store":false}`
	if got := request(body, "route:models"); got.Code != 403 {
		t.Fatalf("scope denied = %d", got.Code)
	}
	for _, invalid := range []string{
		`{"model":"public","input":"hello","stream":"true"}`,
		`{"model":"public","input":"hello","background":true}`,
		`{"model":"public","input":"hello","background":"true"}`,
	} {
		if got := request(invalid, ""); got.Code != 422 {
			t.Fatalf("unsupported response mode = %d %s", got.Code, invalid)
		}
	}
	if got := request(body, "route:responses"); got.Code != 200 || !strings.Contains(got.Body.String(), `"id":"resp_test"`) || got.Header().Get("X-Gateway-Provider") != "a" {
		t.Fatalf("native JSON = %d %s", got.Code, got.Body.String())
	}
	usage, err := db.Request(ctx, "responses-request-1")
	if err != nil || usage.InputTokens == nil || *usage.InputTokens != 8 || usage.OutputTokens == nil || *usage.OutputTokens != 3 || usage.Operation != "responses" {
		t.Fatalf("response usage = %+v %v", usage, err)
	}
	if got := request(strings.TrimSuffix(body, "}")+`,"stream":true}`, "route:responses"); got.Code != 200 || got.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(got.Body.String(), "response.output_text.delta") {
		t.Fatalf("native SSE = %d %s", got.Code, got.Body.String())
	}
	previous := calls.Load()
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["openai_responses"] = false })
	if got := request(body, ""); got.Code != 404 || calls.Load() != previous {
		t.Fatalf("flag denied = %d calls=%d", got.Code, calls.Load())
	}
}

// A stateless native Responses request falls back to the next target;
// one that continues or creates provider state stays on one send.
func TestOpenAIResponsesStatefulPinnedStatelessFallsBack(t *testing.T) {
	var firstCalls, secondCalls atomic.Int64
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstCalls.Add(1)
		if r.URL.Path != "/v1/responses" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.WriteHeader(429)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { secondCalls.Add(1); w.WriteHeader(200) }))
	defer second.Close()
	s := fixture(t, first.URL+"/v1", second.URL+"/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["openai_responses"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"responses"} })
	request := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := request(`{"model":"public","input":"hello","previous_response_id":"resp_1"}`); got.Code != 422 || firstCalls.Load() != 0 {
		t.Fatalf("stateful multi target = %d calls=%d", got.Code, firstCalls.Load())
	}
	if got := request(`{"model":"public","input":"hello"}`); got.Code != 200 || firstCalls.Load() != 1 || secondCalls.Load() != 1 {
		t.Fatalf("stateless fallback = %d calls=%d/%d", got.Code, firstCalls.Load(), secondCalls.Load())
	}
	for _, stateful := range []string{
		`{"model":"public","input":"hello","tools":[{"type":"web_search"}]}`,
		`{"model":"public","input":"hello","tools":[{"type":"mcp","server_label":"x","server_url":"https://mcp.invalid"}]}`,
		`{"model":"public","input":"hello","prompt":{"id":"pmpt_1"}}`,
		`{"model":"public","input":[{"type":"item_reference","id":"msg_1"}]}`,
	} {
		before := firstCalls.Load()
		if got := request(stateful); got.Code != 429 || firstCalls.Load() != before+1 || secondCalls.Load() != 1 {
			t.Fatalf("stateful %s fell back: %d calls=%d/%d", stateful, got.Code, firstCalls.Load(), secondCalls.Load())
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Targets = s.config.Load().Models[0].Targets[:1] })
	if got := request(`{"model":"public","input":"hello","previous_response_id":"resp_1"}`); got.Code != 429 || firstCalls.Load() != 6 {
		t.Fatalf("single target continuation = %d calls=%d", got.Code, firstCalls.Load())
	}
}
