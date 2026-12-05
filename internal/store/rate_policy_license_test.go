package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestRatePolicyLicenseAtomicWindowConversionAndTerminalPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	p := config.RatePolicy{ID: "licensed-rate", Subject: "model", SubjectID: "canonical", RequestsPerWindow: 60, Window: "1h"}
	v, e := s.UpsertRatePolicy(ctx, p, 0, "seed")
	if e != nil {
		t.Fatal(e)
	}
	snapshot := func() string {
		t.Helper()
		var value string
		if e := s.pool.QueryRow(ctx, `SELECT json_build_object('body',(SELECT body FROM gateway_rate_policy_overrides WHERE id=$1),'version',(SELECT version FROM gateway_control_state WHERE id=1),'audit',(SELECT count(*)FROM gateway_control_audit))::text`, p.ID).Scan(&value); e != nil {
			t.Fatal(e)
		}
		return value
	}
	guard := func(denied string, base *config.RatePolicy) context.Context {
		return WithRatePolicyMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, after []string) error {
			if slices.Contains(after, denied) {
				return ErrEntitlementLicense
			}
			return nil
		}), v, "", denied), base, v)
	}
	original := snapshot()
	minute := p
	minute.Window = "1m"
	legacy := config.RatePolicy{ID: p.ID, Subject: "key", SubjectID: "key", RPM: 5}
	for _, q := range []config.RatePolicy{minute, legacy} {
		if _, e = s.UpsertRatePolicy(guard("long_window_rate_limits", nil), q, v, "refuse-conversion"); !errors.Is(e, ErrEntitlementLicense) {
			t.Fatal("longwindow removal bypass", e)
		}
	}
	if _, e = s.DeleteRatePolicyOverride(guard("model_rate_limits", nil), p.ID, v, "refuse-delete"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("model delete bypass", e)
	}
	if snapshot() != original {
		t.Fatal("refusal changed config/audit")
	}
	// Child-only classification leaves unrelated legacy minute writes free.
	free := config.RatePolicy{ID: "free-minute", Subject: "key", SubjectID: "key", RPM: 10}
	v, e = s.UpsertRatePolicy(guard("long_window_rate_limits", nil), free, v, "free-legacy")
	if e != nil {
		t.Fatal("free writer blocked", e)
	}
	original = snapshot()
	stale := WithRatePolicyMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, _ []string) error { return nil }), v, "", "long_window_rate_limits"), nil, v-1)
	if _, e = s.UpsertRatePolicy(stale, free, v, "stale-policy"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale captured policy", e)
	}
	staleAuthority := WithRatePolicyMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, _ []string) error { return nil }), v-1, "", "long_window_rate_limits"), nil, v)
	if _, e = s.UpsertRatePolicy(staleAuthority, free, v, "stale-authority"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale authority free action", e)
	}
	// DELETE must classify the YAML baseline restored by reversion as well.
	base := p
	base.Window = "1d"
	base.ID = free.ID
	if _, e = s.DeleteRatePolicyOverride(guard("long_window_rate_limits", &base), free.ID, v, "readonly-yaml-reversion"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("YAML restore bypass", e)
	}
	if snapshot() != original {
		t.Fatal("rejected CAS/reversion mutated snapshot")
	}
	trial, e := s.ObserveTrial(ctx, trialClaims("rate-policy-terminal"), strings.Repeat("b", 64), "activate")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id=$1`, trial.LicenseID); e != nil {
		t.Fatal(e)
	}
	original = snapshot() // The authorized activation owns its own audit event.
	terminal := WithRatePolicyMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, _ []string) error { return nil }), v, trial.LicenseID, "model_rate_limits"), nil, v)
	if _, e = s.UpsertRatePolicy(terminal, p, v, "terminal-authority"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("terminal trial bypass", e)
	}
	if snapshot() != original {
		t.Fatal("rejected CAS/trial/reversion mutated snapshot")
	}
}
