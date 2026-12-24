package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func quoteString(value string) *string { return &value }
func TestAdvisoryCostExactArithmeticAndCoverage(t *testing.T) {
	cases := []struct {
		name                                string
		quote                               advisoryCostQuote
		input                               costEstimateRequest
		status, total, known, daily, thirty string
	}{
		{"text", advisoryCostQuote{Status: "available", InputPerMillion: "0.15", OutputPerMillion: "0.6"}, costEstimateRequest{InputTokens: quoteString("3"), OutputTokens: quoteString("5"), RequestsPerDay: quoteString("100")}, "available", "0.00000345", "0.00000345", "0.000345", "0.01035"},
		{"tiny", advisoryCostQuote{Status: "available", InputPerMillion: "0.000000000000000001", OutputPerMillion: "0"}, costEstimateRequest{InputTokens: quoteString("1")}, "available", "0.000000000000000000000001", "0.000000000000000000000001", "0.000000000000000000000001", "0.00000000000000000000003"},
		{"media", advisoryCostQuote{Status: "available", UnitPrice: "0.04"}, costEstimateRequest{Quantity: quoteString("2.500"), RequestsPerDay: quoteString("3")}, "available", "0.1", "0.1", "0.3", "9"},
		{"partial", advisoryCostQuote{Status: "partial", InputPerMillion: "0.15"}, costEstimateRequest{InputTokens: quoteString("2"), OutputTokens: quoteString("5")}, "partial", "", "0.0000003", "", ""},
		{"unknown", advisoryCostQuote{Status: "unknown"}, costEstimateRequest{InputTokens: quoteString("0")}, "unknown", "", "", "", ""},
		{"disagreement", advisoryCostQuote{Status: "available", Confidence: "higher_of_disagreeing", InputPerMillion: "2", OutputPerMillion: "4"}, costEstimateRequest{InputTokens: quoteString("1")}, "available", "0.000002", "0.000002", "0.000002", "0.00006"},
	}
	text := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := tc.quote
			calculateAdvisoryQuote(&q, tc.input)
			if q.Status != tc.status || text(q.TotalUSD) != tc.total || text(q.KnownSubtotalUSD) != tc.known || text(q.DailyUSD) != tc.daily || text(q.ThirtyDayUSD) != tc.thirty {
				t.Fatal("incorrect exact quote", q)
			}
			if q.RequestsPerDay == "" {
				t.Fatal("request multiplier missing")
			}
			if q.TotalUSD != nil && q.KnownSubtotalUSD == nil {
				t.Fatal("total without covered subtotal")
			}
		})
	}
}

func TestAdvisoryCostCanonicalRequest(t *testing.T) {
	invalid := []string{
		`{}`, `{"source":"openrouter","model_id":"x"}`, `{"source":"openrouter","model_id":"x","input_tokens":1}`, `{"source":"openrouter","model_id":"x","Input_tokens":"1"}`, `{"source":"openrouter","model_id":"x","input_tokens":"1","input_tokens":"2"}`, `{"source":"openrouter","model_id":"x","input_tokens":null}`, `{"source":"openrouter","model_id":"x","input_tokens":"01"}`, `{"source":"openrouter","model_id":"x","input_tokens":"1e3"}`, `{"source":"openrouter","model_id":"x","input_tokens":"-1"}`, `{"source":"openrouter","model_id":"x","input_tokens":"1.0"}`, `{"source":"openrouter","model_id":"x","input_tokens":"1","price":"0"}`, `{"source":"openrouter","model_id":"x","input_tokens":"1","provider_id":"private"}`, `{"source":"openrouter","model_id":"x","input_tokens":"1","requests_per_day":"+1"}`, `{"source":"openrouter","model_id":"x","input_tokens":"1","expected_basis_id":"invalid"}`, `{"source":"cost_map","model_id":"x","quantity":".5","unit":"per_image"}`, `{"source":"cost_map","model_id":"x","quantity":"1","unit":"per_image","input_tokens":"1"}`, `{"source":"cost_map","model_id":"x","quantity":"1"}`, `{"source":"configured","model_id":"x","input_tokens":"1"}`, `{"source":"openrouter","model_id":"x","input_tokens":"1"} {}`,
	}
	for _, body := range invalid {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		if _, ok := decodeCostEstimate(w, r); ok || w.Code != 400 {
			t.Fatal("accepted ambiguous request", body, w.Code)
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"source":"cost_map","model_id":"x","quantity":"1.00","unit":"per_image","requests_per_day":"0"}`))
	if _, ok := decodeCostEstimate(w, r); !ok {
		t.Fatal("valid decimal quote refused", w.Code)
	}
}

func TestAdvisoryCostHTTPSourceBasisAndFailure(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["advisory_cost_calculator"] = true
	c.Features["external_model_catalog"] = true
	calls := 0
	beforeVersion := s.version.Load()
	defer func() {
		if s.version.Load() != beforeVersion {
			t.Fatal("read-only calculator mutated control version")
		}
	}()
	offline := false
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if offline {
			return nil, errors.New("controlled offline")
		}
		if r.Header.Get("Authorization") != "" {
			t.Fatal("public price fetch leaked credential")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"lab/model","pricing":{"prompt":"0.00000015","completion":"0.0000006"}},{"id":"lab/partial","pricing":{"prompt":"0.00000015"}},{"id":"lab/free","pricing":{"prompt":"0","completion":"0"}}]}`))}, nil
	})
	post := func(body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "POST", "/api/v1/admin/pricing/estimate", cookie, "", body)
	}
	first := post(`{"source":"openrouter","model_id":"lab/model","input_tokens":"3","output_tokens":"5"}`)
	var q advisoryCostQuote
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &q) != nil || q.TotalUSD == nil || *q.TotalUSD != "0.00000345" || q.RateSource != "openrouter" || len(q.BasisID) != 64 || calls != 1 {
		t.Fatal("source quote", first.Code, first.Body.String(), calls)
	}
	if first.Header().Get("Cache-Control") != "no-store" || first.Header().Get("X-Request-Id") == "" {
		t.Fatal("quote lacks privacy/correlation", first.Header())
	}
	second := post(`{"source":"openrouter","model_id":"lab/model","input_tokens":"1","requests_per_day":"2","expected_basis_id":"` + q.BasisID + `"}`)
	var changed advisoryCostQuote
	_ = json.Unmarshal(second.Body.Bytes(), &changed)
	if second.Code != 200 || changed.BasisID != q.BasisID || changed.DailyUSD == nil || *changed.DailyUSD != "0.0000003" {
		t.Fatal("quantities changed rate basis", second.Code, second.Body.String())
	}
	partial := post(`{"source":"openrouter","model_id":"lab/partial","input_tokens":"2","output_tokens":"5"}`)
	var p advisoryCostQuote
	_ = json.Unmarshal(partial.Body.Bytes(), &p)
	if partial.Code != 200 || p.Status != "estimated" || p.TotalUSD == nil || *p.TotalUSD != "0.00000105" || len(p.EstimateBasis) == 0 {
		t.Fatal("unpriced output became free", partial.Code, partial.Body.String())
	}
	if r := post(`{"source":"openrouter","model_id":"lab/free","input_tokens":"100"}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"total_usd":"0"`) {
		t.Fatal("provider published zero", r.Code)
	}
	s.catalogMu.Lock()
	entry := s.catalogCache["openrouter"]
	entry.FetchedAt = time.Now().Add(-time.Hour)
	s.catalogCache["openrouter"] = entry
	s.catalogMu.Unlock()
	offline = true
	stale := post(`{"source":"openrouter","model_id":"lab/model","input_tokens":"3"}`)
	var st advisoryCostQuote
	_ = json.Unmarshal(stale.Body.Bytes(), &st)
	if stale.Code != 200 || !st.Stale || st.FetchedAt == nil || !st.FetchedAt.Equal(entry.FetchedAt) {
		t.Fatal("stale rate re-dated", stale.Code)
	}
	if r := post(`{"source":"openrouter","model_id":"lab/model","input_tokens":"3","expected_basis_id":"` + q.BasisID + `"}`); r.Code != 409 {
		t.Fatal("basis drift accepted", r.Code)
	}
	if r := post(`{"source":"cost_map","model_id":"new","input_tokens":"1"}`); r.Code != 503 {
		t.Fatal("unavailable became quote", r.Code)
	}
	if r := adminProviderRequest(s, "POST", "/api/v1/admin/pricing/estimate", "", "", `{}`); r.Code != 401 {
		t.Fatal("anonymous calculator", r.Code)
	}
	c.Features["advisory_cost_calculator"] = false
	before := calls
	if r := post(`{"source":"openrouter","model_id":"lab/model","input_tokens":"1"}`); r.Code != 404 || calls != before {
		t.Fatal("disabled quote fetched", r.Code, calls)
	}
}

func TestAdvisoryCostLongContext(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["advisory_cost_calculator"] = true
	c.Features["external_model_catalog"] = true
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{
			"lab/model":{"litellm_provider":"lab","mode":"chat","input_cost_per_token":1e-7,"output_cost_per_token":5e-7,
				"input_cost_per_token_above_100k_tokens":5e-7,"output_cost_per_token_above_100k_tokens":2.5e-6,
				"input_cost_per_token_batches":5e-8,"output_cost_per_token_batches":2.5e-7,
				"input_cost_per_token_above_100k_tokens_batches":2.5e-7,"output_cost_per_token_above_100k_tokens_batches":1.25e-6,
				"input_cost_per_token_flex":5e-8,"output_cost_per_token_flex":2.5e-7},
			"lab/incomplete":{"litellm_provider":"lab","mode":"chat","input_cost_per_token":1e-7,"output_cost_per_token":5e-7,
				"input_cost_per_token_above_100k_tokens":5e-7,
				"input_cost_per_token_batches":5e-8,"output_cost_per_token_batches":2.5e-7,
				"input_cost_per_token_above_100k_tokens_batches":2.5e-7}
		}`))}, nil
	})
	var baseBasis string
	for _, tc := range []struct {
		name, model, input, tier, total, reason string
	}{
		{"below", "model", "99999", "default", "0.0100499", ""},
		{"at", "model", "100000", "default", "0.01005", ""},
		{"above", "model", "100001", "default", "0.0502505", ""},
		{"batch", "model", "100001", "batch", "0.02512525", ""},
		{"unpriced flex", "model", "100001", "flex", "", "service_tier_long_context_unpriced"},
		{"incomplete", "incomplete", "100001", "default", "", "service_tier_long_context_unpriced"},
		{"incomplete batch at threshold", "incomplete", "100000", "batch", "0.005025", ""},
		{"incomplete batch above threshold", "incomplete", "100001", "batch", "", "service_tier_long_context_unpriced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"source":"cost_map","model_id":"lab/` + tc.model + `","input_tokens":"` + tc.input + `","output_tokens":"100","service_tier":"` + tc.tier + `"}`
			response := adminProviderRequest(s, "POST", "/api/v1/admin/pricing/estimate", cookie, "", body)
			var q advisoryCostQuote
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &q) != nil {
				t.Fatal(response.Code, response.Body.String())
			}
			if tc.total == "" {
				if q.Status != "estimated" || q.TotalUSD == nil || len(q.EstimateBasis) == 0 {
					t.Fatal(response.Body.String())
				}
				return
			}
			if q.Status != "available" || q.TotalUSD == nil || *q.TotalUSD != tc.total {
				t.Fatal(response.Body.String())
			}
			switch tc.name {
			case "below":
				baseBasis = q.BasisID
			case "at":
				if q.BasisID != baseBasis {
					t.Fatal("quantity changed the base rate basis")
				}
			case "above":
				if q.BasisID != baseBasis {
					t.Fatal("crossing the threshold changed the published rate basis")
				}
			}
		})
	}
}

func TestAdvisoryCostCommunityMediaAndManualProfiles(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["advisory_cost_calculator"] = true
	c.Features["external_model_catalog"] = true
	c.Features["automatic_price_catalog"] = true
	c.Features["manual_price_catalog"] = true
	now := time.Now().UTC()
	s.catalogCache["cost_map"] = catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: now, Models: []catalogModel{{ID: "community/free", Source: "cost_map", Mode: "chat", Pricing: json.RawMessage(`{"input_cost_per_token":0,"output_cost_per_token":0}`)}, {ID: "community/image", Source: "cost_map", Mode: "image_generation", Pricing: json.RawMessage(`{"output_cost_per_image":0.04}`)}}}
	post := func(body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "POST", "/api/v1/admin/pricing/estimate", cookie, "", body)
	}
	if r := post(`{"source":"cost_map","model_id":"community/free","input_tokens":"100"}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"reason":"zero_rate_needs_corroboration"`) || strings.Contains(r.Body.String(), `"total_usd"`) {
		t.Fatal("uncorroborated community zero", r.Code, r.Body.String())
	}
	r := post(`{"source":"cost_map","model_id":"community/image","quantity":"2.50","unit":"per_image","requests_per_day":"3"}`)
	var q advisoryCostQuote
	_ = json.Unmarshal(r.Body.Bytes(), &q)
	if r.Code != 200 || q.TotalUSD == nil || *q.TotalUSD != "0.1" || q.Quantity != "2.5" || q.ThirtyDayUSD == nil || *q.ThirtyDayUSD != "9" {
		t.Fatal("media unit quote", r.Code, r.Body.String())
	}
	if r := post(`{"source":"cost_map","model_id":"community/image","quantity":"2","unit":"per_character"}`); r.Code != 422 {
		t.Fatal("unit mismatch converted", r.Code)
	}
	target := c.Models[0].Targets[0]
	c.Features["price_source_cost_map"] = false
	c.Features["price_source_modelsdev"] = false
	c.PriceBook = []config.ManualPrice{{ProviderID: target.Provider, ModelID: target.Model, InputPerMillion: "2", OutputPerMillion: "3", EffectiveFrom: now.Add(-time.Hour).Format(time.RFC3339), SourceURL: "https://example.com/approved-rate"}}
	request, _ := json.Marshal(map[string]string{"source": "configured", "alias": c.Models[0].ID, "provider_id": target.Provider, "model_id": target.Model, "input_tokens": "1000000", "output_tokens": "1000000"})
	r = post(string(request))
	q = advisoryCostQuote{}
	_ = json.Unmarshal(r.Body.Bytes(), &q)
	if r.Code != 200 || q.TotalUSD == nil || *q.TotalUSD != "5" || q.Source != "configured" || q.RateSource != "manual" || !q.Manual || q.EffectiveFrom == "" {
		t.Fatal("versioned manual profile", r.Code, r.Body.String())
	}
	for _, role := range []string{"admin", "viewer", "operator", "user", "team_admin"} {
		req := httptest.NewRequest("POST", "/", nil)
		req.Pattern = "POST /api/admin/pricing/estimate"
		want := role == "admin" || role == "viewer" || role == "operator"
		if consoleRouteAllowed(role, req) != want {
			t.Fatal("calculator role policy", role)
		}
	}
}
