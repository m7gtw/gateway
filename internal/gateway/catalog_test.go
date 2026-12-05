package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProviderCatalogParsers(t *testing.T) {
	cases := []struct{ source, body, id string }{
		{"openrouter", `{"data":[{"id":"lab/model","name":"Model","context_length":8192,"architecture":{"input_modalities":["text","image"]},"pricing":{"prompt":"0.000001"},"supported_parameters":["temperature"]}]}`, "lab/model"},
		{"deepinfra", `[{"model_name":"lab/other","tags":["text-generation"],"deprecated":null,"replaced_by":null}]`, "lab/other"},
		{"cost_map", `{"sample_spec":{"litellm_provider":"example","mode":"chat"},"openai/gpt-test":{"litellm_provider":"openai","mode":"chat","max_input_tokens":128000,"max_tokens":4096,"input_cost_per_token":0.0000025,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0.0000001,"supports_vision":true,"supports_function_calling":true}}`, "openai/gpt-test"},
	}
	for _, tc := range cases {
		models, err := parseCatalog(tc.source, []byte(tc.body))
		if err != nil || len(models) != 1 || models[0].ID != tc.id {
			t.Fatalf("%s: %+v %v", tc.source, models, err)
		}
		if tc.source == "cost_map" && (models[0].Provider != "openai" || models[0].Mode != "chat" || models[0].ContextLength == nil || *models[0].ContextLength != 128000 || len(models[0].InputModalities) != 2 || !strings.Contains(string(models[0].Pricing), `"cache_read_input_token_cost"`)) {
			t.Fatalf("cost map metadata lost: %+v", models[0])
		}
	}
	for _, raw := range []string{`{"data":[]}`, `{"data":{}}`, `{`} {
		if _, err := parseCatalog("openrouter", []byte(raw)); err == nil {
			t.Fatalf("accepted invalid catalog %q", raw)
		}
	}
	for _, raw := range []string{`{}`, `{"sample_spec":{"litellm_provider":"example","mode":"chat"}}`, `{bad`, `{"broken":null}`} {
		if _, err := parseCatalog("cost_map", []byte(raw)); err == nil {
			t.Fatalf("accepted invalid cost map %q", raw)
		}
	}
}

func TestCatalogSlowSourceDoesNotBlockOtherSources(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["external_model_catalog"] = true })
	started, release, slowDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "raw.githubusercontent.com" {
			close(started)
			<-release
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"lab/model":{"litellm_provider":"lab","mode":"chat"}}`)), Header: make(http.Header)}, nil
		}
		if r.URL.Host != "openrouter.ai" {
			t.Errorf("unexpected catalog source %s", r.URL.Host)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"lab/model"}]}`)), Header: make(http.Header)}, nil
	})
	go func() {
		defer close(slowDone)
		if got := adminGet(s, "/api/admin/catalog/models?source=cost_map", cookie); got.Code != 200 {
			t.Errorf("cost map fetch = %d", got.Code)
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("slow catalog fetch never started")
	}
	fastDone := make(chan int, 1)
	go func() { fastDone <- adminGet(s, "/api/admin/catalog/models?source=openrouter", cookie).Code }()
	select {
	case status := <-fastDone:
		if status != 200 {
			t.Errorf("other source = %d", status)
		}
	case <-time.After(time.Second):
		t.Error("slow source blocked unrelated source")
	}
	close(release)
	<-slowDone
}

func TestCatalogFetchBoundsAndFixedOrigin(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "openrouter.ai" {
			t.Fatalf("unexpected host %s", r.URL.Host)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"lab/model"}]}`)), Header: make(http.Header)}, nil
	})}
	snapshot, err := fetchCatalog(context.Background(), client, "openrouter", catalogURLs["openrouter"], catalogAuth{})
	if err != nil || len(snapshot.Models) != 1 || snapshot.FetchedAt.IsZero() {
		t.Fatalf("snapshot = %+v %v", snapshot, err)
	}
	client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(strings.Repeat("a", (16<<20)+2))), Header: make(http.Header)}, nil
	})
	if _, err := fetchCatalog(context.Background(), client, "openrouter", catalogURLs["openrouter"], catalogAuth{}); err == nil {
		t.Fatal("oversize catalog accepted")
	}
}

func TestCostMapCatalogModalitiesAndMissingRates(t *testing.T) {
	models, err := parseCatalog("cost_map", []byte(`{"b":{"litellm_provider":"lab","mode":"audio_transcription","max_tokens":1024},"a":{"litellm_provider":"lab","mode":"image_generation","input_cost_per_image":0.04},"invalid":{"mode":"chat"}}`))
	if err != nil || len(models) != 2 || models[0].ID != "a" || models[1].ID != "b" {
		t.Fatalf("sorted usable models = %+v %v", models, err)
	}
	if models[0].OutputModalities[0] != "image" || !strings.Contains(string(models[0].Pricing), `"input_cost_per_image"`) || models[1].InputModalities[0] != "audio" || len(models[1].Pricing) != 0 {
		t.Fatalf("modalities/prices = %+v", models)
	}
}

func TestAccountCatalogMetadataAndMalformedResponses(t *testing.T) {
	groq, err := parseCatalog("groq", []byte(`{"data":[{"id":"llama-test","owned_by":"groq","context_window":131072,"active":false}]}`))
	if err != nil || len(groq) != 1 || groq[0].ContextLength == nil || *groq[0].ContextLength != 131072 || groq[0].Active == nil || *groq[0].Active || len(groq[0].Pricing) != 0 {
		t.Fatalf("Groq metadata: %+v %v", groq, err)
	}
	xai, err := parseCatalog("xai", []byte(`{"data":[{"id":"grok-test","aliases":["grok-latest"],"context_length":256000,"prompt_text_token_price":12500,"completion_text_token_price":25000,"prompt_text_token_price_long_context":25000,"long_context_threshold":128000}]}`))
	if err != nil || len(xai) != 1 || xai[0].Tags[0] != "grok-latest" || xai[0].ContextLength == nil || *xai[0].ContextLength != 256000 || !strings.Contains(string(xai[0].Pricing), `"long_context_threshold"`) {
		t.Fatalf("xAI metadata: %+v %v", xai, err)
	}
	for _, source := range []string{"groq", "xai"} {
		for _, body := range []string{`{}`, `{"data":[]}`, `{"data":[{}]}`, `{bad`} {
			if _, err := parseCatalog(source, []byte(body)); err == nil {
				t.Errorf("%s accepted %q", source, body)
			}
		}
	}
}

func TestAuthenticatedCatalogUsesOnlyMatchingProviderAndInvalidatesRotatedSecret(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["external_model_catalog"] = true
	c.Features["authenticated_provider_catalog"] = true
	c.Providers = append(c.Providers, config.Provider{ID: "spoof", Protocol: "openai", BaseURL: "https://api.x.ai.evil.test/v1", APIKey: "leak"})
	var calls int
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != catalogURLs["xai"] || r.Header.Get("Authorization") != "Bearer secret-"+string(rune('0'+calls)) {
			t.Errorf("request %d leaked or wrong: %s %s", calls, r.URL, r.Header.Get("Authorization"))
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"grok-test"}]}`)), Header: make(http.Header)}, nil
	})
	if got := adminGet(s, "/api/admin/catalog/models?source=xai", cookie); got.Code != 409 || calls != 0 {
		t.Fatalf("unmatched provider: %d, calls %d", got.Code, calls)
	}
	c.Providers = append(c.Providers, config.Provider{ID: "xai", Protocol: "openai", BaseURL: "https://api.x.ai/v1/", APIKey: "secret-1"})
	for _, wantCalls := range []int{1, 1, 2} {
		if wantCalls == 2 {
			c.Providers[len(c.Providers)-1].APIKey = "secret-2"
		}
		got := adminGet(s, "/api/admin/catalog/models?source=xai", cookie)
		if got.Code != 200 || calls != wantCalls || got.Header().Get("Cache-Control") != "private, no-store" || strings.Contains(got.Body.String(), "secret-") {
			t.Fatalf("catalog response %d: %d calls %d body %s", wantCalls, got.Code, calls, got.Body.String())
		}
		var snapshot catalogSnapshot
		if err := json.Unmarshal(got.Body.Bytes(), &snapshot); err != nil || snapshot.CredentialDigest != "" {
			t.Fatalf("digest exposed: %+v %v", snapshot, err)
		}
	}
	c.Features["authenticated_provider_catalog"] = false
	if got := adminGet(s, "/api/admin/catalog/models?source=xai", cookie); got.Code != 404 || calls != 2 {
		t.Fatalf("flag off: %d, calls %d", got.Code, calls)
	}
}

func TestAuthenticatedCatalogRequiresConnectionSelectionAndIsolatesSnapshots(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["external_model_catalog"] = true
	c.Features["authenticated_provider_catalog"] = true
	c.Providers = append(c.Providers,
		config.Provider{ID: "openai-a", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "secret-a"},
		config.Provider{ID: "openai-b", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "secret-b"},
	)
	calls := 0
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != catalogURLs["openai"] {
			t.Errorf("unexpected URL %s", r.URL)
		}
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer secret-")
		if key != "a" && key != "b" {
			t.Errorf("unexpected credential used")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"model-` + key + `"}]}`)), Header: make(http.Header)}, nil
	})
	for _, path := range []string{
		"/api/admin/catalog/models?source=openai",
		"/api/admin/catalog/models?source=openai&provider_id=unknown",
	} {
		if got := adminGet(s, path, cookie); got.Code != 409 || calls != 0 {
			t.Fatalf("ambiguous or unknown provider: %d calls %d", got.Code, calls)
		}
	}
	for _, tc := range []struct{ id, model string }{{"openai-a", "model-a"}, {"openai-b", "model-b"}, {"openai-a", "model-a"}} {
		got := adminGet(s, "/api/admin/catalog/models?source=openai&provider_id="+tc.id, cookie)
		if got.Code != 200 || !strings.Contains(got.Body.String(), tc.model) || strings.Contains(got.Body.String(), "secret-") {
			t.Fatalf("%s catalog: %d %s", tc.id, got.Code, got.Body.String())
		}
	}
	if calls != 2 {
		t.Fatalf("connection cache isolation failed, fetches %d", calls)
	}
}

func TestAccountCatalogRejectsRedirectBeforeCredentialCanTravel(t *testing.T) {
	called := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		called++
		if r.URL.Host != "api.groq.com" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://attacker.invalid/collect"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	if _, err := fetchCatalog(context.Background(), client, "groq", catalogURLs["groq"], catalogAuth{Key: "secret"}); err == nil || called != 1 {
		t.Fatalf("redirect accepted: %v, calls %d", err, called)
	}
}

func TestNativeAccountCatalogsUseOfficialAuthenticationAndCompletePagination(t *testing.T) {
	openai, err := parseCatalog("openai", []byte(`{"data":[{"id":"gpt-test","owned_by":"openai","shutdown_date":"2026-12-31"}]}`))
	if err != nil || len(openai) != 1 || openai[0].Provider != "openai" || openai[0].ShutdownDate != "2026-12-31" || len(openai[0].Pricing) != 0 {
		t.Fatalf("OpenAI metadata: %+v %v", openai, err)
	}
	var anthropicCalls int
	anthropicClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		anthropicCalls++
		if r.URL.Host != "api.anthropic.com" || r.Header.Get("x-api-key") != "claude-secret" || r.Header.Get("Authorization") != "" || r.Header.Get("anthropic-version") != "2023-06-01" || r.URL.Query().Get("limit") != "1000" {
			t.Errorf("Anthropic request %d: %s %v", anthropicCalls, r.URL, r.Header)
		}
		body := `{"data":[{"id":"claude-a","display_name":"Claude A","max_input_tokens":200000,"lifecycle":"deprecated","capabilities":{"image_input":{"supported":true}}}],"has_more":true,"last_id":"claude-a"}`
		if anthropicCalls == 2 {
			if r.URL.Query().Get("after_id") != "claude-a" {
				t.Errorf("missing Anthropic cursor: %s", r.URL)
			}
			body = `{"data":[{"id":"claude-b","lifecycle":"retired"}],"has_more":false}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	snapshot, err := fetchCatalog(context.Background(), anthropicClient, "anthropic", catalogURLs["anthropic"], catalogAuth{Key: "claude-secret", APIVersion: "2023-06-01"})
	if err != nil || anthropicCalls != 2 || len(snapshot.Models) != 2 || snapshot.Models[0].ContextLength == nil || *snapshot.Models[0].ContextLength != 200000 || string(snapshot.Models[0].Deprecated) != `"true"` || snapshot.Models[1].Active == nil || *snapshot.Models[1].Active {
		t.Fatalf("Anthropic pages: %+v %v, calls %d", snapshot, err, anthropicCalls)
	}
	var geminiCalls int
	geminiClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		geminiCalls++
		if r.URL.Host != "generativelanguage.googleapis.com" || r.Header.Get("x-goog-api-key") != "gemini-secret" || r.Header.Get("Authorization") != "" || r.URL.Query().Get("key") != "" || r.URL.Query().Get("pageSize") != "1000" {
			t.Errorf("Gemini request %d: %s %v", geminiCalls, r.URL, r.Header)
		}
		body := `{"models":[{"name":"models/gemini-a","displayName":"Gemini A","inputTokenLimit":1048576,"supportedGenerationMethods":["generateContent"]}],"nextPageToken":"a/b+"}`
		if geminiCalls == 2 {
			if r.URL.Query().Get("pageToken") != "a/b+" {
				t.Errorf("missing encoded Gemini cursor: %s", r.URL)
			}
			body = `{"models":[{"name":"models/gemini-b","supportedGenerationMethods":["embedContent"]}]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	snapshot, err = fetchCatalog(context.Background(), geminiClient, "gemini", catalogURLs["gemini"], catalogAuth{Key: "gemini-secret"})
	if err != nil || geminiCalls != 2 || len(snapshot.Models) != 2 || snapshot.Models[0].ID != "gemini-a" || snapshot.Models[0].Name != "Gemini A" || snapshot.Models[0].ContextLength == nil || *snapshot.Models[0].ContextLength != 1048576 || snapshot.Models[1].Tags[0] != "embedContent" {
		t.Fatalf("Gemini pages: %+v %v, calls %d", snapshot, err, geminiCalls)
	}
}

func TestAccountPaginationFailsClosedOnInvalidOrRepeatedCursor(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[{"name":"models/gemini-a"}],"nextPageToken":"same"}`)), Header: make(http.Header)}, nil
	})}
	if _, err := fetchCatalog(context.Background(), client, "gemini", catalogURLs["gemini"], catalogAuth{Key: "secret"}); err == nil {
		t.Fatal("repeated cursor yielded a partial catalog")
	}
	calls := 0
	client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 2 {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(`{"error":"unavailable"}`)), Header: make(http.Header)}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[{"name":"models/gemini-a"}],"nextPageToken":"next"}`)), Header: make(http.Header)}, nil
	})
	if _, err := fetchCatalog(context.Background(), client, "gemini", catalogURLs["gemini"], catalogAuth{Key: "secret"}); err == nil || calls != 2 {
		t.Fatalf("partial catalog published after page failure: %v, calls %d", err, calls)
	}
	if _, _, err := parseAnthropicCatalog([]byte(`{"data":[{"id":"claude-a"}],"has_more":true}`)); err == nil {
		t.Fatal("Anthropic page without last_id accepted")
	}
	if _, _, err := parseGeminiCatalog([]byte(`{"models":[{"name":"https://attacker.invalid/x"}]}`)); err == nil {
		t.Fatal("Gemini foreign model name accepted")
	}
}

func TestCatalogConnectionRequiresNativeProtocolAndOfficialBase(t *testing.T) {
	c := &config.Config{Providers: []config.Provider{
		{ID: "fake-anthropic", Protocol: "openai", BaseURL: "https://api.anthropic.com/v1", APIKey: "wrong"},
		{ID: "fake-gemini", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com.evil.test/v1beta", APIKey: "wrong"},
		{ID: "anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1/", APIKey: "claude-key", APIVersion: "2026-10-21"},
		{ID: "gemini", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta", APIKey: "gemini-key"},
	}}
	if got := catalogConnections(c, "anthropic"); len(got) != 1 || got[0].ID != "anthropic" || got[0].Auth.Key != "claude-key" || got[0].Auth.APIVersion != "2026-10-21" {
		t.Fatalf("Anthropic connection = %+v", got)
	}
	if got := catalogConnections(c, "gemini"); len(got) != 1 || got[0].Auth.Key != "gemini-key" {
		t.Fatalf("Gemini connection = %+v", got)
	}
	c.Providers = c.Providers[:2]
	if got := catalogConnections(c, "anthropic"); len(got) != 0 {
		t.Fatalf("wrong protocol accepted: %+v", got)
	}
	if got := catalogConnections(c, "gemini"); len(got) != 0 {
		t.Fatalf("lookalike host accepted: %+v", got)
	}
}

func TestCatalogConnectionReadinessDoesNotExposeCredential(t *testing.T) {
	s, cookie := adminFixture(t)
	s.config.Load().Providers = append(s.config.Load().Providers, config.Provider{ID: "catalog-without-key", Protocol: "openai", BaseURL: "https://api.openai.com/v1"})
	got := adminGet(s, "/api/admin/config", cookie)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"id":"catalog-without-key"`) || !strings.Contains(got.Body.String(), `"credential_configured":false`) || strings.Contains(got.Body.String(), "upstream-secret") {
		t.Fatalf("sanitized provider readiness = %d %s", got.Code, got.Body.String())
	}
}

func TestCatalogHandlerPropagatesTraceWithoutChangingAuthorization(t *testing.T) {
	for _, source := range []string{"openrouter", "openai", "anthropic"} {
		t.Run(source, func(t *testing.T) {
			s, cookie := adminFixture(t)
			c := s.config.Load()
			c.Features["external_model_catalog"] = true
			c.Features["authenticated_provider_catalog"] = true
			if source != "openrouter" {
				spec := authenticatedCatalogSources[source]
				c.Providers = append(c.Providers, config.Provider{ID: "trace-catalog", Protocol: spec.Protocol, BaseURL: spec.Base, APIKey: "synthetic-catalog-secret"})
			}
			type observed struct {
				trace, id, auth, apiKey, version string
				span                             telemetry.SpanContext
			}
			var calls []observed
			s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls = append(calls, observed{r.Header.Get("traceparent"), r.Header.Get("X-Request-Id"), r.Header.Get("Authorization"), r.Header.Get("x-api-key"), r.Header.Get("anthropic-version"), telemetry.FromContext(r.Context())})
				body := `{"data":[{"id":"controlled-model"}]}`
				if source == "anthropic" {
					if len(calls) == 1 {
						body = `{"data":[{"id":"first"}],"has_more":true,"last_id":"first"}`
					} else {
						body = `{"data":[{"id":"second"}],"has_more":false}`
					}
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})
			const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
			const id = "trace-catalog-parent"
			send := func() *httptest.ResponseRecorder {
				r := httptest.NewRequest("GET", "/api/v1/admin/catalog/models?source="+source, nil)
				r.Header.Set("Cookie", cookie)
				r.Header.Set("Authorization", "Bearer incoming-must-not-leak")
				r.Header.Set("X-Request-Id", id)
				r.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-00")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				return w
			}
			got := send()
			if got.Code != 200 {
				t.Fatalf("catalog route status%d", got.Code)
			}
			_, rootID, _, ok := telemetry.ParseTraceparent(got.Header().Get("traceparent"))
			if !ok {
				t.Fatal("invalid server span")
			}
			expected := 1
			if source == "anthropic" {
				expected = 2
			}
			if len(calls) != expected {
				t.Fatalf("catalog page count%d", len(calls))
			}
			seen := map[string]bool{rootID: true}
			for _, call := range calls {
				tr, sp, flags, valid := telemetry.ParseTraceparent(call.trace)
				if !valid || tr != trace || flags != "00" || seen[sp] || call.id != id || call.span.ParentID != rootID || call.span.SpanID != sp {
					t.Error("catalog outbound lost trace/request identity or fresh page span")
				}
				seen[sp] = true
				switch source {
				case "openrouter":
					if call.auth != "" || call.apiKey != "" {
						t.Error("public catalog received credential")
					}
				case "openai":
					if call.auth != "Bearer synthetic-catalog-secret" || call.apiKey != "" {
						t.Error("provider credential changed")
					}
				case "anthropic":
					if call.apiKey != "synthetic-catalog-secret" || call.auth != "" || call.version != "2023-06-01" {
						t.Error("Anthropic authorization changed")
					}
				}
			}
			if strings.Contains(got.Body.String(), "secret") || strings.Contains(got.Body.String(), "incoming-must-not-leak") {
				t.Fatal("catalog exposed credentials")
			}
			if send().Code != 200 || len(calls) != expected {
				t.Error("trace propagation changed catalog caching")
			}
		})
	}
}

func TestCatalogTraceHeadersPrecedeConnectionSigningAndRemainPrivateWithoutContext(t *testing.T) {
	parent := telemetry.NewRoot("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	parent.RequestID = "connection-parent"
	for _, withParent := range []bool{true, false} {
		t.Run(map[bool]string{true: "parent", false: "no-context"}[withParent], func(t *testing.T) {
			ctx := context.Background()
			if withParent {
				ctx = telemetry.ContextWithSpan(ctx, parent)
			}
			signed := false
			auth := catalogAuth{Sign: func(r *http.Request) error {
				signed = true
				tr, sp, _, ok := telemetry.ParseTraceparent(r.Header.Get("traceparent"))
				if withParent {
					if !ok || tr != parent.TraceID || sp == parent.SpanID || r.Header.Get("X-Request-Id") != parent.RequestID {
						t.Error("signer did not see final correlation headers")
					}
				} else if r.Header.Get("traceparent") != "" || r.Header.Get("X-Request-Id") != "" {
					t.Error("no context manufactured malformed headers")
				}
				r.Header.Set("Authorization", "Synthetic signed credential")
				return nil
			}}
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Header.Get("Authorization") != "Synthetic signed credential" {
					t.Error("signature changed")
				}
				return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://attacker.invalid/collect"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
			})}
			_, err := fetchCatalogPage(ctx, client, "openai", "https://api.openai.com/v1/models", auth, 4096)
			if err == nil || !signed || calls != 1 {
				t.Fatal("redirect was followed or signer bypassed")
			}
		})
	}
}

// Use real gateway and TLS sockets. The fixture changes only the dial target
// and owns its CA; the URL/Host and provider selection remain the fixed catalog
// contract. It never connects to the public network or weakens TLS verification.
func TestCatalogActualTLSRequestsKeepTraceAuthAndRefuseRedirect(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["external_model_catalog"] = true
	c.Features["authenticated_provider_catalog"] = true
	for _, source := range []string{"openai", "anthropic", "xai"} {
		spec := authenticatedCatalogSources[source]
		c.Providers = append(c.Providers, config.Provider{ID: source, Protocol: spec.Protocol, BaseURL: spec.Base, APIKey: "fixture-provider-key"})
	}
	var mu sync.Mutex
	observed := map[string][]http.Header{}
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		observed[r.Host] = append(observed[r.Host], r.Header.Clone())
		mu.Unlock()
		if r.Header.Get("Cookie") != "" {
			t.Error("admin session leaked to catalog")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Host {
		case "openrouter.ai":
			if r.Header.Get("Authorization") != "" {
				t.Error("public catalog credential leak")
			}
			w.Write([]byte(`{"data":[{"id":"public-fixture"}]}`))
		case "api.openai.com":
			if r.Header.Get("Authorization") != "Bearer fixture-provider-key" {
				t.Error("OpenAI provider credential changed")
			}
			w.Write([]byte(`{"data":[{"id":"account-fixture"}]}`))
		case "api.anthropic.com":
			if r.Header.Get("X-Api-Key") != "fixture-provider-key" || r.Header.Get("Authorization") != "" {
				t.Error("Anthropic credential changed")
			}
			if r.URL.Query().Get("after_id") == "" {
				w.Write([]byte(`{"data":[{"id":"first"}],"has_more":true,"last_id":"first"}`))
			} else {
				w.Write([]byte(`{"data":[{"id":"second"}],"has_more":false}`))
			}
		case "api.x.ai":
			w.Header().Set("Location", "https://attacker.invalid/collect")
			w.WriteHeader(302)
		default:
			t.Error("redirect or unexpected catalog host reached")
			w.WriteHeader(500)
		}
	}))
	defer target.Close()
	transport := target.Client().Transport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.TLSClientConfig.ServerName = "example.com"
	if transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("fixture must verify TLS")
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", target.Listener.Addr().String())
	}
	s.catalogClient.Transport = transport
	actual := httptest.NewServer(s.Handler())
	defer actual.Close()
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	for _, tc := range []struct {
		source, host  string
		status, pages int
	}{{"openrouter", "openrouter.ai", 200, 1}, {"openai", "api.openai.com", 200, 1}, {"anthropic", "api.anthropic.com", 200, 2}, {"xai", "api.x.ai", 503, 1}} {
		request, err := http.NewRequest("GET", actual.URL+"/api/v1/admin/catalog/models?source="+tc.source, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Cookie", cookie)
		request.Header.Set("X-Request-Id", "tls-"+tc.source)
		request.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
		response, err := actual.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != tc.status || strings.Contains(string(data), "fixture-provider-key") {
			t.Fatalf("real catalog status%d expected%d", response.StatusCode, tc.status)
		}
		_, root, _, _ := telemetry.ParseTraceparent(response.Header.Get("traceparent"))
		seen := map[string]bool{root: true}
		mu.Lock()
		headers := append([]http.Header(nil), observed[tc.host]...)
		mu.Unlock()
		if len(headers) != tc.pages {
			t.Fatalf("%s pages%d", tc.source, len(headers))
		}
		for _, h := range headers {
			tr, sp, flags, ok := telemetry.ParseTraceparent(h.Get("traceparent"))
			if !ok || tr != trace || flags != "01" || seen[sp] || h.Get("X-Request-Id") != "tls-"+tc.source {
				t.Error("actual TLS catalog lost correlation/fresh span")
			}
			seen[sp] = true
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(observed) != 4 {
		t.Error("redirect created another outbound host")
	}
}
