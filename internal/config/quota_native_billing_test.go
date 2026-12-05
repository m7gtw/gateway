package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func nativeBillingFixture(source string, pages ...string) NativeQuotaBillingImport {
	in := NativeQuotaBillingImport{ID: "native_test", Source: source, AccountID: "account_test", ProviderID: "openai", Connection: strings.Repeat("a", 64), PeriodStart: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), PeriodEnd: time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC), Coverage: "partial"}
	for _, p := range pages {
		in.Pages = append(in.Pages, json.RawMessage(p))
	}
	return in
}
func TestNativeBillingExactAmountsAndAggregateTrust(t *testing.T) {
	cases := []struct{ source, page, amount string }{
		{"openai_costs", `{"object":"page","has_more":false,"next_page":null,"data":[{"object":"bucket","start_time":1790812800,"end_time":1790899200,"results":[{"object":"organization.costs.result","amount":{"value":0.00000015,"currency":"usd"}}]}]}`, "0.00000015"},
		{"anthropic_costs", `{"has_more":false,"next_page":null,"data":[{"starting_at":"2026-10-01T00:00:00Z","ending_at":"2026-10-02T00:00:00Z","results":[{"amount":"123.78912","currency":"USD","model":"claude-test"}]}]}`, "1.2378912"},
		{"google_billing_export", `[{"billing_account_id":"account_test","cost":"0.00000015","currency":"USD","cost_type":"regular","usage_start_time":"2026-10-01T00:00:00Z","usage_end_time":"2026-10-02T00:00:00Z","invoice":{"month":"202610"},"credits":[{"amount":"-0.00000001"}]}]`, "0.00000015"},
	}
	for _, c := range cases {
		t.Run(c.source, func(t *testing.T) {
			v, e := NormalizeNativeQuotaBilling(nativeBillingFixture(c.source, c.page))
			if e != nil {
				t.Fatal(e)
			}
			if v.Lines[0].AmountUSD != c.amount || v.Lines[0].InferenceID != "" || v.Lines[0].ProviderRequestID != "" {
				t.Fatalf("wrong normalization %+v", v.Lines[0])
			}
			if c.source == "google_billing_export" && (len(v.Lines) != 2 || v.Lines[1].AmountUSD != "-0.00000001" || v.Lines[1].Kind != "credit") {
				t.Fatal(v.Lines)
			}
			second, e := NormalizeNativeQuotaBilling(nativeBillingFixture(c.source, c.page))
			if e != nil || BillingImportFingerprint(second) != BillingImportFingerprint(v) {
				t.Fatal("import not deterministic")
			}
		})
	}
}
func TestNativeBillingRejectsIncompleteAndAmbiguousCosts(t *testing.T) {
	good := `{"object":"page","has_more":false,"next_page":null,"data":[{"object":"bucket","start_time":1790812800,"end_time":1790899200,"results":[{"object":"organization.costs.result","amount":{"value":0.01,"currency":"usd"}}]}]}`
	for name, p := range map[string]string{
		"missing_amount":  strings.Replace(good, `"amount":{"value":0.01,"currency":"usd"}`, `"amount":null`, 1),
		"currency":        strings.Replace(good, `"usd"`, `"eur"`, 1),
		"partial_page":    strings.Replace(good, `"has_more":false`, `"has_more":true`, 1),
		"absent_has_more": strings.Replace(good, `"has_more":false,`, "", 1),
		"precision":       strings.Replace(good, `0.01`, `0.0000000000001`, 1),
		"duplicate":       strings.Replace(good, `"results":[`, `"results":[{"object":"organization.costs.result","amount":{"value":0.01,"currency":"usd"}},`, 1),
		"wrong_interval":  strings.Replace(good, `1790812800`, `1790726400`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, e := NormalizeNativeQuotaBilling(nativeBillingFixture("openai_costs", p)); e == nil {
				t.Fatal("accepted invalid export")
			}
		})
	}
	for _, s := range []string{"", "1/2", "NaN", "1e100000", "0.0000000000001"} {
		if _, e := nativeBillingAmount(s, 100); e == nil {
			t.Fatalf("accepted amount %q", s)
		}
	}
}
