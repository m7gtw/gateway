package store

import (
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"time"
)

type quotaAppliedBudgetDecision struct {
	EffectiveBudgetUSD string     `json:"effective_budget_usd"`
	ObservedAt         *time.Time `json:"observed_at"`
	Enabled            *bool      `json:"enabled"`
	Applied            *bool      `json:"applied"`
	QuotaVersion       *int64     `json:"quota_version"`
	BaseFingerprint    string     `json:"base_fingerprint"`
}
type quotaCapturedPolicy struct {
	config.QuotaPolicy
	TemporaryBudgetDecision *quotaAppliedBudgetDecision `json:"temporary_budget_decision,omitempty"`
}

var errQuotaTemporaryCapture = errors.New("temporary budget decision capture is invalid")

func captureQuotaPolicies(policies []config.QuotaPolicy, now time.Time, enabled bool, version int64, fingerprint string) ([]quotaCapturedPolicy, error) {
	out := make([]quotaCapturedPolicy, 0, len(policies))
	for _, p := range config.CloneQuotaPolicies(policies) {
		record := quotaCapturedPolicy{QuotaPolicy: p}
		if p.TemporaryBudgetIncrease != nil {
			effective, applied, err := config.QuotaEffectiveBudget(p, now, enabled)
			if err != nil {
				return nil, err
			}
			observed := now.UTC()
			flag := enabled
			used := applied
			v := version
			record.TemporaryBudgetDecision = &quotaAppliedBudgetDecision{EffectiveBudgetUSD: config.QuotaUSD(effective), ObservedAt: &observed, Enabled: &flag, Applied: &used, QuotaVersion: &v, BaseFingerprint: fingerprint}
		}
		out = append(out, record)
	}
	return out, nil
}
func decodeQuotaCapturedPolicies(raw []byte) ([]quotaCapturedPolicy, error) {
	var out []quotaCapturedPolicy
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errQuotaTemporaryCapture
	}
	for _, p := range out {
		if _, err := capturedQuotaBudget(p); err != nil {
			return nil, err
		}
	}
	return out, nil
}
func capturedQuotaBudget(p quotaCapturedPolicy) (int64, error) {
	if p.TemporaryBudgetIncrease == nil {
		if p.TemporaryBudgetDecision != nil {
			return 0, errQuotaTemporaryCapture
		}
		if p.BudgetUSD == "" {
			return 0, nil
		}
		return config.QuotaDecimalUnits(p.BudgetUSD)
	}
	d := p.TemporaryBudgetDecision
	if d == nil || d.ObservedAt == nil || d.ObservedAt.IsZero() || d.Enabled == nil || d.Applied == nil || d.QuotaVersion == nil || *d.QuotaVersion < 0 || !quotaConnectionPattern(d.BaseFingerprint) {
		return 0, errQuotaTemporaryCapture
	}
	effective, applied, err := config.QuotaEffectiveBudget(p.QuotaPolicy, *d.ObservedAt, *d.Enabled)
	if err != nil || applied != *d.Applied || config.QuotaUSD(effective) != d.EffectiveBudgetUSD {
		return 0, errQuotaTemporaryCapture
	}
	return effective, nil
}
func quotaConnectionPattern(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func quotaTemporaryDenial(p quotaCapturedPolicy) *quotarepo.QuotaTemporaryDenial {
	d := p.TemporaryBudgetDecision
	if d == nil {
		return nil
	}
	return &quotarepo.QuotaTemporaryDenial{ObservedAt: *d.ObservedAt, EffectiveBudgetUSD: d.EffectiveBudgetUSD, Applied: *d.Applied, Enabled: *d.Enabled, QuotaVersion: *d.QuotaVersion, BaseFingerprint: d.BaseFingerprint}
}
