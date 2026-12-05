package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const independentRegistryFiltersSource = `{
 "alpha/Trap":{"litellm_provider":"alpha","mode":"chat","supported_modalities":["text","image"],"supported_output_modalities":["text"],"max_input_tokens":100000,"max_output_tokens":100,"supports_function_calling":false,"supports_reasoning":false,"input_cost_per_token":0},
 "beta/Trap":{"litellm_provider":"beta","mode":"chat","supported_modalities":["text"],"supported_output_modalities":["text"],"max_input_tokens":1024,"max_output_tokens":8192,"supports_function_calling":true,"supports_reasoning":true,"input_cost_per_token":2e-18},
 "alpha/Complete":{"litellm_provider":"alpha","mode":"chat","supported_modalities":["text","image"],"supported_output_modalities":["text"],"max_input_tokens":100000,"max_output_tokens":8192,"supports_function_calling":true,"supports_reasoning":true,"supports_response_schema":true,"supports_prompt_caching":true,"input_cost_per_token":0,"output_cost_per_token":0.000001,"cache_read_input_token_cost":1e-18,"cache_creation_input_token_cost":2e-18,"deprecation_date":"2099-12-01"},
 "alpha/One":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":1e-18,"output_cost_per_token":2e-18,"supports_function_calling":false},
 "alpha/Two":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":2e-18,"output_cost_per_token":1e-18},
 "alpha/DBU":{"litellm_provider":"alpha","mode":"chat","input_dbu_cost_per_token":0},
 "alpha/Audio":{"litellm_provider":"alpha","mode":"chat","input_cost_per_audio_token":0},
 "alpha/Tier":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token_above_200k_tokens":0,"cache_read_input_token_cost_above_200k_tokens":0},
 "alpha/Unknown":{"litellm_provider":"alpha","mode":"chat","supports_reasoning":null,"max_tokens":1000000},
 "alpha/ZeroLimit":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":0,"max_output_tokens":0},
 "alpha/Mixed":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":4e-18,"cache_creation_input_token_cost":3e-18},
 "beta/Mixed":{"litellm_provider":"beta","mode":"chat","input_cost_per_token":3e-18,"cache_creation_input_token_cost":4e-18}
}`

func independentFilteredModels(t *testing.T, query string) []registryModel {
	t.Helper()
	models, err := parseRegistryCostMap([]byte(independentRegistryFiltersSource))
	if err != nil {
		t.Fatal(err)
	}
	f, err := registryListQuery(httptest.NewRequest("GET", "/v1/registry/models?"+query, nil), true)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := filterRegistryModels(models, f, true)
	return out
}

func TestModelRegistryFiltersIndependentSameOfferUnknownAndExactColumnProof(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"input_modalities=text,image&tools=true", []string{"Complete"}},
		{"q=beta%2F&input_modalities=image", []string{}},
		{"min_input_tokens=100000&min_output_tokens=8192", []string{"Complete"}},
		{"tools=false", []string{"One", "Trap"}},
		{"reasoning=false", []string{"Trap"}},
		{"json=true&cache=true&deprecation=published", []string{"Complete"}},
		{"zero_listed_price=true", []string{"Audio", "Complete", "Tier", "Trap"}},
		{"zero_listed_price=false", []string{"Mixed", "One", "Trap", "Two"}},
		{"min_input_tokens=0", []string{"Complete", "Trap", "ZeroLimit"}},
		{"provider=beta&min_input_tokens=100000", []string{}},
	} {
		got := []string{}
		for _, m := range independentFilteredModels(t, tc.query) {
			got = append(got, m.ModelID)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: got %v want %v", tc.query, got, tc.want)
		}
	}
	models := independentFilteredModels(t, "q=Mixed")
	if len(models) != 1 || len(models[0].Offers) != 2 || len(models[0].MatchingOfferIDs) != 2 {
		t.Fatal("matching altered original offers")
	}
	columns := *models[0].Columns
	if columns["input_price"].Value != "0.000000000000000003" || columns["input_price"].OfferID != "beta/Mixed" || columns["cache_write_price"].OfferID != "alpha/Mixed" {
		t.Fatal("independent column selection lost exact source attribution", columns)
	}
	models = independentFilteredModels(t, "q=Mixed&provider=alpha")
	if len(models[0].Offers) != 2 || len(models[0].MatchingOfferIDs) != 1 || (*models[0].Columns)["input_price"].Value != "0.000000000000000004" {
		t.Fatal("column used nonmatching offer or detail was pruned")
	}
	for _, label := range []string{"DBU", "Audio", "Tier", "Unknown"} {
		m := independentFilteredModels(t, "q="+label)[0]
		if _, known := (*m.Columns)["input_price"]; known {
			t.Fatal("incomparable or absent price became base USD token rate", label)
		}
	}
}

func TestModelRegistryFiltersIndependentNumericUnknownLastAndStrictAdmission(t *testing.T) {
	for _, direction := range []string{"asc", "desc"} {
		models := independentFilteredModels(t, "sort=input_price&direction="+direction)
		known := []string{}
		unknownSeen := false
		for _, m := range models {
			_, ok := (*m.Columns)["input_price"]
			if !ok {
				unknownSeen = true
				continue
			}
			if unknownSeen {
				t.Fatal("unknown moved before known", direction)
			}
			known = append(known, m.ModelID)
		}
		want := []string{"Complete", "Trap", "One", "Two", "Mixed"}
		if direction == "desc" {
			want = []string{"Mixed", "Two", "One", "Complete", "Trap"}
		}
		if !reflect.DeepEqual(known, want) {
			t.Fatal("exact decimal order or tie-break changed", direction, known)
		}
	}
	for _, q := range []string{"tools=1", "tools=", "tools=true&tools=false", "min_input_tokens=01", "min_output_tokens=9007199254740992", "min_output_tokens=-1", "input_modalities=text,text", "input_modalities=text,", "provider=", "sort=unknown", "direction=ASC", "output_modality=%00", "q=x&unknown=y"} {
		if _, err := registryListQuery(httptest.NewRequest("GET", "/v1/registry/models?"+q, nil), true); err == nil {
			t.Fatal("ambiguous/unbounded query admitted", q)
		}
	}
	for _, q := range []string{"tools=false", "sort=model", "direction=asc", "provider=alpha"} {
		if _, err := registryListQuery(httptest.NewRequest("GET", "/v1/registry/models?"+q, nil), false); err == nil {
			t.Fatal("disabled advanced query admitted", q)
		}
	}
}

func TestModelRegistryFiltersIndependentPublicFlagBoundaryAndPagination(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["model_registry"] = true
	c.Features["model_registry_filters"] = true
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != registryCostMapURL || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("public filter introduced private source/session")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(independentRegistryFiltersSource))}, nil
	})
	get := func(query string, want int) map[string]json.RawMessage {
		r := httptest.NewRequest("GET", "/v1/registry/models?"+query, nil)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(query, w.Code, w.Body.String())
		}
		var body map[string]json.RawMessage
		if json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatal("invalid JSON")
		}
		return body
	}
	first := get("sort=input_price&direction=asc&limit=2", 200)
	var rows []registryModel
	if json.Unmarshal(first["models"], &rows) != nil || len(rows) != 2 || rows[0].ModelID != "Complete" || rows[1].ModelID != "Trap" {
		t.Fatal("sort happened after pagination")
	}
	second := get("sort=input_price&direction=asc&limit=2&offset=2", 200)
	if json.Unmarshal(second["models"], &rows) != nil || rows[0].ModelID != "One" || rows[1].ModelID != "Two" {
		t.Fatal("next page unstable")
	}
	c.Features["model_registry_filters"] = false
	get("sort=input_price", 400)
	basic := get("q=Mixed", 200)
	if string(basic["filters_enabled"]) != "false" || strings.Contains(string(basic["models"]), "columns") || strings.Contains(string(basic["models"]), "matching_offer_ids") {
		t.Fatal("disabled filter exposed enabled projection")
	}
}
