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

	"github.com/m7gtw/gateway/internal/config"
)

func TestSemanticFallbacksOnContextAndPolicyRefusals(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in struct {
			Model    string
			Messages []struct{ Content string }
		}
		json.NewDecoder(r.Body).Decode(&in)
		text := in.Messages[0].Content
		switch {
		case in.Model == "small" && strings.Contains(text, "long"):
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"code":"context_length_exceeded","message":"This model's maximum context length is 8192 tokens"}}`))
		case in.Model != "safe" && strings.Contains(text, "edgy"):
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"code":"content_filter","message":"The response was filtered"}}`))
		case strings.Contains(text, "huge"):
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"the request exceeds the available context size"}}`))
		case strings.Contains(text, "bad"):
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"invalid temperature"}}`))
		default:
			w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"answered by ` + in.Model + `"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		}
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["semantic_fallbacks"] = true
	c.Models = []config.Model{
		{ID: "public", Targets: []config.Target{{Provider: "a", Model: "small"}}, ContextWindowFallback: "big", ContentPolicyFallback: "safe"},
		{ID: "big", Targets: []config.Target{{Provider: "a", Model: "big"}}, ContextWindowFallback: "public"},
		{ID: "safe", Targets: []config.Target{{Provider: "a", Model: "safe"}}},
	}
	c.Keys[0].AllowedModels = []string{"public", "big", "safe"}
	addTestTextPrices(c, "a", "small", "big", "safe")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	chat := func(text string) *httptest.ResponseRecorder {
		return call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"`+text+`"}]}`)
	}
	for text, want := range map[string]string{
		"a long document": "context_window:big",
		"something edgy":  "content_policy:safe",
	} {
		got := chat(text)
		if got.Code != 200 || got.Header().Get("X-Gateway-Fallback") != want || !strings.Contains(got.Body.String(), "answered by") {
			t.Errorf("%q: %d %q %s", text, got.Code, got.Header().Get("X-Gateway-Fallback"), got.Body.String())
		}
	}
	// One hop only: big refuses too, and its own fallback is not followed.
	calls.Store(0)
	if got := chat("a huge long document"); got.Code != 400 || calls.Load() != 2 {
		t.Fatal("hop limit", got.Code, calls.Load(), got.Body.String())
	}
	// Other 400s are returned as they are.
	if got := chat("bad request"); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid temperature") || got.Header().Get("X-Gateway-Fallback") != "" {
		t.Fatal("unrelated 400", got.Code, got.Body.String())
	}
	// Never widens access.
	c.Keys[0].AllowedModels = []string{"public"}
	if got := chat("a long document"); got.Code != 400 || !strings.Contains(got.Body.String(), "context_length_exceeded") {
		t.Fatal("fallback to a model the key cannot use", got.Code)
	}
	c.Keys[0].AllowedModels = []string{"public", "big", "safe"}
	c.Features["semantic_fallbacks"] = false
	if got := chat("a long document"); got.Code != 400 {
		t.Fatal("flag off", got.Code)
	}
	bad := *c
	bad.Models = []config.Model{{ID: "x", Targets: []config.Target{{Provider: "a", Model: "m"}}, ContextWindowFallback: "x"}}
	if err := bad.Validate(); err == nil {
		t.Fatal("self fallback accepted")
	}
}

// The console sends the new routing fields as raw JSON; each must survive the
// real model handler and a fresh replica reading PostgreSQL.
func TestNewModelFieldsPersistThroughTheAPIPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Features["admin_model_editor"] = true
	t.Setenv("FIELDS_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "FIELDS_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	put := func(id, model string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "PUT", "/api/v1/admin/models/"+id, cookie, csrf, `{"version":`+jsonInt(s.version.Load())+`,"model":`+model+`}`)
	}
	if got := put("long", `{"id":"long","targets":[{"provider":"a","model":"m"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := put("public", `{"id":"public","targets":[{"provider":"a","model":"m","tags":{"tier":"x"},"max_input_tokens":128000,"max_input_tokens_margin_percent":0},{"provider":"a","model":"n"}],"routing_strategy":"least_busy","context_window_fallback":"long","content_policy_fallback":"long","max_request_body_mib":16}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	replica := New(s.base, s.log)
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	m, _ := replica.config.Load().ResolveModel("public")
	if m == nil || m.RoutingStrategy != "least_busy" || m.ContextWindowFallback != "long" || m.ContentPolicyFallback != "long" || m.Targets[0].Tags["tier"] != "x" || m.MaxRequestBodyMiB != 16 ||
		m.Targets[0].MaxInputTokens != 128000 || m.Targets[0].MaxInputTokensMarginPercent == nil || *m.Targets[0].MaxInputTokensMarginPercent != 0 || m.Targets[1].MaxInputTokens != 0 {
		t.Fatalf("fields lost: %+v", m)
	}
	// The configuration view the console saves from carries the limits;
	// an explicit zero margin is kept, not dropped.
	view := adminProviderRequest(s, "GET", "/api/v1/admin/config", cookie, csrf, "")
	if view.Code != 200 || !strings.Contains(view.Body.String(), `"max_request_body_mib":16`) || !strings.Contains(view.Body.String(), `"max_input_tokens":128000,"max_input_tokens_margin_percent":0`) {
		t.Fatal("configuration view lost max_request_body_mib or max_input_tokens", view.Code)
	}
	if got := put("public", `{"id":"public","targets":[{"provider":"a","model":"m"}],"max_request_body_mib":65}`); got.Code != 422 && got.Code != 400 {
		t.Fatal("out-of-range limit accepted through the API", got.Code, got.Body.String())
	}
	if got := put("public", `{"id":"public","targets":[{"provider":"a","model":"m","max_input_tokens_margin_percent":10}]}`); got.Code != 422 && got.Code != 400 {
		t.Fatal("margin without max_input_tokens accepted through the API", got.Code, got.Body.String())
	}
}
