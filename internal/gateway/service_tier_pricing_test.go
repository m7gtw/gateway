package gateway

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// A cost map entry shaped like the published gpt-5 row: the priority
// tier at exactly twice every standard price, flex at half.
const tierCostMapEntry = `{"input_cost_per_token":1.25e-06,"output_cost_per_token":1e-05,"cache_read_input_token_cost":1.25e-07,` +
	`"input_cost_per_token_priority":2.5e-06,"output_cost_per_token_priority":2e-05,"cache_read_input_token_cost_priority":2.5e-07,` +
	`"input_cost_per_token_flex":6.25e-07,"output_cost_per_token_flex":5e-06,"cache_read_input_token_cost_flex":6.25e-08,` +
	`"input_cost_per_token_batches":6.25e-07,"output_cost_per_token_batches":5e-06}`

func tierRate() *store.RateSnapshot {
	rate := &store.RateSnapshot{ProviderID: "openai", ModelID: "m", Connection: "c", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1.25", OutputPerMillion: "10", CacheReadPerMillion: "0.125", Source: "cost_map", SourceURL: "https://example.com/cost-map.json"}
	tiers, _ := costMapServiceTiers(json.RawMessage(tierCostMapEntry))
	for name, tier := range tiers {
		if rate.ServiceTiers == nil {
			rate.ServiceTiers = map[string]store.RateSnapshotServiceTier{}
		}
		tier.Source, tier.SourceURL = "cost_map", rate.SourceURL
		rate.ServiceTiers[name] = tier
	}
	return rate
}

func exactAmount(t *testing.T, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("amount unknown, want %s", want)
	}
	a, okA := new(big.Rat).SetString(*got)
	b, okB := new(big.Rat).SetString(want)
	if !okA || !okB || a.Cmp(b) != 0 {
		t.Fatalf("amount %s, want exactly %s", *got, want)
	}
}

func TestCostMapServiceTiersReadEveryTokenClass(t *testing.T) {
	tiers, _ := costMapServiceTiers(json.RawMessage(tierCostMapEntry))
	want := map[string][3]string{"priority": {"2.5", "20", "0.25"}, "flex": {"0.625", "5", "0.0625"}, "batch": {"0.625", "5", ""}}
	if len(tiers) != len(want) {
		t.Fatalf("tiers %+v", tiers)
	}
	for name, prices := range want {
		got := tiers[name]
		if got.InputPerMillion != prices[0] || got.OutputPerMillion != prices[1] || got.CacheReadPerMillion != prices[2] {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// A tier without both token prices, or with a field the reader cannot
	// place, is dropped rather than priced partially.
	partial, unreadable := costMapServiceTiers(json.RawMessage(`{"input_cost_per_token_priority":2.5e-06,"input_cost_per_token_flex":6e-07,"output_cost_per_token_flex":5e-06,"cache_creation_input_token_cost_above_12hr_flex":1e-06}`))
	if len(partial) != 0 || !unreadable["priority"] || !unreadable["flex"] {
		t.Fatalf("partial tiers priced: %+v %v", partial, unreadable)
	}
	// A tier published at zero for both directions is an uncorroborated
	// zero, not a free tier.
	if zero, _ := costMapServiceTiers(json.RawMessage(`{"input_cost_per_token_flex":0,"output_cost_per_token_flex":0}`)); len(zero) != 0 {
		t.Fatalf("zero tier priced: %+v", zero)
	}
	long, _ := costMapServiceTiers(json.RawMessage(`{"input_cost_per_token_priority":2.5e-06,"output_cost_per_token_priority":2e-05,"input_cost_per_token_above_272k_tokens_priority":5e-06,"output_cost_per_token_above_272k_tokens_priority":3e-05}`))
	if l := long["priority"].LongContext; l == nil || l.ThresholdTokens != 272000 || l.InputPerMillion != "5" || l.OutputPerMillion != "30" {
		t.Fatalf("tier long context: %+v", long)
	}
	// Tier keys never count as an unresolved context tier of the standard price.
	if valuationTieredPrice(json.RawMessage(`{"input_cost_per_token":1e-06,"input_cost_per_token_above_272k_tokens_priority":5e-06}`)) {
		t.Fatal("a tier's long-context key blocked the standard price")
	}
}

func TestServiceTierSelectsTheExactRate(t *testing.T) {
	measure := func(tier string) store.UsageValuation {
		tokens := config.QuotaTokens{Input: 1000, Output: 500, CacheRead: 200, ServiceTier: tier}
		e := store.UsageEvent{Status: 200, Tokens: &tokens}
		return store.EvaluateUsage(e, tierRate(), "")
	}
	standard := measure("default")
	exactAmount(t, standard.AmountUSD, "0.006025")
	for _, tier := range []string{"", "auto"} {
		exactAmount(t, measure(tier).AmountUSD, "0.006025")
	}
	priority := measure("priority")
	exactAmount(t, priority.AmountUSD, "0.01205")
	a, _ := new(big.Rat).SetString(*priority.AmountUSD)
	b, _ := new(big.Rat).SetString(*standard.AmountUSD)
	if a.Cmp(new(big.Rat).Mul(b, big.NewRat(2, 1))) != 0 {
		t.Fatalf("priority is not exactly twice the standard cost: %s vs %s", *priority.AmountUSD, *standard.AmountUSD)
	}
	if priority.Rate == nil || priority.Rate.ServiceTier != "priority" || priority.Rate.InputPerMillion != "2.5" || priority.Rate.ServiceTiers != nil || priority.Rate.Source != "cost_map" {
		t.Fatalf("recorded rate does not prove the tier price: %+v", priority.Rate)
	}
	exactAmount(t, measure("flex").AmountUSD, "0.0030125")
	// An unpublished tier uses the standard rates with estimate provenance.
	for _, tier := range []string{"scale", "unheard-of"} {
		v := measure(tier)
		if v.State != "estimated" || v.Reason != "nearest_field_estimate" || len(v.Basis) == 0 {
			t.Fatalf("%s tier estimate: %+v", tier, v)
		}
		exactAmount(t, v.AmountUSD, "0.006025")
	}
	// Batch publishes no cache read price. Its estimate uses the standard cache read price.
	if v := measure("batch"); v.State != "estimated" || v.Reason != "nearest_field_estimate" {
		t.Fatalf("batch cache read: %+v", v)
	} else {
		exactAmount(t, v.AmountUSD, "0.003025")
	}
	// Above the standard long-context threshold, estimate missing priority long-context rates.
	rate := tierRate()
	rate.LongContext = &store.RateSnapshotLongTier{ThresholdTokens: 500, InputPerMillion: "2.5", OutputPerMillion: "15"}
	tokens := config.QuotaTokens{Input: 1000, Output: 500, ServiceTier: "priority"}
	if v := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: &tokens}, rate, ""); v.State != "estimated" || v.Reason != "nearest_field_estimate" {
		t.Fatalf("tier above the long-context threshold: %+v", v)
	} else {
		exactAmount(t, v.AmountUSD, "0.0125")
	}
	// Discounts and margins apply to the tier price like any other.
	rate = tierRate()
	rate.DiscountPercent = "0.1"
	tokens = config.QuotaTokens{Input: 1000, Output: 500, CacheRead: 200, ServiceTier: "priority"}
	v := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: &tokens}, rate, "")
	exactAmount(t, v.AmountUSD, "0.010845")
	exactAmount(t, v.BaseAmountUSD, "0.01205")
}

func TestReportedServiceTierTravelsWithTheMeasurement(t *testing.T) {
	answer := `{"id":"c","object":"chat.completion","model":"upstream","service_tier":"priority","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":0}}}`
	value := func(body, requested string) (*store.RateSnapshot, string, *config.QuotaTokens) {
		u := &usageState{valuation: &valuationAttempt{rate: valuationRate(), profile: "chat", requestedTier: requested}}
		markValuationResponse(u, []byte(body))
		return u.valuationInputs()
	}
	if _, reason, tokens := value(answer, ""); reason != "" || tokens == nil || tokens.ServiceTier != "priority" {
		t.Fatalf("chat priority: %q %+v", reason, tokens)
	}
	// The reported tier wins over the requested one.
	if _, reason, tokens := value(strings.Replace(answer, `"priority"`, `"default"`, 1), "priority"); reason != "" || tokens.ServiceTier != "default" {
		t.Fatalf("downgraded priority: %q %+v", reason, tokens)
	}
	// A non-standard tier asked for and not reported proves no price.
	unreported := strings.Replace(answer, `"service_tier":"priority",`, "", 1)
	if _, reason, _ := value(unreported, "flex"); reason != "service_tier_unreported" {
		t.Fatalf("unreported flex: %q", reason)
	}
	if _, reason, _ := value(unreported, "auto"); reason != "" {
		t.Fatalf("unreported auto: %q", reason)
	}
	// The usage event records the reported tier, valuation or not.
	capture := &usageCapture{body: []byte(answer)}
	u := &usageState{}
	capture.parse(u)
	if u.serviceTier != "priority" {
		t.Fatalf("event tier %q", u.serviceTier)
	}
	// A Responses stream: the in-progress echo is the requested tier, the
	// terminal response the tier that served it.
	stream := sseEvent("response.created", `{"type":"response.created","response":{"id":"r1","object":"response","model":"upstream","status":"in_progress","service_tier":"auto","usage":null}}`) +
		sseEvent("response.completed", `{"type":"response.completed","response":{"id":"r1","object":"response","model":"upstream","status":"completed","service_tier":"flex","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi","annotations":[]}]}],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":12}}}`)
	v := &valuationAttempt{rate: valuationRate(), profile: "responses"}
	result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(stream), "responses", v)
	if v.reason != "" || v.tokens == nil || v.tokens.ServiceTier != "flex" || result.ServiceTier != "flex" {
		t.Fatalf("responses stream: %q %+v %+v", v.reason, v.tokens, result)
	}
	// The budget measurements read the same tier: chat JSON and the
	// Responses object an adapter meters.
	decoded, _ := quotaJSONObject([]byte(answer))
	if tokens, ok := quotaJSONResponse("chat", "upstream", decoded, nil, false); !ok || tokens.ServiceTier != "priority" {
		t.Fatalf("budget chat measurement: %v %+v", ok, tokens)
	}
	object, _ := quotaJSONObject([]byte(`{"object":"response","model":"upstream","status":"completed","service_tier":"priority","output":[],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":12}}`))
	if _, tokens, ok := quotaResponsesObject(object); !ok || tokens.ServiceTier != "priority" {
		t.Fatalf("responses object: %v %+v", ok, tokens)
	}
	object["service_tier"] = json.Number("7")
	if _, _, ok := quotaResponsesObject(object); ok {
		t.Fatal("a tier that is not a name was measured")
	}
}

func TestServiceTierBudgetPricesReserveAndSettle(t *testing.T) {
	rate := config.QuotaRate{ProviderID: "openai", Model: "m", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1.25", OutputUSDPerMillion: "10", CacheReadUSDPerMillion: "0.125", Revision: "approved_1",
		ServiceTiers: map[string]config.QuotaTierRate{"priority": {InputUSDPerMillion: "2.5", OutputUSDPerMillion: "20", CacheReadUSDPerMillion: "0.25"}, "flex": {InputUSDPerMillion: "0.625", OutputUSDPerMillion: "5"}}}
	if err := config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{rate}}); err != nil {
		t.Fatal(err)
	}
	cost := func(tier string) (int64, error) {
		return config.QuotaTokenCost(rate, config.QuotaTokens{Input: 1000, Output: 500, CacheRead: 200, ServiceTier: tier})
	}
	standard, _ := cost("default")
	priority, err := cost("priority")
	if err != nil || standard != 6_025_000_000 || priority != 2*standard {
		t.Fatalf("standard %d priority %d %v", standard, priority, err)
	}
	if _, err := cost("flex"); err == nil {
		t.Fatal("a flex cache read was charged without an approved flex cache price")
	}
	if _, err := cost("scale"); err == nil {
		t.Fatal("an unapproved tier was charged")
	}
	// The reservation holds the higher of the requested tier and the
	// standard prices: never less than what either can bill.
	reservedStandard, _ := config.QuotaReserveTierCost(rate, "default", 1000, 500)
	// No tier, or auto: the provider project's own tier may apply, so every
	// approved tier counts.
	for _, tier := range []string{"", "auto"} {
		if unpinned, _ := config.QuotaReserveTierCost(rate, tier, 1000, 500); unpinned != 12_500_000_000 {
			t.Fatalf("%q tier reservation %d", tier, unpinned)
		}
	}
	reservedPriority, _ := config.QuotaReserveTierCost(rate, "priority", 1000, 500)
	reservedFlex, _ := config.QuotaReserveTierCost(rate, "flex", 1000, 500)
	if reservedStandard != 6_250_000_000 || reservedPriority != 12_500_000_000 || reservedFlex != reservedStandard {
		t.Fatalf("reservations %d %d %d", reservedStandard, reservedPriority, reservedFlex)
	}
	if config.RequestedPriceTier("fast") != "priority" || config.RequestedPriceTier("flex") != "flex" {
		t.Fatal("fast mode does not reserve at the priority price")
	}
	if _, err := config.QuotaReserveTierCost(rate, "scale", 1000, 500); err == nil {
		t.Fatal("unapproved tier reserved")
	}
	// A tier asked for above the long-context threshold has no approved
	// price there and is refused before the call.
	long := rate
	long.LongContext = &config.QuotaLongContext{ThresholdTokens: 500, InputUSDPerMillion: "2.5", OutputUSDPerMillion: "15"}
	if config.QuotaServiceTierReservable(long, "priority", 1000) || !config.QuotaServiceTierReservable(long, "priority", 400) || !config.QuotaServiceTierReservable(long, "", 1000) {
		t.Fatal("long-context tier admission")
	}
	bad := rate
	bad.ServiceTiers = map[string]config.QuotaTierRate{"turbo": {InputUSDPerMillion: "1", OutputUSDPerMillion: "1"}}
	if config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{bad}}) == nil {
		t.Fatal("unknown tier name approved")
	}
	bad.ServiceTiers = map[string]config.QuotaTierRate{"priority": {InputUSDPerMillion: "1"}}
	if config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{bad}}) == nil {
		t.Fatal("tier without an output price approved")
	}
}

func TestServiceTierBudgetLedgerPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	base := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_usd", Subject: "team", SubjectID: "platform", BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "openai", Model: "model", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "approved_1",
		ServiceTiers: map[string]config.QuotaTierRate{"priority": {InputUSDPerMillion: "2", OutputUSDPerMillion: "4"}}}}}
	admit := func(tier string) (*store.QuotaReservation, error) {
		a := authorQuotaAdmission() // 20 input + 30 output tokens
		a.ServiceTier, a.EnforceTPM = tier, false
		return db.ReserveQuota(ctx, base, a)
	}
	if _, err := admit("flex"); err == nil {
		t.Fatal("an unapproved tier was reserved")
	}
	res, err := admit("priority")
	if err != nil || res.ReservedUSD != "0.00016" {
		t.Fatalf("priority reservation %+v %v", res, err)
	}
	// Served at priority: settled at the priority price.
	tokens := config.QuotaTokens{Input: 20, Output: 30, ServiceTier: "priority"}
	if err := db.SettleQuotaTokens(ctx, res.ID, &tokens, true, false); err != nil {
		t.Fatal(err)
	}
	if unpinned, err := admit(""); err != nil || unpinned.ReservedUSD != "0.00016" {
		t.Fatalf("unpinned reservation %+v %v", unpinned, err)
	}
	standard, err := admit("default")
	if err != nil || standard.ReservedUSD != "0.00008" {
		t.Fatalf("standard reservation %+v %v", standard, err)
	}
	// Reported scale, which the rate does not approve: held, not settled at
	// the standard price.
	scale := config.QuotaTokens{Input: 20, Output: 30, ServiceTier: "scale"}
	if err := db.SettleQuotaTokens(ctx, standard.ID, &scale, true, false); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var state string
	var actual *int64
	if err := conn.QueryRow(ctx, `SELECT state,actual_units FROM gateway_quota_reservations WHERE id=$1`, res.ID).Scan(&state, &actual); err != nil || state != "settled" || actual == nil || *actual != 160_000_000 {
		t.Fatalf("priority settlement %s %v %v", state, actual, err)
	}
	if err := conn.QueryRow(ctx, `SELECT state,actual_units FROM gateway_quota_reservations WHERE id=$1`, standard.ID).Scan(&state, &actual); err != nil || state != "unknown" || actual != nil {
		t.Fatalf("unapproved tier settlement %s %v %v", state, actual, err)
	}
	// The immutable measurement proof keeps the tier: a reservation whose
	// settlement failed and is reconciled from the proof settles at the
	// priority price, not the standard one.
	lost, err := admit("priority")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SettleQuota(ctx, lost.ID, nil, nil, false, false); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordQuotaTokenMeasurement(ctx, lost.ID, config.QuotaTokens{Input: 20, Output: 30, ServiceTier: "priority"}, "", nil); err != nil {
		t.Fatal(err)
	}
	proof, fp, err := db.QuotaMeasurement(ctx, lost.ID)
	if err != nil || proof.ServiceTier != "priority" {
		t.Fatalf("measurement proof %+v %v", proof, err)
	}
	if _, err := db.ReconcileQuotaReservation(ctx, store.QuotaReconcileInput{ID: "tier_recover", ReservationID: lost.ID, MeasurementFingerprint: fp, Version: 0}, "tier"); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT state,actual_units FROM gateway_quota_reservations WHERE id=$1`, lost.ID).Scan(&state, &actual); err != nil || state != "settled" || actual == nil || *actual != 160_000_000 {
		t.Fatalf("reconciled priority %s %v %v", state, actual, err)
	}
	// The usage event keeps the tier the provider reported.
	event := valuationEvent("platform")
	event.ServiceTier = "priority"
	measured := config.QuotaTokens{Input: 100, Output: 20, ServiceTier: "priority"}
	event.Tokens = &measured
	v := store.EvaluateUsage(event, tierRate(), "")
	if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), event, v); err != nil {
		t.Fatal(err)
	}
	got, err := db.Request(ctx, event.RequestID)
	if err != nil || got.ServiceTier != "priority" {
		t.Fatalf("event tier %+v %v", got, err)
	}
	var body []byte
	if err := conn.QueryRow(ctx, `SELECT s.body FROM gateway_usage_valuations v JOIN gateway_usage_rate_snapshots s ON s.id=v.rate_snapshot_id ORDER BY v.usage_id DESC LIMIT 1`).Scan(&body); err != nil || !json.Valid(body) || !strings.Contains(strings.ReplaceAll(string(body), " ", ""), `"service_tier":"priority"`) {
		t.Fatalf("rate snapshot %s %v", body, err)
	}
}

func TestServiceTierPricesResolveWithTheirSource(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"manual_price_catalog": true, "price_source_cost_map": true}, Providers: []config.Provider{{ID: "openai", Protocol: "openai", Preset: "openai", BaseURL: "https://api.openai.com/v1"}}, Models: []config.Model{{ID: "public", Targets: []config.Target{{Provider: "openai", Model: "gpt-5"}}}}}
	fetched := time.Date(2026, 11, 8, 8, 39, 2, 0, time.UTC)
	feeds := map[string]pricingFeed{"cost_map": {snapshot: catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: fetched, Models: []catalogModel{{ID: "gpt-5", Source: "cost_map", Provider: "openai", Mode: "chat", Pricing: json.RawMessage(tierCostMapEntry)}}}}}
	price := oneResolvedPrice(t, c, feeds, fetched)
	if price.Status != "available" {
		t.Fatalf("price %+v", price)
	}
	priority := price.ServiceTiers["priority"]
	if priority.InputPerMillion != "2.5" || priority.OutputPerMillion != "20" || priority.Source != "cost_map" || priority.FetchedAt == nil || !priority.FetchedAt.Equal(fetched) {
		t.Fatalf("priority %+v", priority)
	}
	// A manual tier fills a tier no catalog priced, with its own source; a
	// tier the entry leaves out keeps the catalog's price.
	c.PriceBook = []config.ManualPrice{{ProviderID: "openai", ModelID: "gpt-5", InputPerMillion: "9", OutputPerMillion: "9", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices",
		ServiceTiers: map[string]config.ManualTierPrice{"priority": {InputPerMillion: "99", OutputPerMillion: "99"}, "scale": {InputPerMillion: "3", OutputPerMillion: "30"}}}}
	c.PriceBook[0].ServiceTiers = map[string]config.ManualTierPrice{"priority": {InputPerMillion: "99", OutputPerMillion: "99"}}
	entry := strings.Replace(tierCostMapEntry, `"input_cost_per_token_priority":2.5e-06,"output_cost_per_token_priority":2e-05,"cache_read_input_token_cost_priority":2.5e-07,`, "", 1)
	feeds["cost_map"].snapshot.Models[0].Pricing = json.RawMessage(entry)
	price = oneResolvedPrice(t, c, feeds, fetched)
	manual := price.ServiceTiers["priority"]
	if manual.Source != "manual" || !manual.Manual || manual.Override || manual.InputPerMillion != "99" || price.ServiceTiers["flex"].Source != "cost_map" || price.ServiceTiers["flex"].Manual {
		t.Fatalf("gap-filled tiers %+v", price.ServiceTiers)
	}
	// The standard rate is the manual one, over the catalog's.
	if price.Source != "manual" || price.InputPerMillion != "9" || !price.Override {
		t.Fatalf("standard rate %+v", price)
	}
	// A manual tier wins over the catalog's published price for that tier,
	// marked as an override.
	feeds["cost_map"].snapshot.Models[0].Pricing = json.RawMessage(tierCostMapEntry)
	price = oneResolvedPrice(t, c, feeds, fetched)
	if won := price.ServiceTiers["priority"]; won.Source != "manual" || won.InputPerMillion != "99" || !won.Override || price.ServiceTiers["flex"].Source != "cost_map" {
		t.Fatalf("manual tier over a published one %+v", price.ServiceTiers)
	}
	// A tier the catalog publishes in a shape the reader cannot price is
	// priced by the manual tier too, and that is also an override.
	feeds["cost_map"].snapshot.Models[0].Pricing = json.RawMessage(strings.Replace(tierCostMapEntry, `"input_cost_per_token_priority":2.5e-06,`, `"input_cost_per_token_priority":2.5e-06,"cache_creation_input_token_cost_above_12hr_priority":5e-06,`, 1))
	price = oneResolvedPrice(t, c, feeds, fetched)
	if won := price.ServiceTiers["priority"]; won.Source != "manual" || won.InputPerMillion != "99" || !won.Override {
		t.Fatalf("unreadable published tier %+v", price.ServiceTiers)
	}
	// The valuation snapshot carries only fresh tiers.
	stale := map[string]resolvedServiceTier{"flex": {RateSnapshotServiceTier: store.RateSnapshotServiceTier{InputPerMillion: "1", OutputPerMillion: "1"}, Stale: true}}
	if snapshotServiceTiers(stale) != nil {
		t.Fatal("a stale tier priced an answer")
	}
}

func TestAdvisoryQuoteServiceTier(t *testing.T) {
	tiers := map[string]resolvedServiceTier{}
	parsed, _ := costMapServiceTiers(json.RawMessage(tierCostMapEntry))
	for name, tier := range parsed {
		tier.Source = "cost_map"
		tiers[name] = resolvedServiceTier{RateSnapshotServiceTier: tier}
	}
	quote := newAdvisoryQuote(costEstimateRequest{Source: "cost_map", ModelID: "gpt-5", ServiceTier: "priority"})
	quote.Status, quote.InputPerMillion, quote.OutputPerMillion = "available", "1.25", "10"
	quoteServiceTier(&quote, "priority", tiers)
	input, output := "1000000", "250000"
	calculateAdvisoryQuote(&quote, costEstimateRequest{InputTokens: &input, OutputTokens: &output})
	if quote.Status != "available" || quote.TotalUSD == nil || *quote.TotalUSD != "7.5" || quote.ServiceTier != "priority" {
		t.Fatalf("priority quote %+v", quote)
	}
	for _, w := range quote.Warnings {
		if strings.Contains(w, "service_tiers") || w == "standard_service_tier_only" {
			t.Fatalf("generic tier warning kept on a tier quote: %v", quote.Warnings)
		}
	}
	if !strings.Contains(strings.Join(quote.Warnings, ","), "service_tier_priority_only") || len(quote.Coverage) == 0 || quote.Coverage[0] != "published_service_tier_rates_only" {
		t.Fatalf("tier coverage %v %v", quote.Warnings, quote.Coverage)
	}
	standard := newAdvisoryQuote(costEstimateRequest{Source: "cost_map", ModelID: "gpt-5"})
	if !strings.Contains(strings.Join(standard.Warnings, ","), "standard_service_tier_only") {
		t.Fatalf("standard quote warnings %v", standard.Warnings)
	}
	unpriced := newAdvisoryQuote(costEstimateRequest{ServiceTier: "priority"})
	unpriced.Status, unpriced.InputPerMillion, unpriced.OutputPerMillion = "available", "1.25", "10"
	quoteServiceTier(&unpriced, "priority", nil)
	calculateAdvisoryQuote(&unpriced, costEstimateRequest{InputTokens: &input})
	if unpriced.Status != "unknown" || unpriced.Reason != "service_tier_unpriced" || unpriced.TotalUSD != nil || unpriced.KnownSubtotalUSD != nil {
		t.Fatalf("unpriced tier quoted: %+v", unpriced)
	}
}

// End to end through the gateway: the provider's reported tier
// prices the answer from the manual price book's tier, and the request log
// keeps the tier; an answer in a tier the book does not price stays
// unknown, never valued at the standard rate.
func TestServiceTierValuationEndToEndPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	var tier atomic.Value
	tier.Store("priority")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"upstream-model","service_tier":"` + tier.Load().(string) + `","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}}`))
	}))
	defer provider.Close()
	s := fixture(t, provider.URL)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["usage_analytics"] = true
	c.Features["usage_valuation"] = true
	c.Features["manual_price_catalog"] = true
	c.PriceBook = []config.ManualPrice{{ProviderID: c.Providers[0].ID, ModelID: "upstream-model", InputPerMillion: "1.25", OutputPerMillion: "2.5", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices",
		ServiceTiers: map[string]config.ManualTierPrice{"priority": {InputPerMillion: "2.5", OutputPerMillion: "5"}}}}
	send := func(id string) {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}],"service_tier":"priority"}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("route=%d %s", w.Code, w.Body.String())
		}
	}
	send("tier-priority")
	tier.Store("scale")
	send("tier-scale")
	tier.Store("default")
	send("tier-default")
	report, err := db.UsageValuations(context.Background(), store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, 0, 50)
	if err != nil || len(report.Items) != 3 {
		t.Fatalf("valuations %d %v", len(report.Items), err)
	}
	for _, item := range report.Items {
		switch item.RequestID {
		case "tier-priority":
			// 100 × 2.5 + 20 × 5 per million: exactly twice the standard 0.000175.
			exactAmount(t, item.AmountUSD, "0.00035")
			if item.Rate == nil || item.Rate.ServiceTier != "priority" || item.Rate.Source != "manual" || item.ServiceTier != "priority" {
				t.Fatalf("priority rate %+v %q", item.Rate, item.ServiceTier)
			}
		case "tier-scale":
			if item.State != "estimated" || item.Reason != "nearest_field_estimate" || len(item.Basis) == 0 || item.ServiceTier != "scale" {
				t.Fatalf("scale valued %+v", item.UsageValuation)
			}
			exactAmount(t, item.AmountUSD, "0.000175")
		case "tier-default":
			exactAmount(t, item.AmountUSD, "0.000175")
		default:
			t.Fatalf("unexpected request %q", item.RequestID)
		}
	}
	for id, want := range map[string]string{"tier-priority": "priority", "tier-scale": "scale", "tier-default": "default"} {
		if event, err := db.Request(context.Background(), id); err != nil || event.ServiceTier != want {
			t.Fatalf("%s event tier %q %v", id, event.ServiceTier, err)
		}
	}
}
