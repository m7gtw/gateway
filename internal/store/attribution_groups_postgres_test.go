package store

import (
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"strings"
	"sync"
	"testing"
	"time"
)

func attributionTestPolicy() config.AttributionGroupPolicy {
	return config.AttributionGroupPolicy{
		Groups: []config.AttributionGroup{
			{ID: "support-bot", Kind: "application", TeamID: "acme"},
			{ID: "ci-repo", Kind: "repository", TeamID: "acme"},
			{ID: "acme-other", Kind: "custom", TeamID: "acme"},
			{ID: "beta-app", Kind: "application", TeamID: "beta"},
		},
		Rules: []config.AttributionRule{
			{ID: "support-keys", Group: "support-bot", Precedence: 10, KeyIDs: []string{"k_support"}},
			{ID: "ci-keys", Group: "ci-repo", Precedence: 20, KeyIDs: []string{"k_ci", "k_support"}},
			{ID: "beta-all", Group: "beta-app", Precedence: 10, Models: []string{"public"}},
		},
		Teams: []config.AttributionTeam{{TeamID: "acme", Unmatched: "default_group", DefaultGroup: "acme-other"}, {TeamID: "gamma", Unmatched: "deny"}},
	}
}

func groupAdmission(key, team, group string) QuotaAdmission {
	a := hierarchyAdmission(key, team)
	a.AttributionGroup, a.AttributionGroupsEnabled = group, true
	a.HierarchicalQuotasEnabled = false
	return a
}

// Rule sets are immutable numbered versions under compare-and-set; the
// YAML base is adopted once, a console version is never replaced by a YAML
// change, and a version cannot drop a group an enabled policy targets.
func TestAttributionRuleSetVersionsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	if _, err := s.CurrentAttributionRuleSet(ctx); !errors.Is(err, ErrAttributionRuleSetMissing) {
		t.Fatal("empty database must report no rule set", err)
	}
	base := attributionTestPolicy()
	v, err := s.AdoptAttributionBase(ctx, base, config.QuotaConfig{})
	if err != nil || v != 1 {
		t.Fatal(v, err)
	}
	if v, err = s.AdoptAttributionBase(ctx, base, config.QuotaConfig{}); err != nil || v != 1 {
		t.Fatal("re-adopting the same base must not add a version", v, err)
	}
	set, err := s.CurrentAttributionRuleSet(ctx)
	if err != nil || set.Version != 1 || set.Source != "yaml" || set.Fingerprint != config.AttributionGroupPolicyFingerprint(base) {
		t.Fatal(set, err)
	}
	edited := attributionTestPolicy()
	edited.Rules = edited.Rules[:2]
	if _, err = s.PublishAttributionRuleSet(ctx, config.QuotaConfig{}, edited, "console", 0, "req-stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale version must conflict", err)
	}
	if v, err = s.PublishAttributionRuleSet(ctx, config.QuotaConfig{}, edited, "console", 1, "req-publish"); err != nil || v != 2 {
		t.Fatal(v, err)
	}
	changedBase := attributionTestPolicy()
	changedBase.Teams = nil
	if v, err = s.AdoptAttributionBase(ctx, changedBase, config.QuotaConfig{}); err != nil || v != 2 {
		t.Fatal("a YAML change must not replace a console version", v, err)
	}
	// Revert to the YAML base, then an older replica's YAML (a body some
	// version already held) is never adopted again.
	if v, err = s.PublishAttributionRuleSet(ctx, config.QuotaConfig{}, changedBase, "yaml", 2, "req-revert"); err != nil || v != 3 {
		t.Fatal(v, err)
	}
	if v, err = s.AdoptAttributionBase(ctx, base, config.QuotaConfig{}); err != nil || v != 3 {
		t.Fatal("a previously held body must not be re-adopted", v, err)
	}
	if v, err = s.PublishAttributionRuleSet(ctx, config.QuotaConfig{}, edited, "console", 3, "req-publish-again"); err != nil || v != 4 {
		t.Fatal(v, err)
	}
	quota := hierarchyQuota(config.QuotaPolicy{ID: "group_cap", Subject: "group", SubjectID: "beta-app", BudgetUSD: "1", BudgetPeriod: "day"})
	noBeta := attributionTestPolicy()
	noBeta.Groups, noBeta.Rules = noBeta.Groups[:3], noBeta.Rules[:2]
	var ref *AttributionReferenceError
	if _, err = s.PublishAttributionRuleSet(ctx, quota, noBeta, "console", 4, "req-drop"); !errors.As(err, &ref) {
		t.Fatal("dropping a group with an enabled budget must be refused", err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_attribution_rule_sets SET source='console' WHERE version=1`); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatal("versions must be immutable", err)
	}
	if _, err = s.pool.Exec(ctx, `DELETE FROM gateway_attribution_rule_sets WHERE version=1`); err == nil {
		t.Fatal("versions must not be deletable")
	}
	old, err := s.AttributionRuleSetVersion(ctx, 1)
	if err != nil || len(old.Policy.Rules) != 3 {
		t.Fatal("history must keep the original body", err)
	}
	history, err := s.AttributionRuleSetHistory(ctx, 10)
	if err != nil || len(history) != 4 || history[0].Version != 4 || history[0].Rules != 2 || history[1].Source != "yaml" || history[3].Source != "yaml" {
		t.Fatal(history, err)
	}
	var audits int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='attribution_groups'`).Scan(&audits); err != nil || audits != 3 {
		t.Fatal("each publication and revert must be audited once", audits, err)
	}
	if _, err = s.AttributionRuleSetVersion(ctx, 99); !errors.Is(err, ErrAttributionVersionNotFound) {
		t.Fatal(err)
	}
	// A disabled console user cannot publish.
	if _, err = s.pool.Exec(ctx, `INSERT INTO gateway_console_users(id,name,role,token_sha256,disabled_at) VALUES('u_off','off','admin','\x01',now()),('u_view','view','viewer','\x02',NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{"u_off", "u_view", "u_missing"} {
		if _, err = s.PublishAttributionRuleSet(WithAuditActor(ctx, actor), config.QuotaConfig{}, edited, "console", 4, "req-denied"); !errors.Is(err, ErrTeamForbidden) {
			t.Fatal("only a live global administrator may publish", actor, err)
		}
	}
}

// A group budget is a cumulative hard ceiling held by concurrent
// reservations of every key of the group, never charges another team, and
// keeps an unknown outcome held until it is substantiated.
func TestAttributionGroupBudgetPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	if _, err := s.AdoptAttributionBase(ctx, attributionTestPolicy(), config.QuotaConfig{}); err != nil {
		t.Fatal(err)
	}
	q := hierarchyQuota(config.QuotaPolicy{ID: "support_cap", Subject: "group", SubjectID: "support-bot", BudgetUSD: "2", BudgetPeriod: "lifetime"}, config.QuotaPolicy{ID: "ci_soft", Subject: "group", SubjectID: "ci-repo", BudgetUSD: "0.5", BudgetPeriod: "day", SoftBudget: true, AlertThresholds: []int{100}})
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var admitted []string
	refused := 0
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		key := []string{"k_support", "k_support2"}[i%2]
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.ReserveQuota(ctx, q, groupAdmission(key, "acme", "support-bot"))
			mu.Lock()
			defer mu.Unlock()
			var exceeded *QuotaExceeded
			switch {
			case err == nil && r != nil:
				admitted = append(admitted, r.ID)
			case errors.As(err, &exceeded) && exceeded.PolicyID == "support_cap":
				refused++
			default:
				t.Errorf("unexpected result %v %v", r, err)
			}
		}()
	}
	wg.Wait()
	// 0.5 USD each against 2 USD: exactly four, whatever the interleaving.
	if len(admitted) != 4 || refused != 12 {
		t.Fatalf("admitted %d refused %d", len(admitted), refused)
	}
	if got := hierarchyCounter(t, s, "group", "support-bot", "lifetime"); got != 2_000_000_000_000 {
		t.Fatal("group counter", got)
	}
	// Unknown outcome: the hold stays, so the group stays full.
	if err := s.SettleQuota(ctx, admitted[0], nil, nil, false, false); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.pool.QueryRow(ctx, `SELECT state FROM gateway_quota_reservations WHERE id=$1`, admitted[0]).Scan(&state); err != nil || state != "unknown" {
		t.Fatal("unknown cost must not become zero", state, err)
	}
	if _, err := s.ReserveQuota(ctx, q, groupAdmission("k_support", "acme", "support-bot")); err == nil {
		t.Fatal("an unknown hold must keep the ceiling reached")
	}
	// A measured settlement below the hold returns exactly the difference.
	in, out := int64(100_000), int64(0)
	if err := s.SettleQuota(ctx, admitted[1], &in, &out, true, false); err != nil {
		t.Fatal(err)
	}
	if got := hierarchyCounter(t, s, "group", "support-bot", "lifetime"); got != 1_600_000_000_000 {
		t.Fatal("settled group counter", got)
	}
	// Another group of the same team, and the same group name asserted by a
	// request of another team, are never charged to this ceiling.
	if r, err := s.ReserveQuota(ctx, q, groupAdmission("k_x", "acme", "acme-other")); err != nil || r != nil {
		t.Fatal("another group was charged", r, err)
	}
	if r, err := s.ReserveQuota(ctx, q, groupAdmission("k_beta", "beta", "beta-app")); err != nil || r != nil {
		t.Fatal("another team was charged", r, err)
	}
	if got := hierarchyCounter(t, s, "group", "support-bot", "lifetime"); got != 1_600_000_000_000 {
		t.Fatal("isolation changed the counter", got)
	}
	// With the flag off, a request of the owning team is refused instead of
	// running without the group ceiling; other teams are unaffected.
	off := groupAdmission("k_support", "acme", "")
	off.AttributionGroupsEnabled = false
	if _, err := s.ReserveQuota(ctx, q, off); !errors.Is(err, quotarepo.ErrQuotaAttributionGroupsDisabled) {
		t.Fatal("flag off must fail closed for the owning team", err)
	}
	other := groupAdmission("k_beta", "beta", "")
	other.AttributionGroupsEnabled = false
	if r, err := s.ReserveQuota(ctx, q, other); err != nil || r != nil {
		t.Fatal("flag off must not affect other teams", r, err)
	}
	// A soft group budget alerts without denying.
	for i := 0; i < 2; i++ {
		if r, err := s.ReserveQuota(ctx, q, groupAdmission("k_ci", "acme", "ci-repo")); err != nil || r == nil {
			t.Fatal("soft group budget must not deny", err)
		}
	}
	var alerts int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_alerts WHERE policy_id='ci_soft' AND subject='group' AND subject_id='ci-repo'`).Scan(&alerts); err != nil || alerts != 1 {
		t.Fatal("soft group budget must alert once", alerts, err)
	}
}

// Usage events and durable receipts keep the captured attribution, the
// receipt refuses a different final attribution, and the report counts
// coverage per source and version before aggregation by team.
func TestAttributionCaptureAndReportPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC()
	events := []UsageEvent{
		{At: now, RequestID: "r1", TraceID: strings.Repeat("a", 32), Principal: "p", KeyID: "k_support", Team: "acme", Operation: "chat", Model: "public", Status: 200, AttributionGroup: "support-bot", AttributionRule: "support-keys", AttributionVersion: 1, AttributionSource: "rule"},
		{At: now, RequestID: "r2", TraceID: strings.Repeat("a", 32), Principal: "p", KeyID: "k_x", Team: "acme", Operation: "chat", Model: "public", Status: 200, AttributionGroup: "acme-other", AttributionVersion: 2, AttributionSource: "team_default"},
		{At: now, RequestID: "r3", TraceID: strings.Repeat("a", 32), Principal: "p", KeyID: "k_y", Team: "zeta", Operation: "chat", Model: "public", Status: 200, AttributionVersion: 2, AttributionSource: "unmatched"},
		{At: now, RequestID: "r4", TraceID: strings.Repeat("a", 32), Principal: "p", KeyID: "k_z", Team: "acme", Operation: "chat", Model: "public", Status: 200},
	}
	for _, e := range events {
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	bad := events[0]
	bad.RequestID, bad.AttributionRule = "r5", ""
	if err := s.Record(ctx, bad); err == nil {
		t.Fatal("a rule source without a rule must be rejected by the schema")
	}
	report, err := s.AttributionGroupReport(ctx, AttributionReportFilter{From: now.Add(-time.Hour), To: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	c := report.Coverage
	if c.Events != 4 || c.ByRule != 1 || c.TeamDefault != 1 || c.Unmatched != 1 || c.NotEvaluated != 1 || len(c.Versions) != 2 || len(report.Groups) != 3 {
		t.Fatalf("coverage %+v groups %+v", c, report.Groups)
	}
	for _, g := range report.Groups {
		if g.NotValued != g.Requests || g.EstimatedUSD != "0" {
			t.Fatal("unvalued events must be reported as not valued, not as zero cost", g)
		}
	}
	scoped, err := s.AttributionGroupReport(ctx, AttributionReportFilter{From: now.Add(-time.Hour), To: now.Add(time.Hour), Team: "zeta"})
	if err != nil || scoped.Coverage.Events != 1 || len(scoped.Groups) != 1 || scoped.Groups[0].Team != "zeta" {
		t.Fatal("team filter must apply before aggregation", scoped, err)
	}
	receipt := UsageEvent{RequestID: "d1", TraceID: strings.Repeat("b", 32), Principal: "p", KeyID: "k_support", Team: "acme", Operation: "chat", Model: "public", AttributionGroup: "support-bot", AttributionRule: "support-keys", AttributionVersion: 1, AttributionSource: "rule"}
	id := strings.Repeat("d", 32)
	if err = s.BeginDurableUsage(ctx, id, receipt, nil); err != nil {
		t.Fatal(err)
	}
	moved := receipt
	moved.Status, moved.AttributionGroup, moved.AttributionRule = 200, "ci-repo", "ci-keys"
	if err = s.FinalizeDurableUsage(ctx, id, moved, nil, false); !errors.Is(err, ErrConflict) {
		t.Fatal("the final event must not move the receipt to another group", err)
	}
	receipt.Status = 200
	if err = s.FinalizeDurableUsage(ctx, id, receipt, nil, false); err != nil {
		t.Fatal(err)
	}
	var group, source string
	var version int64
	if err = s.pool.QueryRow(ctx, `SELECT attribution_group,attribution_source,attribution_version FROM gateway_usage_events WHERE request_id='d1'`).Scan(&group, &source, &version); err != nil || group != "support-bot" || source != "rule" || version != 1 {
		t.Fatal(group, source, version, err)
	}
}

// A quota write that introduces a group budget checks the group against the
// effective rule set under the attribution lock, and a YAML base that would
// drop a budgeted group is not adopted.
func TestAttributionQuotaReferencesPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	if _, err := s.AdoptAttributionBase(ctx, attributionTestPolicy(), config.QuotaConfig{}); err != nil {
		t.Fatal(err)
	}
	base := hierarchyQuota()
	v, err := s.QuotaCatalog(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	missing := config.QuotaPolicy{ID: "ghost_cap", Subject: "group", SubjectID: "ghost", BudgetUSD: "1", BudgetPeriod: "day"}
	if _, err = s.UpsertQuotaPolicy(ctx, base, missing, v.Version, v.BaseFingerprint, "req-ghost"); !errors.Is(err, ErrQuotaGroupUnknown) {
		t.Fatal("a budget naming an undefined group must be refused", err)
	}
	present := config.QuotaPolicy{ID: "beta_cap", Subject: "group", SubjectID: "beta-app", BudgetUSD: "1", BudgetPeriod: "day"}
	if _, err = s.UpsertQuotaPolicy(ctx, base, present, v.Version, v.BaseFingerprint, "req-beta"); err != nil {
		t.Fatal(err)
	}
	dropped := attributionTestPolicy()
	dropped.Groups, dropped.Rules = dropped.Groups[:3], dropped.Rules[:2]
	var ref *AttributionReferenceError
	if head, err := s.AdoptAttributionBase(ctx, dropped, base); !errors.As(err, &ref) || head != 1 {
		t.Fatal("a YAML base dropping a budgeted group must not be adopted", head, err)
	}
	if set, err := s.CurrentAttributionRuleSet(ctx); err != nil || set.Version != 1 || set.Policy.GroupTeam("beta-app") != "beta" {
		t.Fatal("the effective version must stay", err)
	}
}
