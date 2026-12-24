package config

import (
	"strings"
	"testing"
)

func TestQuotaGovernanceCanonicalSubjectsSoftThresholdsAndClone(t *testing.T) {
	for _, subject := range []string{"key", "team", "model", "user", "project", "organization"} {
		id := "exact_identity"
		if subject == "project" {
			id = "my_team/exact_identity"
		}
		q := QuotaConfig{Policies: []QuotaPolicy{{ID: "test_limit", Subject: subject, SubjectID: id, BudgetUSD: "0.001", BudgetPeriod: "day", SoftBudget: true, AlertThresholds: []int{80, 100}}}}
		if e := ValidateQuotaConfig(q); e != nil {
			t.Fatalf("%s: %v", subject, e)
		}
		clone := CloneQuotaConfig(q)
		clone.Policies[0].AlertThresholds[0] = 1
		if q.Policies[0].AlertThresholds[0] != 80 {
			t.Fatal("threshold clone aliases base")
		}
	}
	for _, p := range []QuotaPolicy{{ID: "test_limit", Subject: "email", SubjectID: "someone", TPM: 1}, {ID: "test_limit", Subject: "model", SubjectID: strings.Repeat("a", 129), TPM: 1}, {ID: "test_limit", Subject: "team", SubjectID: "team_one", TPM: 1, SoftBudget: true}, {ID: "test_limit", Subject: "team", SubjectID: "team_one", BudgetUSD: "1", BudgetPeriod: "day", AlertThresholds: []int{80, 80}}, {ID: "test_limit", Subject: "team", SubjectID: "team_one", BudgetUSD: "1", BudgetPeriod: "day", AlertThresholds: []int{101}}, {ID: "test_limit", Subject: "team", SubjectID: "team_one", BudgetUSD: "1", BudgetPeriod: "day", AlertThresholds: []int{1, 2, 3, 4, 5, 6}}} {
		if e := ValidateQuotaConfig(QuotaConfig{Policies: []QuotaPolicy{p}}); e == nil {
			t.Fatalf("invalid policy accepted: %+v", p)
		}
	}
}
