package store

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"strings"
	"testing"
	"time"
)

func TestQuotaTemporaryCaptureImmutableAndRejectsMissingProof(t *testing.T) {
	now := time.Date(2026, 11, 12, 22, 0, 0, 0, time.UTC)
	q, _ := temporaryTestProfile(now)
	records, err := captureQuotaPolicies(q.Policies, now, true, 7, strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	q.Policies[0].TemporaryBudgetIncrease.AmountUSD = "99"
	raw, _ := json.Marshal(records)
	got, err := decodeQuotaCapturedPolicies(raw)
	if err != nil || got[0].TemporaryBudgetIncrease.AmountUSD != "0.000001" {
		t.Fatal("capture aliases policy", err)
	}
	for _, change := range []func(*quotaCapturedPolicy){func(p *quotaCapturedPolicy) { p.TemporaryBudgetDecision = nil }, func(p *quotaCapturedPolicy) { p.TemporaryBudgetDecision.ObservedAt = nil }, func(p *quotaCapturedPolicy) { p.TemporaryBudgetDecision.Enabled = nil }, func(p *quotaCapturedPolicy) { p.TemporaryBudgetDecision.EffectiveBudgetUSD = "0.000001" }, func(p *quotaCapturedPolicy) { p.TemporaryBudgetDecision.BaseFingerprint = "bad" }} {
		copy, _ := decodeQuotaCapturedPolicies(raw)
		change(&copy[0])
		bad, _ := json.Marshal(copy)
		if _, err = decodeQuotaCapturedPolicies(bad); err == nil {
			t.Fatal("missing or inconsistent captured decision accepted")
		}
	}
	legacy := config.QuotaPolicy{ID: "legacy", Subject: "key", SubjectID: "key_id", BudgetUSD: "1", BudgetPeriod: "day"}
	old, _ := json.Marshal([]config.QuotaPolicy{legacy})
	captured, _ := captureQuotaPolicies([]config.QuotaPolicy{legacy}, now, false, 0, strings.Repeat("a", 64))
	current, _ := json.Marshal(captured)
	if string(old) != string(current) {
		t.Fatal("legacy snapshot bytes changed")
	}
}
