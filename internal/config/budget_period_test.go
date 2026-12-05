package config

import "testing"

// A budget period is one of six exact names. A duration-looking
// string ("12months", "1month", "30d") is refused where it is written, so it
// can never be read as a shorter window and reset a long budget every night.
func TestBudgetPeriodsAreExactNamesNeverDurations(t *testing.T) {
	durations := []string{"12months", "1month", "1months", "1mo", "12mo", "1y", "1year", "365d", "30d", "1d", "24h", "1w", "monthly", "months", "yearly", "annual", " month", "month ", "Month", "MONTH"}
	for _, period := range durations {
		if ValidQuotaBudgetPeriod(period) {
			t.Fatalf("budget period %q accepted", period)
		}
		policy := QuotaPolicy{ID: "limit", Subject: "key", SubjectID: "key_id", BudgetUSD: "1", BudgetPeriod: period}
		if err := ValidateQuotaConfig(QuotaConfig{Policies: []QuotaPolicy{policy}}); err == nil {
			t.Fatalf("policy with budget period %q accepted", period)
		}
		// The per-child template of a parent policy follows the same rule.
		parent := QuotaPolicy{ID: "team", Subject: "team", SubjectID: "team_id", BudgetUSD: "10", BudgetPeriod: "year", Child: &QuotaChildTemplate{BudgetUSD: "1", BudgetPeriod: period}}
		if err := ValidateQuotaConfig(QuotaConfig{Policies: []QuotaPolicy{parent}}); err == nil {
			t.Fatalf("child template with budget period %q accepted", period)
		}
	}
	// The long periods the strings stand for exist under their own names.
	for _, period := range []string{"month", "quarter", "year", "lifetime"} {
		policy := QuotaPolicy{ID: "limit", Subject: "key", SubjectID: "key_id", BudgetUSD: "1", BudgetPeriod: period}
		if err := ValidateQuotaConfig(QuotaConfig{Policies: []QuotaPolicy{policy}}); err != nil {
			t.Fatalf("budget period %q: %v", period, err)
		}
	}
}
