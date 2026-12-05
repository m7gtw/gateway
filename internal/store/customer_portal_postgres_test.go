package store

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func customerAdmission(key, team, org, customerTeam, member string) QuotaAdmission {
	a := hierarchyAdmission(key, team)
	a.HierarchicalQuotasEnabled = false
	a.CustomerOrg, a.CustomerTeam, a.CustomerMember = org, customerTeam, member
	return a
}

func putCustomer(t *testing.T, s *Store, v CustomerRecord) CustomerRecord {
	t.Helper()
	out, err := s.PutCustomerRecord(WithAuditActor(t.Context(), "bootstrap_admin"), v, nil, "req-"+v.ID)
	if err != nil {
		t.Fatal(v.Kind, v.ID, err)
	}
	return out
}

// Organization, team and member ceilings are reserved together under
// concurrency: no level passes its own ceiling and the organization's
// cumulative ceiling holds over every member.
func TestCustomerCeilingsConcurrentPostgres(t *testing.T) {
	s, _ := inventoryTestStore(t)
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-1", Kind: CustomerKindOrg, ID: "org-1", CustomerBudget: CustomerBudget{BudgetUSD: "2", BudgetPeriod: "month"}})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-1", Kind: CustomerKindTeam, ID: "eng"})
	for _, m := range []string{"alice", "bob"} {
		putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-1", Kind: CustomerKindMember, ID: m, CustomerTeam: "eng", CustomerBudget: CustomerBudget{BudgetUSD: "1.5", BudgetPeriod: "month"}})
	}
	q := hierarchyQuota()
	var mu sync.Mutex
	admitted, refusedBy := 0, map[string]int{}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		member := []string{"alice", "bob"}[i%2]
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.ReserveQuota(t.Context(), q, customerAdmission("k_backend", "acme", "org-1", "eng", member))
			mu.Lock()
			defer mu.Unlock()
			var exceeded *QuotaExceeded
			switch {
			case err == nil && r != nil:
				admitted++
			case errors.As(err, &exceeded):
				refusedBy[exceeded.PolicyID]++
			default:
				t.Errorf("unexpected %v %v", r, err)
			}
		}()
	}
	wg.Wait()
	// 0.5 USD each: the organization's 2 USD admits exactly four.
	if admitted != 4 || refusedBy["customer:org"]+refusedBy["customer:member"] != 12 {
		t.Fatal(admitted, refusedBy)
	}
	if got := hierarchyCounter(t, s, config.QuotaCustomerOrgSubject, "acme/org-1", "month"); got != 2_000_000_000_000 {
		t.Fatal("organization counter", got)
	}
	if a, b := hierarchyCounter(t, s, config.QuotaCustomerMemberSubject, "acme/org-1/alice", "month"), hierarchyCounter(t, s, config.QuotaCustomerMemberSubject, "acme/org-1/bob", "month"); a > 1_500_000_000_000 || b > 1_500_000_000_000 || a+b != 2_000_000_000_000 {
		t.Fatal("member counters", a, b)
	}
	if got := hierarchyCounter(t, s, config.QuotaCustomerTeamSubject, "acme/org-1/eng", "month"); got != 2_000_000_000_000 {
		t.Fatal("team counter (no ceiling, still counted)", got)
	}
	detail, err := s.CustomerOrganization(t.Context(), "acme", "org-1")
	if err != nil || detail.Organization.Effective == nil || detail.Organization.Effective.CommittedUSD != "2" || len(detail.Members) != 2 || len(detail.Teams) != 1 {
		t.Fatal(detail, err)
	}
}

// The same customer IDs under another operator team, and another
// organization of the same team, are separate customers.
func TestCustomerIsolationPostgres(t *testing.T) {
	s, _ := inventoryTestStore(t)
	for _, team := range []string{"acme", "beta"} {
		putCustomer(t, s, CustomerRecord{TeamID: team, OrgID: "shared", Kind: CustomerKindOrg, ID: "shared", CustomerBudget: CustomerBudget{BudgetUSD: "0.5", BudgetPeriod: "day"}})
	}
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "other", Kind: CustomerKindOrg, ID: "other", CustomerBudget: CustomerBudget{BudgetUSD: "0.5", BudgetPeriod: "day"}})
	q := hierarchyQuota()
	if r, err := s.ReserveQuota(t.Context(), q, customerAdmission("k_a", "acme", "shared", "", "")); err != nil || r == nil {
		t.Fatal(r, err)
	}
	if _, err := s.ReserveQuota(t.Context(), q, customerAdmission("k_a", "acme", "shared", "", "")); err == nil {
		t.Fatal("acme/shared is full")
	}
	for _, a := range []QuotaAdmission{customerAdmission("k_b", "beta", "shared", "", ""), customerAdmission("k_a", "acme", "other", "", "")} {
		if r, err := s.ReserveQuota(t.Context(), q, a); err != nil || r == nil {
			t.Fatal("another customer was charged", a.TeamID, a.CustomerOrg, err)
		}
	}
	// A customer of beta cannot be named by acme: it does not exist there.
	if _, err := s.ResolveCustomer(t.Context(), "gamma", CustomerIdentity{Org: "shared"}); !errors.Is(err, ErrCustomerUnknown) {
		t.Fatal(err)
	}
	// A record deleted after resolution refuses the reservation.
	org, _ := s.CustomerRecordByID(t.Context(), "acme", "other", CustomerKindOrg, "other")
	if err := s.DeleteCustomerRecord(WithAuditActor(t.Context(), "bootstrap_admin"), "acme", "other", CustomerKindOrg, "other", org.Version, "req-del"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveQuota(t.Context(), q, customerAdmission("k_a", "acme", "other", "", "")); !errors.Is(err, ErrCustomerUnknown) {
		t.Fatal("a deleted customer must not be admitted", err)
	}
}

// Trust is per key and per team; a key trusted for one team asserts
// nothing for another, and only a live administrator changes trust.
func TestCustomerTrustPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	admin := WithAuditActor(ctx, "bootstrap_admin")
	if team, err := s.PutCustomerTrustedKey(admin, "k_yaml", "acme", true, "req-trust"); err != nil || team != "acme" {
		t.Fatal(team, err)
	}
	if ok, require, err := s.CustomerKeyTrust(ctx, "k_yaml", "acme"); err != nil || !ok || !require {
		t.Fatal(ok, require, err)
	}
	for _, c := range [][2]string{{"k_yaml", "beta"}, {"k_other", "acme"}} {
		if ok, _, err := s.CustomerKeyTrust(ctx, c[0], c[1]); err != nil || ok {
			t.Fatal("untrusted key asserted identity", c, ok, err)
		}
	}
	if _, err := s.PutCustomerTrustedKey(admin, "k_yaml", "beta", false, "req-move"); !errors.Is(err, ErrConflict) {
		t.Fatal("a trust entry must not move to another team", err)
	}
	if _, err := s.PutCustomerTrustedKey(admin, "k_unknown_managed", "", false, "req-missing"); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatal("an unknown managed key must be refused", err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_console_users(id,name,role,token_sha256,disabled_at) VALUES('u_view','view','viewer','\x02',NULL),('u_off','off','admin','\x03',now())`); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{"u_view", "u_off", "u_missing"} {
		actx := WithAuditActor(ctx, actor)
		if _, err := s.PutCustomerTrustedKey(actx, "k_x", "acme", false, "req"); !errors.Is(err, ErrTeamForbidden) {
			t.Fatal("trust write by", actor, err)
		}
		if _, err := s.PutCustomerRecord(actx, CustomerRecord{TeamID: "acme", OrgID: "o", Kind: CustomerKindOrg, ID: "o"}, nil, "req"); !errors.Is(err, ErrTeamForbidden) {
			t.Fatal("record write by", actor, err)
		}
	}
	if err := s.DeleteCustomerTrustedKey(admin, "k_yaml", "req-untrust"); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := s.CustomerKeyTrust(ctx, "k_yaml", "acme"); err != nil || ok {
		t.Fatal("revoked trust must not hold", ok, err)
	}
}

// The trusted keys a reader lists are its teams' keys: the teams filter
// before the bound of 1000, so a thousand keys of another organization's
// team, sorting first, never push a reader's own key off its page.
func TestCustomerTrustedKeysFilterBeforeTheBoundPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_customer_trusted_keys(key_id,team_id,actor) SELECT 'k_acme_'||g,'acme','test' FROM generate_series(1,1000) g;
INSERT INTO gateway_customer_trusted_keys(key_id,team_id,actor) VALUES('k_zeta','zeta','test')`); err != nil {
		t.Fatal(err)
	}
	own, err := s.CustomerTrustedKeys(ctx, []string{"zeta"})
	if err != nil || len(own) != 1 || own[0].KeyID != "k_zeta" || own[0].TeamID != "zeta" {
		t.Fatal("the reader's own key", own, err)
	}
	if none, err := s.CustomerTrustedKeys(ctx, []string{}); err != nil || len(none) != 0 {
		t.Fatal("a reader of no team", none, err)
	}
	if all, err := s.CustomerTrustedKeys(ctx, nil); err != nil || len(all) != 1000 {
		t.Fatal("a global reader's page stays bounded", len(all), err)
	}
}

// Default profiles are assigned to new members and followed live; an
// override replaces the ceiling until it expires by the database clock,
// and never resets spend.
func TestCustomerProfilesAndOverridesPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	admin := WithAuditActor(ctx, "bootstrap_admin")
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-2", Kind: CustomerKindOrg, ID: "org-2"})
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-2", Kind: CustomerKindProfile, ID: "starter", CustomerBudget: CustomerBudget{BudgetUSD: "0.5", BudgetPeriod: "day"}})
	org, _ := s.CustomerRecordByID(ctx, "acme", "org-2", CustomerKindOrg, "org-2")
	org.ProfileID = "starter"
	v := org.Version
	if _, err := s.PutCustomerRecord(admin, org, &v, "req-default"); err != nil {
		t.Fatal(err)
	}
	m := putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-2", Kind: CustomerKindMember, ID: "carol"})
	if m.ProfileID != "starter" {
		t.Fatal("a new member must get the default profile", m.ProfileID)
	}
	q := hierarchyQuota()
	a := func() QuotaAdmission { return customerAdmission("k", "acme", "org-2", "", "carol") }
	if r, err := s.ReserveQuota(ctx, q, a()); err != nil || r == nil {
		t.Fatal(err)
	}
	var exceeded *QuotaExceeded
	if _, err := s.ReserveQuota(ctx, q, a()); !errors.As(err, &exceeded) || exceeded.PolicyID != "customer:member" {
		t.Fatal("the profile ceiling must refuse", err)
	}
	if _, err := s.SetCustomerOverride(admin, "acme", "org-2", "carol", &CustomerOverride{BudgetUSD: "1", ExpiresAt: time.Now().Add(-time.Minute)}, m.Version, "req-past"); !errors.Is(err, ErrCustomerInvalid) {
		t.Fatal("an expired override must be refused", err)
	}
	m, err := s.SetCustomerOverride(admin, "acme", "org-2", "carol", &CustomerOverride{BudgetUSD: "1", ExpiresAt: time.Now().Add(time.Hour), Reason: "launch week"}, m.Version, "req-override")
	if err != nil || m.Override == nil {
		t.Fatal(m, err)
	}
	if r, err := s.ReserveQuota(ctx, q, a()); err != nil || r == nil {
		t.Fatal("the override must raise the ceiling", err)
	}
	if _, err := s.ReserveQuota(ctx, q, a()); err == nil {
		t.Fatal("the override ceiling must hold")
	}
	// Expiry by the database clock: the profile ceiling applies again and
	// the spend under the override stays counted.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_customer_records SET override_expires_at=clock_timestamp()-interval '1 second' WHERE id='carol'`); err != nil {
		t.Fatal(err)
	}
	if got := hierarchyCounter(t, s, config.QuotaCustomerMemberSubject, "acme/org-2/carol", "day"); got != 1_000_000_000_000 {
		t.Fatal("spend must survive the override", got)
	}
	detail, err := s.CustomerOrganization(ctx, "acme", "org-2")
	if err != nil || detail.Members[0].Effective.Source != "profile" || detail.Members[0].Effective.BudgetUSD != "0.5" {
		t.Fatal(detail.Members[0].Effective, err)
	}
	// A raised profile is followed by its members.
	p, _ := s.CustomerRecordByID(ctx, "acme", "org-2", CustomerKindProfile, "starter")
	p.BudgetUSD = "2"
	pv := p.Version
	if _, err = s.PutCustomerRecord(admin, p, &pv, "req-raise"); err != nil {
		t.Fatal(err)
	}
	if r, err := s.ReserveQuota(ctx, q, a()); err != nil || r == nil {
		t.Fatal("the raised profile must apply", err)
	}
	if err := s.DeleteCustomerRecord(admin, "acme", "org-2", CustomerKindProfile, "starter", p.Version+1, "req-del"); !errors.Is(err, ErrCustomerInUse) {
		t.Fatal("a profile in use must not be deleted", err)
	}
	var audits int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action LIKE 'customer.%'`).Scan(&audits); err != nil || audits < 6 {
		t.Fatal("customer writes must be audited", audits, err)
	}
}

// A member whose own soft budget equals the unlimited sentinel is still a
// soft budget under an override, and a 200-character reason fits (review).
func TestCustomerOverrideEdgesPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	admin := WithAuditActor(ctx, "bootstrap_admin")
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-4", Kind: CustomerKindOrg, ID: "org-4"})
	m := putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-4", Kind: CustomerKindMember, ID: "dave", CustomerBudget: CustomerBudget{BudgetUSD: "1000000", SoftBudget: true, AlertThresholds: []int{}}})
	reason := strings.Repeat("r", 200)
	m, err := s.SetCustomerOverride(admin, "acme", "org-4", "dave", &CustomerOverride{BudgetUSD: "0.5", ExpiresAt: time.Now().Add(time.Hour), Reason: reason}, m.Version, "req")
	if err != nil || m.Override.Reason != reason {
		t.Fatal(err)
	}
	q := hierarchyQuota()
	for i := 0; i < 2; i++ {
		if r, err := s.ReserveQuota(ctx, q, customerAdmission("k", "acme", "org-4", "", "dave")); err != nil || r == nil {
			t.Fatal("an override of a soft budget must stay soft", i, err)
		}
	}
}

// A level crossing a threshold raises customer_budget_crossed exactly
// once per window and threshold, also under concurrent requests.
func TestCustomerBudgetCrossedOncePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	putCustomer(t, s, CustomerRecord{TeamID: "acme", OrgID: "org-3", Kind: CustomerKindOrg, ID: "org-3", CustomerBudget: CustomerBudget{BudgetUSD: "1", BudgetPeriod: "day", SoftBudget: true, AlertThresholds: []int{50, 100}}})
	q := hierarchyQuota()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, err := s.ReserveQuota(ctx, q, customerAdmission("k", "acme", "org-3", "", "")); err != nil || r == nil {
				t.Error("a soft ceiling must not refuse", err)
			}
		}()
	}
	wg.Wait()
	rows, err := s.pool.Query(ctx, `SELECT subject,detail->>'threshold',detail->>'team',detail->>'level' FROM gateway_alert_events WHERE event='customer_budget_crossed' ORDER BY 2`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var subject, threshold, team, level string
		if err = rows.Scan(&subject, &threshold, &team, &level); err != nil {
			t.Fatal(err)
		}
		got = append(got, subject+"/"+team+"/"+level+"/"+threshold)
	}
	if len(got) != 2 || got[0] != "org-3/acme/org/100" || got[1] != "org-3/acme/org/50" {
		t.Fatal("each threshold must alert once", got)
	}
}

// Usage events keep the customer; the report filters one operator team
// and groups by level or day.
func TestCustomerUsageReportPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	at := time.Now().UTC().Add(-time.Hour)
	in, out := int64(10), int64(5)
	for _, e := range []UsageEvent{
		{At: at, RequestID: "r1", TraceID: "t1", Principal: "p", KeyID: "k", Team: "acme", Operation: "chat", Model: "m", Status: 200, InputTokens: &in, OutputTokens: &out, CustomerOrg: "org-1", CustomerTeam: "eng", CustomerMember: "alice"},
		{At: at, RequestID: "r2", TraceID: "t2", Principal: "p", KeyID: "k", Team: "acme", Operation: "chat", Model: "m", Status: 200, InputTokens: &in, OutputTokens: &out, CustomerOrg: "org-1", CustomerTeam: "eng", CustomerMember: "bob"},
		{At: at, RequestID: "r3", TraceID: "t3", Principal: "p", KeyID: "k", Team: "beta", Operation: "chat", Model: "m", Status: 200, InputTokens: &in, OutputTokens: &out, CustomerOrg: "org-1"},
		{At: at, RequestID: "r4", TraceID: "t4", Principal: "p", KeyID: "k", Team: "acme", Operation: "chat", Model: "m", Status: 200},
	} {
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	report, err := s.CustomerUsage(ctx, CustomerUsageFilter{From: at.Add(-time.Minute), To: at.Add(time.Minute), Team: "acme", By: "member"})
	if err != nil || len(report.Rows) != 2 || report.Rows[0].Member != "alice" || report.Rows[0].InputTokens != 10 {
		t.Fatal(report, err)
	}
	report, err = s.CustomerUsage(ctx, CustomerUsageFilter{From: at.Add(-time.Minute), To: at.Add(time.Minute), Team: "acme", By: "org"})
	if err != nil || len(report.Rows) != 1 || report.Rows[0].Requests != 2 || report.Rows[0].NotValued != 2 {
		t.Fatal("another team's customer must not be counted", report, err)
	}
	if _, err = s.CustomerUsage(ctx, CustomerUsageFilter{From: at, To: at, Team: "acme", By: "org"}); !errors.Is(err, ErrCustomerInvalid) {
		t.Fatal(err)
	}
}
