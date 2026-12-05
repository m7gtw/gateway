package config

import (
	"strings"
	"testing"
	"time"
)

func financeSample() QuotaBillingImport {
	return QuotaBillingImport{ID: "billing_one", Source: "openai_costs", SourceURL: "https://api.openai.com/v1/organization/costs", SourceSHA256: strings.Repeat("a", 64), AccountID: "account-a", PeriodStart: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), PeriodEnd: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), Currency: "USD", Coverage: "partial", Lines: []QuotaBillingLine{{ID: "line-1", ProviderID: "openai", Connection: strings.Repeat("b", 64), UpstreamModel: "exact", Kind: "charge", AmountUSD: "0.1"}}}
}
func TestQuotaFinanceStatementBoundsAndSignedDecimals(t *testing.T) {
	v := financeSample()
	if e := ValidateBillingImport(v); e != nil {
		t.Fatal(e)
	}
	for _, mutate := range []func(*QuotaBillingImport){func(v *QuotaBillingImport) { v.SourceURL = "https://user:secret@example.org/a" }, func(v *QuotaBillingImport) { v.SourceURL += "?token=secret" }, func(v *QuotaBillingImport) { v.Currency = "BRL" }, func(v *QuotaBillingImport) { v.PeriodEnd = v.PeriodStart }, func(v *QuotaBillingImport) { v.Lines[0].AmountUSD = "-1" }, func(v *QuotaBillingImport) { v.Lines[0].AmountUSD = "0.1234567890123" }, func(v *QuotaBillingImport) { v.Lines = append(v.Lines, v.Lines[0]) }, func(v *QuotaBillingImport) { v.Lines[0].InferenceID = "request-client" }, func(v *QuotaBillingImport) { v.Lines[0].Kind = "unknown" }, func(v *QuotaBillingImport) { v.Coverage = "full_invoice" }} {
		bad := financeSample()
		mutate(&bad)
		if ValidateBillingImport(bad) == nil {
			t.Fatalf("accepted invalid statement: %+v", bad)
		}
	}
	v = financeSample()
	v.Lines[0].Kind = "credit"
	v.Lines[0].AmountUSD = "-0.123456"
	if e := ValidateBillingImport(v); e != nil {
		t.Fatal(e)
	}
	tiny, e := BillingUSDUnits("0.00000015")
	if e != nil || tiny != 150000 {
		t.Fatalf("provider amount precision %d %v", tiny, e)
	}
	n, e := BillingUSDUnits("-0.123456")
	if e != nil || SignedQuotaUSD(n) != "-0.123456" {
		t.Fatalf("decimal %d %v", n, e)
	}
	for _, s := range []string{"-0", "-0.000", "1e-3", "NaN", "+1", "01", "1000001"} {
		if _, e := BillingUSDUnits(s); e == nil {
			t.Fatalf("accepted decimal %q", s)
		}
	}
}
