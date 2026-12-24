package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// The embedding adapters hand every provider call's own count to the meter;
// one call without it proves nothing.
func TestEmbeddingMetersAddEveryCallOrProveNothing(t *testing.T) {
	titan := func(header string) bedrockCall {
		return func(_ context.Context, _ string, _ []byte) (*http.Response, error) {
			h := http.Header{}
			if header != "" {
				h.Set(bedrockInputTokensHead, header)
			}
			return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(`{"embedding":[0.5]}`))}, nil
		}
	}
	plan := &bedrockEmbeddingPlan{family: "titan", model: "amazon.titan-embed-text-v2:0", inputs: []string{"a", "b", "c"}}
	for name, tc := range map[string]struct {
		header string
		ok     bool
	}{"counted": {"4", true}, "missing": {"", false}, "not a number": {"x", false}} {
		m := &providerMeter{pinned: plan.model}
		if _, err := plan.run(context.Background(), titan(tc.header), "alias", m); err != nil {
			t.Fatal(err)
		}
		model, tokens, ok := m.result()
		if ok != tc.ok || ok && (model != plan.model || tokens != config.QuotaTokens{Input: 12}) {
			t.Errorf("titan %s: %s %+v %v", name, model, tokens, ok)
		}
	}
	cohere := func(meta string) bedrockCall {
		return func(_ context.Context, _ string, payload []byte) (*http.Response, error) {
			return cohereResponse(200, `{"embeddings":{"float":[[0.1]]},"meta":`+meta+`}`), nil
		}
	}
	co := &cohereEmbeddingPlan{model: "embed-v4.0", inputs: []string{"a"}, inputTyp: "search_document"}
	for name, tc := range map[string]struct {
		meta string
		ok   bool
	}{
		"billed":        {`{"billed_units":{"input_tokens":5}}`, true},
		"no billing":    {`{}`, false},
		"billed images": {`{"billed_units":{"input_tokens":5,"images":1}}`, false},
	} {
		m := &providerMeter{pinned: co.model}
		if _, err := co.run(context.Background(), cohere(tc.meta), "alias", m); err != nil {
			t.Fatal(err)
		}
		if _, tokens, ok := m.result(); ok != tc.ok || ok && tokens.Input != 5 {
			t.Errorf("cohere %s: %+v %v", name, tokens, ok)
		}
	}
	vertex := func(stats string) bedrockCall {
		return func(_ context.Context, _ string, _ []byte) (*http.Response, error) {
			return cohereResponse(200, `{"predictions":[{"embeddings":{"values":[0.1],"statistics":`+stats+`}}]}`), nil
		}
	}
	vx := &vertexEmbeddingPlan{model: "gemini-embedding-001", inputs: []string{"a"}}
	for name, tc := range map[string]struct {
		stats string
		ok    bool
	}{
		"counted":   {`{"token_count":6,"truncated":false}`, true},
		"truncated": {`{"token_count":6,"truncated":true}`, false},
		"no count":  {`{"truncated":false}`, false},
		"fraction":  {`{"token_count":6.5}`, false},
	} {
		m := &providerMeter{pinned: vx.model}
		if _, err := vx.run(context.Background(), vertex(tc.stats), "alias", m); err != nil {
			t.Fatal(err)
		}
		if _, tokens, ok := m.result(); ok != tc.ok || ok && tokens.Input != 6 {
			t.Errorf("vertex %s: %+v %v", name, tokens, ok)
		}
	}
}

func TestQuotaEmbeddingsOnTranslatedProvidersWithPostgres(t *testing.T) {
	var missing atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/model/"):
			if !missing.Load() {
				w.Header().Set(bedrockInputTokensHead, "3")
			}
			_, _ = io.WriteString(w, `{"embedding":[0.1,0.2]}`)
		case r.URL.Path == "/v2/embed":
			var in struct {
				Texts []string `json:"texts"`
			}
			_ = json.Unmarshal(raw, &in)
			vectors, _ := json.Marshal(make([][]float64, len(in.Texts)))
			_, _ = io.WriteString(w, strings.ReplaceAll(`{"embeddings":{"float":V},"meta":{"billed_units":{"input_tokens":7}}}`, "V", strings.ReplaceAll(string(vectors), "null", "[0.1]")))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	t.Setenv("TEST_QUOTA_EMBED_DB", url)
	providers := []config.Provider{
		{ID: "up-bedrock", Protocol: "bedrock", BaseURL: srv.URL, CustomEndpoint: true, AllowInsecureHTTP: true, APIKeyEnv: "TEST_PROVIDER_KEY"},
		{ID: "up-cohere", Protocol: "cohere", BaseURL: srv.URL + "/v2", APIKeyEnv: "TEST_PROVIDER_KEY"},
	}
	c := &config.Config{Version: 1, Features: map[string]bool{}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "test", Principal: "app", Kind: "service_account", SHA256: sha256Hex(testToken), AllowedModels: []string{"titan", "cohere"}, Scopes: []string{"route:*"}}),
		Providers: providers,
		Models: []config.Model{
			{ID: "titan", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "up-bedrock", Model: "amazon.titan-embed-text-v2:0"}}},
			{ID: "cohere", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "up-cohere", Model: "embed-v4.0"}}},
		}}
	for _, flag := range []string{"embeddings", "budget_limits", "tpm_limits", "durable_usage", "usage_analytics", "quota_embeddings"} {
		c.Features[flag] = true
	}
	c.Storage.DatabaseURLEnv = "TEST_QUOTA_EMBED_DB"
	c.Storage.Database.AdmissionTimeout = gatewaytest.AdmissionTimeout
	c.Storage.Database.AdminTimeout, c.Storage.Database.BackgroundTimeout = gatewaytest.AdmissionTimeout, gatewaytest.AdmissionTimeout
	c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "embed", Subject: "key", SubjectID: "test", TPM: 1_000_000, BudgetUSD: "10", BudgetPeriod: "month"}}}
	for i, p := range providers {
		c.Quotas.Rates = append(c.Quotas.Rates, config.QuotaRate{ProviderID: p.ID, Model: c.Models[i].Targets[0].Model, Connection: config.QuotaConnection(p), InputUSDPerMillion: "0.02", OutputUSDPerMillion: "0", Revision: "embed_v1"})
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model  string
		tokens int64
	}{{"titan", 6}, {"cohere", 7}} {
		got := sendIngress(s, "POST", "/v1/embeddings", `{"model":"`+tc.model+`","input":["hello","world"]}`)
		id := got.Header().Get("X-Gateway-Quota-Reservation")
		if got.Code != 200 || id == "" {
			t.Fatalf("%s: %d %s", tc.model, got.Code, got.Body.String())
		}
		if state, units := quotaState(t, conn, id); state != "settled" || units == nil || *units != tc.tokens*20_000 {
			t.Fatalf("%s: %s %v", tc.model, state, units)
		}
	}
	// One Titan call without its count: the reservation stays.
	missing.Store(true)
	got := sendIngress(s, "POST", "/v1/embeddings", `{"model":"titan","input":["hello","world"]}`)
	if state, _ := quotaState(t, conn, got.Header().Get("X-Gateway-Quota-Reservation")); state != "unknown" {
		t.Fatalf("titan without a count: %s", state)
	}
	// input_type passes on a translated provider.
	if got := sendIngress(s, "POST", "/v1/embeddings", `{"model":"cohere","input":"hello","input_type":"search_query"}`); got.Code != 200 {
		t.Fatalf("cohere input_type: %d %s", got.Code, got.Body.String())
	}
}
