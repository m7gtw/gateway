package config

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func TestQuotaTemporaryExactExpiryBoundsCloneAndMetadata(t *testing.T) {
	now := time.Date(2026, 11, 12, 22, 0, 0, 0, time.UTC)
	p := QuotaPolicy{ID: "temporary", Subject: "key", SubjectID: "key_id", BudgetUSD: "0.000001", BudgetPeriod: "day", TemporaryBudgetIncrease: &QuotaTemporaryBudgetIncrease{AmountUSD: "0.000002", ExpiresAt: "2026-11-13T03:30:00.000000001+05:30"}}
	if ValidateQuotaConfig(QuotaConfig{Policies: []QuotaPolicy{p}}) != nil {
		t.Fatal("valid exact profile rejected")
	}
	limit, active, err := QuotaEffectiveBudget(p, now, true)
	if err != nil || !active || QuotaUSD(limit) != "0.000003" {
		t.Fatal("fractional exact addition failed", err)
	}
	expiry, _ := QuotaTemporaryExpiry(p.TemporaryBudgetIncrease.ExpiresAt)
	for _, state := range []struct {
		at   time.Time
		flag bool
	}{{expiry, true}, {now, false}} {
		limit, active, err = QuotaEffectiveBudget(p, state.at, state.flag)
		if err != nil || active || QuotaUSD(limit) != "0.000001" {
			t.Fatal("boundary/flagoff weakened base", err)
		}
	}
	copy := CloneQuotaConfig(QuotaConfig{Policies: []QuotaPolicy{p}})
	if copy.Policies[0].TemporaryBudgetIncrease.ExpiresAt != "2026-11-12T22:00:00.000000001Z" {
		t.Fatal("UTC not normalized")
	}
	copy.Policies[0].TemporaryBudgetIncrease.AmountUSD = "1"
	if p.TemporaryBudgetIncrease.AmountUSD != "0.000002" {
		t.Fatal("clone aliases source profile")
	}
	for _, value := range []string{"2026-11-12", "2026-11-12T22:00:00", "2026-11-12T22:00:00+24:00", "2026-11-12T22:00:00.1234567890Z", "9999-12-31T23:59:59-23:59", "0001-01-01T00:00:00+23:59"} {
		if _, err = QuotaTemporaryExpiry(value); err == nil {
			t.Fatal("invalid/unrepresentable absolute expiry accepted")
		}
	}
	bad := p
	v := *p.TemporaryBudgetIncrease
	v.AmountUSD = "1000000"
	bad.TemporaryBudgetIncrease = &v
	if ValidateQuotaTemporaryIncrease(bad) == nil {
		t.Fatal("sum escaped existing USD bound")
	}
	old, next := ParameterDefinitionsV16(), ParameterDefinitionsV17()
	a, _ := json.Marshal(old.Parameters)
	b, _ := json.Marshal(next.Parameters[:len(old.Parameters)])
	if next.Version != 17 || !bytes.Equal(a, b) {
		t.Fatal("published metadata changed")
	}
	if TenantPlanFeature("temporary_budget_increases") || !RuntimeMutableFeature("temporary_budget_increases") {
		t.Fatal("temporary switch is not runtime operator control")
	}
}
func TestQuotaTemporaryStrictYAML(t *testing.T) {
	prefix := "quotas:\n  policies:\n    - id: temporary\n      subject: key\n      subject_id: key_id\n      budget_usd: '1'\n      budget_period: day\n      temporary_budget_increase: "
	for _, raw := range []string{`{amount_usd: 1, expires_at: '2026-11-12T22:00:00Z'}`, `{amount_usd: '1', expires_at: null}`, `{amount_usd: '1', expires_at: true}`, `{amount_usd: '1', expires_at: '2026-11-12'}`, `{Amount_USD: '1', expires_at: '2026-11-12T22:00:00Z'}`, `{amount_usd: '1', expires_at: '2026-11-12T22:00:00Z', unknown: 1}`} {
		if _, err := decodeConfig([]byte(prefix+raw+"\n"), true); err == nil {
			t.Fatal("coerced or ambiguous YAML profile admitted")
		}
	}
	got, err := decodeConfig([]byte(prefix+`{amount_usd: '1', expires_at: 2026-11-13T03:30:00+05:30}`+"\n"), true)
	if err != nil || got.Quotas.Policies[0].TemporaryBudgetIncrease.ExpiresAt != "2026-11-12T22:00:00Z" {
		t.Fatal("natural absolute YAML timestamp not normalized", err)
	}
}
