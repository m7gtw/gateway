package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"strings"
	"sync"
	"testing"
)

func hierarchyAdmission(key, team string) QuotaAdmission {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return QuotaAdmission{ID: hex.EncodeToString(id[:]), RequestID: "hierarchy-" + key, TraceID: strings.Repeat("c", 32), KeyID: key, TeamID: team, Model: "public", ProviderID: "provider", UpstreamModel: "upstream", Connection: strings.Repeat("a", 64), InputTokens: 500_000, OutputTokens: 500, EnforceBudget: true, EnforceTPM: true, LifetimeBudgetsEnabled: true, HierarchicalQuotasEnabled: true}
}

func hierarchyQuota(policies ...config.QuotaPolicy) config.QuotaConfig {
	// 1 USD per million input tokens and 0 per output token: each admission
	// above reserves exactly 0.5 USD.
	return config.QuotaConfig{Policies: policies, Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "0", Revision: "hierarchy"}}}
}

func hierarchyCounter(t *testing.T, s *Store, subject, id, dimension string) int64 {
	t.Helper()
	var used int64
	if err := s.pool.QueryRow(t.Context(), `SELECT COALESCE(sum(used),0) FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension=$3`, subject, id, dimension).Scan(&used); err != nil {
		t.Fatal(err)
	}
	return used
}

// Concurrent children of one parent never exceed their own ceiling, never
// use a sibling's room, and together never pass the parent's cumulative
// ceiling; settlement moves the child and the parent by the same exact
// amount.
func TestQuotaHierarchyConcurrentChildrenPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	q := hierarchyQuota(config.QuotaPolicy{ID: "team_tree", Subject: "team", SubjectID: "acme", BudgetUSD: "3", BudgetPeriod: "lifetime", Child: &config.QuotaChildTemplate{Selector: "key", BudgetUSD: "1"}})
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	keys := []string{"k_one", "k_two", "k_three", "k_four"}
	var mu sync.Mutex
	admitted := map[string][]string{}
	refusedChild, refusedParent := 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		key := keys[i%len(keys)]
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.ReserveQuota(ctx, q, hierarchyAdmission(key, "acme"))
			mu.Lock()
			defer mu.Unlock()
			var exceeded *QuotaExceeded
			switch {
			case err == nil && r != nil:
				admitted[key] = append(admitted[key], r.ID)
			case errors.As(err, &exceeded) && exceeded.PolicyID == "team_tree" && exceeded.Child:
				refusedChild++
			case errors.As(err, &exceeded) && exceeded.PolicyID == "team_tree":
				refusedParent++
			default:
				t.Errorf("unexpected admission result: %v", err)
			}
		}()
	}
	wg.Wait()
	total := 0
	for _, key := range keys {
		// 1 USD per child at 0.5 USD each: at most two per key.
		if len(admitted[key]) > 2 {
			t.Fatalf("child %s exceeded its own ceiling: %d", key, len(admitted[key]))
		}
		total += len(admitted[key])
		childID := config.QuotaChildCounterID(q.Policies[0], key)
		if got, want := hierarchyCounter(t, s, "child", childID, "lifetime"), int64(len(admitted[key]))*500_000_000_000; got != want {
			t.Fatalf("child %s counter %d, want %d", key, got, want)
		}
	}
	// The parent caps the four children (8 possible) at six.
	if total != 6 || refusedChild+refusedParent != 24-6 || refusedParent == 0 {
		t.Fatalf("admitted %d, child refusals %d, parent refusals %d", total, refusedChild, refusedParent)
	}
	if got := hierarchyCounter(t, s, "team", "acme", "lifetime"); got != 3_000_000_000_000 {
		t.Fatalf("parent counter %d", got)
	}
	// Settle one reservation below its hold: child and parent release the
	// same exact difference.
	var key string
	for _, k := range keys {
		if len(admitted[k]) > 0 {
			key = k
			break
		}
	}
	in, out := int64(100_000), int64(0)
	if err := s.SettleQuota(ctx, admitted[key][0], &in, &out, true, false); err != nil {
		t.Fatal(err)
	}
	childID := config.QuotaChildCounterID(q.Policies[0], key)
	if got, want := hierarchyCounter(t, s, "child", childID, "lifetime"), int64(len(admitted[key]))*500_000_000_000-400_000_000_000; got != want {
		t.Fatalf("settled child counter %d, want %d", got, want)
	}
	if got := hierarchyCounter(t, s, "team", "acme", "lifetime"); got != 2_600_000_000_000 {
		t.Fatalf("settled parent counter %d", got)
	}
	// A key of another team is not this template's child at all.
	other, err := s.ReserveQuota(ctx, q, hierarchyAdmission("k_one", "beta"))
	if err != nil || other != nil {
		t.Fatalf("another team's key was charged: %v %v", other, err)
	}
	// A refused reservation rolls back, so only admitted children have
	// counters to list.
	withUse := 0
	for _, k := range keys {
		if len(admitted[k]) > 0 {
			withUse++
		}
	}
	status, err := s.QuotaChildStatus(ctx, q, "team_tree", 10)
	if err != nil || len(status.Children) != withUse || status.Truncated || status.BudgetPeriod != "lifetime" {
		t.Fatalf("child status %+v %v", status, err)
	}
	for _, c := range status.Children {
		want := config.QuotaUSD(int64(len(admitted[c.ChildID])) * 500_000_000_000)
		if c.ChildID == key {
			want = config.QuotaUSD(int64(len(admitted[c.ChildID]))*500_000_000_000 - 400_000_000_000)
		}
		if c.CommittedUSD == nil || *c.CommittedUSD != want {
			t.Fatalf("child %s committed %v, want %s", c.ChildID, c.CommittedUSD, want)
		}
	}
	if _, err := s.QuotaChildStatus(ctx, q, "missing", 10); !errors.Is(err, ErrQuotaPolicyNotFound) {
		t.Fatal("status of an unknown template", err)
	}
	// Each child charge counts once in the child and once in its parent.
	assertQuotaLedgerConserved(t, s, "concurrent children and a settlement")
}

// A child identity the server cannot establish refuses the request rather
// than letting it run without its child ceiling; the flag off refuses the
// covered request rather than enforcing the parent alone; organization
// parents keep each team's counters apart.
func TestQuotaHierarchyFailClosedPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	user := hierarchyQuota(config.QuotaPolicy{ID: "per_user", Subject: "team", SubjectID: "acme", Child: &config.QuotaChildTemplate{Selector: "user", TPM: 1_000_000}})
	_, err := s.ReserveQuota(ctx, user, hierarchyAdmission("k_one", "acme"))
	var limit *QuotaProfileLimit
	if !errors.As(err, &limit) || limit.Reason != "child_identity_required" || !errors.Is(err, ErrQuotaProfile) {
		t.Fatal("missing user binding was not refused", err)
	}
	off := hierarchyAdmission("k_one", "acme")
	off.HierarchicalQuotasEnabled = false
	if _, err = s.ReserveQuota(ctx, user, off); err == nil || !strings.Contains(err.Error(), "hierarchical") {
		t.Fatal("flag off admitted a covered request", err)
	}
	var count int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_reservations`).Scan(&count); err != nil || count != 0 {
		t.Fatal("refusals left reservations", count, err)
	}
	// A TPM-only child under no parent limit still reserves its own
	// minute counter, never a sibling's.
	tpm := hierarchyQuota(config.QuotaPolicy{ID: "per_key_tpm", Subject: "team", SubjectID: "acme", Child: &config.QuotaChildTemplate{Selector: "key", TPM: 600_000}})
	if _, err = s.ReserveQuota(ctx, tpm, hierarchyAdmission("k_one", "acme")); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReserveQuota(ctx, tpm, hierarchyAdmission("k_two", "acme")); err != nil {
		t.Fatal("sibling shared the first child's minute", err)
	}
	// The flag off refuses only when the template limits an enforced
	// dimension: a TPM-only template under budget-only enforcement is inert.
	inertAdmission := hierarchyAdmission("k_three", "acme")
	inertAdmission.HierarchicalQuotasEnabled, inertAdmission.EnforceTPM = false, false
	if r, err := s.ReserveQuota(ctx, tpm, inertAdmission); err != nil || r != nil {
		t.Fatal("an inert template refused or reserved", r, err)
	}
	var subjects []string
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT subject||'='||subject_id FROM gateway_quota_counters ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var v string
		_ = rows.Scan(&v)
		subjects = append(subjects, v)
	}
	rows.Close()
	if fmt.Sprint(subjects) != "[child=team:acme/key:k_one child=team:acme/key:k_two]" {
		t.Fatal("unexpected counters", subjects)
	}
}

// A child refusal never carries the parent's temporary-increase decision.
func TestQuotaHierarchyChildRefusalHasNoTemporaryDecisionPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	increase := &config.QuotaTemporaryBudgetIncrease{AmountUSD: "5", ExpiresAt: "2999-01-01T00:00:00Z"}
	q := hierarchyQuota(config.QuotaPolicy{ID: "tree", Subject: "team", SubjectID: "acme", BudgetUSD: "1", BudgetPeriod: "lifetime", TemporaryBudgetIncrease: increase, Child: &config.QuotaChildTemplate{Selector: "key", BudgetUSD: "0.75"}})
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	a := hierarchyAdmission("k_one", "acme")
	a.TemporaryBudgetIncreasesEnabled = true
	if _, err := s.ReserveQuota(ctx, q, a); err != nil {
		t.Fatal(err)
	}
	a = hierarchyAdmission("k_one", "acme")
	a.TemporaryBudgetIncreasesEnabled = true
	_, err := s.ReserveQuota(ctx, q, a)
	var exceeded *QuotaExceeded
	if !errors.As(err, &exceeded) || !exceeded.Child || exceeded.TemporaryDecision != nil {
		t.Fatalf("child refusal %+v %v", exceeded, err)
	}
}

// Migration 135 admits the reachable hierarchical charge profile: every
// subject, both scopes and all eight child templates on one reservation.
func TestQuotaHierarchyChargeCapacityPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if e := s.EnsureDeclaredTeams(ctx, []config.Key{{Team: "quota_team"}}); e != nil {
		t.Fatal(e)
	}
	person, e := s.CreateConsoleUser(ctx, "Hierarchy user", "user", []string{"quota_team"}, quotaCapDigest("synthetic-hierarchy-person"), "bootstrap_admin", "h-person")
	if e != nil {
		t.Fatal(e)
	}
	key := ManagedKey{ID: "quota_key", Alias: "Quota key", Kind: "virtual", Principal: "cap", Team: "quota_team", AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}
	if e = s.CreateManagedKey(ctx, key, quotaCapDigest("synthetic-hierarchy-key"), "h-key", 0); e != nil {
		t.Fatal(e)
	}
	org, e := s.WriteQuotaAccount(ctx, QuotaAccount{Kind: "organization", Name: "Hierarchy org"}, "h-org")
	if e != nil {
		t.Fatal(e)
	}
	project, e := s.WriteQuotaAccount(ctx, QuotaAccount{Kind: "project", Name: "Hierarchy project", ParentID: org.ID}, "h-project")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.WriteQuotaAttribution(ctx, QuotaAttribution{KeyID: key.ID, UserID: person.ID, ProjectID: project.ID, OrganizationID: org.ID}, "h-attribution"); e != nil {
		t.Fatal(e)
	}
	q := hierarchyQuota()
	for _, p := range [][2]string{{"key", key.ID}, {"team", key.Team}, {"model", "public"}, {"user", person.ID}, {"project", project.ID}, {"organization", org.ID}, {"end_user", key.Team}} {
		q.Policies = append(q.Policies, config.QuotaPolicy{ID: "policy_" + p[0], Subject: p[0], SubjectID: p[1], TPM: 100000000, TPD: 1000000000, BudgetUSD: "100", BudgetPeriod: "day"})
	}
	parents := map[string]string{"team": key.Team, "project": project.ID, "organization": org.ID}
	for _, parent := range []string{"team", "project", "organization"} {
		for _, selector := range config.QuotaChildSelectors[parent] {
			q.Policies = append(q.Policies, config.QuotaPolicy{ID: "tree_" + parent + "_" + selector, Subject: parent, SubjectID: parents[parent], Child: &config.QuotaChildTemplate{Selector: selector, TPM: 100000000, TPD: 1000000000, BudgetUSD: "10", BudgetPeriod: "day"}})
		}
	}
	if e = config.ValidateQuotaConfig(q); e != nil {
		t.Fatal(e)
	}
	a := hierarchyAdmission(key.ID, key.Team)
	a.EndUser, a.EnforceTPD = "user_one", true
	r, e := s.ReserveQuota(ctx, q, a)
	if e != nil || r == nil {
		t.Fatal("reachable hierarchical profile refused", e)
	}
	var charges, size int
	if e = s.pool.QueryRow(ctx, `SELECT jsonb_array_length(charges),octet_length(charges::text) FROM gateway_quota_reservations WHERE id=$1`, a.ID).Scan(&charges, &size); e != nil || charges != 132 || size > 65536 {
		t.Fatal("hierarchical charge profile", charges, size, e)
	}
}
