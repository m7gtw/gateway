package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"strings"
	"testing"
)

func TestQuotaLifetimeLicenseAtomicMarkersPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	life := config.QuotaPolicy{ID: "lifetime_limit", Subject: "key", SubjectID: "key_test", BudgetUSD: "1", BudgetPeriod: "lifetime"}
	empty := config.QuotaConfig{}
	base := config.QuotaConfig{Policies: []config.QuotaPolicy{life}}
	view, e := s.QuotaCatalog(ctx, base)
	if e != nil {
		t.Fatal(e)
	}
	version, fp := view.Version, view.BaseFingerprint
	var controlVersion int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&controlVersion); e != nil {
		t.Fatal(e)
	}
	guard := func(denied string) context.Context {
		return WithQuotaCalendarMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, after []string) error {
			if slices.Contains(after, denied) {
				return ErrEntitlementLicense
			}
			return nil
		}), controlVersion, "", denied), controlVersion)
	}
	snapshot := func() string {
		t.Helper()
		var v string
		if e := s.pool.QueryRow(ctx, `SELECT json_build_object('state',row_to_json(q),'audit',(SELECT count(*)FROM gateway_control_audit))::text FROM gateway_quota_state q WHERE id=1`).Scan(&v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	original := snapshot()
	calendar := life
	calendar.BudgetPeriod = "quarter"
	for _, p := range []config.QuotaPolicy{life, calendar} {
		if _, e = s.UpsertQuotaPolicy(guard("lifetime_budget_limits"), base, p, version, fp, "readonly-lifetime"); !errors.Is(e, ErrEntitlementLicense) {
			t.Fatal("life before/after bypass", e)
		}
	}
	if snapshot() != original {
		t.Fatal("denied mutation changed state")
	}
	// Calendar-only classification does not capture free lifetime policy writes.
	version, e = s.UpsertQuotaPolicy(guard("calendar_budget_periods"), base, life, version, fp, "free-lifetime")
	if e != nil {
		t.Fatal("lifetime swallowed by calendar license", e)
	}
	if _, e = s.UpsertQuotaPolicy(guard("calendar_budget_periods"), base, calendar, version, fp, "readonly-calendar-conversion"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("calendar after profile bypass", e)
	}
	// Hiding lifetime YAML beneath a calendar override cannot license a revert.
	version, e = s.UpsertQuotaPolicy(ctx, base, calendar, version, fp, "seed-calendar-override")
	if e != nil {
		t.Fatal(e)
	}
	original = snapshot()
	if _, e = s.DeleteQuotaPolicy(guard("lifetime_budget_limits"), base, life.ID, version, fp, "readonly-lifetime-revert"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("lifetime YAML restore bypass", e)
	}
	if _, e = s.AdoptQuotaBase(guard("lifetime_budget_limits"), empty, version, config.QuotaBaseFingerprint(empty), "readonly-lifetime-remove-base"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("old lifetime base marker lost", e)
	}
	if snapshot() != original {
		t.Fatal("revert/adopt refusal changed audit/state")
	}
	trial, e := s.ObserveTrial(ctx, trialClaims("quota-lifetime-terminal"), strings.Repeat("d", 64), "activate")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id=$1`, trial.LicenseID); e != nil {
		t.Fatal(e)
	}
	terminal := WithQuotaCalendarMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, _ []string) error { return nil }), controlVersion, trial.LicenseID, "lifetime_budget_limits"), controlVersion)
	original = snapshot()
	if _, e = s.UpsertQuotaPolicy(terminal, base, life, version, fp, "terminal-life"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("trial terminal bypass", e)
	}
	if snapshot() != original {
		t.Fatal("terminal refusal mutated state")
	}
	version, e = s.AdoptQuotaBase(ctx, empty, version, config.QuotaBaseFingerprint(empty), "authorized-empty-base")
	if e != nil {
		t.Fatal(e)
	}
	var marker bool
	if e = s.pool.QueryRow(ctx, `SELECT base_lifetime_periods_present FROM gateway_quota_state WHERE id=1`).Scan(&marker); e != nil || marker {
		t.Fatal("lifetime adopted marker not replaced", marker, e)
	}
	original = snapshot()
	if _, e = s.AdoptQuotaBase(guard("lifetime_budget_limits"), base, version, fp, "readonly-lifetime-add-base"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("new lifetime base bypass", e)
	}
	if snapshot() != original {
		t.Fatal("adoption refusal changed marker/fingerprint/audit")
	}
}
