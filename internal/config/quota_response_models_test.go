package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func approvedResponseRate() QuotaRate {
	return QuotaRate{ProviderID: "openai", Model: "gpt-4o-mini", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "0.15", OutputUSDPerMillion: "0.6", Revision: "approved_alias"}
}
func TestQuotaResponseModelsExplicitLiteralAndDeepClone(t *testing.T) {
	rate := approvedResponseRate()
	rate.ResponseModels = []string{"gpt-4o-mini-2024-07-18"}
	base := QuotaConfig{Rates: []QuotaRate{rate}}
	if err := ValidateQuotaConfig(base); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{rate.Model, rate.ResponseModels[0]} {
		if !QuotaResponseModelAllowed(rate.Model, model, &rate) {
			t.Fatal("approved response denied", model)
		}
	}
	if QuotaResponseModelAllowed(rate.Model, "gpt-4o-mini-other", &rate) || QuotaResponseModelAllowed(rate.Model, rate.ResponseModels[0], nil) || QuotaResponseModelAllowed("different-request", rate.ResponseModels[0], &rate) {
		t.Fatal("implicit alias authority")
	}
	clone := CloneQuotaConfig(base)
	clone.Rates[0].ResponseModels[0] = "mutated"
	if base.Rates[0].ResponseModels[0] != "gpt-4o-mini-2024-07-18" {
		t.Fatal("approval slice aliasing")
	}
	for _, models := range [][]string{{""}, {"x", "x"}, {"*"}, {"gpt-*"}, {"has space"}, {"\nmodel"}, {strings.Repeat("x", 257)}, {"a", "b", "c", "d", "e", "f", "g", "h", "i"}} {
		bad := CloneQuotaConfig(base)
		bad.Rates[0].ResponseModels = models
		if err := ValidateQuotaConfig(bad); err == nil {
			t.Fatal("invalid list accepted", models)
		}
	}
	rate.ResponseModels = []string{}
	if err := ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{rate}}); err != nil {
		t.Fatal("empty approval must retain exact default", err)
	}
	rate.Unit, rate.Variant, rate.UnitUSD = "image", "fixed", "1"
	rate.InputUSDPerMillion, rate.OutputUSDPerMillion = "0", "0"
	rate.ResponseModels = []string{"extra"}
	if err := ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{rate}}); err == nil {
		t.Fatal("text alias approval attached to physical rate")
	}
}
func TestQuotaResponseModelsLegacyFingerprintAndStrictJSON(t *testing.T) {
	rate := approvedResponseRate()
	q := QuotaConfig{Rates: []QuotaRate{rate}}
	legacy := `{"policies":[],"rates":[{"provider_id":"openai","model":"gpt-4o-mini","connection":"` + strings.Repeat("a", 64) + `","input_usd_per_million":"0.15","output_usd_per_million":"0.6","revision":"approved_alias"}]}`
	sum := sha256.Sum256([]byte(legacy))
	if QuotaBaseFingerprint(q) != hex.EncodeToString(sum[:]) {
		t.Fatal("legacy fingerprint changed")
	}
	q.Rates[0].ResponseModels = []string{}
	if QuotaBaseFingerprint(q) != hex.EncodeToString(sum[:]) {
		t.Fatal("empty list changed default fingerprint")
	}
	raw, _ := json.Marshal(rate)
	bad := strings.TrimSuffix(string(raw), "}") + `,"response_models":null}`
	if err := json.Unmarshal([]byte(bad), &rate); err == nil {
		t.Fatal("null approval accepted")
	}
	bad = strings.TrimSuffix(string(raw), "}") + `,"unrecognized":true}`
	if err := json.Unmarshal([]byte(bad), &rate); err == nil {
		t.Fatal("custom decoder weakened unknown fields")
	}
}
