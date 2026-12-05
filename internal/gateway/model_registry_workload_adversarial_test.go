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
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

const independentWorkloadSource = `{"alpha/Pair":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token":1e-06,"output_cost_per_token":9e-06},"beta/Pair":{"litellm_provider":"beta","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token":9e-06,"output_cost_per_token":1e-06},"alpha/Tiny":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token":1e-18,"output_cost_per_token":2e-18},"alpha/PartialZero":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token":1e-06},"alpha/NoRates":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000},"alpha/AllZero":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token":0,"output_cost_per_token":0},"alpha/DBU":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000,"input_dbu_cost_per_token":0,"output_dbu_cost_per_token":0},"alpha/TierOnly":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token_above_200k_tokens":0,"output_cost_per_token_above_200k_tokens":0},"alpha/UnknownLimits":{"litellm_provider":"alpha","mode":"chat","input_cost_per_token":1e-09,"output_cost_per_token":2e-09},"alpha/ExceedsLimits":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":1,"max_output_tokens":1,"input_cost_per_token":1e-10,"output_cost_per_token":2e-10},"alpha/Embedding":{"litellm_provider":"alpha","mode":"embedding","input_cost_per_token":1e-06,"max_input_tokens":10000,"max_output_tokens":0},"alpha/UnpricedEmbedding":{"litellm_provider":"alpha","mode":"embedding","max_input_tokens":10000},"alpha/Decision":{"litellm_provider":"alpha","mode":"evaluation","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token":1e-07,"output_cost_per_token":3e-07,"supported_endpoints":["/v1/systemone"]},"alpha/Rerank":{"litellm_provider":"alpha","mode":"rerank","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token":1e-08,"output_cost_per_token":2e-08},"alpha/Image":{"litellm_provider":"alpha","mode":"image_generation","output_cost_per_image":0.125},"alpha/Speech":{"litellm_provider":"alpha","mode":"audio_speech","input_cost_per_character":1.5e-05},"alpha/Audio":{"litellm_provider":"alpha","mode":"audio_transcription","input_cost_per_second":0.2},"alpha/Video":{"litellm_provider":"alpha","mode":"video_generation","output_cost_per_second":0.3},"alpha/UnknownSeconds":{"litellm_provider":"alpha","output_cost_per_second":0},"alpha/FreeImage":{"litellm_provider":"alpha","mode":"image_generation","output_cost_per_image":0},"alpha/VideoConflict":{"litellm_provider":"alpha","mode":"video_generation","output_cost_per_second":0.3,"output_cost_per_video_per_second":0.4},"alpha/VideoAgree":{"litellm_provider":"alpha","mode":"video_generation","output_cost_per_second":0.3,"output_cost_per_video_per_second":0.3},"alpha/OneSidedZero":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token":0},"alpha/SubPrecision":{"litellm_provider":"alpha","mode":"chat","max_input_tokens":10000000,"max_output_tokens":1000000,"input_cost_per_token":1e-30,"output_cost_per_token":2e-30}}`

func independentWorkloadID(mode, label string) string {
	d := sha256.Sum256([]byte(mode + "\x00" + label))
	return "m_" + hex.EncodeToString(d[:])
}

func TestRegistryWorkloadIndependentBoundedAdmissionReleaseAndPrivatePriceIsolation(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["model_registry"] = true
	c.Features["model_registry_cost_comparison"] = true
	c.Features["external_model_catalog"] = false
	c.Features["advisory_cost_calculator"] = false
	c.Models[0].ID = "PRIVATE_ALIAS_CANARY"
	c.PriceBook = []config.ManualPrice{{ProviderID: "alpha", ModelID: "Pair", InputPerMillion: "0", OutputPerMillion: "0", SourceURL: "https://PRIVATE_PRICE_CANARY.invalid"}}
	calls, failSource := 0, false
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != registryCostMapURL || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("planner consulted private/unapproved source")
		}
		if failSource {
			return nil, errors.New("controlled original source unavailable")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(independentWorkloadSource))}, nil
	})
	post := func(ctx context.Context, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/registry/cost-comparison", strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("Cookie", cookie)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal("public planner", w.Code, w.Body.String())
		}
		return w
	}
	body := `{"all_models":true,"input_tokens":"3","output_tokens":"7","requests_per_day":"11"}`
	for range cap(s.heavyLimit) {
		s.heavyLimit <- struct{}{}
	}
	post(context.Background(), body, 503)
	if calls != 0 || len(s.heavyLimit) != cap(s.heavyLimit) {
		t.Fatal("saturated anonymous planner fetched source or stole slot")
	}
	for len(s.heavyLimit) > 0 {
		<-s.heavyLimit
	}
	canceled, stop := context.WithCancel(context.Background())
	stop()
	post(canceled, body, 499)
	if calls != 0 || len(s.heavyLimit) != 0 {
		t.Fatal("canceled planner fetched source or retained slot")
	}
	w := post(context.Background(), body, 200)
	var result registryWorkloadComparison
	if json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatal("native handler returned invalid quote DTO")
	}
	independentWorkloadMoney(t, independentWorkloadRow(t, result, "alpha/Pair").Quote.TotalUSD, "0.000066")
	for _, secret := range []string{"PRIVATE_ALIAS_CANARY", "PRIVATE_PRICE_CANARY"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("private price/config exposed")
		}
	}
	if len(s.heavyLimit) != 0 {
		t.Fatal("successful planner retained shared admission")
	}
	s.registryCache = nil
	failSource = true
	post(context.Background(), body, 503)
	if len(s.heavyLimit) != 0 {
		t.Fatal("source failure retained shared admission")
	}
	before := calls
	post(context.Background(), `{"all_models":true,"input_tokens":"3","input_per_million":"0"}`, 400)
	if calls != before || len(s.heavyLimit) != 0 {
		t.Fatal("client rate override reached source or retained slot")
	}
}
func independentWorkloadText(v string) *string { return &v }
func independentWorkloadSnapshot(t *testing.T) registryResearchSnapshot {
	t.Helper()
	models, err := parseRegistryCostMap([]byte(independentWorkloadSource))
	if err != nil {
		t.Fatal(err)
	}
	d := sha256.Sum256([]byte(independentWorkloadSource))
	return registryResearchSnapshot{Models: models, Sources: []registrySource{{Source: "cost_map", SourceURL: registryCostMapURL, DataSHA256: hex.EncodeToString(d[:]), FetchedAt: time.Unix(1760000000, 0)}}}
}
func independentWorkloadInput() registryWorkloadRequest {
	return registryWorkloadRequest{AllModels: true, Limit: 200, Estimate: costEstimateRequest{Source: "cost_map", InputTokens: independentWorkloadText("3"), OutputTokens: independentWorkloadText("7"), RequestsPerDay: independentWorkloadText("11")}}
}
func independentWorkloadRow(t *testing.T, out registryWorkloadComparison, id string) registryWorkloadRow {
	t.Helper()
	for _, r := range out.Rows {
		if r.OfferID == id {
			return r
		}
	}
	t.Fatal("missing original offer", id)
	return registryWorkloadRow{}
}
func independentWorkloadMoney(t *testing.T, value *string, want string) {
	t.Helper()
	if value == nil || *value != want {
		t.Fatal("exact planning amount", value, want)
	}
}

func TestRegistryWorkloadIndependentSameOfferExactProjectionAndRankCoverage(t *testing.T) {
	snapshot := independentWorkloadSnapshot(t)
	input := independentWorkloadInput()
	input.AllModels = false
	for _, label := range []string{"Pair", "Tiny", "PartialZero", "AllZero", "UnknownLimits", "ExceedsLimits"} {
		input.Models = append(input.Models, independentWorkloadID("chat", label))
	}
	out, err := calculateRegistryWorkload(context.Background(), snapshot, input)
	if err != nil {
		t.Fatal(err)
	}
	tiny := independentWorkloadRow(t, out, "alpha/Tiny")
	independentWorkloadMoney(t, tiny.Quote.TotalUSD, "0.000000000000000017")
	independentWorkloadMoney(t, tiny.Quote.DailyUSD, "0.000000000000000187")
	independentWorkloadMoney(t, tiny.Quote.ThirtyDayUSD, "0.00000000000000561")
	if tiny.Rank == nil || *tiny.Rank != 1 || tiny.Compatibility != "compatible" {
		t.Fatal("exact complete row not ranked")
	}
	partial := independentWorkloadRow(t, out, "alpha/PartialZero")
	if partial.Quote.Status != "partial" || partial.Quote.TotalUSD != nil || partial.Rank != nil {
		t.Fatal("partial known zero became cheap total")
	}
	independentWorkloadMoney(t, partial.Quote.KnownSubtotalUSD, "0.000003")
	uncertain := independentWorkloadRow(t, out, "alpha/UnknownLimits")
	if uncertain.Quote.Status != "available" || uncertain.Compatibility != "unknown" || uncertain.Rank != nil {
		t.Fatal("unpublished bounds gained competitive authority")
	}
	for _, id := range []string{"alpha/AllZero", "alpha/ExceedsLimits"} {
		row := independentWorkloadRow(t, out, id)
		if row.Quote.TotalUSD != nil || row.Rank != nil {
			t.Fatal("unknown/incompatible gained full total or rank", id)
		}
	}
	for i, id := range []string{"alpha/Tiny", "beta/Pair", "alpha/Pair"} {
		if out.Rows[i].OfferID != id {
			t.Fatal("complete rows sorted using partial subtotal or provider column minima")
		}
	}
	paired := independentWorkloadInput()
	paired.AllModels = false
	paired.Models = []string{independentWorkloadID("chat", "Pair")}
	paired.Estimate.InputTokens = independentWorkloadText("1000")
	paired.Estimate.OutputTokens = independentWorkloadText("1000")
	quotes, err := calculateRegistryWorkload(context.Background(), snapshot, paired)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range quotes.Rows {
		independentWorkloadMoney(t, row.Quote.TotalUSD, "0.01")
		if row.Quote.ModelID != row.OfferID || row.Quote.ProviderID != row.Provider || row.Quote.Source != "cost_map" {
			t.Fatal("original public rate identity lost")
		}
	}
	partialInput := independentWorkloadInput()
	partialInput.AllModels = false
	partialInput.Models = []string{independentWorkloadID("chat", "Tiny"), independentWorkloadID("chat", "PartialZero")}
	partialInput.Estimate.InputTokens = independentWorkloadText("0")
	partialResult, err := calculateRegistryWorkload(context.Background(), snapshot, partialInput)
	if err != nil {
		t.Fatal(err)
	}
	zeroPartial := independentWorkloadRow(t, partialResult, "alpha/PartialZero")
	independentWorkloadMoney(t, zeroPartial.Quote.KnownSubtotalUSD, "0")
	if zeroPartial.Quote.Status != "partial" || zeroPartial.Rank != nil || partialResult.Rows[0].OfferID != "alpha/Tiny" {
		t.Fatal("partial known subtotalzero sorted as complete cheap price")
	}
	preciseInput := independentWorkloadInput()
	preciseInput.AllModels = false
	preciseInput.Models = []string{independentWorkloadID("chat", "SubPrecision")}
	precise, err := calculateRegistryWorkload(context.Background(), snapshot, preciseInput)
	if err != nil {
		t.Fatal(err)
	}
	independentWorkloadMoney(t, precise.Rows[0].Quote.TotalUSD, "0.000000000000000000000000000017")
	if precise.Rows[0].Quote.InputPerMillion != "0.000000000000000000000001" {
		t.Fatal("native base rate rounded during per-million normalization")
	}
	input = independentWorkloadInput()
	input.Limit = 2
	first, err := calculateRegistryWorkload(context.Background(), snapshot, input)
	if err != nil {
		t.Fatal(err)
	}
	input.Offset = 2
	next, err := calculateRegistryWorkload(context.Background(), snapshot, input)
	if err != nil {
		t.Fatal(err)
	}
	if first.BasisID != next.BasisID || next.Rows[0].Rank == nil || *next.Rows[0].Rank != 3 || next.Rows[1].Rank == nil || *next.Rows[1].Rank != 4 {
		t.Fatal("pagination changed source basis/global scope ranks")
	}
	if out.Coverage.SourceOffers != out.Coverage.ProfileOffers+out.Coverage.ExcludedOffers || out.Coverage.SourceModels != out.Coverage.ProfileModels+out.Coverage.ExcludedModels {
		t.Fatal("source coverage denominator lost")
	}
}

func TestRegistryWorkloadIndependentBasisZeroUnknownAndExactMediaProfiles(t *testing.T) {
	snapshot := independentWorkloadSnapshot(t)
	input := independentWorkloadInput()
	input.AllModels = false
	input.Models = []string{independentWorkloadID("chat", "Tiny")}
	initial, err := calculateRegistryWorkload(context.Background(), snapshot, input)
	if err != nil {
		t.Fatal(err)
	}
	base := initial.Rows[0].Quote.BasisID
	input.Estimate.RequestsPerDay = independentWorkloadText("999999999999999999")
	input.Estimate.ExpectedBasisID = &initial.BasisID
	snapshot.Sources[0].FetchedAt = snapshot.Sources[0].FetchedAt.Add(time.Hour)
	later, err := calculateRegistryWorkload(context.Background(), snapshot, input)
	if err != nil || later.BasisID != initial.BasisID || later.Rows[0].Quote.BasisID != base {
		t.Fatal("quantities/day/capture time changed rate identity", err)
	}
	independentWorkloadMoney(t, later.Rows[0].Quote.DailyUSD, "16.999999999999999983")
	independentWorkloadMoney(t, later.Rows[0].Quote.ThirtyDayUSD, "509.99999999999999949")
	snapshot.Sources[0].DataSHA256 = strings.Repeat("f", 64)
	changed, err := calculateRegistryWorkload(context.Background(), snapshot, input)
	if !errors.Is(err, errWorkloadBasisChanged) || len(changed.Rows) != 0 {
		t.Fatal("stale reviewed basis produced new totals", err)
	}
	snapshot = independentWorkloadSnapshot(t)
	input = independentWorkloadInput()
	input.AllModels = false
	input.Models = []string{independentWorkloadID("chat", "NoRates"), independentWorkloadID("chat", "AllZero"), independentWorkloadID("chat", "OneSidedZero"), independentWorkloadID("embedding", "UnpricedEmbedding")}
	input.Estimate.InputTokens = independentWorkloadText("0")
	input.Estimate.OutputTokens = independentWorkloadText("0")
	input.Estimate.RequestsPerDay = independentWorkloadText("0")
	zero, err := calculateRegistryWorkload(context.Background(), snapshot, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range zero.Rows {
		if row.Quote.Status != "unknown" || row.Quote.TotalUSD != nil || row.Quote.KnownSubtotalUSD != nil || row.Rank != nil {
			t.Fatal("unpriced zero quantities invented a known zero", row.OfferID)
		}
	}
	for _, tc := range []struct{ mode, label, unit, quantity, total string }{{"image_generation", "Image", "per_image", "2.5", "0.3125"}, {"audio_transcription", "Audio", "per_audio_second", "1.234567891", "0.2469135782"}, {"audio_speech", "Speech", "per_character", "100000", "1.5"}, {"video_generation", "Video", "per_video_second", "2.5", "0.75"}} {
		request := registryWorkloadRequest{Models: []string{independentWorkloadID(tc.mode, tc.label)}, Limit: 50, Estimate: costEstimateRequest{Source: "cost_map", Quantity: &tc.quantity, Unit: &tc.unit}}
		result, err := calculateRegistryWorkload(context.Background(), snapshot, request)
		if err != nil {
			t.Fatal(err)
		}
		independentWorkloadMoney(t, result.Rows[0].Quote.TotalUSD, tc.total)
		if result.Rows[0].Quote.Unit != tc.unit {
			t.Fatal("media source mode/unit guessed")
		}
	}
	request := registryWorkloadRequest{Models: []string{independentWorkloadID("video_generation", "VideoConflict")}, Limit: 50, Estimate: costEstimateRequest{Source: "cost_map", Quantity: independentWorkloadText("2.5"), Unit: independentWorkloadText("per_video_second")}}
	conflict, err := calculateRegistryWorkload(context.Background(), snapshot, request)
	if err != nil || conflict.Rows[0].Quote.Status != "conflict" || conflict.Rows[0].Quote.TotalUSD != nil || conflict.Rows[0].Rank != nil {
		t.Fatal("conflicting native video rates silently selected", err)
	}
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if _, err := calculateRegistryWorkload(canceled, snapshot, independentWorkloadInput()); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled calculation returned a quote", err)
	}
}

func TestRegistryWorkloadIndependentStrictPublicRequest(t *testing.T) {
	id := independentWorkloadID("chat", "Tiny")
	for _, body := range []string{`{"all_models":true,"input_tokens":3}`, `{"all_models":true,"input_tokens":"01"}`, `{"all_models":true,"input_tokens":"1e3"}`, `{"all_models":true,"input_tokens":"-0"}`, `{"all_models":true,"input_tokens":null}`, `{"all_models":true,"input_tokens":"1000000000000000000"}`, `{"all_models":true,"input_tokens":"1","input_tokens":"2"}`, `{"all_models":true,"input_tokens":"1","unit":"per_image","quantity":"1"}`, `{"all_models":true,"unit":"per_second","quantity":"1"}`, `{"all_models":true,"unit":"per_image","quantity":"1.1234567891"}`, `{"all_models":true,"input_tokens":"1","input_per_million":"0"}`, `{"all_models":true,"input_tokens":"1","source_url":"https://private.invalid"}`, `{"all_models":true,"input_tokens":"1","limit":1.5}`, `{"all_models":true,"input_tokens":"1","offset":10001}`, `{"all_models":false,"input_tokens":"1"}`, `{"models":["` + id + `","` + id + `"],"input_tokens":"1"}`, `{"models":["` + id + `"],"all_models":true,"input_tokens":"1"}`} {
		r := httptest.NewRequest("POST", "/v1/registry/cost-comparison", strings.NewReader(body))
		w := httptest.NewRecorder()
		if _, ok := decodeRegistryWorkload(w, r); ok || w.Code != 400 {
			t.Fatal("unsafe/noncanonical body accepted", body, w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/v1/registry/cost-comparison", strings.NewReader(`{"models":["`+id+`"],"all_models":false,"input_tokens":"999999999999999999","requests_per_day":"0","limit":200,"offset":0}`))
	if _, ok := decodeRegistryWorkload(httptest.NewRecorder(), r); !ok {
		t.Fatal("bounded exact integer-string profile rejected")
	}
}
