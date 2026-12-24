package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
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
	addTestTextPrices(c, "a", "embedder", "coder-upstream", "weather-upstream")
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
		return &config.Config{Version: 1, Features: map[string]bool{}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"auto"}, Scopes: []string{"route:chat"}}), Providers: []config.Provider{{ID: "a", Protocol: "openai", BaseURL: "http://localhost:1/v1", Auth: &config.ProviderAuth{Type: "none"}}},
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

// imageChat sends a chat request to the auto alias whose last user turn
// carries a part of the given type next to its text.
func imageChat(s *Server, prompt, part string) *httptest.ResponseRecorder {
	content := []map[string]any{{"type": "text", "text": prompt}}
	switch part {
	case "image_url":
		content = append(content, map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64,iVBORw0KGgo="}})
	case "input_audio":
		content = append(content, map[string]any{"type": "input_audio", "input_audio": map[string]string{"data": "UklGRg==", "format": "wav"}})
	case "file":
		content = append(content, map[string]any{"type": "file", "file": map[string]string{"file_data": "data:application/pdf;base64,JVBERi0=", "filename": "a.pdf"}})
	}
	body, _ := json.Marshal(map[string]any{"model": "auto", "messages": []map[string]any{{"role": "user", "content": content}}})
	return call(s, "POST", "/v1/chat/completions", testToken, string(body))
}

// A request with image, audio or file input skips the tiers whose alias
// cannot take it, moving up to the next tier that can, then to the
// default; with none, it is refused before any provider call.
func TestModalityRoutingMovesUpToATierThatTakesTheInput(t *testing.T) {
	s, _, _ := autoRouteFixture(t)
	c := s.config.Load()
	for i := range c.Models {
		switch c.Models[i].ID {
		case "public":
			c.Models[i].InputModalities = []string{"text"}
		case "coder":
			c.Models[i].InputModalities = []string{"text", "image"}
		}
	}
	auto := &c.Models[len(c.Models)-1]
	auto.AutoRoute = &config.AutoRoute{Strategy: "complexity", Default: "public", ModalityRouting: true, Tiers: map[string]string{"simple": "public", "complex": "coder", "reasoning": "weather"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ part, route, upstream, reason string }{
		{"", "simple", "upstream-model", ""},
		{"image_url", "complex", "coder-upstream", "modality_escalation"},
		// The coder declares no audio; weather declares nothing and the
		// registry does not describe it, so it is kept.
		{"input_audio", "reasoning", "weather-upstream", "modality_escalation"},
	} {
		got := imageChat(s, "hello there", tc.part)
		if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != tc.route || got.Header().Get("X-Gateway-Auto-Route-Reason") != tc.reason || !strings.Contains(got.Body.String(), "served by "+tc.upstream) {
			t.Fatalf("%q: %d %v %s", tc.part, got.Code, got.Header(), got.Body.String())
		}
	}
	// A part type written with JSON escapes is the same part to the
	// provider that decodes it: the request moves like any image.
	for _, part := range []string{`{"type":"image\u005furl","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}`, `{"ty\u0070e":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}`} {
		got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"auto","messages":[{"role":"user","content":[{"type":"text","text":"hello there"},`+part+`]}]}`)
		if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "complex" || got.Header().Get("X-Gateway-Auto-Route-Reason") != "modality_escalation" {
			t.Fatalf("escaped image part %s: %d %v %s", part, got.Code, got.Header(), got.Body.String())
		}
	}
	// A request decided on a higher tier is not moved down.
	d := s.decideAutoRoute(t.Context(), c, &c.Keys[0], auto, autoRouteInput{history: agentHistory{parsed: true, lastUserText: "Think step by step and evaluate the pros and cons of each option, then deduce the answer"}, modalities: modalityImage})
	if d.Route != "reasoning" || d.Reason == "modality_escalation" || d.Modality == nil || !d.Modality.Checked[0].Accepts || d.Modality.Checked[0].Source != "unknown" {
		t.Fatalf("%+v %+v", d, d.Modality)
	}
	// No alias takes audio once weather says it does not: 422 before any call.
	c.Models[slices.IndexFunc(c.Models, func(m config.Model) bool { return m.ID == "weather" })].InputModalities = []string{"text", "image"}
	if got := imageChat(s, "hello there", "input_audio"); got.Code != 422 || !strings.Contains(got.Body.String(), "modality_unsupported") || !strings.Contains(got.Body.String(), "audio") {
		t.Fatal(got.Code, got.Body.String())
	}
	// An alias takes it but the key may not call it: 403, never a wider route.
	c.Keys[0].AllowedModels = []string{"auto", "public"}
	if got := imageChat(s, "hello there", "image_url"); got.Code != 403 || !strings.Contains(got.Body.String(), "image input") {
		t.Fatal(got.Code, got.Body.String())
	}
	c.Keys[0].AllowedModels = []string{"auto", "public", "coder", "weather"}
	// Files count as well, on the alias's own declaration.
	if got := imageChat(s, "hello there", "file"); got.Code != 422 {
		t.Fatal("file", got.Code, got.Body.String())
	}
	// With modality routing off nothing moves.
	auto.AutoRoute.ModalityRouting = false
	if got := imageChat(s, "hello there", "image_url"); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "simple" {
		t.Fatal("off", got.Code, got.Header())
	}
}

// On a semantic router the request goes to the next route that passed its
// threshold and takes the input, else the default; a request no alias can
// take is refused before the embedding call.
func TestModalityRoutingOnSemanticRoutes(t *testing.T) {
	s, embeddings, _ := autoRouteFixture(t)
	c := s.config.Load()
	for i := range c.Models {
		switch c.Models[i].ID {
		case "coder", "weather":
			c.Models[i].InputModalities = []string{"text"}
		case "public":
			c.Models[i].InputModalities = []string{"text", "image"}
		}
	}
	c.Models[len(c.Models)-1].AutoRoute.ModalityRouting = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := imageChat(s, "Write a Python function that sorts", "image_url")
	if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "default" || got.Header().Get("X-Gateway-Auto-Route-Reason") != "modality_escalation" || !strings.Contains(got.Body.String(), "served by upstream-model") {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	if got := imageChat(s, "Write a Python function that sorts", ""); got.Header().Get("X-Gateway-Auto-Route") != "code" || got.Header().Get("X-Gateway-Auto-Route-Reason") != "" {
		t.Fatal("text input moved", got.Header())
	}
	before := embeddings.Load()
	if got := imageChat(s, "Write a Python function that sorts", "input_audio"); got.Code != 422 || embeddings.Load() != before {
		t.Fatal("audio", got.Code, embeddings.Load()-before, got.Body.String())
	}
}

// The input kinds are read on the three surfaces, in earlier turns and
// inside tool results.
func TestRequestModalitiesOnEverySurface(t *testing.T) {
	for _, tc := range []struct {
		capability, field, raw string
		want                   inputModalities
	}{
		{"chat", "messages", `[{"role":"user","content":"plain"}]`, 0},
		{"chat", "messages", `[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/y.png"}}]},{"role":"assistant","content":"ok"},{"role":"user","content":"and now?"}]`, modalityImage},
		{"chat", "messages", `[{"role":"tool","tool_call_id":"c","content":[{"type":"file","file":{"file_id":"f"}}]},{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"x","format":"wav"}}]}]`, modalityFile | modalityAudio},
		{"messages", "messages", `[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"x"}}]}]}]`, modalityImage},
		{"messages", "messages", `[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"x"}},{"type":"text","text":"sum"}]}]`, modalityFile},
		{"responses", "input", `"just text"`, 0},
		{"responses", "input", `[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"https://x"}]}]`, modalityImage},
		{"responses", "input", `[{"type":"function_call_output","call_id":"c","output":[{"type":"input_file","file_id":"f"}]}]`, modalityFile},
		{"chat", "messages", `not json`, 0},
		// A tool's own arguments are not parts, and text that quotes JSON is text.
		{"messages", "messages", `[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"save","input":{"type":"image","nested":[{"type":"file"}]}}]},{"role":"user","content":"see {\"type\":\"image_url\"}"}]`, 0},
		{"responses", "input", `[{"type":"computer_call_output","call_id":"c","output":{"type":"computer_screenshot","image_url":"data:image/png;base64,AAAA"}}]`, modalityImage},
		// Escapes in the member name or in the type decode to the same
		// part; an escaped "input" is still a tool's own arguments, and
		// text that quotes an escaped part is still text.
		{"chat", "messages", `[{"role":"user","content":[{"ty\u0070e":"image_url","image_url":{"url":"https://x/y.png"}}]}]`, modalityImage},
		{"chat", "messages", `[{"role":"user","content":[{"type":"image\u005furl","image_url":{"url":"https://x/y.png"}}]}]`, modalityImage},
		{"chat", "messages", `[{"role":"user","content":[{"\u0074\u0079\u0070\u0065":"\u0066ile","file":{"file_id":"f"}}]}]`, modalityFile},
		{"messages", "messages", `[{"role":"user","content":[{"type":"im\u0061ge","source":{"type":"base64","media_type":"image/png","data":"x"}}]}]`, modalityImage},
		{"responses", "input", `[{"type":"message","role":"user","content":[{"type":"input\u005Fimage","image_url":"https://x"}]}]`, modalityImage},
		{"messages", "messages", `[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"save","in\u0070ut":{"type":"image"}}]},{"role":"user","content":"see {\"ty\\u0070e\":\"image_url\"}"}]`, 0},
		{"chat", "messages", `[{"role":"user","content":[{"type":"image\uZZZZurl"}]}]`, 0},
		// Modality routing moves a request only for a kind an alias can
		// declare: a type it does not know is not one.
		{"chat", "messages", `[{"role":"user","content":[{"type":"video_url","video_url":{"url":"https://x/v.mp4"}},{"image_url":{"url":"https://x/y.png"}}]}]`, 0},
		// A stored prompt's variables are Responses input.
		{"responses", "prompt", `{"id":"pmpt_1","variables":{"city":"Lisbon","photo":{"type":"input_image","image_url":"https://x/y.png"},"doc":{"type":"input_file","file_id":"f"}}}`, modalityImage | modalityFile},
		{"chat", "prompt", `{"variables":{"photo":{"type":"input_image"}}}`, 0},
	} {
		if got := requestModalities(tc.capability, map[string]json.RawMessage{tc.field: json.RawMessage(tc.raw)}); got != tc.want {
			t.Errorf("%s %s: %v, want %v", tc.capability, tc.raw, got.names(), tc.want.names())
		}
	}
}

// The scan reads member names and the value after "type", never the text
// of a prompt or the bytes of an image: a long conversation full of escapes
// costs no allocation, and only an escaped name or type is decoded.
func TestScanPartsDecodesNoContent(t *testing.T) {
	prompt := strings.Repeat(`line one\nline two \"quoted\" a\/b \u00e9 `, 4000)
	image := strings.Repeat(`iVBORw0KGgo\/AAAA`, 20000)
	raw := []byte(`[{"role":"system","content":"` + prompt + `"},{"role":"user","content":[{"type":"text","text":"` + prompt + `"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + image + `"}}]}]`)
	if len(raw) < 500_000 || !json.Valid(raw) {
		t.Fatal("fixture", len(raw))
	}
	var got inputModalities
	if allocs := testing.AllocsPerRun(20, func() { got = scanParts(raw) }); allocs != 0 || got&modalityImage == 0 {
		t.Fatalf("scanning %d bytes of escaped content: %v allocations, found %v", len(raw), allocs, got.names())
	}
	// One short escaped name and type: those two are decoded, at a small
	// fixed cost that the 200 KB of text beside them does not change.
	escaped := []byte(`[{"role":"user","content":[{"type":"text","text":"` + prompt + `"},{"ty\u0070e":"image\u005furl"}]}]`)
	if allocs := testing.AllocsPerRun(20, func() { got = scanParts(escaped) }); allocs > 16 || got&modalityImage == 0 {
		t.Fatalf("an escaped name and type: %v allocations, found %v", allocs, got.names())
	}
}

// A declaration on the alias wins; else the catalogs that enumerate input
// rule a kind out, the cost map's derived list only names what it has, and
// an alias neither describes is kept.
func TestAliasAcceptsReadsTheDeclarationThenTheRegistry(t *testing.T) {
	c := &config.Config{Models: []config.Model{
		{ID: "declared", InputModalities: []string{"text"}, Targets: []config.Target{{Provider: "p", Model: "vision"}}},
		{ID: "vision", Targets: []config.Target{{Provider: "p", Model: "vision"}}},
		{ID: "text", Targets: []config.Target{{Provider: "p", Model: "text"}}},
		{ID: "costmap", Targets: []config.Target{{Provider: "p", Model: "costmap"}}},
		{ID: "mixed", Targets: []config.Target{{Provider: "p", Model: "vision"}, {Provider: "p", Model: "text"}}},
		{ID: "unlisted", Targets: []config.Target{{Provider: "p", Model: "nowhere"}}},
	}}
	item := func(model string, listings map[string][]string) resolvedPrice {
		r := resolvedPrice{ProviderID: "p", ModelID: model}
		for _, source := range []string{"openrouter", "modelsdev", "cost_map"} {
			r.addModalities(source, listings[source])
		}
		return r
	}
	registry := modalityRegistry{
		priceKey("p", "vision"):  item("vision", map[string][]string{"modelsdev": {"text", "image", "pdf"}, "cost_map": {"text"}}),
		priceKey("p", "text"):    item("text", map[string][]string{"openrouter": {"text"}}),
		priceKey("p", "costmap"): item("costmap", map[string][]string{"cost_map": {"text"}}),
	}
	for _, tc := range []struct {
		alias   string
		want    inputModalities
		accepts bool
		source  string
	}{
		{"declared", modalityImage, false, "declared"},
		{"vision", modalityImage | modalityFile, true, "registry"},
		{"vision", modalityAudio, false, "registry"},
		{"text", modalityImage, false, "registry"},
		{"costmap", modalityImage, true, "unknown"},
		{"mixed", modalityImage, false, "registry"},
		{"unlisted", modalityAudio, true, "unknown"},
	} {
		if accepts, source := aliasAccepts(c, registry, tc.alias, tc.want); accepts != tc.accepts || source != tc.source {
			t.Errorf("%s %v: %v %s", tc.alias, tc.want.names(), accepts, source)
		}
	}
}

// The routing test takes modalities without content and shows every alias
// the gate looked at.
func TestAutoRouteAdminTestShowsTheModalityGate(t *testing.T) {
	s, _, _ := autoRouteFixture(t)
	token := "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("x", 40))
	c := s.config.Load()
	c.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	c.Features["ui"] = true
	for i := range c.Models {
		if c.Models[i].ID == "coder" {
			c.Models[i].InputModalities = []string{"text"}
		}
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"token":"`+token+`"}`)))
	admin := w.Result().Cookies()[0].String()
	csrf := strings.Split(admin, ".")[1]
	if got := adminWrite(s, "/api/admin/auto-routes/test", admin, csrf, `{"model":"auto","text":"please fix this function","modalities":["image"]}`); got.Code != 400 {
		t.Fatal("modalities without modality_routing", got.Code)
	}
	c.Models[len(c.Models)-1].AutoRoute.ModalityRouting = true
	if got := adminWrite(s, "/api/admin/auto-routes/test", admin, csrf, `{"model":"auto","text":"x","modalities":["video"]}`); got.Code != 400 {
		t.Fatal("unknown modality", got.Code)
	}
	got := adminWrite(s, "/api/admin/auto-routes/test", admin, csrf, `{"model":"auto","text":"please fix this function","modalities":["image"]}`)
	var d autoRouteDecision
	json.Unmarshal(got.Body.Bytes(), &d)
	if got.Code != 200 || d.Route != "default" || d.Reason != "modality_escalation" || d.Modality == nil || d.Modality.From != "code" || len(d.Modality.Checked) != 2 || d.Modality.Checked[0].Source != "declared" || d.Modality.Checked[0].Accepts || !d.Modality.Checked[1].Accepts {
		t.Fatal(got.Code, got.Body.String())
	}
}

func TestInputModalitiesValidation(t *testing.T) {
	s, _, _ := autoRouteFixture(t)
	c := s.config.Load()
	coder := &c.Models[slices.IndexFunc(c.Models, func(m config.Model) bool { return m.ID == "coder" })]
	for _, bad := range [][]string{{"video"}, {"text", "text"}, {"Image"}} {
		coder.InputModalities = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "input_modalities") {
			t.Errorf("%v: %v", bad, err)
		}
	}
	coder.InputModalities = []string{"text", "image", "audio", "file"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// A router takes what its routed aliases take; it declares nothing.
	c.Models[len(c.Models)-1].InputModalities = []string{"text"}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "declares no input_modalities") {
		t.Fatal("router declared input", err)
	}
	c.Models[len(c.Models)-1].InputModalities = nil
}
