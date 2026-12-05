package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

const independentRegistrySource = `{
 "sample_spec":{"litellm_provider":"sample","mode":"chat"},
 "alpha/Foo":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":8192,"supports_function_calling":false,"input_cost_per_token":1e-18,"input_cost_per_audio_token":0.25,"source":"https://public.example/pricing","api_key":"SOURCE_SECRET_CANARY"},
 "beta/Foo":{"litellm_provider":"beta","mode":"chat","supports_function_calling":true,"input_dbu_cost_per_token":0.5},
 "gamma/Foo":{"litellm_provider":"gamma","mode":"responses"},
 "alpha/Foo-2026-09-01":{"litellm_provider":"alpha","mode":"chat"},
 "alpha/Foo-q4":{"litellm_provider":"alpha","mode":"chat"},
 "alpha/foo":{"litellm_provider":"alpha","mode":"chat"},
 "alpha/us/Foo":{"litellm_provider":"alpha","mode":"chat"},
 "alpha/alpha/Foo":{"litellm_provider":"alpha","mode":"chat"}
}`

func TestModelRegistryIndependentLiteralIdentityExactRatesAndOwnedFacts(t *testing.T) {
	models, err := parseRegistryCostMap([]byte(independentRegistrySource))
	if err != nil || len(models) != 7 {
		t.Fatal("literal source identity merged variants", len(models), err)
	}
	var common registryModel
	for _, model := range models {
		sum := sha256.Sum256([]byte(model.Mode + "\x00" + model.ModelID))
		if model.ID != "m_"+hex.EncodeToString(sum[:]) {
			t.Fatal("content-derived identity differs from published label rule")
		}
		if model.ModelID == "Foo" && model.Mode == "chat" {
			common = model
		}
	}
	if common.OfferCount != 2 || common.Name != "Foo" || len(common.Offers) != 2 {
		t.Fatal("provider offers not preserved separately", common)
	}
	one, two := common.Offers[0], common.Offers[1]
	if one.ID != "alpha/Foo" || two.ID != "beta/Foo" || one.Features["supports_function_calling"] || !two.Features["supports_function_calling"] {
		t.Fatal("feature facts were combined across same-label offers")
	}
	if _, known := one.Features["supports_reasoning"]; known {
		t.Fatal("absent feature became known false")
	}
	prices := map[string]registryPrice{}
	for _, p := range one.Prices {
		prices[p.Parameter] = p
	}
	if p := prices["input_cost_per_token"]; p.Amount != "0.000000000000000001" || p.Currency != "USD" || p.Unit != "per_token" {
		t.Fatal("tiny input rate rounded or unit changed", p)
	}
	if p := prices["input_cost_per_audio_token"]; p.Amount != "0.25" || p.Unit != "per_audio_token" {
		t.Fatal("audio token silently became text/second rate", p)
	}
	if len(two.Prices) != 1 || two.Prices[0].Currency != "DBU" || two.Prices[0].Unit != "per_token" {
		t.Fatal("DBU silently became USD", two.Prices)
	}
	public, _ := json.Marshal(models)
	if strings.Contains(string(public), "SOURCE_SECRET_CANARY") || strings.Contains(string(public), "sample_spec") {
		t.Fatal("unapproved source field/sample was published")
	}
	if _, err := parseRegistryCostMap([]byte(`{"x":{"litellm_provider":"one","mode":"chat"},"x":{"litellm_provider":"two","mode":"chat"}}`)); err == nil {
		t.Fatal("duplicate source identity accepted")
	}
	if _, err := parseRegistryCostMap([]byte(`{"x":{"litellm_provider":"one","mode":"chat","input_cost_per_token":1e1000000}}`)); err == nil {
		t.Fatal("unbounded source number accepted")
	}
}

func TestModelRegistryIndependentPublicPrivacyAndDisabledEnrichment(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["model_registry"] = true
	c.ModelRegistry = config.ModelRegistryConfig{Sources: &config.ModelRegistrySources{CostMap: true, ModelsDev: true}}
	c.Models[0].ID = "PRIVATE_ALIAS_CANARY"
	c.Providers[0].BaseURL = "https://PRIVATE_HOST_CANARY.invalid/v1"
	c.PriceBook = []config.ManualPrice{{ProviderID: "alpha", ModelID: "Foo", InputPerMillion: "0", OutputPerMillion: "0", SourceURL: "https://PRIVATE_PRICE_CANARY.invalid"}}
	fetches := map[string]int{}
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("public source inherited a private credential")
		}
		fetches[r.URL.String()]++
		body := independentRegistrySource
		if r.URL.String() == "https://models.dev/api.json" {
			body = `{"alpha":{"models":{"Foo":{"name":"Exact public enrichment","release_date":"2026-09-01","api_key":"ENRICHMENT_SECRET_CANARY"},"foo":{"name":"Different case"}}},"beta":{"models":{"other":{"name":"Wrong identity"}}}}`
		} else if r.URL.String() != "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json" {
			t.Fatal("public registry consulted unapproved/private endpoint")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	get := func(session string) (*httptest.ResponseRecorder, map[string]json.RawMessage) {
		t.Helper()
		r := httptest.NewRequest("GET", "/v1/registry/models?limit=50", nil)
		r.Header.Set("X-Request-Id", "independent-public-registry")
		if session != "" {
			r.Header.Set("Cookie", session)
			r.Header.Set("Authorization", "Bearer INVALID_PRIVATE_CREDENTIAL")
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var view map[string]json.RawMessage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil {
			t.Fatal("public snapshot", w.Code)
		}
		for _, canary := range []string{"PRIVATE_ALIAS_CANARY", "PRIVATE_HOST_CANARY", "PRIVATE_PRICE_CANARY", "SOURCE_SECRET_CANARY", "ENRICHMENT_SECRET_CANARY", "INVALID_PRIVATE_CREDENTIAL"} {
			if strings.Contains(w.Body.String(), canary) {
				t.Fatal("private field entered public projection", canary)
			}
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Request-Id") != "independent-public-registry" || w.Header().Get("Set-Cookie") != "" {
			t.Fatal("public response acquired session state or lost correlation")
		}
		return w, view
	}
	w, _ := get("")
	if !strings.Contains(w.Body.String(), "Exact public enrichment") || strings.Contains(w.Body.String(), "Wrong identity") {
		t.Fatal("enrichment was not an exact provider/model match")
	}
	get(cookie)
	c.ModelRegistry = config.ModelRegistryConfig{Sources: &config.ModelRegistrySources{CostMap: true, ModelsDev: false}}
	w, _ = get("")
	if strings.Contains(w.Body.String(), "Exact public enrichment") || strings.Contains(w.Body.String(), `"metadata_source":"modelsdev"`) || fetches["https://models.dev/api.json"] != 1 {
		t.Fatal("disabled source retained enriched facts or fetched anyway")
	}
}

func TestModelRegistryIndependentTimeoutStaleAndDeepCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		calls := 0
		s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(independentRegistrySource))}, nil
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		lookup := func(caller context.Context) (registrySourceSnapshot, error) {
			ctx, cancel := context.WithTimeout(caller, time.Second)
			defer cancel()
			return s.cachedRegistrySource(caller, ctx, "cost_map", time.Second, time.Minute)
		}
		first, err := lookup(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		first.Models[0].Offers[0].Features["supports_reasoning"] = true
		first.Models[0].Offers[0].Limits["max_tokens"] = 123
		first.Models[0].Offers[0].Prices = append(first.Models[0].Offers[0].Prices, registryPrice{Parameter: "consumer-only"})
		fresh, err := lookup(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range fresh.Models[0].Offers[0].Prices {
			if p.Parameter == "consumer-only" {
				t.Fatal("cache price ownership leaked")
			}
		}
		if fresh.Models[0].Offers[0].Features["supports_reasoning"] || fresh.Models[0].Offers[0].Limits["max_tokens"] == 123 {
			t.Fatal("cache map ownership leaked")
		}
		time.Sleep(2 * time.Minute)
		stale, err := lookup(context.Background())
		if err != nil || !stale.Source.Stale || stale.Source.DataSHA256 != fresh.Source.DataSHA256 || !stale.Source.FetchedAt.Equal(fresh.Source.FetchedAt) {
			t.Fatal("source timeout lost last successful identity", err)
		}
		func() {
			semaphore, _ := s.catalogFetchMu.LoadOrStore("registry:cost_map", make(chan struct{}, 1))
			lock := semaphore.(chan struct{})
			lock <- struct{}{}
			defer func() { <-lock }()
			contended, err := lookup(context.Background())
			if err != nil || !contended.Source.Stale || !contended.Source.FetchedAt.Equal(fresh.Source.FetchedAt) || contended.Source.DataSHA256 != fresh.Source.DataSHA256 {
				t.Fatal("live caller lost cached source after bounded admission timeout", err)
			}
		}()
		caller, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := lookup(caller); !errors.Is(err, context.Canceled) {
			t.Fatal("cancelled public caller received a cached success", err)
		}
	})
}
