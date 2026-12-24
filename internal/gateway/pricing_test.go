package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestPublishedRateUnitsPrecisionAndMissing(t *testing.T) {
	for _, tc := range []struct {
		source, mode, body, input, output string
		ok                                bool
	}{
		{"deepinfra", "text-generation", `{"type":"tokens","cents_per_input_token":0.00012,"cents_per_output_token":0.0006}`, "1.2", "6", true},
		{"openrouter", "", `{"prompt":"0.0000001","completion":"0"}`, "0.1", "0", true},
		{"cost_map", "chat", `{"input_cost_per_token":1.5e-7,"output_cost_per_token":6e-7}`, "0.15", "0.6", true},
		{"deepinfra", "text-generation", `{"type":"seconds","cents_per_input_token":1,"cents_per_output_token":1}`, "", "", false},
		{"openrouter", "", `{"prompt":"-1","completion":"0.1"}`, "", "", false},
		{"openrouter", "", `{"prompt":null,"completion":1}`, "", "", false},
		{"openrouter", "", `{"prompt":"1e-99","completion":"0"}`, "", "", false},
		{"cost_map", "image_generation", `{"input_cost_per_token":1,"output_cost_per_token":1}`, "", "", false},
	} {
		t.Run(tc.source+tc.body, func(t *testing.T) {
			input, output, ok := textTokenRates(catalogModel{Source: tc.source, Mode: tc.mode, Pricing: json.RawMessage(tc.body)})
			if ok != tc.ok || ok && (input != tc.input || output != tc.output) {
				t.Fatalf("got %q %q %t", input, output, ok)
			}
		})
	}
}

func TestAutomaticPricingIdentityFallbackAndUnknown(t *testing.T) {
	now := time.Now()
	c := &config.Config{Features: map[string]bool{"manual_price_catalog": true, "price_source_cost_map": true}, Providers: []config.Provider{
		{ID: "official", Protocol: "openai", BaseURL: "https://api.openai.com/v1"},
		{ID: "intermediary", Protocol: "openai", BaseURL: "https://openrouter.ai/api/v1"},
		{ID: "openai", Protocol: "openai", BaseURL: "https://evil.example/v1"},
	}, Models: []config.Model{{ID: "alias", Targets: []config.Target{{Provider: "official", Model: "gpt-test"}, {Provider: "intermediary", Model: "openai/gpt-test"}, {Provider: "openai", Model: "gpt-test"}, {Provider: "official", Model: "missing"}}}}, PriceBook: []config.ManualPrice{{ProviderID: "official", ModelID: "gpt-test", InputPerMillion: "99", OutputPerMillion: "99", EffectiveFrom: now.Add(-time.Hour).Format(time.RFC3339), SourceURL: "https://example.com/pricing"}, {ProviderID: "official", ModelID: "missing", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: now.Add(time.Hour).Format(time.RFC3339)}}}
	models, _ := parseCatalog("cost_map", []byte(`{"gpt-test":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000001,"output_cost_per_token":0.000002},"anthropic/gpt-test":{"litellm_provider":"anthropic","mode":"chat","input_cost_per_token":9,"output_cost_per_token":9}}`))
	feeds := map[string]pricingFeed{"cost_map": {snapshot: catalogSnapshot{Source: "cost_map", Models: models, FetchedAt: now, SourceURL: catalogURLs["cost_map"]}}}
	// Both a catalog price and an effective manual entry: the manual entry
	// wins and says it overrode an available automatic price.
	// The catalog's vote stays visible.
	items := resolvePrices(c, feeds, now)
	if len(items) != 4 || items[0].InputPerMillion != "99" || items[0].Source != "manual" || !items[0].Manual || !items[0].Override || items[0].FetchedAt != nil || items[0].Confidence != "manual" || len(items[0].Votes) != 1 || items[0].Votes[0].InputPerMillion != "1" {
		t.Fatalf("manual over catalog: %+v", items)
	}
	// A future entry is not in force: the catalog keeps it unknown/priced as
	// it would be without one.
	if items[1].Status != "unknown" || items[2].Status != "unknown" || items[3].Status != "unknown" || items[3].Manual {
		t.Fatalf("identity: %+v", items)
	}
	// Catalog only: the manual book off leaves the catalog price.
	c.Features["manual_price_catalog"] = false
	if got := resolvePrices(c, feeds, now); len(got) != 4 || got[0].InputPerMillion != "1" || got[0].Source != "cost_map" || got[0].Manual || got[0].Override {
		t.Fatalf("catalog only: %+v", got)
	}
	// Manual only: no catalog price, the entry prices it, no override.
	c.Features["manual_price_catalog"] = true
	feeds["cost_map"] = pricingFeed{err: errors.New("offline")}
	items = resolvePrices(c, feeds, now)
	if len(items) != 4 || !items[0].Manual || items[0].Override || items[0].InputPerMillion != "99" || items[0].FetchedAt != nil {
		t.Fatalf("manual only: %+v", items)
	}
	c.Features["manual_price_catalog"] = false
	if got := resolvePrices(c, feeds, now); len(got) != 4 || got[0].Status != "unknown" {
		t.Fatalf("manual flag ignored: %+v", got)
	}
}

func TestPricingOriginAndProtocolAllowlist(t *testing.T) {
	for _, base := range []string{"http://api.openai.com/v1", "https://api.openai.com.evil/v1", "https://api.openai.com/v1?x=1", "https://user:pass@api.openai.com/v1", "https://api.openai.com:443/v1"} {
		if refs := pricingSources(allPriceSources, config.Provider{Protocol: "openai", BaseURL: base}); len(refs) != 0 {
			t.Fatal("accepted " + base)
		}
		if refs := pricingSources(allPriceSources, config.Provider{Protocol: "openai", BaseURL: base, Preset: "openai"}); len(refs) != 0 {
			t.Fatal("named preset vouched for " + base)
		}
	}
	if refs := pricingSources(allPriceSources, config.Provider{Protocol: "anthropic", BaseURL: "https://api.openai.com/v1"}); len(refs) != 0 {
		t.Fatal("protocol confused")
	}
}

func TestPricingEndpointFlagAndNoSecret(t *testing.T) {
	s, cookie := adminFixture(t)
	if got := adminGet(s, "/api/admin/pricing", cookie); got.Code != 404 {
		t.Fatalf("disabled = %d", got.Code)
	}
	c := s.config.Load()
	c.Features["automatic_price_catalog"] = true
	c.Providers = []config.Provider{{ID: "provider", Protocol: "openai", BaseURL: "https://api.deepinfra.com/v1/openai", APIKey: "never-publish-this"}}
	c.Models = []config.Model{{ID: "test", Targets: []config.Target{{Provider: "provider", Model: "lab/test"}}}}
	calls := 0
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" {
			t.Fatal("credential sent to public price feed")
		}
		// The community catalogs are also consulted as votes; only the
		// provider's own feed answers here.
		if r.URL.Host != "api.deepinfra.com" {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}
		calls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[{"model_name":"lab/test","type":"text-generation","pricing":{"type":"tokens","cents_per_input_token":0.0001,"cents_per_output_token":0.0002}}]`)), Header: make(http.Header)}, nil
	})
	for i := 0; i < 2; i++ {
		got := adminGet(s, "/api/admin/pricing", cookie)
		if got.Code != 200 || !strings.Contains(got.Body.String(), `"input_per_million":"1"`) || !strings.Contains(got.Body.String(), `"confidence":"provider_published"`) || strings.Contains(got.Body.String(), "never-publish-this") {
			t.Fatalf("pricing = %d %s", got.Code, got.Body.String())
		}
	}
	if calls != 1 {
		t.Fatalf("cache calls = %d", calls)
	}
}

func TestCatalogCancelledWaitAndStaleSnapshot(t *testing.T) {
	s, _ := adminFixture(t)
	lock := make(chan struct{}, 1)
	lock <- struct{}{}
	s.catalogFetchMu.Store("openrouter", lock)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s.cachedCatalog(ctx, "openrouter", "openrouter", "", catalogURLs["openrouter"], catalogAuth{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel=%v", err)
	}
	<-lock
	s.catalogCache["openrouter"] = catalogSnapshot{FetchedAt: time.Now().Add(-time.Hour), Models: []catalogModel{{ID: "old"}}}
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })
	entry, stale, err := s.cachedCatalog(context.Background(), "openrouter", "openrouter", "", catalogURLs["openrouter"], catalogAuth{})
	if err != nil || !stale || entry.Models[0].ID != "old" {
		t.Fatalf("stale=%+v %t %v", entry, stale, err)
	}
	if _, _, err := s.cachedCatalog(context.Background(), "openrouter", "openrouter", "new-credential", catalogURLs["openrouter"], catalogAuth{}); err == nil {
		t.Fatal("old credential snapshot reused")
	}
}

func TestOpenRouterAllModalitiesPaginationAndRepeatedPage(t *testing.T) {
	calls := 0
	rows := []string{}
	for i := 0; i < 1000; i++ {
		rows = append(rows, fmt.Sprintf(`{"id":"model-%d"}`, i))
	}
	firstPage := `{"data":[` + strings.Join(rows, ",") + `]}`
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Query().Get("output_modalities") != "all" || r.URL.Query().Get("limit") != "1000" {
			t.Fatal("missing complete catalog query")
		}
		body := firstPage
		if calls > 1 {
			body = `{"data":[]}`
			if r.URL.Query().Get("offset") != "1000" {
				t.Fatal("wrong next offset")
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	result, err := fetchCatalog(context.Background(), client, "openrouter", catalogURLs["openrouter"], catalogAuth{})
	if err != nil || len(result.Models) != 1000 || calls != 2 {
		t.Fatalf("complete=%d calls%d %v", len(result.Models), calls, err)
	}
	client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(firstPage)), Header: make(http.Header)}, nil
	})
	if _, err := fetchCatalog(context.Background(), client, "openrouter", catalogURLs["openrouter"], catalogAuth{}); err == nil {
		t.Fatal("repeated page accepted")
	}
}

func TestCatalogRefreshWaitHasDeadlineWithoutCallerTimeout(t *testing.T) {
	s, _ := adminFixture(t)
	refresh := make(chan struct{}, 1)
	refresh <- struct{}{}
	s.catalogFetchMu.Store("openrouter", refresh)
	defer func() { <-refresh }()
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("blocked refresh must not send another network request")
		return nil, errors.New("unexpected request")
	})
	done := make(chan error, 1)
	go func() {
		_, _, err := s.cachedCatalog(context.Background(), "openrouter", "openrouter", "", catalogURLs["openrouter"], catalogAuth{})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("refresh wait did not expire: %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("refresh waiter is unbounded without caller deadline")
	}
}

func TestManualPriceKeepsOnlyRealSeparateMetadataProvenance(t *testing.T) {
	now := time.Now()
	contextLength := 8192
	c := &config.Config{Features: map[string]bool{"manual_price_catalog": true, "price_source_cost_map": true}, Providers: []config.Provider{{ID: "official", Protocol: "openai", BaseURL: "https://api.openai.com/v1"}}, Models: []config.Model{{ID: "alias", Targets: []config.Target{{Provider: "official", Model: "model-test"}}}}, PriceBook: []config.ManualPrice{{ProviderID: "official", ModelID: "model-test", InputPerMillion: "1", OutputPerMillion: "2", SourceURL: "https://example.com/manual-price", EffectiveFrom: now.Add(-time.Hour).Format(time.RFC3339)}}}
	feeds := map[string]pricingFeed{"cost_map": {snapshot: catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: now, Models: []catalogModel{{ID: "model-test", Source: "cost_map", Provider: "openai", Mode: "chat", ContextLength: &contextLength, Parameters: []string{"temperature"}}}}, stale: true}}
	item := resolvePrices(c, feeds, now)[0]
	if item.Source != "manual" || item.SourceURL != "https://example.com/manual-price" || item.FetchedAt != nil || item.Stale || item.MetadataSource != "cost_map" || item.MetadataSourceURL != catalogURLs["cost_map"] || item.MetadataFetchedAt == nil || !item.MetadataFetchedAt.Equal(now) || !item.MetadataStale || item.ContextLength == nil {
		t.Fatalf("provenance mixed: %+v", item)
	}
	feeds["cost_map"] = pricingFeed{err: errors.New("unavailable")}
	item = resolvePrices(c, feeds, now)[0]
	if item.Source != "manual" || item.FetchedAt != nil || item.MetadataSource != "" || item.MetadataFetchedAt != nil || item.MetadataStale || item.ContextLength != nil {
		t.Fatalf("fabricated metadata: %+v", item)
	}
	feeds["cost_map"] = pricingFeed{snapshot: catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: now, Models: []catalogModel{{ID: "model-test", Source: "cost_map", Provider: "openai", Mode: "chat"}}}}
	item = resolvePrices(c, feeds, now)[0]
	if item.MetadataSource != "" || item.MetadataFetchedAt != nil {
		t.Fatalf("empty metadata given provenance: %+v", item)
	}
}
