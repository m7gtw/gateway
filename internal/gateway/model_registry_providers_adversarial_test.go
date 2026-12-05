package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const independentProviderSource = `{"alpha/Shared":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":1e-18,"output_cost_per_token":3e-18,"supported_endpoints":["/v1/chat/completions","/v1/responses"]},"Shared":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":3e-18,"output_cost_per_token":2e-18,"cache_read_input_token_cost":4e-18,"supported_endpoints":["/v1/chat/completions"]},"beta/Shared":{"litellm_provider":"beta","mode":"chat","input_cost_per_token":1e-18,"output_cost_per_token":1e-18,"cache_read_input_token_cost":4e-18,"supported_endpoints":["/v1/chat/completions"]},"gamma/Shared":{"litellm_provider":"gamma","mode":"chat","input_cost_per_token":2e-18,"output_cost_per_token":1e-18,"supported_endpoints":["/v1/messages"]},"alpha/Solo":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":1e-18},"Solo":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":2e-18},"alpha/DBU":{"litellm_provider":"alpha","mode":"chat","input_dbu_cost_per_token":0},"beta/DBU":{"litellm_provider":"beta","mode":"chat","input_cost_per_token":1e-18},"alpha/Media":{"litellm_provider":"alpha","mode":"chat","input_cost_per_audio_token":0},"beta/Media":{"litellm_provider":"beta","mode":"chat","input_cost_per_token":1e-18},"alpha/ModeSplit":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":0},"beta/ModeSplit":{"litellm_provider":"beta","mode":"embedding","input_cost_per_token":0},"Alpha/ExactCase":{"litellm_provider":"Alpha","mode":"chat","input_cost_per_token":0,"supported_endpoints":["/v1/images/generations"]},"alpha/region/Regional":{"litellm_provider":"alpha/region","mode":"chat","input_cost_per_token":0,"supported_endpoints":["/v1/chat/completions"]},"alpha/Other":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":2e-18},"beta/Other":{"litellm_provider":"beta","mode":"chat","input_cost_per_token":1e-18},"alpha/region/BadPaths":{"litellm_provider":"alpha/region","mode":"chat","supported_endpoints":["//evil.example/private","/v1/../secret","/v1/%2e%2e/private","/v1/chat?api_key=SOURCE_SECRET_CANARY"]},"alpha/NoMode":{"litellm_provider":"alpha","input_cost_per_token":0},"beta/NoMode":{"litellm_provider":"beta","input_cost_per_token":0},"alpha/TypedDecision":{"litellm_provider":"alpha","mode":"evaluation","supported_endpoints":["/v1/systemone"]},"service/Guard":{"litellm_provider":"service","mode":"guardrail","guardrail_cost_per_unit":{"contentPolicyUnits":0.001,"sensitiveInformationPolicyFreeUnits":0,"arbitrary":99}}}`
const independentProviderMetadataSource = `{"alpha":{"name":"Public Alpha","doc":"https://public.example/docs","api":"https://api.public.example/v1","env":["PRIVATE_ENV_CANARY"],"npm":"PRIVATE_PACKAGE_CANARY","models":{"Shared":{"name":"Shared public model"}}},"beta":{"name":"Public Beta","doc":"javascript:PRIVATE_URL_CANARY","api":"https://api.public.example/v1?key=PRIVATE_QUERY_CANARY","models":{}},"unrelated":{"name":"PRIVATE_UNRELATED_CANARY","models":{}}}`

func TestRegistryProvidersIndependentDistinctSellerCoverageAndUnknownSorting(t *testing.T) {
	models, err := parseRegistryCostMap([]byte(independentProviderSource))
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := parseRegistryProviderMetadata([]byte(independentProviderMetadataSource))
	if err != nil {
		t.Fatal(err)
	}
	providers, rows, _ := registryProviders(registryResearchSnapshot{Models: models, ProviderMetadata: metadata})
	byID := map[string]registryProvider{}
	for _, p := range providers {
		byID[p.ProviderID] = p
		if p.ID != registryProviderID(p.ProviderID) {
			t.Fatal("source identity lost")
		}
	}
	for id, want := range map[string]registryPriceCoverage{
		"alpha":        {PricedModels: 5, EligibleModels: 2, LowestModels: 1, TiedModels: 1},
		"beta":         {PricedModels: 6, EligibleModels: 2, LowestModels: 2, TiedModels: 1},
		"gamma":        {PricedModels: 1, EligibleModels: 1, LowestModels: 0, TiedModels: 0},
		"Alpha":        {PricedModels: 1, EligibleModels: 0, LowestModels: 0, TiedModels: 0},
		"alpha/region": {PricedModels: 1, EligibleModels: 0, LowestModels: 0, TiedModels: 0},
	} {
		if got := byID[id].PriceCoverage["input_price"]; got != want {
			t.Fatalf("%s duplicate/currency/mode coverage got%+v want%+v", id, got, want)
		}
	}
	if byID["alpha"].ModelCount != 8 || byID["alpha"].OfferCount != 10 || len(rows["alpha"]) != 10 {
		t.Fatal("duplicate original offers changed model denominator")
	}
	if byID["alpha"].PriceCoverage["output_price"] != (registryPriceCoverage{1, 1, 0, 0}) || byID["gamma"].PriceCoverage["output_price"] != (registryPriceCoverage{1, 1, 1, 1}) {
		t.Fatal("exact output tie or independent dimension changed")
	}
	if byID["alpha"].PriceCoverage["cache_read_price"] != (registryPriceCoverage{1, 1, 1, 1}) {
		t.Fatal("cache dimension mixed with input/output")
	}
	for _, direction := range []string{"asc", "desc"} {
		got := append([]registryProvider(nil), providers...)
		f := registryProviderQuery{Sort: "input_lowest", Direction: direction}
		for i := range got {
			for j := i + 1; j < len(got); j++ {
				if registryProviderLess(got[j], got[i], f) {
					got[i], got[j] = got[j], got[i]
				}
			}
		}
		ids := []string{}
		for _, p := range got {
			ids = append(ids, p.ProviderID)
		}
		want := []string{"gamma", "alpha", "beta", "Alpha", "alpha/region", "service"}
		if direction == "desc" {
			want = []string{"beta", "alpha", "gamma", "Alpha", "alpha/region", "service"}
		}
		if !reflect.DeepEqual(ids, want) {
			t.Fatal("zero eligible is unknown, not numeric zero; known count sorting", direction, ids)
		}
	}
	foundDecision := false
	for _, row := range rows["alpha"] {
		if row.ModelID == "TypedDecision" && row.Mode == "evaluation" && reflect.DeepEqual(row.Offer.SupportedEndpoints, []string{"/v1/systemone"}) {
			foundDecision = true
		}
	}
	if !foundDecision {
		t.Fatal("published decision listing excluded by mode classification")
	}
	guard := rows["service"][0].Offer
	if len(guard.Prices) != 2 {
		t.Fatal("structured service conditions omitted")
	}
	for _, rate := range guard.Prices {
		if rate.Unit != "per_unit" || rate.Currency != "USD" || rate.Condition == "arbitrary" {
			t.Fatal("service rates reclassified or unapproved condition leaked", rate)
		}
		if rate.Condition == "sensitiveInformationPolicyFreeUnits" && rate.Amount != "0" {
			t.Fatal("published conditional zero became unknown")
		}
	}
	clone := cloneRegistryModels(models)
	for i := range clone {
		for j := range clone[i].Offers {
			if len(clone[i].Offers[j].SupportedEndpoints) > 0 {
				clone[i].Offers[j].SupportedEndpoints[0] = "/private-mutated"
			}
		}
	}
	original, _ := json.Marshal(models)
	if strings.Contains(string(original), "private-mutated") {
		t.Fatal("endpoint backing array shared")
	}
}

func TestRegistryProvidersIndependentNativeHandlerSourcePrivacyFiltersAndFlags(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["model_registry"] = true
	c.Features["model_registry_providers"] = true
	c.Features["model_registry_filters"] = false
	c.ModelRegistry = config.ModelRegistryConfig{Sources: &config.ModelRegistrySources{CostMap: true, ModelsDev: true}}
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("private source credential")
		}
		body := independentProviderSource
		if r.URL.String() == registryModelsDevURL {
			body = independentProviderMetadataSource
		} else if r.URL.String() != registryCostMapURL {
			t.Fatal("unapproved source")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	get := func(path string, want int) map[string]json.RawMessage {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-Request-Id", "independent-providers")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(path, w.Code, w.Body.String())
		}
		for _, secret := range []string{"PRIVATE_ENV_CANARY", "PRIVATE_PACKAGE_CANARY", "PRIVATE_URL_CANARY", "PRIVATE_QUERY_CANARY", "PRIVATE_UNRELATED_CANARY", "SOURCE_SECRET_CANARY"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("unapproved provider field escaped", secret)
			}
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Request-Id") != "independent-providers" {
			t.Fatal("public cache/correlation changed")
		}
		var out map[string]json.RawMessage
		if json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("not JSON")
		}
		return out
	}
	index := get("/v1/registry/providers?limit=200", 200)
	var providers []registryProvider
	if json.Unmarshal(index["providers"], &providers) != nil || len(providers) != 6 {
		t.Fatal("exact provider IDs merged")
	}
	var alpha registryProvider
	for _, p := range providers {
		if p.ProviderID == "alpha" {
			alpha = p
		}
		if p.ProviderID == "beta" && (p.DocsURL != "" || p.APIURL != "") {
			t.Fatal("unsafe provider URL published")
		}
	}
	if alpha.Name != "Public Alpha" || alpha.DocsURL != "https://public.example/docs" || alpha.APIURL != "https://api.public.example/v1" || alpha.MetadataSource != "modelsdev" {
		t.Fatal("exact safe provider enrichment missing")
	}
	// The provider's own documentation link keeps its wire name; the
	// documentation site root lives only at the payload's top level.
	if !strings.Contains(string(index["providers"]), `"docs_url":"https://public.example/docs"`) || strings.Contains(string(index["providers"]), "docs_site_url") {
		t.Fatal("provider docs_url wire name changed")
	}
	if _, ok := index["docs_site_url"]; !ok {
		t.Fatal("documentation site root missing")
	}
	filtered := get("/v1/registry/providers?endpoint=%2Fv1%2Fresponses&q=Public%20Alpha", 200)
	var chosen []registryProvider
	if json.Unmarshal(filtered["providers"], &chosen) != nil || len(chosen) != 1 || chosen[0].PriceCoverage["input_price"] != alpha.PriceCoverage["input_price"] {
		t.Fatal("filtered page changed full-snapshot denominator")
	}
	detail := get("/v1/registry/providers/"+alpha.ID+"?q=Solo&endpoint=%2Fv1%2Fresponses", 200)
	if string(detail["total"]) != "0" {
		t.Fatal("detail filters matched different original offers")
	}
	detail = get("/v1/registry/providers/"+alpha.ID+"?endpoint=%2Fv1%2Fresponses", 200)
	if string(detail["total"]) != "1" {
		t.Fatal("published endpoint offer identity lost")
	}
	for _, q := range []string{"endpoint=%2F%2Fevil.example", "endpoint=%2Fv1%2F..%2Fsecret", "endpoint=%2Fv1%2F%252e%252e%2Fsecret", "endpoint=%2Fv1%2Fchat%3Fkey%3Dsecret", "endpoint=%2Fv1%2Fchat&endpoint=%2Fv1%2Fmessages", "sort=unknown", "limit=01"} {
		get("/v1/registry/providers?"+q, 400)
	}
	get("/v1/registry/providers/p_not-valid", 404)
	c.ModelRegistry = config.ModelRegistryConfig{Sources: &config.ModelRegistrySources{CostMap: true, ModelsDev: false}}
	bare := get("/v1/registry/providers?q=alpha", 200)
	if strings.Contains(string(bare["providers"]), "modelsdev") || strings.Contains(string(bare["providers"]), "Public Alpha") {
		t.Fatal("disabled optional source retained provider metadata")
	}
	c.Features["model_registry_providers"] = false
	get("/v1/registry/providers", 404)
	basic := get("/v1/registry/models", 200)
	if string(basic["providers_enabled"]) != "false" {
		t.Fatal("public availability mismatched flag")
	}
}
