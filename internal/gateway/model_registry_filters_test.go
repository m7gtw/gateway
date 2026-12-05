package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func registryFilterRequest(t *testing.T, query string) registryFilters {
	t.Helper()
	r := httptest.NewRequest("GET", "/v1/registry/models"+query, nil)
	f, e := registryListQuery(r, true)
	if e != nil {
		t.Fatal(e)
	}
	return f
}
func filterOffer(id, provider string) registryOffer {
	return registryOffer{ID: id, Provider: provider, ModelID: "shared", Mode: "chat", Limits: map[string]int64{}, Features: map[string]bool{}, InputModalities: []string{}, OutputModalities: []string{}, Prices: []registryPrice{}}
}
func registrySameOfferTrap() []registryModel {
	a, b := filterOffer("a/shared", "a"), filterOffer("b/shared", "b")
	a.Limits = map[string]int64{"max_input_tokens": 1000000, "max_output_tokens": 16000}
	b.Limits = map[string]int64{"max_input_tokens": 5000, "max_output_tokens": 2000}
	a.Features["supports_function_calling"] = false
	b.Features["supports_function_calling"] = true
	a.InputModalities = []string{"text", "image"}
	b.InputModalities = []string{"text"}
	a.OutputModalities = []string{"text"}
	b.OutputModalities = []string{"text"}
	a.Prices = []registryPrice{{Parameter: "input_cost_per_token", Amount: "0.000002", Currency: "USD", Unit: "per_token"}}
	b.Prices = []registryPrice{{Parameter: "input_cost_per_token", Amount: "0.000001", Currency: "USD", Unit: "per_token"}}
	a.DeprecationDate = "2030-01-01"
	return []registryModel{{ID: "shared-id", Name: "shared", ModelID: "shared", Mode: "chat", Providers: []string{"a", "b"}, OfferCount: 2, Offers: []registryOffer{a, b}}}
}
func TestRegistryFiltersRequireSameOfferAndKnownBooleans(t *testing.T) {
	models := registrySameOfferTrap()
	for _, query := range []string{"?input_modalities=text,image&tools=true", "?min_input_tokens=100000&tools=true", "?provider=a&tools=true", "?q=b%2Fshared&tools=false", "?json=false", "?input_modalities=text,video", "?output_modality=audio"} {
		f := registryFilterRequest(t, query)
		got, _ := filterRegistryModels(models, f, true)
		if len(got) != 0 {
			t.Fatal("cross-offer/unknown matched", query)
		}
	}
	got, facets := filterRegistryModels(models, registryFilterRequest(t, "?input_modalities=text,image&tools=false&min_input_tokens=100000&deprecation=published"), true)
	if len(got) != 1 || len(got[0].Offers) != 2 || len(got[0].MatchingOfferIDs) != 1 || got[0].MatchingOfferIDs[0] != "a/shared" {
		t.Fatal("matching identity/original offers lost")
	}
	if len(facets.Providers) != 2 || len(facets.InputModalities) != 2 {
		t.Fatal("facets derived from filtered offers")
	}
	if (*got[0].Columns)["input_price"].OfferID != "a/shared" || (*got[0].Columns)["input_limit"].Value != "1000000" {
		t.Fatal("column took an unmatched offer")
	}
	future, _ := filterRegistryModels(models, registryFilterRequest(t, "?deprecation=published"), true)
	if len(future) != 1 || len(future[0].MatchingOfferIDs) != 1 {
		t.Fatal("future deprecation treated as already retired")
	}
}
func TestRegistryFilterZeroListedUSDIsNotFreeCall(t *testing.T) {
	models := registrySameOfferTrap()
	a, b := &models[0].Offers[0], &models[0].Offers[1]
	a.Prices = append(a.Prices, registryPrice{Parameter: "cache_read_input_token_cost", Amount: "0", Currency: "USD", Unit: "per_token"})
	b.Prices = append(b.Prices, registryPrice{Parameter: "input_dbu_cost_per_token", Amount: "0", Currency: "DBU", Unit: "per_token"})
	got, _ := filterRegistryModels(models, registryFilterRequest(t, "?zero_listed_price=true"), true)
	if len(got) != 1 || len(got[0].MatchingOfferIDs) != 1 || got[0].MatchingOfferIDs[0] != a.ID {
		t.Fatal("zero cache rate must match, DBU zero must not")
	}
	got, _ = filterRegistryModels(models, registryFilterRequest(t, "?zero_listed_price=false"), true)
	if len(got) != 1 || got[0].MatchingOfferIDs[0] != b.ID {
		t.Fatal("known nonzero USD")
	}
	a.Prices = nil
	b.Prices = []registryPrice{{Parameter: "input_dbu_cost_per_token", Amount: "0", Currency: "DBU", Unit: "per_token"}}
	for _, q := range []string{"?zero_listed_price=true", "?zero_listed_price=false"} {
		got, _ := filterRegistryModels(models, registryFilterRequest(t, q), true)
		if len(got) != 0 {
			t.Fatal("unknown USD price became zero/nonzero")
		}
	}
}
func TestRegistryColumnsUseExactIndependentOfferAttributedProfiles(t *testing.T) {
	models := registrySameOfferTrap()
	a, b := &models[0].Offers[0], &models[0].Offers[1]
	a.Prices = []registryPrice{{Parameter: "input_cost_per_token", Amount: "0.000000000000000002", Currency: "USD", Unit: "per_token"}, {Parameter: "output_cost_per_token", Amount: "0.000000000000000001", Currency: "USD", Unit: "per_token"}, {Parameter: "input_cost_per_token_batches", Amount: "0", Currency: "USD", Unit: "per_token"}}
	b.Prices = []registryPrice{{Parameter: "input_cost_per_token", Amount: "0.000000000000000001", Currency: "USD", Unit: "per_token"}, {Parameter: "output_cost_per_token", Amount: "0.000000000000000002", Currency: "USD", Unit: "per_token"}, {Parameter: "cache_read_input_token_cost_above_200k_tokens", Amount: "0", Currency: "USD", Unit: "per_token"}, {Parameter: "cache_creation_input_token_cost", Amount: "0.0007", Currency: "USD", Unit: "per_audio_token"}}
	a.MetadataSource = "modelsdev"
	a.ReleaseDate = "2026-01-01"
	b.MetadataSource = "modelsdev"
	b.ReleaseDate = "2026-02-01"
	got, _ := filterRegistryModels(models, registryFilterRequest(t, ""), true)
	cols := *got[0].Columns
	if cols["input_price"].OfferID != b.ID || cols["output_price"].OfferID != a.ID || cols["input_limit"].OfferID != a.ID || cols["release"].OfferID != b.ID {
		t.Fatal("independent column attribution", cols)
	}
	if _, known := cols["cache_read_price"]; known {
		t.Fatal("tier treated as base rate")
	}
	if _, known := cols["cache_write_price"]; known {
		t.Fatal("audio rate treated as text")
	}
	if cols["input_price"].Value != "0.000000000000000001" || cols["input_price"].Currency != "USD" || cols["input_price"].Unit != "per_token" {
		t.Fatal("exact native price")
	}
	copy := cloneRegistryModels(got)
	(*copy[0].Columns)["input_price"] = registryMetric{Value: "999"}
	copy[0].MatchingOfferIDs[0] = "changed"
	if (*got[0].Columns)["input_price"].Value == "999" || got[0].MatchingOfferIDs[0] == "changed" {
		t.Fatal("columns/IDs shallow-cloned")
	}
}
func TestRegistrySortExactUnknownLastAndStableTies(t *testing.T) {
	makeModel := func(id, price string) registryModel {
		o := filterOffer(id, "p")
		if price != "" {
			o.Prices = []registryPrice{{Parameter: "input_cost_per_token", Amount: price, Currency: "USD", Unit: "per_token"}}
		}
		return registryModel{ID: id, ModelID: id, Name: id, Offers: []registryOffer{o}}
	}
	models := []registryModel{makeModel("unknown", ""), makeModel("b", "0.000000000000000002"), makeModel("a", "0.000000000000000001"), makeModel("a-tie", "0.000000000000000001")}
	for _, tc := range []struct {
		direction string
		want      []string
	}{{"asc", []string{"a", "a-tie", "b", "unknown"}}, {"desc", []string{"b", "a", "a-tie", "unknown"}}} {
		got, _ := filterRegistryModels(models, registryFilterRequest(t, "?sort=input_price&direction="+tc.direction), true)
		for i, id := range tc.want {
			if got[i].ID != id {
				t.Fatal("exact unknownlast order", tc.direction, i, got[i].ID)
			}
		}
	}
}
func TestRegistryFilterQueryStrictAndFlagOff(t *testing.T) {
	for _, q := range []string{"?tools=1", "?tools=TRUE", "?tools=false&tools=true", "?input_modalities=", "?input_modalities=text,text", "?input_modalities=text,,image", "?min_input_tokens=01", "?min_input_tokens=-1", "?min_input_tokens=9007199254740992", "?min_input_tokens=1e3", "?provider=", "?deprecation=retired", "?sort=cost", "?direction=down", "?output_modality="} {
		if _, e := registryListQuery(httptest.NewRequest("GET", "/"+q, nil), true); e == nil {
			t.Fatal("invalid advanced query", q)
		}
	}
	if _, e := registryListQuery(httptest.NewRequest("GET", "/?sort=model", nil), false); e == nil {
		t.Fatal("advanced behavior bypasses flag")
	}
	s := registryGateway(t)
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(registryFixture))}, nil
	})
	off := adminGet(s, "/v1/registry/models", "")
	var body map[string]json.RawMessage
	if off.Code != 200 || json.Unmarshal(off.Body.Bytes(), &body) != nil || string(body["filters_enabled"]) != "false" || strings.Contains(off.Body.String(), "matching_offer_ids") {
		t.Fatal("disabled base portal regression")
	}
	if got := adminGet(s, "/v1/registry/models?tools=true", ""); got.Code != 400 {
		t.Fatal("disabled query", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_registry_filters"] = true })
	on := adminGet(s, "/v1/registry/models?provider=vendor&tools=true&limit=1", "")
	if on.Code != 200 || !strings.Contains(on.Body.String(), `"filters_enabled":true`) || !strings.Contains(on.Body.String(), `"matching_offer_ids"`) {
		t.Fatal("enabled public metadata", on.Code, on.Body.String())
	}
	if got := adminGet(s, "/v1/registry/models?q=absent&tools=true", ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"providers":["other","vendor","z"]`) {
		t.Fatal("facets lost with zero matches")
	}
	// No shared source/offer map is mutated by concurrent typed filtering.
	models, _ := parseRegistryCostMap([]byte(registryFixture))
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			filterRegistryModels(models, registryFilterRequest(t, "?sort=input_price"), true)
		}()
	}
	wg.Wait()
}
