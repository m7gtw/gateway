package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"strings"
	"testing"
)

func TestQuotaCalendarLicenseAtomicBaseAndPolicyPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	weekly := config.QuotaPolicy{ID: "calendar_limit", Subject: "key", SubjectID: "key_test", BudgetUSD: "1", BudgetPeriod: "week"}
	base := config.QuotaConfig{Policies: []config.QuotaPolicy{weekly}}
	view, e := s.QuotaCatalog(ctx, base)
	if e != nil {
		t.Fatal(e)
	}
	version := view.Version
	fingerprint := view.BaseFingerprint
	var controlVersion int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&controlVersion); e != nil {
		t.Fatal(e)
	}
	guard := func() context.Context {
		return WithQuotaCalendarMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, after []string) error {
			if slices.Contains(after, "calendar_budget_periods") {
				return ErrEntitlementLicense
			}
			return nil
		}), controlVersion, "", "calendar_budget_periods"), controlVersion)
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
	month := weekly
	month.BudgetPeriod = "month"
	for _, p := range []config.QuotaPolicy{weekly, month} {
		if _, e = s.UpsertQuotaPolicy(guard(), base, p, version, fingerprint, "readonly-calendar-edit"); !errors.Is(e, ErrEntitlementLicense) {
			t.Fatal("before/after policy bypass", e)
		}
	}
	if snapshot() != original {
		t.Fatal("denied mutation changed quota state/audit")
	}
	legacy := config.QuotaPolicy{ID: "legacy_free", Subject: "key", SubjectID: "key_test", BudgetUSD: "1", BudgetPeriod: "day"}
	version, e = s.UpsertQuotaPolicy(guard(), base, legacy, version, fingerprint, "free-legacy")
	if e != nil {
		t.Fatal("legacy free write blocked", e)
	}
	// A legacy override cannot hide an enterprise YAML baseline from DELETE.
	version, e = s.UpsertQuotaPolicy(ctx, base, month, version, fingerprint, "seed-hidden-calendar")
	if e != nil {
		t.Fatal(e)
	}
	original = snapshot()
	if _, e = s.DeleteQuotaPolicy(guard(), base, weekly.ID, version, fingerprint, "readonly-revert"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("YAML restoration bypass", e)
	}
	empty := config.QuotaConfig{}
	if _, e = s.AdoptQuotaBase(guard(), empty, version, config.QuotaBaseFingerprint(empty), "readonly-remove-base"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("old adopted marker lost", e)
	}
	if snapshot() != original {
		t.Fatal("denied revert/adopt changed state")
	}
	// A stale control snapshot is fenced even when the quota action is free.
	stale := WithQuotaCalendarMutation(guard(), controlVersion-1)
	if _, e = s.UpsertQuotaPolicy(stale, base, legacy, version, fingerprint, "stale-free"); !errors.Is(e, ErrConflict) {
		t.Fatal("global control fence", e)
	}
	stale = WithQuotaCalendarMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, _ []string) error { return nil }), controlVersion-1, "", "calendar_budget_periods"), controlVersion)
	if _, e = s.UpsertQuotaPolicy(stale, base, legacy, version, fingerprint, "stale-license-free"); !errors.Is(e, ErrConflict) {
		t.Fatal("global authority fence", e)
	}
	if _, e = s.UpsertQuotaPolicy(guard(), base, legacy, version-1, fingerprint, "stale-quota"); !errors.Is(e, ErrConflict) {
		t.Fatal("separate quota CAS", e)
	}
	if snapshot() != original {
		t.Fatal("conflict changed state")
	}
	trial, e := s.ObserveTrial(ctx, trialClaims("quota-calendar-terminal"), strings.Repeat("c", 64), "activate")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id=$1`, trial.LicenseID); e != nil {
		t.Fatal(e)
	}
	terminal := WithQuotaCalendarMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, _ []string) error { return nil }), controlVersion, trial.LicenseID, "calendar_budget_periods"), controlVersion)
	original = snapshot()
	if _, e = s.UpsertQuotaPolicy(terminal, base, weekly, version, fingerprint, "terminal-calendar"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("terminal trial bypass", e)
	}
	if snapshot() != original {
		t.Fatal("trial refusal mutated state")
	}
	// After an explicitly authorized adoption, only the new base marker survives.
	version, e = s.AdoptQuotaBase(ctx, empty, version, config.QuotaBaseFingerprint(empty), "authorized-base-change")
	if e != nil {
		t.Fatal(e)
	}
	var marker bool
	if e = s.pool.QueryRow(ctx, `SELECT base_calendar_periods_present FROM gateway_quota_state WHERE id=1`).Scan(&marker); e != nil || marker {
		t.Fatal("base marker not replaced", marker, e)
	}
	original = snapshot()
	if _, e = s.AdoptQuotaBase(guard(), base, version, config.QuotaBaseFingerprint(base), "readonly-add-base"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("new base calendar bypass", e)
	}
	if snapshot() != original {
		t.Fatal("denied new base changed fingerprint/marker/audit")
	}
}
