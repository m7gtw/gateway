package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNativeBillingReviewRejectsAmbiguousStandaloneExports(t *testing.T) {
	page := `{"object":"page","has_more":false,"next_page":null,"data":[{"object":"bucket","start_time":1790812800,"end_time":1790899200,"results":[{"object":"organization.costs.result","amount":{"value":0.000000123456,"currency":"usd"}}]}]}`
	if _, err := NormalizeNativeQuotaBilling(nativeBillingFixture("openai_costs", page)); err != nil {
		t.Fatalf("inverse valid precision: %v", err)
	}
	for name, raw := range map[string]string{
		"duplicate_cost": strings.Replace(page, `"value":0.000000123456`, `"value":0.1,"value":0.000000123456`, 1),
		"case_alias":     strings.Replace(page, `"value":0.000000123456`, `"value":0.1,"VALUE":0.000000123456`, 1),
		"invalid_utf8":   strings.Replace(page, `"usd"`, "\"us"+string([]byte{0xff})+"\"", 1),
		"deep_unknown":   strings.Replace(page, `"object":"page"`, `"unknown":`+strings.Repeat(`[`, 13)+`0`+strings.Repeat(`]`, 13)+`,"object":"page"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizeNativeQuotaBilling(nativeBillingFixture("openai_costs", raw)); err == nil {
				t.Fatal("ambiguous native cost accepted outside HTTP gate")
			}
		})
	}
	google := `[{"billing_account_id":"account_test","cost":"0.01","currency":"USD","cost_type":"regular","usage_start_time":"2026-10-01T00:00:00Z","usage_end_time":"2026-10-02T00:00:00Z","invoice":{"month":"202610"}}]`
	for _, month := range []string{"xxxxxx", "196912", "202600", "202613", "000001"} {
		in := nativeBillingFixture("google_billing_export", strings.Replace(google, "202610", month, 1))
		if _, err := NormalizeNativeQuotaBilling(in); err == nil {
			t.Errorf("invalid invoice month %s accepted", month)
		}
	}
	valid := nativeBillingFixture("google_billing_export", google)
	if _, err := NormalizeNativeQuotaBilling(valid); err != nil {
		t.Fatal("valid invoice month", err)
	}
	valid.Pages = append(valid.Pages, json.RawMessage(google))
	if _, err := NormalizeNativeQuotaBilling(valid); err == nil {
		t.Fatal("duplicate Google source rows accepted")
	}
}
