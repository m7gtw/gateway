package config

import (
	"strings"
	"testing"
)

// The clients list of a quota policy.
func TestQuotaClientsValidation(t *testing.T) {
	policy := func(edit func(*QuotaPolicy)) QuotaConfig {
		p := QuotaPolicy{ID: "eng-claude", Subject: "team", SubjectID: "engineering", BudgetUSD: "120", BudgetPeriod: "month", Clients: []string{"claude-code"}}
		edit(&p)
		return QuotaConfig{Policies: []QuotaPolicy{p}}
	}
	for name, edit := range map[string]func(*QuotaPolicy){
		"one client":         func(*QuotaPolicy) {},
		"several clients":    func(p *QuotaPolicy) { p.Clients = []string{"claude-code", "codex", "copilot"} },
		"user agent product": func(p *QuotaPolicy) { p.Clients = []string{"user-agent:githubcopilotchat"} },
		"a member":           func(p *QuotaPolicy) { p.Subject, p.SubjectID = "user", "usr_alex" },
		"a membership":       func(p *QuotaPolicy) { p.Subject, p.SubjectID = MembershipSubject, "usr_alex/engineering" },
		"a key with tpm":     func(p *QuotaPolicy) { p.Subject, p.SubjectID, p.TPM = "key", "key_ci", 1000 },
		"a subject list": func(p *QuotaPolicy) {
			p.Subject, p.SubjectID, p.Subjects = QuotaSubjectListSubject, "", []QuotaSubjectRef{{Subject: "team", ID: "engineering"}, {Subject: "team", ID: "design"}}
		},
		"alerts": func(p *QuotaPolicy) { p.AlertThresholds = []int{50, 90} },
	} {
		if err := ValidateQuotaConfig(policy(edit)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	many := make([]string, QuotaMaxPolicyClients+1)
	for i := range many {
		many[i] = "tool-" + string(rune('a'+i))
	}
	for name, edit := range map[string]func(*QuotaPolicy){
		"a duplicate":         func(p *QuotaPolicy) { p.Clients = []string{"codex", "codex"} },
		"an upper-case name":  func(p *QuotaPolicy) { p.Clients = []string{"Claude-Code"} },
		"an empty name":       func(p *QuotaPolicy) { p.Clients = []string{""} },
		"an empty product":    func(p *QuotaPolicy) { p.Clients = []string{"user-agent:"} },
		"a name with a slash": func(p *QuotaPolicy) { p.Clients = []string{"a/b"} },
		"a name over 64":      func(p *QuotaPolicy) { p.Clients = []string{strings.Repeat("a", 65)} },
		"too many":            func(p *QuotaPolicy) { p.Clients = many },
		"a model subject":     func(p *QuotaPolicy) { p.Subject, p.SubjectID = "model", "public" },
		"an end user subject": func(p *QuotaPolicy) { p.Subject = "end_user" },
		"a global subject":    func(p *QuotaPolicy) { p.Subject, p.SubjectID = "global", "gateway" },
		"a child template":    func(p *QuotaPolicy) { p.Child = &QuotaChildTemplate{Selector: "key", TPM: 10} },
		"budget fallbacks":    func(p *QuotaPolicy) { p.BudgetFallbacks = []QuotaBudgetFallback{{AtPercent: 80, Model: "cheap"}} },
		"a temporary increase": func(p *QuotaPolicy) {
			p.TemporaryBudgetIncrease = &QuotaTemporaryBudgetIncrease{AmountUSD: "1", ExpiresAt: "2099-01-01T00:00:00Z"}
		},
		"a client and no limit": func(p *QuotaPolicy) { p.BudgetUSD, p.BudgetPeriod = "", "" },
	} {
		if err := ValidateQuotaConfig(policy(edit)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The flag and what it requires.
func TestAIToolBudgetsFlagRequirements(t *testing.T) {
	q := []QuotaPolicy{{ID: "eng-claude", Subject: "team", SubjectID: "engineering", TPM: 100, Clients: []string{"claude-code"}}}
	if err := validateQuotaSubjectFeatures(q, map[string]bool{}); err == nil || !strings.Contains(err.Error(), AIToolBudgetsFlag) {
		t.Fatal("clients without the flag", err)
	}
	if err := validateQuotaSubjectFeatures(q, map[string]bool{AIToolBudgetsFlag: true}); err != nil {
		t.Fatal(err)
	}
	if got := FeatureEdition(AIToolBudgetsFlag); got != "community" {
		t.Fatal("edition", got)
	}
}

// The counter of a client is its own, and a clone shares nothing.
func TestQuotaClientCounterAndClone(t *testing.T) {
	team := QuotaPolicy{ID: "a", Subject: "team", SubjectID: "engineering", Clients: []string{"claude-code", "codex"}}
	member := QuotaPolicy{ID: "b", Subject: MembershipSubject, SubjectID: "usr_alex/engineering", Clients: []string{"copilot"}}
	if got := QuotaClientCounterID(team, "claude-code"); got != "team:engineering/claude-code" {
		t.Fatal(got)
	}
	if got := QuotaClientCounterID(member, "copilot"); got != "membership:usr_alex/engineering/copilot" {
		t.Fatal(got)
	}
	if QuotaClientCounterID(team, "codex") == QuotaClientCounterID(team, "claude-code") {
		t.Fatal("two clients share a counter")
	}
	if !QuotaPolicyHasClient(team, "codex") || QuotaPolicyHasClient(team, "copilot") || QuotaPolicyHasClient(team, "") {
		t.Fatal("client membership")
	}
	if QuotaClientName("githubcopilotchat", true) != "user-agent:githubcopilotchat" || QuotaClientName("codex", false) != "codex" || QuotaClientName("", true) != "" {
		t.Fatal("client name")
	}
	clone := CloneQuotaPolicies([]QuotaPolicy{team})
	clone[0].Clients[0] = "changed"
	if team.Clients[0] != "claude-code" {
		t.Fatal("clone shares the clients list")
	}
	rows := ExpandQuotaClients([]QuotaPolicy{team, member, {ID: "c", Subject: "team", SubjectID: "engineering"}})
	if len(rows) != 4 || rows[0].Clients[0] != "claude-code" || rows[1].Clients[0] != "codex" || len(rows[3].Clients) != 0 {
		t.Fatalf("%+v", rows)
	}
	// A policy without clients keeps its fingerprint: the field is omitted.
	if a, b := QuotaBaseFingerprint(QuotaConfig{Policies: []QuotaPolicy{{ID: "c", Subject: "team", SubjectID: "x", TPM: 1}}}), QuotaBaseFingerprint(QuotaConfig{Policies: []QuotaPolicy{{ID: "c", Subject: "team", SubjectID: "x", TPM: 1, Clients: []string{}}}}); a != b {
		t.Fatal("an empty clients list changed the fingerprint")
	}
}
