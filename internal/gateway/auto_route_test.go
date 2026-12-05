package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// keywordVector embeds by topic so routing is deterministic in tests.
func keywordVector(text string) []float64 {
	text = strings.ToLower(text)
	switch {
	case strings.Contains(text, "python") && strings.Contains(text, "rain"):
		return []float64{0.6, 0.8, 0}
	case strings.Contains(text, "python") || strings.Contains(text, "function"):
		return []float64{1, 0.05, 0}
	case strings.Contains(text, "rain") || strings.Contains(text, "weather"):
		return []float64{0, 1, 0.05}
	}
	return []float64{0.05, 0, 1}
}

func autoRouteFixture(t *testing.T) (*Server, *atomic.Int64, *atomic.Bool) {
	t.Helper()
	var embeddings atomic.Int64
	var embeddingsDown atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
			Input []string
		}
		json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path == "/v1/embeddings" {
			embeddings.Add(1)
			if embeddingsDown.Load() {
				w.WriteHeader(500)
				return
			}
			data := []map[string]any{}
			for i, text := range body.Input {
				data = append(data, map[string]any{"index": i, "embedding": keywordVector(text)})
			}
			json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]int{"prompt_tokens": 1, "total_tokens": 1}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": "served by " + body.Model}}}, "usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1}})
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["auto_routing"] = true
	c.Models = append(c.Models,
		config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "embedder"}}},
		config.Model{ID: "coder", Targets: []config.Target{{Provider: "a", Model: "coder-upstream"}}},
		config.Model{ID: "weather", Targets: []config.Target{{Provider: "a", Model: "weather-upstream"}}},
		config.Model{ID: "auto", AutoRoute: &config.AutoRoute{EmbeddingModel: "embed", Default: "public", Routes: []config.AutoRouteRoute{
			{Name: "code", Target: "coder", Utterances: []string{"write a python function", "fix this function"}},
			{Name: "forecast", Target: "weather", Utterances: []string{"will it rain tomorrow"}, Threshold: 0.9},
		}}},
	)
	c.Keys[0].AllowedModels = []string{"auto", "public", "coder", "weather"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return s, &embeddings, &embeddingsDown
}

func autoChat(s *Server, prompt string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"model": "auto", "messages": []map[string]any{{"role": "system", "content": "be brief"}, {"role": "user", "content": []map[string]string{{"type": "text", "text": prompt}}}}})
	return call(s, "POST", "/v1/chat/completions", testToken, string(body))
}

func TestAutoRouteSendsEachPromptToTheClosestPermittedRoute(t *testing.T) {
	s, embeddings, embeddingsDown := autoRouteFixture(t)
	for _, tc := range []struct{ prompt, route, upstream string }{
		{"Write a Python function that sorts", "code", "coder-upstream"},
		{"Is rain expected at the weekend?", "forecast", "weather-upstream"},
		{"Tell me a joke", "default", "upstream-model"},
	} {
		got := autoChat(s, tc.prompt)
		if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != tc.route || !strings.Contains(got.Body.String(), "served by "+tc.upstream) {
			t.Fatalf("%q: %d %s %s", tc.prompt, got.Code, got.Header().Get("X-Gateway-Auto-Route"), got.Body.String())
		}
	}
	// One index build for three utterances plus one query per request.
	if embeddings.Load() != 4 {
		t.Fatal("index rebuilt or queries batched wrongly", embeddings.Load())
	}
	// A key that may not call coder never reaches it through auto.
	c := s.config.Load()
	c.Keys[0].AllowedModels = []string{"auto", "public"}
	if got := autoChat(s, "write a python function"); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "default" {
		t.Fatal("auto widened access", got.Code, got.Header())
	}
	c.Keys[0].AllowedModels = []string{"auto"}
	if got := autoChat(s, "tell me a joke"); got.Code != 403 {
		t.Fatal("default the key may not call", got.Code)
	}
	c.Keys[0].AllowedModels = []string{"auto", "public", "coder", "weather"}
	// A failing embedding model degrades to the default, not to an error.
	embeddingsDown.Store(true)
	if got := autoChat(s, "write a python function"); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "default" {
		t.Fatal("embedding failure", got.Code, got.Header())
	}
	embeddingsDown.Store(false)
	// Editing the routes builds a new index.
	before := embeddings.Load()
	c.Models[len(c.Models)-1].AutoRoute.Routes[1].Utterances = []string{"weather forecast please"}
	if got := autoChat(s, "what is the weather"); got.Header().Get("X-Gateway-Auto-Route") != "forecast" || embeddings.Load() != before+2 {
		t.Fatal("route edit", got.Header(), embeddings.Load()-before)
	}
	// When several routes pass their thresholds, the closest one wins, not
	// the first declared.
	c.Models[len(c.Models)-1].AutoRoute.Routes[1].Threshold = 0.5
	if got := autoChat(s, "python script that predicts rain"); got.Header().Get("X-Gateway-Auto-Route") != "forecast" {
		t.Fatal("closest route", got.Header())
	}
	if got := call(s, "POST", "/v1/responses", testToken, `{"model":"auto","input":"hi"}`); got.Code != 422 && got.Code != 404 {
		t.Fatal("auto alias reached a non-chat operation", got.Code)
	}
	c.Features["auto_routing"] = false
	if got := autoChat(s, "tell me a joke"); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
}

func TestAutoRouteAdminTestShowsEveryScore(t *testing.T) {
	s, _, _ := autoRouteFixture(t)
	token := "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("x", 40))
	c := s.config.Load()
	c.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	c.Features["ui"] = true
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"token":"`+token+`"}`)))
	admin := w.Result().Cookies()[0].String()
	csrf := strings.Split(admin, ".")[1]
	got := adminWrite(s, "/api/admin/auto-routes/test", admin, csrf, `{"model":"auto","text":"please fix this function"}`)
	var d autoRouteDecision
	json.Unmarshal(got.Body.Bytes(), &d)
	if got.Code != 200 || d.Route != "code" || d.Reason != "matched" || len(d.Scores) != 2 || d.Scores[1].Threshold != 0.9 || d.Scores[0].Score < d.Scores[1].Score {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := adminWrite(s, "/api/admin/auto-routes/test", admin, csrf, `{"model":"public","text":"x"}`); got.Code != 404 {
		t.Fatal("non-auto alias", got.Code)
	}
	if got := adminWrite(s, "/api/admin/auto-routes/test", admin, "wrong", `{"model":"auto","text":"x"}`); got.Code != 403 {
		t.Fatal("csrf", got.Code)
	}
}

func TestAutoRouteConfigRejectsChainsAndMissingAliases(t *testing.T) {
	base := func() *config.Config {
		return &config.Config{Version: 1, Features: map[string]bool{}, Keys: []config.Key{{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"auto"}, Scopes: []string{"route:chat"}}}, Providers: []config.Provider{{ID: "a", Protocol: "openai", BaseURL: "http://localhost:1/v1", Auth: &config.ProviderAuth{Type: "none"}}},
			Models: []config.Model{
				{ID: "chat", Targets: []config.Target{{Provider: "a", Model: "m"}}},
				{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "e"}}},
				{ID: "all/*", Targets: []config.Target{{Provider: "a", Model: "*"}}},
				{ID: "auto", AutoRoute: &config.AutoRoute{EmbeddingModel: "embed", Default: "chat", Routes: []config.AutoRouteRoute{{Name: "r", Target: "chat", Utterances: []string{"x"}}}}},
			}}
	}
	if err := base().Validate(); err != nil {
		t.Fatal("valid config refused", err)
	}
	for name, mutate := range map[string]func(*config.AutoRoute, *config.Model){
		"targets":           func(_ *config.AutoRoute, m *config.Model) { m.Targets = []config.Target{{Provider: "a", Model: "m"}} },
		"embedding is chat": func(a *config.AutoRoute, _ *config.Model) { a.EmbeddingModel = "chat" },
		"default missing":   func(a *config.AutoRoute, _ *config.Model) { a.Default = "nope" },
		"chain to auto":     func(a *config.AutoRoute, _ *config.Model) { a.Routes[0].Target = "auto" },
		"wildcard target":   func(a *config.AutoRoute, _ *config.Model) { a.Routes[0].Target = "all/*" },
		"no utterances":     func(a *config.AutoRoute, _ *config.Model) { a.Routes[0].Utterances = nil },
		"threshold":         func(a *config.AutoRoute, _ *config.Model) { a.Routes[0].Threshold = 1.5 },
		"reserved name":     func(a *config.AutoRoute, _ *config.Model) { a.Routes[0].Name = "default" },
		"duplicate name": func(a *config.AutoRoute, _ *config.Model) {
			a.Routes = append(a.Routes, a.Routes[0])
		},
		"embedding capability": func(_ *config.AutoRoute, m *config.Model) { m.Capabilities = []string{"embeddings"} },
	} {
		c := base()
		m := &c.Models[3]
		mutate(m.AutoRoute, m)
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestLastUserTextBoundsAndSkipsOtherRoles(t *testing.T) {
	raw := json.RawMessage(`[{"role":"user","content":"first"},{"role":"assistant","content":"x"},{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:,"}},{"type":"text","text":"héllo wörld"}]},{"role":"tool","content":"t"}]`)
	if got := lastUserText(raw, 5); got != "héllo" {
		t.Fatalf("%q", got)
	}
	if got := lastUserText(json.RawMessage(`{"bad":1}`), 10); got != "" {
		t.Fatal(got)
	}
}
