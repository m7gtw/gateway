package quotarepo

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A clients policy counts only the listed clients, and its alerts
// read only its clients' own counters.
func TestClientsPolicyMatching(t *testing.T) {
	tool := config.QuotaPolicy{ID: "eng-claude", Subject: "team", SubjectID: "engineering", BudgetUSD: "1", BudgetPeriod: "month", Clients: []string{"claude-code", "codex"}}
	whole := config.QuotaPolicy{ID: "eng", Subject: "team", SubjectID: "engineering", BudgetUSD: "5", BudgetPeriod: "month"}
	member := config.QuotaPolicy{ID: "alex-copilot", Subject: "user", SubjectID: "usr_alex", TPM: 10, Clients: []string{"copilot"}}
	alex := QuotaAttribution{UserID: "usr_alex"}
	for _, c := range []struct {
		name   string
		policy config.QuotaPolicy
		a      QuotaAdmission
		who    QuotaAttribution
		want   bool
	}{
		{"the tool's own request", tool, QuotaAdmission{TeamID: "engineering", Client: "claude-code"}, alex, true},
		{"another listed tool", tool, QuotaAdmission{TeamID: "engineering", Client: "codex"}, alex, true},
		{"a tool not listed", tool, QuotaAdmission{TeamID: "engineering", Client: "copilot"}, alex, false},
		{"no recognized client", tool, QuotaAdmission{TeamID: "engineering"}, alex, false},
		{"the tool in another team", tool, QuotaAdmission{TeamID: "design", Client: "claude-code"}, alex, false},
		{"the team policy, any client", whole, QuotaAdmission{TeamID: "engineering", Client: "copilot"}, alex, true},
		{"the team policy, no client", whole, QuotaAdmission{TeamID: "engineering"}, alex, true},
		{"the member's tool", member, QuotaAdmission{TeamID: "engineering", Client: "copilot"}, alex, true},
		{"another member's tool", member, QuotaAdmission{TeamID: "engineering", Client: "copilot"}, QuotaAttribution{UserID: "usr_sam"}, false},
		{"the member's other tool", member, QuotaAdmission{TeamID: "engineering", Client: "claude-code"}, alex, false},
	} {
		if got := Matching(c.policy, c.a, c.who); got != c.want {
			t.Errorf("%s: matching %v, want %v", c.name, got, c.want)
		}
	}
	// The subject alone still matches: the fail-closed check of a disabled
	// flag reads it.
	if !MatchingSubject(tool, QuotaAdmission{TeamID: "engineering"}, alex) || MatchingSubject(tool, QuotaAdmission{TeamID: "design"}, alex) {
		t.Fatal("subject matching")
	}
	disabled := tool
	disabled.Disabled = true
	if Matching(disabled, QuotaAdmission{TeamID: "engineering", Client: "claude-code"}, alex) {
		t.Fatal("a disabled clients policy matched")
	}

	own := Charge{Subject: config.QuotaClientSubject, SubjectID: "team:engineering/claude-code", Dimension: "month"}
	if !AlertApplies(tool, own) {
		t.Fatal("the tool's counter raises no alert")
	}
	for name, c := range map[string]Charge{
		"the team's counter":       {Subject: "team", SubjectID: "engineering", Dimension: "month"},
		"an unlisted tool":         {Subject: config.QuotaClientSubject, SubjectID: "team:engineering/copilot", Dimension: "month"},
		"another team's tool":      {Subject: config.QuotaClientSubject, SubjectID: "team:design/claude-code", Dimension: "month"},
		"another period":           {Subject: config.QuotaClientSubject, SubjectID: "team:engineering/claude-code", Dimension: "day"},
		"another subject, same id": {Subject: config.QuotaClientSubject, SubjectID: "key:engineering/claude-code", Dimension: "month"},
	} {
		if AlertApplies(tool, c) {
			t.Errorf("%s: alert applies", name)
		}
	}
	if AlertApplies(whole, own) || !AlertApplies(whole, Charge{Subject: "team", SubjectID: "engineering", Dimension: "month"}) {
		t.Fatal("the team policy's alerts")
	}
}

func TestProjectQuotaMatchesTheOwningTeam(t *testing.T) {
	policy := config.QuotaPolicy{Subject: "project", SubjectID: "team_a/research"}
	project := QuotaAttribution{ProjectID: "research"}
	if !Matching(policy, QuotaAdmission{TeamID: "team_a", Tenant: "org_a"}, project) {
		t.Fatal("key in the project's team missed its project quota")
	}
	if Matching(policy, QuotaAdmission{TeamID: "team_b", Tenant: "org_b"}, project) {
		t.Fatal("another team's project with the same ID matched the quota")
	}
	if Matching(config.QuotaPolicy{Subject: "organization", SubjectID: "old_account"},
		QuotaAdmission{TeamID: "team_a", Tenant: "org_a"}, QuotaAttribution{OrganizationID: "old_account"}) {
		t.Fatal("historical quota account was accepted as the key's organization")
	}
}
