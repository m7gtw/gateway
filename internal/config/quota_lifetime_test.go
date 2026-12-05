package config

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestQuotaLifetimeMetadataAndFlag(t *testing.T) {
	q := QuotaConfig{Policies: []QuotaPolicy{{ID: "lifetime", Subject: "key", SubjectID: "key_id", BudgetUSD: "1", BudgetPeriod: "lifetime"}}}
	if ValidateQuotaConfig(q) != nil || ExtendedQuotaBudgetPeriod("lifetime") || !LifetimeQuotaBudgetPeriod("lifetime") || len(QuotaBudgetPeriods()) != 5 || len(MoneyQuotaBudgetPeriods()) != 6 {
		t.Fatal("lifetime confused with calendar")
	}
	previous, next := ParameterDefinitionsV15(), ParameterDefinitionsV16()
	a, _ := json.Marshal(previous.Parameters)
	b, _ := json.Marshal(next.Parameters[:len(previous.Parameters)])
	if next.Version != 16 || !bytes.Equal(a, b) || len(next.Parameters) != len(previous.Parameters)+1 {
		t.Fatal("V15 metadata changed")
	}
	if !KnownFeature("lifetime_budget_limits") || !RuntimeMutableFeature("lifetime_budget_limits") || TenantPlanFeature("lifetime_budget_limits") {
		t.Fatal("lifetime flag is not runtime operator control")
	}
	meta := QuotaLifetimeMetadata()
	if meta.Reset != "never" || meta.Default != nil || meta.Period != "lifetime" {
		t.Fatal("invented lifetime default/reset")
	}
}
