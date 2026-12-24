package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

func TestDraftProviderDiscoveryPostgres(t *testing.T) {
	var calls atomic.Int32
	credential := strings.Join([]string{"draft", "fixture", "value"}, "-")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+credential {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"data":[{"id":"current-model"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	defer upstream.Close()
	s, _, admin := ownershipFixture(t, upstream.URL+"/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_DRAFT_PROVIDER_ENCRYPTION", strings.Repeat("4b", 32))
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_DRAFT_PROVIDER_ENCRYPTION"
		c.Features["provider_management"] = true
		c.Features["external_model_catalog"] = true
		c.Features["provider_model_discovery"] = true
	}
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	viewerCSRF := strings.Split(viewer, ".")[1]
	version := s.version.Load()
	body, err := json.Marshal(map[string]any{
		"version": version,
		"provider": map[string]any{
			"id": "draft", "protocol": "openai", "base_url": upstream.URL + "/v1",
		},
		"secret": credential,
	})
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/admin/catalog/models?source=connection&provider_id=draft"
	for _, check := range []struct {
		cookie, token string
		status        int
	}{
		{"", "", http.StatusUnauthorized},
		{admin, "", http.StatusForbidden},
		{viewer, viewerCSRF, http.StatusForbidden},
	} {
		got := adminProviderRequest(s, "POST", path, check.cookie, check.token, string(body))
		if got.Code != check.status || calls.Load() != 0 {
			t.Fatalf("unauthorized discovery status %d, upstream calls %d", got.Code, calls.Load())
		}
	}
	for _, want := range []int{1, 0} {
		got := adminProviderRequest(s, "POST", path, admin, csrf, string(body))
		var snapshot catalogSnapshot
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &snapshot) != nil ||
			snapshot.Models == nil || len(snapshot.Models) != want || snapshot.Stale || snapshot.Source != "connection" ||
			got.Header().Get("Cache-Control") != "private, no-store" || strings.Contains(got.Body.String(), credential) {
			t.Fatalf("unexpected draft listing status %d, model count %d, want %d", got.Code, len(snapshot.Models), want)
		}
		if want == 1 && snapshot.Models[0].ID != "current-model" {
			t.Fatalf("unexpected draft model %q", snapshot.Models[0].ID)
		}
	}
	if got := adminGet(s, path, admin); got.Code != http.StatusNotFound || s.version.Load() != version || calls.Load() != 2 {
		t.Fatalf("draft persisted or reused a listing: GET %d, version %d, calls %d", got.Code, s.version.Load(), calls.Load())
	}
}

func TestConnectionDiscoveryUsesEachConnectionsOwnAuth(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["external_model_catalog"] = true
	c.Features["provider_model_discovery"] = true
	t.Setenv("LAB_AZURE_KEY", "azure-secret")
	c.Providers = append(c.Providers,
		config.Provider{ID: "azure", Protocol: "openai", BaseURL: "https://lab.openai.azure.com/openai/v1", APIKeyEnv: "LAB_AZURE_KEY", Auth: &config.ProviderAuth{Type: "header", Header: "api-key"}},
		config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", APIKey: "anthropic-secret"},
		config.Provider{ID: "bedrock", Protocol: "bedrock", BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com", Auth: &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "container"}},
		config.Provider{ID: "vertex", Protocol: "openai", BaseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/p/locations/us-central1/endpoints/openapi", Auth: &config.ProviderAuth{Type: "gcp_adc"}},
	)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"AccessKeyId": "ASIA", "SecretAccessKey": "s", "Token": "tok", "Expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	defer agent.Close()
	s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string {
		return map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": agent.URL}[k]
	}}
	calls := map[string]*http.Request{}
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls[r.URL.Host] = r
		body := `{"data":[{"id":"nano-lab","model":"gpt-4.1-nano","status":"succeeded","object":"deployment"},{"id":"creating","model":"gpt-4.1","status":"running"}]}`
		switch r.URL.Host {
		case "api.anthropic.com":
			body = `{"data":[{"id":"claude-haiku-4-5","display_name":"Claude Haiku 4.5","type":"model"}],"has_more":false}`
		case "bedrock.us-east-1.amazonaws.com":
			body = `{"modelSummaries":[{"modelId":"anthropic.claude-haiku-4-5:0","modelName":"Claude Haiku 4.5","providerName":"Anthropic","inputModalities":["TEXT","IMAGE"],"outputModalities":["TEXT"],"inferenceTypesSupported":["INFERENCE_PROFILE"],"responseStreamingSupported":true,"modelLifecycle":{"status":"ACTIVE"}}]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	get := func(id string) *httptest.ResponseRecorder {
		return adminGet(s, "/api/admin/catalog/models?source=connection&provider_id="+id, cookie)
	}
	for _, tc := range []struct{ id, model string }{{"azure", "nano-lab"}, {"claude", "claude-haiku-4-5"}, {"bedrock", "anthropic.claude-haiku-4-5:0"}} {
		got := get(tc.id)
		var snapshot catalogSnapshot
		json.Unmarshal(got.Body.Bytes(), &snapshot)
		if got.Code != 200 || len(snapshot.Models) == 0 || snapshot.Models[0].ID != tc.model || snapshot.Source != "connection" || got.Header().Get("Cache-Control") != "private, no-store" || strings.Contains(got.Body.String(), "secret") {
			t.Fatalf("%s: %d %s", tc.id, got.Code, got.Body.String())
		}
	}
	if r := calls["lab.openai.azure.com"]; r.URL.Path != "/openai/deployments" || r.URL.Query().Get("api-version") != "2022-12-01" || r.Header.Get("api-key") != "azure-secret" || r.Header.Get("Authorization") != "" {
		t.Fatalf("azure request: %s %v", r.URL, r.Header)
	}
	if r := calls["api.anthropic.com"]; r.URL.Path != "/v1/models" || r.Header.Get("x-api-key") != "anthropic-secret" || r.Header.Get("anthropic-version") == "" {
		t.Fatalf("anthropic request: %s %v", r.URL, r.Header)
	}
	if r := calls["bedrock.us-east-1.amazonaws.com"]; r.URL.Path != "/foundation-models" || !strings.Contains(r.Header.Get("Authorization"), "/us-east-1/bedrock/aws4_request") || r.Header.Get("X-Amz-Security-Token") != "tok" {
		t.Fatalf("bedrock request: %s %v", r.URL, r.Header)
	}
	if got := get("vertex"); got.Code != 422 {
		t.Fatal("vertex", got.Code)
	}
	if got := get("missing"); got.Code != 404 {
		t.Fatal("unknown connection", got.Code)
	}
	// Rotating the key must not reuse the snapshot listed with the old one.
	t.Setenv("LAB_AZURE_KEY", "azure-rotated")
	get("azure")
	if calls["lab.openai.azure.com"].Header.Get("api-key") != "azure-rotated" {
		t.Fatal("rotated credential reused a cached listing")
	}
	// A rejected credential is an auth failure, not an unavailable catalog.
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
	})
	t.Setenv("LAB_AZURE_KEY", "azure-wrong")
	if got := get("azure"); got.Code != 502 || !strings.Contains(got.Body.String(), "provider_auth_failed") {
		t.Fatal("rejected credential", got.Code, got.Body.String())
	}
	c.Features["provider_model_discovery"] = false
	if got := get("azure"); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
}

func TestWildcardAliasesExpandInModelListing(t *testing.T) {
	var listings int
	failing := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listings++
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer upstream-secret" || failing {
			w.WriteHeader(500)
			return
		}
		w.Write([]byte(`{"data":[{"id":"Qwen/A"},{"id":"a/../secret"},{"id":"exact"},{"id":"deep/B"},{"id":"Qwen/A"},{"id":"retired","active":false},{"id":"Other/C"},{"id":"bad id"},{"id":"<script>"}]}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["provider_model_discovery"] = true
	c.Models = append(c.Models,
		config.Model{ID: "local/*", Targets: []config.Target{{Provider: "a", Model: "*"}}},
		config.Model{ID: "local/deep/*", Targets: []config.Target{{Provider: "a", Model: "*"}}},
		config.Model{ID: "local/exact", Targets: []config.Target{{Provider: "a", Model: "other"}}},
	)
	list := func(models ...string) []string {
		c.Keys[0].AllowedModels = models
		got := call(s, "GET", "/v1/models", testToken, "")
		var out struct {
			Data []struct{ ID string } `json:"data"`
		}
		json.Unmarshal(got.Body.Bytes(), &out)
		ids := []string{}
		for _, m := range out.Data {
			ids = append(ids, m.ID)
		}
		sort.Strings(ids)
		return ids
	}
	// local/deep/B would route through the longer wildcard (upstream "B"), so
	// local/* must not list it; local/exact is its own route.
	if got := strings.Join(list("local/*"), ","); got != "local/*,local/Other/C,local/Qwen/A,local/deep/*,local/deep/Other/C,local/deep/Qwen/A,local/deep/deep/B,local/deep/exact,local/exact" {
		t.Fatal("wildcard key", got)
	}
	if got := strings.Join(list("local/Qwen/A"), ","); got != "local/Qwen/A" || listings != 1 {
		t.Fatal("single-model key", got, listings)
	}
	s.catalogMu.Lock()
	s.catalogCache = map[string]catalogSnapshot{}
	s.catalogMu.Unlock()
	if got := strings.Join(list("public"), ","); got != "public" || listings != 1 {
		t.Fatal("unrelated key listed or fetched", got, listings)
	}
	// A failing provider keeps the plain wildcard and is not retried at once.
	s.catalogMu.Lock()
	s.catalogCache = map[string]catalogSnapshot{}
	s.catalogMu.Unlock()
	failing = true
	before := listings
	for range 3 {
		if got := strings.Join(list("local/*"), ","); got != "local/*,local/deep/*,local/exact" {
			t.Fatal("failure fallback", got)
		}
	}
	if listings != before+1 {
		t.Fatal("down provider hammered", listings-before)
	}
	c.Features["provider_model_discovery"] = false
	s.discoveryFailures.Delete("a")
	if list("local/*"); listings != before+1 {
		t.Fatal("flag off still fetched")
	}
}

// The console offers "Add a model from <connection>" only where the live
// model listing can answer: the provider view says so per connection. A
// client_subscription connection holds no credential to list with, and a
// protocol or host the gateway cannot list (Vertex AI, Cohere) would end in
// an error page.
func TestProviderViewSaysWhichConnectionsListModels(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(c *config.Config) {
		c.Features[config.SubscriptionPassthroughFlag] = true
		c.Providers = append(c.Providers,
			config.Provider{ID: "plan", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}},
			config.Provider{ID: "vertex", Protocol: "openai", BaseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/p/locations/us-central1/endpoints/openapi"},
			config.Provider{ID: "cohere", Protocol: "cohere", BaseURL: "https://api.cohere.com"},
			config.Provider{ID: "listed", Protocol: "openai", BaseURL: "https://api.openai.example/v1"},
		)
	})
	got := adminGet(s, "/api/v1/admin/config", cookie)
	var view struct {
		Providers []struct {
			ID           string `json:"id"`
			ModelListing *bool  `json:"model_listing"`
		} `json:"providers"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	want := map[string]bool{"plan": false, "vertex": false, "cohere": false, "listed": true}
	seen := 0
	for _, p := range view.Providers {
		expected, ok := want[p.ID]
		if !ok {
			continue
		}
		seen++
		if p.ModelListing == nil || *p.ModelListing != expected {
			t.Errorf("%s: model_listing %v, want %v", p.ID, p.ModelListing, expected)
		}
	}
	if seen != len(want) {
		t.Fatal("providers missing from the view", got.Body.String())
	}
}
