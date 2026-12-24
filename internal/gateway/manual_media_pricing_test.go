package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A media model no catalog prices (a Replicate image model; the
// cost map lists Replicate's chat models only) is priced from a manual entry
// in the same unit; a manual entry also wins over a published rate,
// marked as an override.
func manualMediaConfig() *config.Config {
	c := mediaPricingConfig()
	c.Features["manual_price_catalog"] = true
	replicate, _ := config.LookupProviderPreset("replicate")
	c.Providers = append(c.Providers, config.Provider{ID: "replicate", Preset: "replicate", Protocol: replicate.Protocol, BaseURL: replicate.BaseURL})
	alias := func(id, capability, provider, model string) config.Model {
		return config.Model{ID: id, Capabilities: []string{capability}, Targets: []config.Target{{Provider: provider, Model: model}}}
	}
	c.Models = append(c.Models,
		alias("img-replicate", "images", "replicate", "black-forest-labs/flux-schnell"),
		alias("img-replicate-future", "images", "replicate", "black-forest-labs/flux-dev"),
		alias("img-replicate-wrong-unit", "images", "replicate", "black-forest-labs/flux-pro"),
		alias("chat-replicate", "chat", "replicate", "black-forest-labs/flux-schnell"),
	)
	entry := func(model, unit, price, from string) config.ManualPrice {
		return config.ManualPrice{ProviderID: "replicate", ModelID: model, Unit: unit, UnitPrice: price, EffectiveFrom: from, SourceURL: "https://replicate.com/black-forest-labs/flux-schnell"}
	}
	c.PriceBook = []config.ManualPrice{
		entry("black-forest-labs/flux-schnell", "per_image", "0.003", "2026-01-01T00:00:00Z"),
		entry("black-forest-labs/flux-dev", "per_image", "0.025", "2999-01-01T00:00:00Z"),
		entry("black-forest-labs/flux-pro", "per_character", "0.04", "2026-01-01T00:00:00Z"),
		// A catalog price for this model exists; the manual one wins.
		{ProviderID: "recraft", ModelID: "recraftv3", Unit: "per_image", UnitPrice: "9", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
	}
	return c
}

func TestManualMediaPricesFillUncataloguedModels(t *testing.T) {
	feeds := map[string]pricingFeed{"cost_map": {snapshot: mediaCatalog()}}
	got := map[string]resolvedPrice{}
	for _, it := range resolvePrices(manualMediaConfig(), feeds, time.Now()) {
		got[it.Alias] = it
	}
	if p := got["img-replicate"]; p.Status != "available" || p.Unit != "per_image" || p.UnitPrice != "0.003" || p.Source != "manual" || !p.Manual || p.Override || p.Confidence != "manual" || p.EffectiveFrom != "2026-01-01T00:00:00Z" || p.InputPerMillion != "" || p.FetchedAt != nil {
		t.Fatalf("manual media price: %+v", p)
	}
	for alias, why := range map[string]string{
		"img-replicate-future":     "an entry effective in the future",
		"img-replicate-wrong-unit": "an entry in another unit",
		"chat-replicate":           "a media entry for a text alias",
	} {
		if p := got[alias]; p.Status == "available" {
			t.Errorf("%s priced from %s: %+v", alias, why, p)
		}
	}
	if p := got["img-recraft"]; p.Source != "manual" || p.UnitPrice != "9" || !p.Manual || !p.Override || p.FetchedAt != nil || p.Confidence != "manual" {
		t.Fatalf("manual entry did not win over a published media rate: %+v", p)
	}
	// The flag gates the manual book: the published rate is back.
	off := manualMediaConfig()
	off.Features["manual_price_catalog"] = false
	for _, it := range resolvePrices(off, feeds, time.Now()) {
		if it.Manual || it.Override {
			t.Fatalf("manual price used with the flag off: %+v", it)
		}
		if it.Alias == "img-recraft" && (it.Source != "cost_map" || it.UnitPrice != "0.04") {
			t.Fatalf("catalog media rate without the manual book: %+v", it)
		}
	}
}

func TestManualMediaPriceValidation(t *testing.T) {
	base := func() config.ManualPrice {
		return config.ManualPrice{ProviderID: "replicate", ModelID: "owner/model", Unit: "per_image", UnitPrice: "0.003", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://replicate.com/pricing"}
	}
	fx, _ := adminFixture(t)
	// Validate checks only that a database URL is named; nothing connects.
	t.Setenv("PRICE_BOOK_MEDIA_VALIDATE_URL", "postgres://validation-only.invalid/gw")
	valid := func(p config.ManualPrice) error {
		c, err := cloneConfig(fx.config.Load())
		if err != nil {
			t.Fatal(err)
		}
		c.Storage.DatabaseURLEnv = "PRICE_BOOK_MEDIA_VALIDATE_URL"
		c.PriceBook = []config.ManualPrice{p}
		return c.Validate()
	}
	if err := valid(base()); err != nil {
		t.Fatal("valid media entry refused:", err)
	}
	for name, mutate := range map[string]func(*config.ManualPrice){
		"unknown unit":          func(p *config.ManualPrice) { p.Unit = "per_token" },
		"missing unit price":    func(p *config.ManualPrice) { p.UnitPrice = "" },
		"negative unit price":   func(p *config.ManualPrice) { p.UnitPrice = "-1" },
		"exponent unit price":   func(p *config.ManualPrice) { p.UnitPrice = "3e-3" },
		"text rate beside unit": func(p *config.ManualPrice) { p.InputPerMillion = "1" },
		"tiers beside unit": func(p *config.ManualPrice) {
			p.ServiceTiers = map[string]config.ManualTierPrice{"flex": {InputPerMillion: "1", OutputPerMillion: "1"}}
		},
		"unit price without unit": func(p *config.ManualPrice) {
			p.Unit, p.InputPerMillion, p.OutputPerMillion = "", "1", "2"
		},
		"text entry without rates": func(p *config.ManualPrice) { p.Unit, p.UnitPrice = "", "" },
	} {
		p := base()
		mutate(&p)
		if err := valid(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// A text entry keeps its JSON shape; a media entry omits the text rates.
	text, _ := json.Marshal(config.ManualPrice{ProviderID: "a", ModelID: "m", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/p"})
	media, _ := json.Marshal(base())
	if string(text) != `{"provider_id":"a","model_id":"m","input_per_million":"1","output_per_million":"2","effective_from":"2026-01-01T00:00:00Z","source_url":"https://example.com/p"}` || strings.Contains(string(media), "per_million") || !strings.Contains(string(media), `"unit":"per_image","unit_price":"0.003"`) {
		t.Fatalf("JSON shapes: %s %s", text, media)
	}
}

// The manual unit price reaches the frozen rate, and an answer is valued
// by the images it returned.
func TestManualMediaPriceValuesAnswer(t *testing.T) {
	s, _ := adminFixture(t)
	c := manualMediaConfig()
	s.catalogMu.Lock()
	s.catalogCache["cost_map"] = mediaCatalog()
	s.catalogMu.Unlock()
	u := &usageState{model: "img-replicate"}
	ctx := context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u), configContextKey{}, c)
	s.captureValuation(ctx, "replicate", "black-forest-labs/flux-schnell", "images", []byte(`{"prompt":"x","n":2}`))
	if u.valuation == nil || u.valuation.reason != "" || u.valuation.rate == nil || u.valuation.rate.Unit != "per_image" || u.valuation.rate.UnitPrice != "0.003" || !u.valuation.rate.Manual || u.valuation.rate.Source != "manual" {
		t.Fatalf("capture %+v", u.valuation)
	}
	units := "2"
	v := store.EvaluateUsage(store.UsageEvent{Status: 200, MediaUnits: &units}, u.valuation.rate, "")
	if v.State != "known" || v.AmountUSD == nil || v.OutputAmountUSD == nil || !strings.HasPrefix(*v.AmountUSD, "0.006") || v.Reason != "media_unit_estimate" {
		t.Fatalf("valuation %+v", v)
	}
}

// Through the gateway: a Replicate prediction priced only by the manual
// book returns its valued cost, two images at 0.003.
func TestManualMediaPriceReplicateCost(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		io.WriteString(w, `{"status":"succeeded","output":["https://replicate.delivery/a.png","https://replicate.delivery/b.png"]}`)
	}))
	defer upstream.Close()
	t.Setenv("TEST_REPLICATE_TOKEN", "r8-secret")
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[0].APIKeyEnv, c.Providers[0].Auth = "replicate", "TEST_REPLICATE_TOKEN", nil
	c.Models[0].Capabilities = []string{"images"}
	c.Models[0].Targets[0].Model = "black-forest-labs/flux-schnell"
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
	c.PriceBook = []config.ManualPrice{{ProviderID: c.Providers[0].ID, ModelID: "black-forest-labs/flux-schnell", Unit: "per_image", UnitPrice: "0.003", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://replicate.com/black-forest-labs/flux-schnell"}}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	draw := func() *http.Response {
		req, _ := http.NewRequest("POST", gateway.URL+"/v1/images/generations", strings.NewReader(`{"model":"public","prompt":"a lighthouse","n":2,"size":"1024x1024"}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp
	}
	cost := func(resp *http.Response) string {
		if v := resp.Header.Get(costHeader); v != "" {
			return v
		}
		return resp.Trailer.Get(costHeader)
	}
	if resp := draw(); resp.StatusCode != 200 || cost(resp) != "0.006" {
		t.Fatalf("status %d cost %q", resp.StatusCode, cost(resp))
	}
	// Without the entry the request is refused and nothing is sent.
	c.PriceBook = nil
	if resp := draw(); resp.StatusCode != 422 || cost(resp) != "" {
		t.Fatalf("unpriced cost sent: %d %q", resp.StatusCode, cost(resp))
	}
}

// BytePlus ModelArk is read from models.dev, the only catalog listing it.
func TestBytePlusPricedFromModelsDev(t *testing.T) {
	preset, _ := config.LookupProviderPreset("byteplus")
	c := &config.Config{Features: map[string]bool{"price_source_cost_map": true, "price_source_modelsdev": true}}
	refs := pricingSources(c, config.Provider{ID: "ark", Preset: "byteplus", Protocol: preset.Protocol, BaseURL: preset.BaseURL})
	if len(refs) != 1 || refs[0].Source != "modelsdev" || refs[0].Provider != "byteplus" {
		t.Fatalf("refs %+v", refs)
	}
	c.Features["price_source_modelsdev"] = false
	if refs := pricingSources(c, config.Provider{ID: "ark", Preset: "byteplus", Protocol: preset.Protocol, BaseURL: preset.BaseURL}); len(refs) != 0 {
		t.Fatalf("read with the source off: %+v", refs)
	}
	// Another host speaking the same protocol is not BytePlus.
	c.Features["price_source_modelsdev"] = true
	if refs := pricingSources(c, config.Provider{ID: "ark", Preset: "byteplus", Protocol: preset.Protocol, BaseURL: "https://ark.example.com/api/v3"}); len(refs) != 0 {
		t.Fatalf("custom host priced as BytePlus: %+v", refs)
	}
}

// The price book API keeps a media entry on PostgreSQL and answers it back
// in the same shape, history included.
func TestManualMediaPriceBookPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, cookie := adminFixture(t)
	s.base.Features["manual_price_catalog"] = true
	s.base.Features["price_book_management"] = true
	s.base.Storage.DatabaseURLEnv = "PRICE_BOOK_MEDIA_TEST_DATABASE_URL"
	t.Setenv("PRICE_BOOK_MEDIA_TEST_DATABASE_URL", databaseURL)
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	put := func(version int64, prices []config.ManualPrice) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"version": version, "prices": prices})
		return adminProviderRequest(s, "PUT", "/api/v1/admin/price-book", cookie, csrf, string(body))
	}
	media := config.ManualPrice{ProviderID: "replicate", ModelID: "black-forest-labs/flux-schnell", Unit: "per_image", UnitPrice: "0.003", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://replicate.com/black-forest-labs/flux-schnell"}
	bad := media
	bad.InputPerMillion = "1"
	if w := put(0, []config.ManualPrice{bad}); w.Code != 422 {
		t.Fatalf("mixed entry %d %s", w.Code, w.Body)
	}
	w := put(0, []config.ManualPrice{media})
	if w.Code != 200 {
		t.Fatalf("put %d %s", w.Code, w.Body)
	}
	var saved struct {
		Version int64                `json:"version"`
		Prices  []config.ManualPrice `json:"prices"`
	}
	read := adminGet(s, "/api/v1/admin/price-book", cookie)
	if err := json.Unmarshal(read.Body.Bytes(), &saved); err != nil || len(saved.Prices) != 1 || !reflect.DeepEqual(saved.Prices[0], media) {
		t.Fatalf("read back %d %s", read.Code, read.Body)
	}
	revision := adminGet(s, "/api/v1/admin/price-book/history/"+strconv.FormatInt(saved.Version, 10), cookie)
	if revision.Code != 200 || !strings.Contains(revision.Body.String(), `"unit":"per_image","unit_price":"0.003"`) {
		t.Fatalf("history %d %s", revision.Code, revision.Body)
	}
	if got := s.config.Load().PriceBook; len(got) != 1 || got[0].UnitPrice != "0.003" {
		t.Fatalf("live config %+v", got)
	}
}

// SQL written into a price book entry is stored and read back as the text it
// is: the write binds its values as parameters and builds no SQL from them.
// A dynamic scanner reads the write as injectable because two identical
// requests answer differently; that difference is the version check, shown
// here with a harmless value too. Its own payloads hold spaces and are
// refused by validation before any write.
func TestPriceBookStoresSQLTextAsDataPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, cookie := adminFixture(t)
	s.base.Features["manual_price_catalog"] = true
	s.base.Features["price_book_management"] = true
	s.base.Storage.DatabaseURLEnv = "PRICE_BOOK_SQL_TEXT_TEST_DATABASE_URL"
	t.Setenv("PRICE_BOOK_SQL_TEXT_TEST_DATABASE_URL", databaseURL)
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	csrf := strings.Split(cookie, ".")[1]
	put := func(version int64, modelID string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"version": version, "prices": []config.ManualPrice{{
			ProviderID: "replicate", ModelID: modelID, Unit: "per_image", UnitPrice: "0.003",
			EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://replicate.com/x"}}})
		return adminProviderRequest(s, "PUT", "/api/v1/admin/price-book", cookie, csrf, string(body))
	}
	var saved struct {
		Version int64                `json:"version"`
		Prices  []config.ManualPrice `json:"prices"`
	}
	version := int64(0)
	// The scanner's own two conditions are refused alike before any write:
	// a model ID holds no white space. Neither is "true" or "false" here.
	for _, condition := range []string{"John Doe AND 1=1 -- ", "John Doe AND 1=2 -- "} {
		if w := put(version, condition); w.Code != 422 || !strings.Contains(w.Body.String(), "invalid_price_book") {
			t.Fatalf("%q: %d %s", condition, w.Code, w.Body)
		}
	}
	// SQL that needs no white space passes validation and must be stored
	// as the text it is.
	payloads := []string{
		"x'OR'1'='1",
		"x'AND/**/1=1--",
		"x'AND/**/1=2--",
		"x';DROP/**/TABLE/**/gateway_price_book_revisions;--",
		`x";UPDATE/**/gateway_control_state/**/SET/**/version=0;--`,
		"x'||(SELECT/**/pg_sleep(5))||'",
		"$1;SELECT/**/1",
	}
	for _, payload := range payloads {
		started := time.Now()
		w := put(version, payload)
		// A true and a false condition are written alike: both are values.
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &saved) != nil || saved.Version != version+1 {
			t.Fatalf("%q: %d %s", payload, w.Code, w.Body)
		}
		if took := time.Since(started); took > 3*time.Second {
			t.Fatalf("%q: the write took %s: the text was executed", payload, took)
		}
		version = saved.Version
		read := adminGet(s, "/api/v1/admin/price-book", cookie)
		if err := json.Unmarshal(read.Body.Bytes(), &saved); err != nil || len(saved.Prices) != 1 || saved.Prices[0].ModelID != payload {
			t.Fatalf("%q read back as %s", payload, read.Body)
		}
		// The revision holds the same bytes, as one JSON value.
		var stored string
		if err := conn.QueryRow(ctx, `SELECT body->0->>'model_id' FROM gateway_price_book_revisions WHERE version=$1`, version).Scan(&stored); err != nil || stored != payload {
			t.Fatalf("%q stored as %q (%v)", payload, stored, err)
		}
	}
	// Nothing ran: the table is there with one revision per write, and the
	// configuration version is the last one written.
	var revisions, state int64
	if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_price_book_revisions), (SELECT version FROM gateway_control_state WHERE id=1)`).Scan(&revisions, &state); err != nil || revisions != int64(len(payloads)) || state != version {
		t.Fatalf("revisions %d, state version %d, want %d and %d (%v)", revisions, state, len(payloads), version, err)
	}
	// What a scanner reads as a boolean condition: the same request sent
	// again answers 409, whatever its text, because the version moved.
	for _, modelID := range []string{"x'AND/**/1=1--", "plain-model"} {
		if w := put(version-1, modelID); w.Code != 409 || !strings.Contains(w.Body.String(), "version_conflict") {
			t.Fatalf("stale write of %q: %d %s", modelID, w.Code, w.Body)
		}
	}
}
