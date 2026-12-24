package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const workloadFixture = `{"a/Model":{"litellm_provider":"a","mode":"chat","input_cost_per_token":0.0000002,"output_cost_per_token":0.0000006,"max_input_tokens":1000,"max_output_tokens":1000},"b/Model":{"litellm_provider":"b","mode":"chat","input_cost_per_token":0.0000005,"output_cost_per_token":0.0000001,"max_input_tokens":1000,"max_output_tokens":1000},"partial/Partial":{"litellm_provider":"partial","mode":"chat","input_cost_per_token":0.0000001,"max_input_tokens":1000,"max_output_tokens":1000},"uncertain/UnknownLimit":{"litellm_provider":"uncertain","mode":"chat","input_cost_per_token":1e-24,"output_cost_per_token":2e-24},"over/OverLimit":{"litellm_provider":"over","mode":"chat","input_cost_per_token":1e-24,"output_cost_per_token":2e-24,"max_input_tokens":2,"max_output_tokens":1000},"zero/Zero":{"litellm_provider":"zero","mode":"chat","input_cost_per_token":0,"output_cost_per_token":0,"max_input_tokens":1000,"max_output_tokens":1000},"missing/Missing":{"litellm_provider":"missing","mode":"chat","max_input_tokens":1000,"max_output_tokens":1000},"embed/Embedding":{"litellm_provider":"embed","mode":"embedding","input_cost_per_token":0.0000002,"max_input_tokens":1000},"rerank/Reranker":{"litellm_provider":"rerank","mode":"rerank","input_cost_per_token":0.0000003,"max_input_tokens":1000},"decision/Decision":{"litellm_provider":"decision","mode":"evaluation","input_cost_per_token":0.0000002,"output_cost_per_token":0.0000001,"max_input_tokens":1000,"max_output_tokens":1000},"native/NativeDecision":{"litellm_provider":"native","mode":"decisions","input_cost_per_token":0.0000001,"output_cost_per_token":0.0000002,"max_input_tokens":1000,"max_output_tokens":1000},"image/Image":{"litellm_provider":"image","mode":"image_generation","output_cost_per_image":0.04,"max_input_tokens":1,"max_output_tokens":1},"video/Video":{"litellm_provider":"video","mode":"video_generation","output_cost_per_second":0.02,"output_cost_per_video_per_second":0.03}}`

func workloadSnapshot(t *testing.T) registryResearchSnapshot {
	t.Helper()
	models, e := parseRegistryCostMap([]byte(workloadFixture))
	if e != nil {
		t.Fatal(e)
	}
	return registryResearchSnapshot{Models: models, Sources: []registrySource{{Source: "cost_map", DataSHA256: strings.Repeat("a", 64), SourceURL: registryCostMapURL, FetchedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}}
}
func workloadInput(t *testing.T, body string) registryWorkloadRequest {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	v, ok := decodeRegistryWorkload(w, r)
	if !ok {
		t.Fatal("invalid test request", w.Code, w.Body.String())
	}
	return v
}
func workloadRowNamed(t *testing.T, rows []registryWorkloadRow, offer string) registryWorkloadRow {
	t.Helper()
	for _, row := range rows {
		if row.OfferID == offer {
			return row
		}
	}
	t.Fatal("missing row", offer)
	return registryWorkloadRow{}
}

func TestRegistryWorkloadUsesPublishedLongContext(t *testing.T) {
	models, err := parseRegistryCostMap([]byte(`{
		"a/Model":{"litellm_provider":"a","mode":"chat","max_input_tokens":200000,"max_output_tokens":1000,
			"input_cost_per_token":1e-7,"output_cost_per_token":5e-7,
			"input_cost_per_token_above_100k_tokens":5e-7,"output_cost_per_token_above_100k_tokens":2.5e-6},
		"b/Model":{"litellm_provider":"b","mode":"chat","max_input_tokens":200000,"max_output_tokens":1000,
			"input_cost_per_token":1e-7,"output_cost_per_token":5e-7,"output_cost_per_token_above_100k_tokens":2.5e-6}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := registryResearchSnapshot{Models: models, Sources: []registrySource{{Source: "cost_map"}}}
	input := workloadInput(t, `{"all_models":true,"input_tokens":"100001","output_tokens":"100"}`)
	out, err := calculateRegistryWorkload(t.Context(), snapshot, input)
	if err != nil {
		t.Fatal(err)
	}
	priced := workloadRowNamed(t, out.Rows, "a/Model").Quote
	if priced.TotalUSD == nil || *priced.TotalUSD != "0.0502505" {
		t.Fatal(priced)
	}
	missing := workloadRowNamed(t, out.Rows, "b/Model").Quote
	if missing.Status != "unknown" || missing.Reason != "service_tier_long_context_unpriced" || missing.TotalUSD != nil {
		t.Fatal(missing)
	}
}
func TestRegistryWorkloadExactPerOfferMathEligibilityAndOrder(t *testing.T) {
	snapshot := workloadSnapshot(t)
	input := workloadInput(t, `{"all_models":true,"input_tokens":"3","output_tokens":"5","requests_per_day":"100","limit":200}`)
	out, e := calculateRegistryWorkload(context.Background(), snapshot, input)
	if e != nil {
		t.Fatal(e)
	}
	a, b := workloadRowNamed(t, out.Rows, "a/Model"), workloadRowNamed(t, out.Rows, "b/Model")
	if a.Quote.TotalUSD == nil || *a.Quote.TotalUSD != "0.0000036" || *a.Quote.DailyUSD != "0.00036" || *a.Quote.ThirtyDayUSD != "0.0108" || b.Quote.TotalUSD == nil || *b.Quote.TotalUSD != "0.000002" {
		t.Fatal("same-offer exact arithmetic", a.Quote, b.Quote)
	}
	if a.Rank == nil || b.Rank == nil || *b.Rank >= *a.Rank {
		t.Fatal("cheapest comparable per-offer order")
	}
	partial := workloadRowNamed(t, out.Rows, "partial/Partial")
	if partial.Quote.Status != "partial" || partial.Quote.TotalUSD != nil || partial.Quote.KnownSubtotalUSD == nil || *partial.Quote.KnownSubtotalUSD != "0.0000003" || partial.Rank != nil {
		t.Fatal("partial promoted to complete")
	}
	unknown := workloadRowNamed(t, out.Rows, "uncertain/UnknownLimit")
	if unknown.Compatibility != "unknown" || unknown.Rank != nil || unknown.Quote.TotalUSD == nil || *unknown.Quote.TotalUSD != "0.000000000000000000000013" {
		t.Fatal("unknown limits or tiny rates rounded", unknown)
	}
	over := workloadRowNamed(t, out.Rows, "over/OverLimit")
	if over.Compatibility != "incompatible" || over.Quote.TotalUSD != nil || over.Rank != nil {
		t.Fatal("exceeded limit ranked")
	}
	zero := workloadRowNamed(t, out.Rows, "zero/Zero")
	if zero.Quote.Status != "unknown" || zero.Quote.TotalUSD != nil || zero.Rank != nil {
		t.Fatal("uncorroborated zero rates ranked")
	}
	for _, offer := range []string{"embed/Embedding", "rerank/Reranker"} {
		row := workloadRowNamed(t, out.Rows, offer)
		if row.Compatibility != "incompatible" || row.Quote.TotalUSD != nil {
			t.Fatal("input-only output invented", offer)
		}
	}
	if workloadRowNamed(t, out.Rows, "decision/Decision").Quote.TotalUSD == nil || workloadRowNamed(t, out.Rows, "native/NativeDecision").Quote.TotalUSD == nil {
		t.Fatal("declared token-priced decision profile excluded")
	}
	for i, row := range out.Rows {
		if row.Rank != nil && *row.Rank != i+1 {
			t.Fatal("global complete rank order")
		}
		if row.Quote.ModelID != row.OfferID || row.Quote.ProviderID != row.Provider || row.Quote.Source != "cost_map" || row.Quote.RequestsPerDay != "100" {
			t.Fatal("original provenance/echo")
		}
	}
	if out.Coverage.SourceModels != 12 || out.Coverage.SourceOffers != 13 || out.Coverage.ProfileOffers != 10 || out.Coverage.ExcludedOffers != 3 {
		t.Fatal("explicit allsource profile coverage", out.Coverage)
	}
}
func TestRegistryWorkloadZeroNoRateSelectedUnsupportedAndMedia(t *testing.T) {
	snapshot := workloadSnapshot(t)
	missing := comparedID(t, snapshot.Models, "Missing", "chat")
	image := comparedID(t, snapshot.Models, "Image", "image_generation")
	embed := comparedID(t, snapshot.Models, "Embedding", "embedding")
	input := workloadInput(t, `{"models":["`+missing+`","`+image+`","`+embed+`"],"input_tokens":"0","output_tokens":"0"}`)
	out, e := calculateRegistryWorkload(context.Background(), snapshot, input)
	if e != nil {
		t.Fatal(e)
	}
	noRate := workloadRowNamed(t, out.Rows, "missing/Missing")
	if noRate.Quote.Status != "unknown" || noRate.Quote.TotalUSD != nil || noRate.Quote.KnownSubtotalUSD != nil {
		t.Fatal("zero quantities invented a rate")
	}
	notApplicable := workloadRowNamed(t, out.Rows, "image/Image")
	if notApplicable.Compatibility != "not_applicable" || notApplicable.Quote.TotalUSD != nil {
		t.Fatal("unsupported selection silently priced")
	}
	embedded := workloadRowNamed(t, out.Rows, "embed/Embedding")
	if embedded.Quote.TotalUSD == nil || *embedded.Quote.TotalUSD != "0" {
		t.Fatal("valid zero-workload arithmetic")
	}
	media := workloadInput(t, `{"all_models":true,"quantity":"2.500","unit":"per_image","requests_per_day":"3"}`)
	out, e = calculateRegistryWorkload(context.Background(), snapshot, media)
	if e != nil || len(out.Rows) != 1 {
		t.Fatal("media scope", e)
	}
	row := out.Rows[0]
	if row.Compatibility != "unknown" || row.Rank != nil || row.Quote.TotalUSD == nil || *row.Quote.TotalUSD != "0.1" || *row.Quote.DailyUSD != "0.3" || *row.Quote.ThirtyDayUSD != "9" || row.Quote.Quantity != "2.5" || out.Workload.Quantity != "2.5" || row.Quote.Unit != "per_image" {
		t.Fatal("scalar unit/bounds/math", row)
	}
	video := workloadInput(t, `{"all_models":true,"quantity":"2","unit":"per_video_second"}`)
	out, e = calculateRegistryWorkload(context.Background(), snapshot, video)
	if e != nil || len(out.Rows) != 1 || out.Rows[0].Quote.Status != "conflict" || out.Rows[0].Quote.TotalUSD != nil {
		t.Fatal("conflicting same-offer media fields chosen silently", out, e)
	}
}
func TestRegistryWorkloadBasisDriftAndPaginationAreNotQuantityAuthority(t *testing.T) {
	snapshot := workloadSnapshot(t)
	first := workloadInput(t, `{"all_models":true,"input_tokens":"3","output_tokens":"5","limit":2}`)
	out, e := calculateRegistryWorkload(context.Background(), snapshot, first)
	if e != nil {
		t.Fatal(e)
	}
	second := workloadInput(t, `{"all_models":true,"input_tokens":"4","output_tokens":"7","requests_per_day":"0","offset":1,"limit":1,"expected_basis_id":"`+out.BasisID+`"}`)
	changed, e := calculateRegistryWorkload(context.Background(), snapshot, second)
	if e != nil || changed.BasisID != out.BasisID || len(changed.Rows) != 1 || changed.Rows[0].Quote.BasisID != out.Rows[1].Quote.BasisID || changed.Rows[0].Quote.DailyUSD == nil || *changed.Rows[0].Quote.DailyUSD != "0" {
		t.Fatal("quantities/pagination changed rate identity", e)
	}
	snapshot.Sources[0].FetchedAt = snapshot.Sources[0].FetchedAt.Add(time.Hour)
	same, e := calculateRegistryWorkload(context.Background(), snapshot, second)
	if e != nil || same.BasisID != out.BasisID {
		t.Fatal("capturetime changed content basis")
	}
	snapshot.Sources[0].DataSHA256 = strings.Repeat("b", 64)
	if _, e = calculateRegistryWorkload(context.Background(), snapshot, second); !errors.Is(e, errWorkloadBasisChanged) {
		t.Fatal("source change ignored expected basis")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e = calculateRegistryWorkload(cancelled, snapshot, first); !errors.Is(e, context.Canceled) {
		t.Fatal("computation ignored caller cancellation")
	}
}
func TestRegistryWorkloadRequestStrictCanonicalBody(t *testing.T) {
	id := "m_" + strings.Repeat("a", 64)
	for _, body := range []string{`{}`, `{"all_models":true,"input_tokens":1}`, `{"all_models":true,"input_tokens":null}`, `{"all_models":true,"input_tokens":"01"}`, `{"all_models":true,"input_tokens":"1e3"}`, `{"all_models":true,"input_tokens":"1","quantity":"1","unit":"per_image"}`, `{"all_models":true,"quantity":"1","unit":"per_second"}`, `{"all_models":true,"quantity":".1","unit":"per_image"}`, `{"all_models":true,"input_tokens":"1","requests_per_day":"-1"}`, `{"all_models":true,"input_tokens":"1","limit":null}`, `{"all_models":true,"input_tokens":"1","price":"0"}`, `{"all_models":true,"input_tokens":"1","input_tokens":"2"}`, `{"all_models":true,"models":["` + id + `"],"input_tokens":"1"}`, `{"models":["` + id + `","` + id + `"],"input_tokens":"1"}`, `{"models":["alias"],"input_tokens":"1"}`} {
		w := httptest.NewRecorder()
		if _, ok := decodeRegistryWorkload(w, httptest.NewRequest("POST", "/", strings.NewReader(body))); ok || w.Code != 400 {
			t.Fatal("unsafe workload request", body, w.Code)
		}
	}
	w := httptest.NewRecorder()
	huge := `{"all_models":true,"input_tokens":"1","x":"` + strings.Repeat("x", 17<<10) + `"}`
	if _, ok := decodeRegistryWorkload(w, httptest.NewRequest("POST", "/", strings.NewReader(huge))); ok || w.Code != 413 {
		t.Fatal("unbounded workload body")
	}
}
func TestRegistryWorkloadPublicHTTPFlagPrivacyAndDrift(t *testing.T) {
	s := registryGateway(t)
	c := s.config.Load()
	c.Features["model_registry_cost_comparison"] = true
	c.Features["advisory_cost_calculator"] = false
	c.Features["model_registry_compare"] = false
	c.Models[0].ID = "private-alias-canary"
	c.Providers[0].ID = "private-provider-canary"
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != registryCostMapURL || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("private source/cookie leakage")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(workloadFixture))}, nil
	})
	post := func(body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "POST", "/v1/registry/cost-comparison", "", "", body)
	}
	first := post(`{"all_models":true,"input_tokens":"3","output_tokens":"5","limit":2}`)
	var out registryWorkloadComparison
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &out) != nil || len(out.Rows) != 2 || !out.CostComparisonEnabled || !strings.Contains(first.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("public workload API", first.Code, first.Body.String())
	}
	for _, secret := range []string{"private-alias-canary", "private-provider-canary"} {
		if strings.Contains(first.Body.String(), secret) {
			t.Fatal("private inventory exposed")
		}
	}
	if got := post(`{"all_models":true,"input_tokens":"3","expected_basis_id":"` + strings.Repeat("0", 64) + `"}`); got.Code != 409 || strings.Contains(got.Body.String(), "total_usd") {
		t.Fatal("drift did not stop totals")
	}
	if got := post(`{"models":["m_` + strings.Repeat("f", 64) + `"],"input_tokens":"1"}`); got.Code != 404 {
		t.Fatal("unknown selection dropped", got.Code)
	}
	c.Features["model_registry_cost_comparison"] = false
	if post(`{"all_models":true,"input_tokens":"1"}`).Code != 404 || !strings.Contains(adminGet(s, "/v1/registry/models", "").Body.String(), `"cost_comparison_enabled":false`) {
		t.Fatal("public cost flag independent boundary")
	}
	if !slices.Contains(first.Result().Header.Values("Content-Type"), "application/json") {
		t.Fatal("response contract")
	}
}

func TestRegistryWorkloadOneSidedCommunityZeroIsUnknownEvenForZeroQuantity(t *testing.T) {
	models, e := parseRegistryCostMap([]byte(`{"p/Zero":{"litellm_provider":"p","mode":"chat","input_cost_per_token":0,"max_input_tokens":1000,"max_output_tokens":1000},"p/Partial":{"litellm_provider":"p","mode":"chat","input_cost_per_token":0.000001,"max_input_tokens":1000,"max_output_tokens":1000}}`))
	if e != nil {
		t.Fatal(e)
	}
	snapshot := registryResearchSnapshot{Models: models}
	for _, counts := range []string{`"input_tokens":"1","output_tokens":"0"`, `"input_tokens":"0","output_tokens":"0"`} {
		out, e := calculateRegistryWorkload(context.Background(), snapshot, workloadInput(t, `{"all_models":true,`+counts+`}`))
		if e != nil {
			t.Fatal(e)
		}
		zero := workloadRowNamed(t, out.Rows, "p/Zero")
		if zero.Quote.Status != "unknown" || zero.Quote.TotalUSD != nil || zero.Quote.KnownSubtotalUSD != nil || zero.Rank != nil || zero.Quote.InputPerMillion != "0" {
			t.Fatal("uncorroborated one-sided zero promoted", zero)
		}
	}
	partial, e := calculateRegistryWorkload(context.Background(), snapshot, workloadInput(t, `{"all_models":true,"input_tokens":"0","output_tokens":"2"}`))
	if e != nil {
		t.Fatal(e)
	}
	row := workloadRowNamed(t, partial.Rows, "p/Partial")
	if row.Quote.Status != "partial" || row.Quote.KnownSubtotalUSD == nil || *row.Quote.KnownSubtotalUSD != "0" || row.Quote.TotalUSD != nil || row.Rank != nil {
		t.Fatal("zero known subtotal mistaken for complete free request")
	}
}
func TestRegistryWorkloadHeavyAdmissionIsSharedBoundedCancellationFirstAndReleased(t *testing.T) {
	s := registryGateway(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_registry_cost_comparison"] = true })
	calls := 0
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(workloadFixture))}, nil
	})
	body := `{"all_models":true,"input_tokens":"3","output_tokens":"5"}`
	for range cap(s.heavyLimit) {
		s.heavyLimit <- struct{}{}
	}
	busy := adminProviderRequest(s, "POST", "/v1/registry/cost-comparison", "", "", body)
	if busy.Code != 503 || calls != 0 || len(s.heavyLimit) != cap(s.heavyLimit) {
		t.Fatal("saturated planner did work or consumed held slots")
	}
	for range cap(s.heavyLimit) {
		<-s.heavyLimit
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("POST", "/v1/registry/cost-comparison", strings.NewReader(body)).WithContext(ctx)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if calls != 0 || len(s.heavyLimit) != 0 || w.Code == 200 {
		t.Fatal("canceled planner acquired/retained work")
	}
	good := adminProviderRequest(s, "POST", "/v1/registry/cost-comparison", "", "", body)
	if good.Code != 200 || calls != 1 || len(s.heavyLimit) != 0 {
		t.Fatal("successful planner failed to release admission")
	}
	drift := adminProviderRequest(s, "POST", "/v1/registry/cost-comparison", "", "", `{"all_models":true,"input_tokens":"3","expected_basis_id":"`+strings.Repeat("0", 64)+`"}`)
	if drift.Code != 409 || len(s.heavyLimit) != 0 {
		t.Fatal("drift response leaked admission")
	}
}
