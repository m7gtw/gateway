package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const providerFixture = `{"alpha/Foo":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":1e-18,"output_cost_per_token":2e-18,"supported_endpoints":["/v1/chat/completions","/v1/responses"]},"Foo":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":2e-18,"output_cost_per_token":1e-18},"beta/Foo":{"litellm_provider":"beta","mode":"chat","input_cost_per_token":1e-18,"output_cost_per_token":3e-18,"supported_endpoints":["/v1/chat/completions"]},"gamma/Foo":{"litellm_provider":"gamma","mode":"chat","input_cost_per_token":2e-18,"output_cost_per_token":5e-19},"solo/Only":{"litellm_provider":"solo","mode":"chat","input_cost_per_token":1e-18},"Only":{"litellm_provider":"solo","mode":"chat","input_cost_per_token":2e-18},"alpha/Unknown":{"litellm_provider":"alpha","input_cost_per_token":0},"beta/Unknown":{"litellm_provider":"beta","input_cost_per_token":0},"audio/Foo":{"litellm_provider":"audio","mode":"chat","input_cost_per_audio_token":0,"input_cost_per_token_batches":0,"input_dbu_cost_per_token":0},"embed/Foo":{"litellm_provider":"embed","mode":"embedding","input_cost_per_token":0}}`

func providerSnapshot(t *testing.T) registryResearchSnapshot {
	t.Helper()
	models, e := parseRegistryCostMap([]byte(providerFixture))
	if e != nil {
		t.Fatal(e)
	}
	return registryResearchSnapshot{Models: models, ProviderMetadata: map[string]registryProviderMetadata{}}
}
func providerNamed(t *testing.T, providers []registryProvider, id string) registryProvider {
	t.Helper()
	for _, p := range providers {
		if p.ProviderID == id {
			return p
		}
	}
	t.Fatal("missing provider", id)
	return registryProvider{}
}
func TestRegistryProviderCoverageDistinctKnownModeComparableBaseRates(t *testing.T) {
	providers, rows, facets := registryProviders(providerSnapshot(t))
	a, b, g, solo, audio, embed := providerNamed(t, providers, "alpha"), providerNamed(t, providers, "beta"), providerNamed(t, providers, "gamma"), providerNamed(t, providers, "solo"), providerNamed(t, providers, "audio"), providerNamed(t, providers, "embed")
	if a.ModelCount != 2 || a.OfferCount != 3 || len(rows["alpha"]) != 3 {
		t.Fatal("duplicate provider offers inflated model count")
	}
	if got := a.PriceCoverage["input_price"]; got.PricedModels != 2 || got.EligibleModels != 1 || got.LowestModels != 1 || got.TiedModels != 1 {
		t.Fatal("duplicate/missing-mode/tie count", got)
	}
	if got := b.PriceCoverage["input_price"]; got.PricedModels != 2 || got.EligibleModels != 1 || got.LowestModels != 1 || got.TiedModels != 1 {
		t.Fatal("tie counted incorrectly", got)
	}
	if g.PriceCoverage["input_price"].LowestModels != 0 || g.PriceCoverage["output_price"].LowestModels != 1 {
		t.Fatal("exact per-column minima")
	}
	if solo.PriceCoverage["input_price"].PricedModels != 1 || solo.PriceCoverage["input_price"].EligibleModels != 0 {
		t.Fatal("single-provider duplicates counted as competing sellers")
	}
	if audio.PriceCoverage["input_price"].PricedModels != 0 || embed.PriceCoverage["input_price"].EligibleModels != 0 {
		t.Fatal("media/DBU/batch/mode profiles conflated")
	}
	if !slices.Equal(facets.SupportedEndpoints, []string{"/v1/chat/completions", "/v1/responses"}) {
		t.Fatal("published endpoint facets", facets)
	}
	if !registryProviderIDPattern.MatchString(a.ID) || a.ID == b.ID || a.ID != registryProviderID("alpha") {
		t.Fatal("unstable provider identity")
	}
	for _, direction := range []string{"asc", "desc"} {
		f := registryProviderQuery{Sort: "input_lowest", Direction: direction}
		if !registryProviderLess(a, solo, f) || registryProviderLess(solo, a, f) {
			t.Fatal("no-eligible unknown must stay last", direction)
		}
	}
}
func TestRegistryProviderMetadataAndEndpointProjectionNeverImportsPrivateFields(t *testing.T) {
	raw := []byte(`{"alpha":{"id":"alpha","name":"Published Alpha","doc":"https://docs.example.com/alpha","api":"https://api.example.com/v1","env":["SECRET_ENV"],"npm":"execute-secret"},"beta":{"id":"mismatch","name":"Wrong Beta"},"gamma":{"name":"Published Gamma","doc":"https://secret@example.com/","api":"https://api.example.com/%7BENV%7D"}}`)
	meta, e := parseRegistryProviderMetadata(raw)
	if e != nil {
		t.Fatal(e)
	}
	if _, known := meta["beta"]; known {
		t.Fatal("ambiguous provider ID enriched")
	}
	snapshot := providerSnapshot(t)
	snapshot.ProviderMetadata = meta
	providers, _, _ := registryProviders(snapshot)
	a := providerNamed(t, providers, "alpha")
	if a.Name != "Published Alpha" || a.MetadataSource != "modelsdev" || a.DocsURL == "" || a.APIURL == "" {
		t.Fatal("exact allowed provider metadata")
	}
	g := providerNamed(t, providers, "gamma")
	if g.DocsURL != "" || g.APIURL != "" {
		t.Fatal("unsafe provider URL")
	}
	encoded, _ := json.Marshal(providers)
	if strings.Contains(string(encoded), "SECRET_ENV") || strings.Contains(string(encoded), "execute-secret") || strings.Contains(string(encoded), "Wrong Beta") {
		t.Fatal("private metadata projection")
	}
	for _, bad := range []string{"https://evil/v1", "//evil/v1", "/v1/../secret", "/v1/%2e%2e/secret", "/v1/chat?secret=1", "/v1/#secret", "/v1//messages", "/v1/line\nbreak"} {
		if validRegistryEndpoint(bad) {
			t.Fatal("unsafe endpoint metadata", bad)
		}
	}
	if got := registryPublishedEndpoints(json.RawMessage(`["/v1/chat/completions","https://evil/"]`)); len(got) != 0 {
		t.Fatal("partially invalid endpoints advertised")
	}
	if got := registryPublishedEndpoints(json.RawMessage(`["/v1/chat/completions","/v1/chat/completions"]`)); len(got) != 1 {
		t.Fatal("duplicate endpoint")
	}
	snapshot.Models[0].Offers[0].SupportedEndpoints = []string{"/v1/chat/completions"}
	source := registrySourceSnapshot{Models: snapshot.Models, ProviderMetadata: meta}
	copy := source.clone()
	copy.ProviderMetadata["alpha"] = registryProviderMetadata{Name: "changed"}
	copy.Models[0].Offers[0].SupportedEndpoints[0] = "changed"
	if source.ProviderMetadata["alpha"].Name == "changed" || source.Models[0].Offers[0].SupportedEndpoints[0] == "changed" {
		t.Fatal("provider snapshot shallow clone")
	}
}
func TestRegistryProviderPublicAPIQueryPagesStatsAndIndependentFlag(t *testing.T) {
	s := registryGateway(t)
	c := s.config.Load()
	c.Features["model_registry_providers"] = true
	c.Features["model_registry_filters"] = false
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != registryCostMapURL {
			t.Error("unexpected source")
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("source leaked authorization")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(providerFixture))}, nil
	})
	get := func(path string) *httptest.ResponseRecorder { return adminGet(s, path, "") }
	all := get("/v1/registry/providers?sort=input_lowest&direction=desc&limit=2")
	var body struct {
		Enabled   bool                   `json:"providers_enabled"`
		Providers []registryProvider     `json:"providers"`
		Total     int                    `json:"total"`
		Facets    registryProviderFacets `json:"facets"`
	}
	if all.Code != 200 || json.Unmarshal(all.Body.Bytes(), &body) != nil || !body.Enabled || len(body.Providers) != 2 || body.Total != 6 || len(body.Facets.SupportedEndpoints) != 2 {
		t.Fatal("public provider directory", all.Code, all.Body.String())
	}
	alphaPath := "/v1/registry/providers/" + registryProviderID("alpha")
	detail := get(alphaPath + "?q=alpha%2FFoo&endpoint=%2Fv1%2Fresponses&limit=1")
	var d struct {
		Provider registryProvider      `json:"provider"`
		Offers   []registryProviderRow `json:"offers"`
		Total    int                   `json:"total"`
	}
	if detail.Code != 200 || json.Unmarshal(detail.Body.Bytes(), &d) != nil || d.Total != 1 || len(d.Offers) != 1 || d.Offers[0].Offer.ID != "alpha/Foo" || d.Provider.OfferCount != 3 || d.Provider.PriceCoverage["input_price"].EligibleModels != 1 {
		t.Fatal("same-offer query vs full stats", detail.Code, detail.Body.String())
	}
	if got := get("/v1/registry/providers?endpoint=%2Fv1%2Fresponses"); got.Code != 200 || !strings.Contains(got.Body.String(), `"total":1`) {
		t.Fatal("directory endpoint filter")
	}
	if got := get(alphaPath + "?q=Foo&endpoint=%2Fv1%2Fembeddings"); got.Code != 200 || !strings.Contains(got.Body.String(), `"total":0`) {
		t.Fatal("unknown path must not fabricate support")
	}
	for _, query := range []string{"?q=a&q=b", "?limit=01", "?offset=10001", "?sort=unknown", "?direction=down", "?endpoint=https://evil"} {
		if got := get("/v1/registry/providers" + query); got.Code != 400 {
			t.Fatal("invalid provider query", query, got.Code)
		}
	}
	if get(alphaPath+"?sort=provider").Code != 400 || get("/v1/registry/providers/raw-unsafe").Code != 404 {
		t.Fatal("detail invalid fields/ID")
	}
	modelList := get("/v1/registry/models")
	if modelList.Code != 200 || !strings.Contains(modelList.Body.String(), `"providers_enabled":true`) {
		t.Fatal("public provider nav metadata")
	}
	c.Features["model_registry_providers"] = false
	if get("/v1/registry/providers").Code != 404 || !strings.Contains(get("/v1/registry/models").Body.String(), `"providers_enabled":false`) {
		t.Fatal("provider feature boundary")
	}
}
func TestRegistryProviderMetadataSharesCapturedSourceSnapshot(t *testing.T) {
	s := registryGateway(t)
	c := s.config.Load()
	c.ModelRegistry.Sources = &config.ModelRegistrySources{CostMap: true, ModelsDev: true}
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := providerFixture
		if r.URL.String() == registryModelsDevURL {
			body = `{"alpha":{"name":"Captured Name","doc":"https://docs.example.com","models":{"Foo":{"name":"Captured model"}}}}`
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	snap, e := s.registrySnapshot(httptest.NewRequest("GET", "/", nil))
	if e != nil {
		t.Fatal(e)
	}
	s.catalogMu.Lock()
	newer := s.registryCache["modelsdev"]
	newer.ProviderMetadata["alpha"] = registryProviderMetadata{Name: "Newer cache name"}
	newer.Source.DataSHA256 = strings.Repeat("f", 64)
	s.registryCache["modelsdev"] = newer
	s.catalogMu.Unlock()
	providers, _, _ := registryProviders(snap)
	if providerNamed(t, providers, "alpha").Name != "Captured Name" || snap.Sources[1].DataSHA256 == strings.Repeat("f", 64) {
		t.Fatal("provider metadata rebound to different source snapshot")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); registryProviders(snap) }()
	}
	wg.Wait()
	c.ModelRegistry.Sources.ModelsDev = false
	disabled, e := s.registrySnapshot(httptest.NewRequest("GET", "/", nil))
	if e != nil || len(disabled.ProviderMetadata) != 0 {
		t.Fatal("disabled optional provider facts retained")
	}
	if _, e = s.cachedRegistrySource(context.Background(), context.Background(), "cost_map", time.Second, time.Minute); e != nil {
		t.Fatal(e)
	}
}

func TestRegistryPreservesPublishedDecisionAndServiceProfiles(t *testing.T) {
	raw := []byte(`{"sample_spec":{},"fallback_generalizations":{},"eu_jev/eu-jeff-latest":{"litellm_provider":"eu_jev","mode":"evaluation","supported_endpoints":["/v1/systemone"],"input_cost_per_token":0.000003,"supports_box_questions":false},"service/guard":{"litellm_provider":"service","mode":"guardrail","guardrail_cost_per_unit":{"contentPolicyUnits":0.001,"sensitiveInformationPolicyFreeUnits":0,"arbitrary":99}},"service/search":{"litellm_provider":"service","mode":"search","input_cost_per_query":0.01},"service/vector":{"litellm_provider":"service","mode":"vector_store","vector_store_cost_per_gb_per_day":0.1}}`)
	models, e := parseRegistryCostMap(raw)
	if e != nil || len(models) != 4 {
		t.Fatal("published services dropped", e, len(models))
	}
	providers, rows, facets := registryProviders(registryResearchSnapshot{Models: models})
	decision := providerNamed(t, providers, "eu_jev")
	if decision.ModelCount != 1 || len(rows["eu_jev"]) != 1 || rows["eu_jev"][0].Mode != "evaluation" || !slices.Contains(facets.SupportedEndpoints, "/v1/systemone") {
		t.Fatal("published decision contract reclassified or lost")
	}
	service := providerNamed(t, providers, "service")
	if service.ModelCount != 3 {
		t.Fatal("service offerings omitted")
	}
	for _, row := range rows["service"] {
		if row.Mode == "guardrail" {
			if len(row.Offer.Prices) != 2 || row.Offer.Prices[0].Unit != "per_unit" {
				t.Fatal("structured published guardrail units lost")
			}
			for _, price := range row.Offer.Prices {
				if price.Condition == "arbitrary" {
					t.Fatal("unapproved condition projected")
				}
			}
		}
	}
}
