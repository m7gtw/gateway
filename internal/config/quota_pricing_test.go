package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func tieredRate() QuotaRate {
	r := cacheRate()
	r.CacheWrite1hUSDPerMillion = "6"
	r.LongContext = &QuotaLongContext{ThresholdTokens: 200_000, InputUSDPerMillion: "6", OutputUSDPerMillion: "22.5", CacheReadUSDPerMillion: "0.6", CacheWriteUSDPerMillion: "7.5", CacheWrite1hUSDPerMillion: "12"}
	return r
}

func TestQuotaLongContextPricesTheWholeRequestAboveTheThreshold(t *testing.T) {
	rate := tieredRate()
	at := QuotaTokens{Input: 200_000, Output: 1000, CacheRead: 100_000, CacheWrite: 50_000, CacheWrite1h: 10_000}
	// At the threshold: the base tier, each category at its own price.
	if got, err := QuotaTokenCost(rate, at); err != nil || got != 40_000*3_000_000+100_000*300_000+50_000*3_750_000+10_000*6_000_000+1000*15_000_000 {
		t.Fatalf("base tier %d %v", got, err)
	}
	above := at
	above.Input++
	if got, err := QuotaTokenCost(rate, above); err != nil || got != 40_001*6_000_000+100_000*600_000+50_000*7_500_000+10_000*12_000_000+1000*22_500_000 {
		t.Fatalf("long-context tier %d %v", got, err)
	}
	// A tier without a cache price cannot price cache tokens above it.
	partial := tieredRate()
	partial.LongContext.CacheReadUSDPerMillion = ""
	if _, err := QuotaTokenCost(partial, above); err == nil {
		t.Fatal("cache read above the threshold priced without its tier price")
	}
	plain := cacheRate()
	if _, err := QuotaTokenCost(plain, QuotaTokens{Input: 10, Output: 1, CacheWrite1h: 2}); err == nil {
		t.Fatal("one-hour write priced without its price")
	}
}

func TestQuotaReserveCostCoversBothTiersAcrossTheThreshold(t *testing.T) {
	rate := tieredRate()
	below, _ := QuotaReserveCost(rate, 100_000, 1000)
	if below != 100_000*6_000_000+1000*15_000_000 {
		// Below the threshold the highest base input-side price is the
		// one-hour write (6), and the base output price.
		t.Fatalf("reservation below the threshold %d", below)
	}
	above, _ := QuotaReserveCost(rate, 300_000, 1000)
	if above != 300_000*12_000_000+1000*22_500_000 {
		t.Fatalf("reservation above the threshold %d", above)
	}
	// Every mix the answer can report costs no more than the reservation.
	for _, mix := range []QuotaTokens{{Input: 300_000, Output: 1000}, {Input: 300_000, Output: 1000, CacheWrite1h: 300_000}, {Input: 150_000, Output: 1000, CacheWrite: 150_000}, {Input: 1, Output: 1000}} {
		if cost, err := QuotaTokenCost(rate, mix); err != nil || cost > above {
			t.Fatalf("%+v costs %d above %d (%v)", mix, cost, above, err)
		}
	}
}

func TestQuotaRatePricingFieldsValidate(t *testing.T) {
	good := tieredRate()
	good.ImageInputTokens, good.MaxImages = 1600, 20
	if err := ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{good}}); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*QuotaRate){
		"zero threshold":          func(r *QuotaRate) { r.LongContext.ThresholdTokens = 0 },
		"tier without output":     func(r *QuotaRate) { r.LongContext.OutputUSDPerMillion = "" },
		"bad tier cache price":    func(r *QuotaRate) { r.LongContext.CacheReadUSDPerMillion = "x" },
		"bad hour price":          func(r *QuotaRate) { r.CacheWrite1hUSDPerMillion = "-1" },
		"image cap without limit": func(r *QuotaRate) { r.ImageInputTokens = 0 },
		"huge image ceiling":      func(r *QuotaRate) { r.ImageInputTokens = 1_000_001 },
		"tier on a unit rate": func(r *QuotaRate) {
			*r = QuotaRate{ProviderID: "openai", Model: "dall-e-3", Connection: strings.Repeat("a", 64), Unit: "image", Variant: "1024x1024_standard", UnitUSD: "0.04", LongContext: &QuotaLongContext{ThresholdTokens: 1, InputUSDPerMillion: "1", OutputUSDPerMillion: "1"}, Revision: "rev_1"}
		},
	} {
		bad := tieredRate()
		bad.ImageInputTokens, bad.MaxImages = 1600, 20
		edit(&bad)
		if err := ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{bad}}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for images, want := range map[int64]int64{0: 0, 1: 1600, 20: 32_000} {
		if got, ok := QuotaImageInput(good, images); !ok || got != want {
			t.Errorf("%d images: %d %v", images, got, ok)
		}
	}
	for _, images := range []int64{-1, 21} {
		if _, ok := QuotaImageInput(good, images); ok {
			t.Errorf("%d images accepted", images)
		}
	}
	if _, ok := QuotaImageInput(cacheRate(), 1); ok {
		t.Fatal("an image accepted without an approved ceiling")
	}
	// The tier is copied, not shared, by a captured rate.
	clone := CloneQuotaRates([]QuotaRate{good})[0]
	clone.LongContext.InputUSDPerMillion = "999"
	if good.LongContext.InputUSDPerMillion != "6" {
		t.Fatal("captured rate shares the tier")
	}
	var decoded QuotaRate
	if err := json.Unmarshal([]byte(`{"provider_id":"p","model":"m","connection":"c","input_usd_per_million":"1","output_usd_per_million":"1","long_context":{"threshold_tokens":5,"input_usd_per_million":"2","output_usd_per_million":"2","surprise":1},"revision":"r"}`), &decoded); err == nil {
		t.Fatal("unknown tier field accepted")
	}
}

// QuotaReserveCost is QuotaReserveTierCost with no service tier named.
func QuotaReserveCost(rate QuotaRate, input, output int64) (int64, error) {
	return QuotaReserveTierCost(rate, "", input, output)
}
