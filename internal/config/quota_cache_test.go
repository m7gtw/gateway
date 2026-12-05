package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func cacheRate() QuotaRate {
	return QuotaRate{ProviderID: "anthropic", Model: "claude-x", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "3", OutputUSDPerMillion: "15", CacheReadUSDPerMillion: "0.3", CacheWriteUSDPerMillion: "3.75", Revision: "rev_1"}
}

func TestQuotaTokenCostPricesEachCacheCategory(t *testing.T) {
	rate := cacheRate()
	// 1,000 input tokens: 600 plain, 300 read from the cache, 100 written to
	// it; 200 output tokens. In 1e-12 USD: 600*3e6 + 300*0.3e6 + 100*3.75e6
	// + 200*15e6.
	got, err := QuotaTokenCost(rate, QuotaTokens{Input: 1000, Output: 200, CacheRead: 300, CacheWrite: 100})
	if want := int64(600*3_000_000 + 300*300_000 + 100*3_750_000 + 200*15_000_000); err != nil || got != want {
		t.Fatalf("cost %d %v, want %d", got, err, want)
	}
	if QuotaUSD(got) != "0.005265" {
		t.Fatalf("USD %s", QuotaUSD(got))
	}
	plain := rate
	plain.CacheReadUSDPerMillion, plain.CacheWriteUSDPerMillion = "", ""
	for name, tokens := range map[string]QuotaTokens{
		"cache read without a price":  {Input: 10, Output: 1, CacheRead: 1},
		"cache write without a price": {Input: 10, Output: 1, CacheWrite: 1},
	} {
		if _, err := QuotaTokenCost(plain, tokens); err == nil {
			t.Errorf("%s: priced as plain input", name)
		}
	}
	if _, err := QuotaTokenCost(rate, QuotaTokens{Input: 10, CacheRead: 6, CacheWrite: 5}); err == nil {
		t.Fatal("cache categories larger than the input")
	}
	if n, err := QuotaTokenCost(plain, QuotaTokens{Input: 10, Output: 1}); err != nil || n != 10*3_000_000+15_000_000 {
		t.Fatalf("plain cost %d %v", n, err)
	}
}

func TestQuotaReserveCostBoundsEveryCategoryMix(t *testing.T) {
	rate := cacheRate()
	reserved, err := QuotaReserveCost(rate, 1000, 200)
	if err != nil {
		t.Fatal(err)
	}
	// Every input token at the cache write price, the highest input price.
	if want := int64(1000*3_750_000 + 200*15_000_000); reserved != want {
		t.Fatalf("reserved %d, want %d", reserved, want)
	}
	for _, mix := range []QuotaTokens{{Input: 1000, Output: 200}, {Input: 1000, Output: 200, CacheWrite: 1000}, {Input: 1000, Output: 200, CacheRead: 500, CacheWrite: 500}} {
		if cost, _ := QuotaTokenCost(rate, mix); cost > reserved {
			t.Fatalf("%+v costs %d above the reservation %d", mix, cost, reserved)
		}
	}
	plain := rate
	plain.CacheReadUSDPerMillion, plain.CacheWriteUSDPerMillion = "", ""
	if n, _ := QuotaReserveCost(plain, 1000, 200); n != 1000*3_000_000+200*15_000_000 {
		t.Fatalf("plain reservation %d", n)
	}
}

func TestQuotaCacheRatesValidateAndKeepFingerprints(t *testing.T) {
	q := QuotaConfig{Rates: []QuotaRate{cacheRate()}}
	if err := ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*QuotaRate){
		"negative":          func(r *QuotaRate) { r.CacheReadUSDPerMillion = "-1" },
		"seven decimals":    func(r *QuotaRate) { r.CacheWriteUSDPerMillion = "0.0000001" },
		"above the ceiling": func(r *QuotaRate) { r.CacheReadUSDPerMillion = "10001" },
		"on a unit rate": func(r *QuotaRate) {
			*r = QuotaRate{ProviderID: "openai", Model: "dall-e-3", Connection: strings.Repeat("a", 64), Unit: "image", Variant: "1024x1024_standard", UnitUSD: "0.04", CacheReadUSDPerMillion: "1", Revision: "rev_1"}
		},
	} {
		bad := cacheRate()
		edit(&bad)
		if err := ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{bad}}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// A rate without cache prices serializes as before, so its fingerprint
	// and captured copies do not change.
	plain := cacheRate()
	plain.CacheReadUSDPerMillion, plain.CacheWriteUSDPerMillion = "", ""
	raw, _ := json.Marshal(plain)
	if strings.Contains(string(raw), "cache") {
		t.Fatalf("empty cache prices serialized: %s", raw)
	}
	var decoded QuotaRate
	if err := json.Unmarshal([]byte(`{"provider_id":"p","model":"m","connection":"c","input_usd_per_million":"1","output_usd_per_million":"1","cache_read_usd_per_million":"0.1","revision":"r"}`), &decoded); err != nil || decoded.CacheReadUSDPerMillion != "0.1" {
		t.Fatalf("strict decoding lost the cache price: %+v %v", decoded, err)
	}
}
