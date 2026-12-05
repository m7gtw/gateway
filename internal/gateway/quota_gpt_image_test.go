package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// GPT Image budgets and token limits. The approved rate carries
// text and image token prices and the operator's per-image output ceiling;
// the request reserves prompt bytes, input images at image_input_tokens and
// n images at image_output_tokens; the answer settles from the scanner's
// proven usage, split into text and image tokens.

func gptImageRate(provider config.Provider, model string) config.QuotaRate {
	return config.QuotaRate{ProviderID: provider.ID, Model: model, Connection: config.QuotaConnection(provider), InputUSDPerMillion: "5", OutputUSDPerMillion: "30", ImageInputUSDPerMillion: "8", ImageOutputUSDPerMillion: "30", ImageInputTokens: 1000, ImageOutputTokens: 2000, Revision: "gpt_image_v1"}
}

func TestQuotaGPTImageRateValidationAndCost(t *testing.T) {
	r := gptImageRate(config.Provider{ID: "openai", Protocol: "openai", BaseURL: "https://api.openai.com/v1"}, "gpt-image-2.6-flare")
	if err := config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{r}}); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*config.QuotaRate){
		"one image price":   func(r *config.QuotaRate) { r.ImageOutputUSDPerMillion = "" },
		"ceiling without":   func(r *config.QuotaRate) { r.ImageInputUSDPerMillion, r.ImageOutputUSDPerMillion = "", "" },
		"ceiling too large": func(r *config.QuotaRate) { r.ImageOutputTokens = 1_000_001 },
		"bad decimal":       func(r *config.QuotaRate) { r.ImageInputUSDPerMillion = "8.1234567" },
		"with long context": func(r *config.QuotaRate) {
			r.LongContext = &config.QuotaLongContext{ThresholdTokens: 10, InputUSDPerMillion: "1", OutputUSDPerMillion: "1"}
		},
		"with service tiers": func(r *config.QuotaRate) {
			r.ServiceTiers = map[string]config.QuotaTierRate{"flex": {InputUSDPerMillion: "1", OutputUSDPerMillion: "1"}}
		},
		"physical unit prices": func(r *config.QuotaRate) {
			*r = config.QuotaRate{ProviderID: "openai", Model: "dall-e-3", Connection: r.Connection, Unit: "image", Variant: "1024x1024_standard", UnitUSD: "0.04", ImageOutputTokens: 1, Revision: "rev_1"}
		},
	} {
		bad := r
		edit(&bad)
		if err := config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{bad}}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// 50 text and 1,000 image input tokens, 2,000 image output tokens:
	// 250 + 8,000 + 60,000 micro-USD = 0.06825.
	tokens := config.QuotaTokens{Input: 1050, Output: 2000, Media: config.QuotaMediaTokens{InputImage: 1000, OutputImage: 2000}}
	cost, err := config.QuotaTokenCost(r, tokens)
	if err != nil || config.QuotaUSD(cost) != "0.06825" {
		t.Fatalf("cost %v %v", config.QuotaUSD(cost), err)
	}
	// Text output in a split answer is priced at the text output price.
	split := config.QuotaTokens{Input: 50, Output: 110, Media: config.QuotaMediaTokens{OutputImage: 100}}
	if cost, err = config.QuotaTokenCost(r, split); err != nil || config.QuotaUSD(cost) != "0.00355" {
		t.Fatalf("split cost %v %v", config.QuotaUSD(cost), err)
	}
	plain := r
	plain.ImageInputUSDPerMillion, plain.ImageOutputUSDPerMillion, plain.ImageOutputTokens = "", "", 0
	if _, err = config.QuotaTokenCost(plain, tokens); err == nil {
		t.Fatal("image tokens priced without image prices")
	}
	if _, err = config.QuotaTokenCost(r, config.QuotaTokens{Input: 10, Output: 1, Media: config.QuotaMediaTokens{InputAudio: 5}}); err == nil {
		t.Fatal("audio tokens priced by an image rate")
	}
	// Reservations price input at the higher of text and image input and
	// output at the higher of text and image output.
	if cost, err = config.QuotaReserveTierCost(r, "", 1000, 2000); err != nil || config.QuotaUSD(cost) != "0.068" {
		t.Fatalf("reserve %v %v", config.QuotaUSD(cost), err)
	}
	if out, ok := config.QuotaImageOutput(r, 3); !ok || out != 6000 {
		t.Fatal(out, ok)
	}
	if _, ok := config.QuotaImageOutput(plain, 1); ok {
		t.Fatal("output ceiling without image prices")
	}
}

func TestQuotaGPTImageProfile(t *testing.T) {
	s := fixture(t, "https://api.openai.com/v1")
	c := s.base
	c.Features["quota_media"] = true
	m := &c.Models[0]
	m.Targets[0].Model = "gpt-image-2.6-flare"
	generation := `{"model":"public","prompt":"a lighthouse","size":"1024x1024","quality":"low","n":2,"output_format":"jpeg"}`
	if _, reason := quotaProfile(c, m, "images", []byte(generation)); reason != "image_token_pricing_requires_separate_profile" {
		t.Fatalf("flag off: %q", reason)
	}
	c.Features["quota_image_tokens"] = true
	a, reason := quotaProfile(c, m, "images", []byte(generation))
	if reason != "" || a.Unit != "" || a.InputTokens != int64(len("a lighthouse")) || a.ImageOutputs != 2 || a.Images != 0 || a.OutputTokens != 0 {
		t.Fatalf("generation: %+v %q", a, reason)
	}
	if a, reason = quotaProfile(c, m, "images", []byte(`{"model":"public","prompt":"x"}`)); reason != "" || a.ImageOutputs != 1 {
		t.Fatalf("default n: %+v %q", a, reason)
	}
	for body, want := range map[string]string{
		`{"model":"public","prompt":"x","stream":true}`:                         "stream_profile_not_supported",
		`{"model":"public","prompt":"x","stream":false,"partial_images":2}`:     "partial_images_unsupported",
		`{"model":"public","prompt":"x","output_format":"svg"}`:                 "unsupported_image_variant",
		`{"model":"public","prompt":"x","output_format":"gif","frame_count":2}`: "unsupported_parameter",
		`{"model":"public","prompt":"x","output_format":"gif"}`:                 "unsupported_image_variant",
		`{"model":"public","prompt":"x","service_tier":"flex"}`:                 "unsupported_parameter",
		`{"model":"public","prompt":"x","n":11}`:                                "invalid_image_count",
		`{"model":"public","prompt":"x","n":"2"}`:                               "invalid_image_count",
		`{"model":"public","prompt":""}`:                                        "invalid_prompt",
		`{"model":"public","prompt":"x","svg":{"model":"m"}}`:                   "unsupported_parameter",
	} {
		if _, reason := quotaProfile(c, m, "images", []byte(body)); reason != want {
			t.Errorf("%s: %q, want %q", body, reason, want)
		}
	}
	m.Targets[0].Model = "dall-e-3"
	if _, reason = quotaProfile(c, m, "images", []byte(`{"model":"public","prompt":"x"}`)); reason == "" {
		t.Fatal("dall-e without its explicit profile")
	}
	m.Targets[0].Model = "gpt-image-2.6-flare"
	png := "data:image/png;base64,iVBORw0KGgo="
	edit := `{"model":"public","prompt":"a kite","images":[{"image_url":"` + png + `"},{"image_url":"https://example.org/a.png"}],"mask":{"image_url":"` + png + `"}}`
	a, reason = quotaImageEditProfile(c, m, []byte(edit), "application/json")
	if reason != "" || a.Images != 3 || a.ImageURLs != 1 || a.ImageOutputs != 1 || a.InputTokens != 6 {
		t.Fatalf("json edit: %+v %q", a, reason)
	}
	ct, mp := editMultipart(t, map[string]string{"model": "public", "prompt": "a kite", "n": "3"}, map[string][]byte{"image[]#1": []byte("a"), "image[]#2": []byte("b")})
	if a, reason = quotaImageEditProfile(c, m, mp, ct); reason != "" || a.Images != 2 || a.ImageOutputs != 3 {
		t.Fatalf("multipart edit: %+v %q", a, reason)
	}
	ct, mp = editMultipart(t, map[string]string{"model": "public", "prompt": "a kite", "stream": "true"}, map[string][]byte{"image": []byte("a")})
	if _, reason = quotaImageEditProfile(c, m, mp, ct); reason != "stream_profile_not_supported" {
		t.Fatalf("multipart stream: %q", reason)
	}
	if _, reason = quotaImageEditProfile(c, m, []byte(`{"model":"public","prompt":"p","images":[{"file_id":"f"}]}`), "application/json"); reason != "invalid_image_edit" {
		t.Fatalf("file id: %q", reason)
	}
}

func TestQuotaGPTImageLedgerPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	provider := config.Provider{ID: "openai", Protocol: "openai", BaseURL: "https://api.openai.com/v1"}
	rate := gptImageRate(provider, "gpt-image-2.6-flare")
	base := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_usd", Subject: "team", SubjectID: "platform", BudgetUSD: "1", BudgetPeriod: "day"}, {ID: "key_tpm", Subject: "key", SubjectID: "key_test", TPM: 100000}}, Rates: []config.QuotaRate{rate}}
	admission := func() store.QuotaAdmission {
		return store.QuotaAdmission{ID: corekit.RandomHex(16), RequestID: "r", KeyID: "key_test", TeamID: "platform", Model: "public", ProviderID: "openai", UpstreamModel: "gpt-image-2.6-flare", Connection: rate.Connection, InputTokens: 6, Images: 3, ImageOutputs: 2, EnforceTPM: true, EnforceBudget: true}
	}
	reservation, err := db.ReserveQuota(ctx, base, admission())
	// 6 + 3 x 1,000 input at 8, 2 x 2,000 output at 30: 0.024048 + 0.12.
	if err != nil || reservation.ReservedTokens != 3006+4000 || reservation.ReservedUSD != "0.144048" {
		t.Fatalf("reservation %+v %v", reservation, err)
	}
	tokens := config.QuotaTokens{Input: 1050, Output: 2000, Media: config.QuotaMediaTokens{InputImage: 1000, OutputImage: 2000}}
	if err = db.RecordQuotaTokenMeasurement(ctx, reservation.ID, tokens, "", nil); err != nil {
		t.Fatal(err)
	}
	proof, fp, err := db.QuotaMeasurement(ctx, reservation.ID)
	if err != nil || fp == "" || proof.ImageInputTokens != 1000 || proof.ImageOutputTokens != 2000 || proof.InputTokens != 1050 || proof.Tokens().Media.OutputImage != 2000 {
		t.Fatalf("proof %+v %v", proof, err)
	}
	if err = db.SettleQuotaTokens(ctx, reservation.ID, &tokens, true, false); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QuotaLedger(ctx, 10, 0)
	if err != nil || len(rows) != 1 || rows[0].State != "settled" || rows[0].ActualUSD == nil || *rows[0].ActualUSD != "0.06825" {
		t.Fatalf("ledger %+v %v", rows, err)
	}
	// A rate without image prices bounds no image output: refused, under a
	// budget as under a token ceiling alone.
	plain := rate
	plain.ImageInputUSDPerMillion, plain.ImageOutputUSDPerMillion, plain.ImageOutputTokens = "", "", 0
	for _, b := range []config.QuotaConfig{{Policies: base.Policies, Rates: []config.QuotaRate{plain}}, {Policies: base.Policies[1:]}} {
		other, _ := isolatedPostgresStore(t)
		a := admission()
		if len(b.Rates) == 0 {
			a.EnforceBudget = false
		}
		if _, err = other.ReserveQuota(ctx, b, a); !errors.Is(err, store.ErrQuotaProfile) {
			t.Fatalf("unbounded image output reserved: %v", err)
		}
	}
	// n x image_output_tokens keeps the 100,000 output bound.
	{
		wide := base
		wideRate := rate
		wideRate.ImageOutputTokens = 20000
		wide.Rates = []config.QuotaRate{wideRate}
		other, _ := isolatedPostgresStore(t)
		a := admission()
		a.ImageOutputs = 10
		if _, err = other.ReserveQuota(ctx, wide, a); !errors.Is(err, store.ErrQuotaProfile) {
			t.Fatalf("output bound passed: %v", err)
		}
	}
	// An image measurement under a rate without image prices stays held.
	other, _ := isolatedPostgresStore(t)
	noImage := admission()
	noImage.Images, noImage.ImageOutputs, noImage.OutputTokens = 0, 0, 100
	textOnly := config.QuotaConfig{Policies: base.Policies, Rates: []config.QuotaRate{plain}}
	held, err := other.ReserveQuota(ctx, textOnly, noImage)
	if err != nil {
		t.Fatal(err)
	}
	if err = other.SettleQuotaTokens(ctx, held.ID, &tokens, true, false); err != nil {
		t.Fatal(err)
	}
	if rows, _ = other.QuotaLedger(ctx, 10, 0); len(rows) != 1 || rows[0].State != "unknown" {
		t.Fatalf("image tokens settled without image prices: %+v", rows)
	}
}

// Through the gateway on PostgreSQL: a budget-protected generation and a
// multipart edit of gpt-image-2.6-flare reserve their bounds and settle
// the usage the answers report after their images.
func TestQuotaGPTImageRoutesSettlePostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	usage := `{"input_tokens":50,"input_tokens_details":{"text_tokens":50,"image_tokens":0},"output_tokens":2000,"total_tokens":2050}`
	calls := 0
	big := strings.Repeat("iVBORw0KGgo+/=", 20000)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, imageAnswer(big, usage))
	}))
	defer upstream.Close()
	s, _ := adminFixture(t)
	s.base.Providers[0].ID = "provider"
	s.base.Models[0].Targets[0].Provider = "provider"
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.base.Models[0].Capabilities = []string{"images", "image_edits"}
	s.base.Models[0].Targets[0].Model = "gpt-image-2.6-flare"
	for _, flag := range []string{"budget_limits", "durable_usage", "quota_media", "quota_image_tokens", "image_generation"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_GPT_IMAGE_DB"
	t.Setenv("TEST_QUOTA_GPT_IMAGE_DB", url)
	s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_images", Subject: "team", SubjectID: "platform", BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{gptImageRate(s.base.Providers[0], "gpt-image-2.6-flare")}}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	send := func(path, contentType string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", contentType)
		got := httptest.NewRecorder()
		s.Handler().ServeHTTP(got, req)
		return got
	}
	if got := send("/v1/images/generations", "application/json", []byte(`{"model":"public","prompt":"a lighthouse","size":"1024x1024","quality":"low"}`)); got.Code != 200 || got.Body.Len() < 200000 {
		t.Fatalf("generation %d %.200s", got.Code, got.Body.String())
	}
	usage = flareUsage
	ct, mp := editMultipart(t, map[string]string{"model": "public", "prompt": "a kite"}, map[string][]byte{"image[]#1": []byte("png-1"), "image[]#2": []byte("png-2"), "mask": []byte("mask")})
	if got := send("/v1/images/edits", ct, mp); got.Code != 200 {
		t.Fatalf("edit %d %.200s", got.Code, got.Body.String())
	}
	before := calls
	if got := send("/v1/images/generations", "application/json", []byte(`{"model":"public","prompt":"x","stream":true,"partial_images":1}`)); got.Code != 422 || !strings.Contains(got.Body.String(), "quota_profile_unsupported") {
		t.Fatalf("stream under a budget: %d %s", got.Code, got.Body.String())
	}
	if calls != before {
		t.Fatal("a refused request reached the provider")
	}
	rows, err := db.QuotaLedger(context.Background(), 10, 0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("ledger %+v %v", rows, err)
	}
	want := map[string][2]string{
		// generation: 12 prompt bytes at 8 and 2,000 output at 30 reserved;
		// 50 text input at 5 and 2,000 image output at 30 settled.
		"0.060096": {"settled", "0.06025"},
		// edit: 6 bytes + 3 images x 1,000 at 8, 2,000 at 30 reserved.
		"0.084048": {"settled", "0.06825"},
	}
	for _, row := range rows {
		w, ok := want[row.ReservedUSD]
		if !ok || row.State != w[0] || row.ActualUSD == nil || *row.ActualUSD != w[1] {
			t.Errorf("row reserved %s state %s actual %v", row.ReservedUSD, row.State, row.ActualUSD)
		}
	}
}
