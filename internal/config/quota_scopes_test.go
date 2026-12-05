package config

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestQuotaScopeTypedMoneyOnlyMetadataAndReferences(t *testing.T) {
	for _, p := range []QuotaPolicy{{ID: "global", Subject: "global", SubjectID: "gateway", BudgetUSD: "1", BudgetPeriod: "lifetime"}, {ID: "provider", Subject: "provider", SubjectID: "provider", BudgetUSD: "1", BudgetPeriod: "month"}} {
		if ValidateQuotaConfig(QuotaConfig{Policies: []QuotaPolicy{p}}) != nil {
			t.Fatal("valid monetary scope rejected")
		}
	}
	for _, p := range []QuotaPolicy{{ID: "global", Subject: "global", SubjectID: "wrong", BudgetUSD: "1", BudgetPeriod: "day"}, {ID: "global", Subject: "global", SubjectID: "gateway", TPM: 1}, {ID: "provider", Subject: "provider", SubjectID: "provider", BudgetUSD: "1", BudgetPeriod: "day", TPD: 1}} {
		if ValidateQuotaConfig(QuotaConfig{Policies: []QuotaPolicy{p}}) == nil {
			t.Fatal("scope grants token/ambiguous identity")
		}
	}
	q := QuotaConfig{Policies: []QuotaPolicy{{ID: "provider", Subject: "provider", SubjectID: "provider", BudgetUSD: "1", BudgetPeriod: "day", Disabled: true}}}
	if ValidateQuotaProviderReferences(q, nil) == nil || ValidateQuotaProviderReferences(q, []Provider{{ID: "provider"}}) != nil {
		t.Fatal("disabled declared provider reference was not validated")
	}
	previous, next := ParameterDefinitionsV17(), ParameterDefinitionsV18()
	a, _ := json.Marshal(previous.Parameters)
	b, _ := json.Marshal(next.Parameters[:len(previous.Parameters)])
	if next.Version != 18 || len(next.Parameters) != 106 || !bytes.Equal(a, b) {
		t.Fatal("old metadata changed")
	}
	for _, flag := range []string{"global_budget_limits", "provider_budget_limits"} {
		if !RuntimeMutableFeature(flag) || TenantPlanFeature(flag) {
			t.Fatal("financial scope is not runtime operator control")
		}
	}
}
