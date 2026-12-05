package config

import "testing"

// Provisioned throughput is a tier an operator may approve; an
// answer served in it without an approved price settles at the standard
// price instead of being held. Media tokens never settle a budget.
func TestProvisionedTierAndMediaInBudgets(t *testing.T) {
	rate := QuotaRate{InputUSDPerMillion: "1", OutputUSDPerMillion: "2"}
	standard, err := QuotaTokenCost(rate, QuotaTokens{Input: 10, Output: 2})
	if err != nil {
		t.Fatal(err)
	}
	if cost, err := QuotaTokenCost(rate, QuotaTokens{Input: 10, Output: 2, ServiceTier: ProvisionedServiceTier}); err != nil || cost != standard {
		t.Fatalf("provisioned without a price: %d %v", cost, err)
	}
	rate.ServiceTiers = map[string]QuotaTierRate{"provisioned": {InputUSDPerMillion: "0", OutputUSDPerMillion: "0"}}
	if err := validateQuotaTiers(rate); err != nil {
		t.Fatalf("provisioned tier refused: %v", err)
	}
	if cost, err := QuotaTokenCost(rate, QuotaTokens{Input: 10, Output: 2, ServiceTier: ProvisionedServiceTier}); err != nil || cost != 0 {
		t.Fatalf("approved provisioned: %d %v", cost, err)
	}
	if _, err := QuotaTokenCost(rate, QuotaTokens{Input: 10, Output: 2, ServiceTier: "flex"}); err == nil {
		t.Fatal("an unapproved tier settled")
	}
	if _, err := QuotaTokenCost(rate, QuotaTokens{Input: 10, Output: 2, Media: QuotaMediaTokens{InputAudio: 1}}); err == nil {
		t.Fatal("media tokens settled a budget")
	}
	if err := validateManualTiers(map[string]ManualTierPrice{"provisioned": {InputPerMillion: "0", OutputPerMillion: "0"}}); err != nil {
		t.Fatalf("manual provisioned tier: %v", err)
	}
	if err := validateManualTiers(map[string]ManualTierPrice{"scale": {InputPerMillion: "1", OutputPerMillion: "1"}}); err == nil {
		t.Fatal("an unknown tier accepted")
	}
	for _, bad := range []QuotaTokens{
		{Input: 10, Output: 2, Media: QuotaMediaTokens{InputAudio: 11}},
		{Input: 10, Output: 2, CacheRead: 5, Media: QuotaMediaTokens{InputImage: 6}},
		{Input: 10, Output: 2, Media: QuotaMediaTokens{OutputAudio: 3}},
	} {
		if bad.Valid() {
			t.Errorf("%+v valid", bad)
		}
	}
}
