package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

const systemOneRequest = `{"model":"public","state":{"text":"Customer requests a refund"},"questions":{"refund":{"type":"noul","instructions":"Is this a refund request?"},"priority":{"type":"choice","criteria":{"low":"Can wait","high":"Act today"}}}}`

func TestSystemOneManagementAndAdaptersWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	var typesafeCalls, cloudflareCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Request-Id") != "systemone-request-1" || r.Header.Get("traceparent") == "" {
			t.Errorf("correlation missing: %q %q", r.Header.Get("X-Request-Id"), r.Header.Get("traceparent"))
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body["state"]) != `{"text":"Customer requests a refund"}` || len(body["questions"]) == 0 {
			t.Errorf("native fields changed: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/systemone":
			typesafeCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer typesafe-secret" || string(body["model"]) != `"jev"` {
				t.Errorf("TypeSafe auth/model: %q %s", r.Header.Get("Authorization"), body["model"])
			}
			_, _ = io.WriteString(w, `{"model":"jev","answers":{"refund":true,"priority":"high"},"usage":{"input_tokens":8,"output_tokens":2}}`)
		case "/client/v4/accounts/account-id/ai/run/@cf/cloudflare/clef":
			cloudflareCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer cloudflare-secret" || string(body["model"]) != `"clef"` {
				t.Errorf("Cloudflare auth/model: %q %s", r.Header.Get("Authorization"), body["model"])
			}
			_, _ = io.WriteString(w, `{"success":true,"result":{"model":"clef","answers":{"refund":true,"priority":"high"},"usage":{"input_tokens":9,"output_tokens":3}},"errors":[],"messages":[]}`)
		default:
			t.Errorf("unexpected upstream path %q", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	t.Setenv("TEST_SYSTEMONE_DATABASE_URL", databaseURL)
	t.Setenv("TEST_SYSTEMONE_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	s.base.Storage.DatabaseURLEnv = "TEST_SYSTEMONE_DATABASE_URL"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_SYSTEMONE_ENCRYPTION_KEY"
	s.base.Features["provider_management"] = true
	s.base.Features["admin_model_editor"] = true
	s.base.Features["systemone_decisions"] = true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	addProvider := func(id, protocol, url, secret string) {
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": map[string]string{"id": id, "protocol": protocol, "base_url": url}, "secret": secret})
		if got := adminProviderRequest(s, "PUT", "/api/admin/providers/"+id, cookie, csrf, string(body)); got.Code != 201 {
			t.Fatalf("provider %s = %d %s", id, got.Code, got.Body.String())
		}
	}
	addProvider("typesafe", "systemone", upstream.URL+"/v1", "typesafe-secret")
	addProvider("cloudflare", "cloudflare_ai", upstream.URL+"/client/v4/accounts/account-id", "cloudflare-secret")
	if got := adminGet(s, "/api/admin/config", cookie); got.Code != 200 || strings.Contains(got.Body.String(), "typesafe-secret") || strings.Contains(got.Body.String(), "cloudflare-secret") {
		t.Fatalf("provider secrets exposed: %d %s", got.Code, got.Body.String())
	}
	setModel := func(provider, model string) {
		addTestTextPrices(s.base, provider, model)
		addTestTextPrices(s.config.Load(), provider, model)
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": map[string]any{"id": "public", "capabilities": []string{"systemone"}, "targets": []map[string]string{{"provider": provider, "model": model}}}})
		if got := adminProviderRequest(s, "PUT", "/api/admin/models/public", cookie, csrf, string(body)); got.Code != 200 {
			t.Fatalf("model %s = %d %s", provider, got.Code, got.Body.String())
		}
	}
	request := func(body, scope string) *httptest.ResponseRecorder {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{scope} })
		r := httptest.NewRequest("POST", "/v1/systemone", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", "systemone-request-1")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	setModel("typesafe", "jev")
	if got := request(systemOneRequest, "route:models"); got.Code != 403 {
		t.Fatalf("scope denied = %d", got.Code)
	}
	for _, invalid := range []string{
		`{"model":"public","state":"","questions":{"q":{"type":"noul","instructions":"yes?"}}}`,
		`{"model":"public","state":"text","questions":{"q":{"type":"box","criteria":{}}}}`,
		`{"model":"public","state":"text","questions":{"q":{"type":"choice","criteria":{}}}}`,
		`{"model":"public","state":"text","questions":{}}`,
		`{"model":"public","state":"text","questions":{"q":{"type":"noul","instructions":"yes?"}},"stream":true}`,
	} {
		if got := request(invalid, "route:systemone"); got.Code != 400 {
			t.Fatalf("invalid body = %d %s", got.Code, invalid)
		}
	}
	if got := request(strings.TrimSuffix(systemOneRequest, "}")+`,"assets":[{"type":"image"}]}`, "route:systemone"); got.Code != 422 {
		t.Fatalf("media = %d", got.Code)
	}
	if typesafeCalls.Load() != 0 {
		t.Fatalf("invalid requests reached provider: %d", typesafeCalls.Load())
	}
	if got := request(systemOneRequest, "route:systemone"); got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "typesafe" || !strings.Contains(got.Body.String(), `"input_tokens":8`) {
		t.Fatalf("TypeSafe = %d %s", got.Code, got.Body.String())
	}
	setModel("cloudflare", "clef")
	if got := request(systemOneRequest, "route:systemone"); got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "cloudflare" || strings.Contains(got.Body.String(), `"success"`) || !strings.Contains(got.Body.String(), `"input_tokens":9`) {
		t.Fatalf("Cloudflare = %d %s", got.Code, got.Body.String())
	}
	usage, err := db.Request(ctx, "systemone-request-1")
	if err != nil || usage.Operation != "systemone" || usage.InputTokens == nil {
		t.Fatalf("System One usage = %+v %v", usage, err)
	}
	before := cloudflareCalls.Load()
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["systemone_decisions"] = false })
	if got := request(systemOneRequest, "route:systemone"); got.Code != 404 || cloudflareCalls.Load() != before {
		t.Fatalf("flag denied = %d calls=%d", got.Code, cloudflareCalls.Load())
	}
}

func TestCloudflareSystemOneEnvelopeRejectsMalformedSuccess(t *testing.T) {
	for _, data := range []string{
		`{"success":false,"result":{"model":"clef","answers":{"q":true}}}`,
		`{"success":true,"result":{"model":"clef","answers":{}}}`,
		`{"success":true,"result":null}`,
		`not-json`,
	} {
		response := &http.Response{Body: io.NopCloser(strings.NewReader(data)), Header: http.Header{}}
		if _, err := normalizeCloudflareSystemOne(response); err == nil {
			t.Fatalf("accepted malformed envelope: %s", data)
		}
	}
}

func TestSystemOneFallbackAfterInvalidCloudflareEnvelope(t *testing.T) {
	var firstCalls, secondCalls atomic.Int64
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstCalls.Add(1)
		if r.URL.Path != "/client/v4/accounts/account-id/ai/run/@cf/cloudflare/clef" {
			t.Errorf("Cloudflare path = %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"success":false,"errors":[{"message":"upstream unavailable"}]}`)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalls.Add(1)
		if r.URL.Path != "/v1/systemone" {
			t.Errorf("TypeSafe path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"jev","answers":{"refund":true}}`)
	}))
	defer second.Close()
	s := fixture(t, first.URL+"/client/v4/accounts/account-id", second.URL+"/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["systemone_decisions"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"systemone"} })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].Protocol = "cloudflare_ai" })
	s.config.Load().Models[0].Targets[0].Model = "clef"
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[1].Protocol = "systemone" })
	s.config.Load().Models[0].Targets[1].Model = "jev"
	addTestTextPrices(s.config.Load(), "a", "clef")
	addTestTextPrices(s.config.Load(), "b", "jev")
	r := httptest.NewRequest("POST", "/v1/systemone", strings.NewReader(systemOneRequest))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("X-Gateway-Provider") != "b" || firstCalls.Load() != 1 || secondCalls.Load() != 1 {
		t.Fatalf("fallback = %d %q calls=%d/%d", w.Code, w.Header().Get("X-Gateway-Provider"), firstCalls.Load(), secondCalls.Load())
	}
}

// TypeSafe images, box questions and long context pass only with
// the client's opt-in header, which reaches TypeSafe and nothing else.
func TestSystemOneTypeSafeOptInsForImagesBoxAndLongContext(t *testing.T) {
	var mu sync.Mutex
	var seen []http.Header
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen, bodies = append(seen, r.Header.Clone()), append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"jev-1.14.0","answers":{"where":{"type":"box","box":{"top":0.1,"bottom":0.9,"left":0.1,"right":0.9},"confidence":0.9}},"usage":{"input_tokens":8,"output_tokens":0}}`)
	}))
	defer upstream.Close()
	clef := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("media reached a Cloudflare target")
	}))
	defer clef.Close()
	s := fixture(t, upstream.URL+"/v1", clef.URL)
	c := s.config.Load()
	c.Features["systemone_decisions"] = true
	c.Providers[0].Protocol = "systemone"
	c.Providers[1].Protocol = "cloudflare_ai"
	c.Models[0].Capabilities = []string{"systemone"}
	c.Models[0].Targets = c.Models[0].Targets[:1]
	c.Models = append(c.Models, config.Model{ID: "clef", Capabilities: []string{"systemone"}, Targets: []config.Target{{Provider: "b", Model: "clef"}}})
	gatewaytest.PriceModels(c)
	c.Keys[0].AllowedModels = []string{"public", "clef"}
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfake"))
	send := func(model string, body map[string]any, headers map[string]string) *httptest.ResponseRecorder {
		body["model"] = model
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", "/v1/systemone", strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	image := func() map[string]any {
		return map[string]any{"state": "Photo: {img}", "assets": map[string]any{"{img}": map[string]string{"type": "image", "format": "png", "data_base64": png}}, "questions": map[string]any{"where": map[string]string{"type": "box", "instructions": "Locate the red square"}}}
	}
	optIn := map[string]string{"TypeSafe-Danger-Zone-Images": "true"}
	if w := send("public", image(), nil); w.Code != 422 || len(seen) != 0 {
		t.Fatalf("images without opt-in: %d %s", w.Code, w.Body)
	}
	if w := send("public", map[string]any{"state": "x", "questions": map[string]any{"where": map[string]string{"type": "box"}}}, nil); w.Code != 400 {
		t.Fatalf("box without opt-in: %d", w.Code)
	}
	if w := send("public", image(), optIn); w.Code != 200 || !strings.Contains(w.Body.String(), `"type":"box"`) {
		t.Fatalf("opted-in image: %d %s", w.Code, w.Body)
	}
	if seen[0].Get("TypeSafe-Danger-Zone-Images") != "true" || seen[0].Get("TypeSafe-Danger-Zone-Long-Context") != "" || !strings.Contains(bodies[0], `"data_base64"`) {
		t.Fatalf("opt-in not forwarded as sent: %v", seen[0])
	}
	for name, mutate := range map[string]func(map[string]any){
		"gif": func(b map[string]any) { b["assets"].(map[string]any)["{img}"].(map[string]string)["format"] = "gif" },
		"not b64": func(b map[string]any) {
			b["assets"].(map[string]any)["{img}"].(map[string]string)["data_base64"] = "%%%"
		},
		"multipart": func(b map[string]any) { b["assets"].(map[string]any)["{img}"].(map[string]string)["part"] = "file1" },
		"audio":     func(b map[string]any) { b["audio"] = []string{"x"} },
	} {
		b := image()
		mutate(b)
		if w := send("public", b, optIn); w.Code != 422 {
			t.Errorf("%s accepted: %d", name, w.Code)
		}
	}
	if w := send("clef", image(), optIn); w.Code != 422 || !strings.Contains(w.Body.String(), "only by TypeSafe") {
		t.Fatalf("media sent to Cloudflare: %d %s", w.Code, w.Body)
	}
	before := len(seen)
	text := map[string]any{"state": "long text", "questions": map[string]any{"q": map[string]string{"type": "noul", "instructions": "Is it long?"}}}
	if w := send("public", text, map[string]string{"TypeSafe-Danger-Zone-Long-Context": "TRUE", "TypeSafe-Danger-Zone-Images": "false"}); w.Code != 200 {
		t.Fatalf("long context: %d", w.Code)
	}
	if h := seen[before]; h.Get("TypeSafe-Danger-Zone-Long-Context") != "true" || h.Get("TypeSafe-Danger-Zone-Images") != "" {
		t.Fatalf("long-context forwarding: %v", h)
	}
}

// The opt-in headers are TypeSafe's: a translated call to an OpenAI
// decisions target must not carry them.
func TestTypeSafeOptInsStayOffOtherProviders(t *testing.T) {
	var got http.Header
	openai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"luna","answers":[{"type":"predicate","name":"q","probability":0.9}],"usage":{"input_tokens":5,"output_tokens":0,"total_tokens":5}}`)
	}))
	defer openai.Close()
	s := fixture(t, openai.URL+"/v1")
	c := s.config.Load()
	c.Features["systemone_decisions"], c.Features["openai_decisions"], c.Features["decision_translation"] = true, true, true
	c.Models[0].Capabilities = []string{"systemone", "decisions"}
	r := httptest.NewRequest("POST", "/v1/systemone", strings.NewReader(`{"model":"public","state":"text","questions":{"q":{"type":"noul","instructions":"Is it long?"}}}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("TypeSafe-Danger-Zone-Long-Context", "true")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || got == nil {
		t.Fatalf("translated call: %d %s", w.Code, w.Body)
	}
	if got.Get("TypeSafe-Danger-Zone-Long-Context") != "" {
		t.Fatal("TypeSafe opt-in leaked to an OpenAI target")
	}
}

func TestSystemOneModelDiscovery(t *testing.T) {
	kind, endpoint, err := discoveryTarget(&config.Provider{Protocol: "systemone", BaseURL: "https://api.typesafe.ai/v1"})
	if err != nil || kind != "systemone" || endpoint != "https://api.typesafe.ai/v1/models" {
		t.Fatal(kind, endpoint, err)
	}
	models, err := parseSystemOneModels([]byte(`{"models":[{"name":"jev-latest","description":"latest","release_date":"2026-09-10"},{"name":""}]}`))
	if err != nil || len(models) != 1 || models[0].ID != "jev-latest" {
		t.Fatal(models, err)
	}
	// vLLM Semantic Router lists the same shape beside an OpenAI "data"
	// list; no vendor is named, since the shape is not TypeSafe's alone.
	models, err = parseCatalog("systemone", []byte(`{"data":[{"id":"vllm-sr/d3-flash","object":"model"}],"models":[{"name":"vllm-sr/d3-flash","description":"d3-flash (9B) decision model"}],"object":"list"}`))
	if err != nil || len(models) != 1 || models[0].ID != "vllm-sr/d3-flash" || models[0].Provider != "" || models[0].Source != "systemone" {
		t.Fatal(models, err)
	}
	for _, bad := range []string{`{"data":[{"id":"x"}]}`, `{"models":[]}`, `not json`} {
		if _, err := parseSystemOneModels([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestSystemOneProviderPath(t *testing.T) {
	for base, want := range map[string]string{
		"https://openrouter.ai/api/alpha":  "/decisions",
		"https://openrouter.ai/api/alpha/": "/decisions",
		"https://openrouter.ai/api/v1":     "",
		"https://api.typesafe.ai/v1":       "",
		"http://openrouter.ai/api/alpha":   "",
	} {
		if got := systemOneProviderPath(&config.Provider{Protocol: "systemone", BaseURL: base}); got != want {
			t.Errorf("%s: %q", base, got)
		}
	}
	if got := systemOneProviderPath(&config.Provider{Protocol: "openai", BaseURL: "https://openrouter.ai/api/alpha"}); got != "" {
		t.Errorf("non-System One protocol got %q", got)
	}
}

// OpenRouter answered an image request with 200 while ignoring the image, so
// media goes only to TypeSafe itself and is refused before any OpenRouter call.
func TestSystemOneMediaRefusedForOpenRouter(t *testing.T) {
	s := fixture(t, "https://openrouter.ai/api/alpha")
	c := s.config.Load()
	c.Features["systemone_decisions"] = true
	c.Providers[0].Protocol = "systemone"
	c.Models[0].Capabilities = []string{"systemone"}
	body := `{"model":"public","state":"Photo: {img}","assets":{"{img}":{"type":"image","format":"png","data_base64":"iVBORw0KGgo="}},"questions":{"where":{"type":"box"}}}`
	r := httptest.NewRequest("POST", "/v1/systemone", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("TypeSafe-Danger-Zone-Images", "true")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "only by TypeSafe") {
		t.Fatalf("media reached OpenRouter: %d %s", w.Code, w.Body)
	}
	for base, want := range map[string]bool{"https://api.typesafe.ai/v1": true, "https://openrouter.ai/api/alpha": false} {
		if got := typeSafeDirect(&config.Provider{Protocol: "systemone", BaseURL: base}); got != want {
			t.Errorf("%s: direct=%v", base, got)
		}
	}
	if typeSafeDirect(&config.Provider{Protocol: "cloudflare_ai", BaseURL: "https://api.cloudflare.com/client/v4/accounts/a"}) {
		t.Error("Cloudflare treated as TypeSafe")
	}
}

type captureTransport struct {
	mu   sync.Mutex
	reqs []*http.Request
	body string
}

func (c *captureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.reqs = append(c.reqs, r)
	c.mu.Unlock()
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(c.body)), Request: r}, nil
}

func TestTypeSafeOptInsNeverReachOpenRouter(t *testing.T) {
	s := fixture(t, "https://openrouter.ai/api/alpha")
	capture := &captureTransport{body: `{"model":"typesafe/jev-1.14","answers":{"q":{"type":"noul","noul":0.9}},"usage":{"input_tokens":5,"output_tokens":1}}`}
	s.client = &http.Client{Transport: capture}
	s.clientHTTP1 = s.client
	c := s.config.Load()
	c.Features["systemone_decisions"] = true
	c.Providers[0].Protocol = "systemone"
	c.Models[0].Capabilities = []string{"systemone"}
	r := httptest.NewRequest("POST", "/v1/systemone", strings.NewReader(`{"model":"public","state":"text","questions":{"q":{"type":"noul","instructions":"Is it long?"}}}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("TypeSafe-Danger-Zone-Long-Context", "true")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || len(capture.reqs) != 1 {
		t.Fatalf("OpenRouter call: %d %s", w.Code, w.Body)
	}
	got := capture.reqs[0]
	if got.URL.String() != "https://openrouter.ai/api/alpha/decisions" || got.Header.Get("TypeSafe-Danger-Zone-Long-Context") != "" {
		t.Fatalf("OpenRouter request %s with opt-in %q", got.URL, got.Header.Get("TypeSafe-Danger-Zone-Long-Context"))
	}
}
