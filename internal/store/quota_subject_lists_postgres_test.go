package store

import (
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"testing"
)

// A policy over a subject list gives each listed subject its own counter,
// and a membership counts one user within one team only.
func TestQuotaSubjectListsAndMembershipsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if e := s.EnsureDeclaredTeams(ctx, []config.Key{{Team: "team_a"}, {Team: "team_b"}}); e != nil {
		t.Fatal(e)
	}
	person, e := s.CreateConsoleUser(ctx, "List user", "user", []string{"team_a", "team_b"}, quotaCapDigest("synthetic-list-person"), "bootstrap_admin", "l-person")
	if e != nil {
		t.Fatal(e)
	}
	keys := map[string]string{"key_a1": "team_a", "key_a2": "team_a", "key_b1": "team_b", "key_other": "team_a"}
	for id, team := range keys {
		if e = s.CreateManagedKey(ctx, ManagedKey{ID: id, Alias: id, Kind: "virtual", Principal: "list", Team: team, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}, quotaCapDigest("synthetic-"+id), "l-"+id, 0); e != nil {
			t.Fatal(e)
		}
	}
	for _, id := range []string{"key_a1", "key_a2", "key_b1"} {
		if _, e = s.WriteQuotaAttribution(ctx, QuotaAttribution{KeyID: id, UserID: person.ID}, "l-attr-"+id); e != nil {
			t.Fatal(e)
		}
	}
	// Each admission reserves 0.5 USD; each listed subject may spend 1 USD.
	q := hierarchyQuota(
		config.QuotaPolicy{ID: "shared_limits", Subject: config.QuotaSubjectListSubject, Subjects: []config.QuotaSubjectRef{{Subject: "key", ID: "key_a1"}, {Subject: "key", ID: "key_b1"}}, BudgetUSD: "1", BudgetPeriod: "lifetime"},
		config.QuotaPolicy{ID: "member_a", Subject: config.MembershipSubject, SubjectID: config.MembershipCounterID(person.ID, "team_a"), BudgetUSD: "1.5", BudgetPeriod: "lifetime"},
	)
	if e = config.ValidateQuotaConfig(q); e != nil {
		t.Fatal(e)
	}
	reserve := func(key string) error {
		_, err := s.ReserveQuota(ctx, q, hierarchyAdmission(key, keys[key]))
		return err
	}
	// key_a1 and key_b1 each have their own 1 USD: two admissions each.
	for _, key := range []string{"key_a1", "key_a1", "key_b1", "key_b1"} {
		if err := reserve(key); err != nil {
			t.Fatalf("%s within its own counter: %v", key, err)
		}
	}
	var exceeded *QuotaExceeded
	if err := reserve("key_b1"); !errors.As(err, &exceeded) || exceeded.PolicyID != "shared_limits" {
		t.Fatalf("key_b1 over its own counter: %v", err)
	}
	if got := hierarchyCounter(t, s, "key", "key_a1", "lifetime"); got != 1_000_000_000_000 {
		t.Fatalf("key_a1 counter %d", got)
	}
	if got := hierarchyCounter(t, s, "key", "key_b1", "lifetime"); got != 1_000_000_000_000 {
		t.Fatalf("key_b1 counter %d", got)
	}
	// The membership counted the user's two team_a admissions (key_a1), not
	// team_b's; a third team_a request through another of its keys passes
	// it (1.5 USD) only once.
	if got := hierarchyCounter(t, s, config.MembershipSubject, config.MembershipCounterID(person.ID, "team_a"), "lifetime"); got != 1_000_000_000_000 {
		t.Fatalf("membership counter %d", got)
	}
	if err := reserve("key_a2"); err != nil {
		t.Fatalf("membership within its ceiling: %v", err)
	}
	if err := reserve("key_a2"); !errors.As(err, &exceeded) || exceeded.PolicyID != "member_a" {
		t.Fatalf("membership over its ceiling: %v", err)
	}
	// A key of the team without the user's attribution is no membership's.
	if err := reserve("key_other"); err != nil {
		t.Fatalf("unattributed key: %v", err)
	}
	if got := hierarchyCounter(t, s, config.MembershipSubject, config.MembershipCounterID(person.ID, "team_b"), "lifetime"); got != 0 {
		t.Fatalf("another team's membership counted %d", got)
	}
	// Status lists one row per listed subject.
	status, e := s.QuotaStatusV5(ctx, q, true, true, true, true, true, false, false)
	if e != nil {
		t.Fatal(e)
	}
	rows, members := 0, 0
	for _, item := range status.Items {
		if item.ID == "shared_limits" {
			rows++
		}
		if item.Subject == config.MembershipSubject {
			members++
		}
	}
	if rows != 2 || members != 1 {
		t.Fatalf("status rows for the list: %d", rows)
	}
	exists, e := s.QuotaSubjectExists(ctx, config.MembershipSubject, config.MembershipCounterID(person.ID, "team_b"))
	if e != nil || !exists {
		t.Fatal("membership exists", exists, e)
	}
	if exists, _ = s.QuotaSubjectExists(ctx, config.MembershipSubject, config.MembershipCounterID(person.ID, "team_missing")); exists {
		t.Fatal("membership of a missing team exists")
	}
}

func TestQuotaSubjectListValidation(t *testing.T) {
	ok := config.QuotaPolicy{ID: "list", Subject: config.QuotaSubjectListSubject, Subjects: []config.QuotaSubjectRef{{Subject: "key", ID: "key_a"}, {Subject: "membership", ID: "user_a/team_a"}}, TPM: 10}
	if err := config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{ok}}); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]config.QuotaPolicy{
		"empty":      {ID: "list", Subject: config.QuotaSubjectListSubject, TPM: 10},
		"duplicate":  {ID: "list", Subject: config.QuotaSubjectListSubject, Subjects: []config.QuotaSubjectRef{{Subject: "key", ID: "key_a"}, {Subject: "key", ID: "key_a"}}, TPM: 10},
		"model":      {ID: "list", Subject: config.QuotaSubjectListSubject, Subjects: []config.QuotaSubjectRef{{Subject: "model", ID: "public"}}, TPM: 10},
		"subject id": {ID: "list", Subject: config.QuotaSubjectListSubject, SubjectID: "key_a", Subjects: []config.QuotaSubjectRef{{Subject: "key", ID: "key_a"}}, TPM: 10},
		"child":      {ID: "list", Subject: config.QuotaSubjectListSubject, Subjects: []config.QuotaSubjectRef{{Subject: "team", ID: "team_a"}}, Child: &config.QuotaChildTemplate{Selector: "key", TPM: 1}},
		"stray list": {ID: "one", Subject: "key", SubjectID: "key_a", Subjects: []config.QuotaSubjectRef{{Subject: "key", ID: "key_b"}}, TPM: 10},
		"membership": {ID: "m", Subject: config.MembershipSubject, SubjectID: "user_a", TPM: 10},
		"bad member": {ID: "list", Subject: config.QuotaSubjectListSubject, Subjects: []config.QuotaSubjectRef{{Subject: "membership", ID: "user_a/team_a/x"}}, TPM: 10},
	} {
		if err := config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{p}}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
