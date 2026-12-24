package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Literal independently calculated oracles cover products beyond int64 and a
// nonzero amount below 18 decimal places. No UI float or author DTO is used.
func TestAdvisoryCostIndependentExactBasisAndUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, cookie := adminFixture(t)
		c := s.config.Load()
		c.Features["external_model_catalog"] = true
		c.Features["advisory_cost_calculator"] = true
		published := time.Now().UTC()
		s.catalogCache["modelsdev"] = catalogSnapshot{Source: "modelsdev", SourceURL: catalogURLs["modelsdev"], FetchedAt: published, Models: []catalogModel{
			{ID: "lab/tiny", Source: "modelsdev", OutputModalities: []string{"text"}, Pricing: json.RawMessage(`{"input":"0.000000000000000001","output":0}`)},
			{ID: "lab/partial", Source: "modelsdev", OutputModalities: []string{"text"}, Pricing: json.RawMessage(`{"input":2}`)},
			{ID: "lab/unknown", Source: "modelsdev", OutputModalities: []string{"text"}, Pricing: json.RawMessage(`{"input":null,"output":null}`)},
		}}
		calls := 0
		s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Header.Get("Authorization") != "" {
				t.Fatal("price fetch carried a credential")
			}
			return nil, errors.New("independent controlled source outage")
		})
		post := func(body string) (*httptest.ResponseRecorder, map[string]json.RawMessage) {
			t.Helper()
			r := httptest.NewRequest("POST", "/api/v1/admin/pricing/estimate", strings.NewReader(body))
			r.Header.Set("Cookie", cookie)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			var v map[string]json.RawMessage
			if json.Unmarshal(w.Body.Bytes(), &v) != nil {
				t.Fatal("non-JSON calculator response", w.Code)
			}
			return w, v
		}
		assertField := func(v map[string]json.RawMessage, key, want string) {
			t.Helper()
			var got string
			if json.Unmarshal(v[key], &got) != nil || got != want {
				t.Fatal("exact field", key, string(v[key]), want)
			}
		}
		w, v := post(`{"source":"modelsdev","model_id":"lab/tiny","input_tokens":"1","requests_per_day":"3"}`)
		if w.Code != 200 {
			t.Fatal("initial quote", w.Code)
		}
		assertField(v, "total_usd", "0.000000000000000000000001")
		assertField(v, "daily_usd", "0.000000000000000000000003")
		assertField(v, "thirty_day_usd", "0.00000000000000000000009")
		var basis string
		_ = json.Unmarshal(v["basis_id"], &basis)
		if len(basis) != 64 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Request-Id") == "" {
			t.Fatal("missing rate identity/privacy/correlation")
		}
		w, v = post(`{"source":"modelsdev","model_id":"lab/tiny","input_tokens":"999999999999999999","requests_per_day":"999999999999999999","expected_basis_id":"` + basis + `"}`)
		if w.Code != 200 {
			t.Fatal("quantities changed immutable rate basis", w.Code)
		}
		assertField(v, "total_usd", "0.000000999999999999999999")
		assertField(v, "daily_usd", "999999999999.999998000000000000000001")
		assertField(v, "thirty_day_usd", "29999999999999.99994000000000000000003")
		w, v = post(`{"source":"modelsdev","model_id":"lab/partial","input_tokens":"2","output_tokens":"3","requests_per_day":"7"}`)
		if w.Code != 200 {
			t.Fatal("partial quote", w.Code)
		}
		assertField(v, "status", "estimated")
		assertField(v, "total_usd", "0.00001")
		assertField(v, "daily_usd", "0.00007")
		assertField(v, "thirty_day_usd", "0.0021")
		if _, present := v["known_subtotal_usd"]; present {
			t.Fatal("estimated total labeled as known")
		}
		var estimateBasis []string
		if json.Unmarshal(v["basis"], &estimateBasis) != nil || len(estimateBasis) == 0 {
			t.Fatal("missing basis for the estimated output rate")
		}
		w, v = post(`{"source":"modelsdev","model_id":"lab/unknown","input_tokens":"0","output_tokens":"0","requests_per_day":"0"}`)
		if w.Code != 200 {
			t.Fatal("unknown reference", w.Code)
		}
		assertField(v, "status", "unknown")
		for _, key := range []string{"total_usd", "daily_usd", "thirty_day_usd", "known_subtotal_usd"} {
			if _, ok := v[key]; ok {
				t.Fatal("unknown reference became free", key)
			}
		}
		// Advance the controlled synctest clock beyond the existing cache lifetime;
		// this is not a wall-clock timing assertion or a sleep/retry for success.
		time.Sleep(16 * time.Minute)
		w, v = post(`{"source":"modelsdev","model_id":"lab/tiny","input_tokens":"1"}`)
		if w.Code != 200 || string(v["stale"]) != "true" {
			t.Fatal("source outage hid stale identity", w.Code)
		}
		var stamp time.Time
		if json.Unmarshal(v["fetched_at"], &stamp) != nil || !stamp.Equal(published) {
			t.Fatal("stale source was re-dated")
		}
		if w, _ := post(`{"source":"modelsdev","model_id":"lab/tiny","input_tokens":"1","expected_basis_id":"` + basis + `"}`); w.Code != 409 {
			t.Fatal("changed reference state accepted as reviewed basis", w.Code)
		}
		if calls != 2 {
			t.Fatal("unexpected external fetch count", calls)
		}
	})
}

func TestAdvisoryCostIndependentReadPermissionAndStrictRequest(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["external_model_catalog"] = true
	c.Features["advisory_cost_calculator"] = true
	c.Features["admin_viewer"] = true
	viewer := "gw_independent_quote_viewer_token_local_only"
	digest := sha256.Sum256([]byte(viewer))
	t.Setenv("INDEPENDENT_QUOTE_VIEWER_SHA", hex.EncodeToString(digest[:]))
	c.Admin.ViewerSHA256Env = "INDEPENDENT_QUOTE_VIEWER_SHA"
	s.catalogCache["openrouter"] = catalogSnapshot{Source: "openrouter", SourceURL: catalogURLs["openrouter"], FetchedAt: time.Now(), Models: []catalogModel{{ID: "lab/model", Source: "openrouter", Pricing: json.RawMessage(`{"prompt":"0.000001","completion":"0"}`)}}}
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("strict/permission case fetched an external source")
		return nil, nil
	})
	login := httptest.NewRequest("POST", "/api/v1/admin/login", strings.NewReader(`{"token":"`+viewer+`"}`))
	lw := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: lw}, login)
	if lw.Code != 200 || len(lw.Result().Cookies()) != 1 {
		t.Fatal("viewer login fixture", lw.Code)
	}
	valid := `{"source":"openrouter","model_id":"lab/model","input_tokens":"1"}`
	post := func(body, session string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/v1/admin/pricing/estimate", strings.NewReader(body))
		if session != "" {
			r.Header.Set("Cookie", session)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := post(valid, lw.Result().Cookies()[0].String()); got.Code != 200 {
		t.Fatal("read-only quote excluded authorized viewer", got.Code)
	}
	if got := post(valid, ""); got.Code != 401 {
		t.Fatal("anonymous quote", got.Code)
	}
	for _, role := range []string{"user", "team_viewer", "team_admin"} {
		r := httptest.NewRequest("POST", "/api/admin/pricing/estimate", nil)
		r.Pattern = "POST /api/admin/pricing/estimate"
		if consoleRouteAllowed(role, r) {
			t.Fatal("private catalog permission granted to scoped role", role)
		}
	}
	for _, body := range []string{
		`{"source":"openrouter","model_id":"lab/model","input_tokens":"1","input_per_million":"0"}`,
		`{"source":"openrouter","model_id":"lab/model","input_tokens":"1","source_url":"https://not-a-price-source.invalid"}`,
		`{"source":"openrouter","model_id":"lab/model","input_tokens":"1","requests_per_day":null}`,
		`{"source":"openrouter","model_id":"lab/model","input_tokens":"1","requests_per_day":"1000000000000000000"}`,
		`{"source":"openrouter","model_id":"lab/model","input_tokens":"1","\u0073ource":"cost_map"}`,
		`{"source":"openrouter","model_id":"lab/model","input_tokens":"1","quantity":"1","unit":"per_image"}`,
	} {
		if got := post(body, cookie); got.Code != 400 {
			t.Fatal("accepted unreviewed or ambiguous quote request", got.Code)
		}
	}
	before := s.version.Load()
	c.Features["advisory_cost_calculator"] = false
	if got := post(valid, cookie); got.Code != 404 {
		t.Fatal("disabled calculator", got.Code)
	}
	if s.version.Load() != before {
		t.Fatal("read-only quotes changed control version")
	}
}

func TestAdvisoryCostQuotesHigherDisagreeingRates(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	for _, flag := range []string{"external_model_catalog", "advisory_cost_calculator", "automatic_price_catalog", "price_source_cost_map", "price_source_modelsdev"} {
		c.Features[flag] = true
	}
	c.PriceBook = nil
	c.Providers[0].BaseURL = "https://api.openai.com/v1"
	s.catalogCache["cost_map"] = catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: time.Now(), Models: []catalogModel{{ID: "upstream-model", Provider: "openai", Source: "cost_map", Mode: "chat", Pricing: json.RawMessage(`{"input_cost_per_token":"0.000001","output_cost_per_token":"0.000002"}`)}}}
	s.catalogCache["modelsdev"] = catalogSnapshot{Source: "modelsdev", SourceURL: catalogURLs["modelsdev"], FetchedAt: time.Now(), Models: []catalogModel{{ID: "openai/upstream-model", Provider: "openai", Source: "modelsdev", OutputModalities: []string{"text"}, Pricing: json.RawMessage(`{"input":2,"output":4}`)}}}
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("configured quote unexpectedly fetched source")
		return nil, nil
	})
	r := httptest.NewRequest("POST", "/api/v1/admin/pricing/estimate", strings.NewReader(`{"source":"configured","alias":"public","provider_id":"a","model_id":"upstream-model","input_tokens":"1000000","output_tokens":"1000000","requests_per_day":"2"}`))
	r.Header.Set("Cookie", cookie)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var v map[string]json.RawMessage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
		t.Fatal("configured quote failed", w.Code, w.Body.String())
	}
	for key, want := range map[string]string{
		"status": `"available"`, "confidence": `"higher_of_disagreeing"`, "rate_source": `"modelsdev"`,
		"input_per_million": `"2"`, "output_per_million": `"4"`,
		"total_usd": `"6"`, "daily_usd": `"12"`, "thirty_day_usd": `"360"`,
	} {
		if string(v[key]) != want {
			t.Fatalf("%s = %s, want %s (%s)", key, v[key], want, w.Body.String())
		}
	}
	if !strings.Contains(string(v["warnings"]), `"sources_disagree"`) {
		t.Fatal("catalog disagreement warning missing", w.Body.String())
	}
}
