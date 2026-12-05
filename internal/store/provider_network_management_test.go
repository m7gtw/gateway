package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestProviderNetworkPolicyCASLicenseAndLiveRolePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	p := config.Provider{ID: "network-policy", Protocol: "openai", BaseURL: "https://example.invalid", Network: &config.ProviderNetwork{NoProxy: []string{".example.invalid"}}}
	v, e := s.UpsertProviderCredentials(ctx, p, nil, nil, 0, "seed")
	if e != nil {
		t.Fatal(e)
	}
	guard := func(actor string, deny bool, version int64) context.Context {
		return WithProviderPoolMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(WithAuditActor(ctx, actor), func(_, after []string) error {
			if deny && slices.Contains(after, "provider_network") {
				return ErrEntitlementLicense
			}
			return nil
		}), version, "", "provider_network"), nil, false, version)
	}
	before := func() string {
		t.Helper()
		var raw string
		if e := s.pool.QueryRow(ctx, `SELECT json_build_object('body',body,'version',(SELECT version FROM gateway_control_state WHERE id=1),'audit',(SELECT count(*)FROM gateway_control_audit))::text FROM gateway_provider_overrides WHERE id=$1`, p.ID).Scan(&raw); e != nil {
			t.Fatal(e)
		}
		return raw
	}()
	for _, next := range []config.Provider{p, {ID: p.ID, Protocol: p.Protocol, BaseURL: p.BaseURL}, {ID: p.ID, Protocol: p.Protocol, BaseURL: p.BaseURL, Network: &config.ProviderNetwork{}}} {
		if _, e = s.UpsertProviderCredentials(guard("bootstrap_admin", true, v), next, nil, nil, v, "denied"); !errors.Is(e, ErrEntitlementLicense) {
			t.Fatalf("union %v", e)
		}
	}
	if _, e = s.DeleteProviderOverride(guard("bootstrap_admin", true, v), p.ID, v, "deny-revert"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("delete", e)
	}
	var raw string
	if e = s.pool.QueryRow(ctx, `SELECT json_build_object('body',body,'version',(SELECT version FROM gateway_control_state WHERE id=1),'audit',(SELECT count(*)FROM gateway_control_audit))::text FROM gateway_provider_overrides WHERE id=$1`, p.ID).Scan(&raw); e != nil || raw != before {
		t.Fatal("denial mutated durable state", e)
	}
	operator, e := s.CreateConsoleUser(ctx, "Network operator", "operator", nil, []byte(strings.Repeat("x", 32)), "bootstrap_admin", "create-op")
	if e != nil {
		t.Fatal(e)
	}
	p.Network = &config.ProviderNetwork{}
	v, e = s.UpsertProviderCredentials(guard(operator.ID, false, v), p, nil, nil, v, "operator-reset")
	if e != nil {
		t.Fatal("operator write", e)
	}
	if _, e = s.UpsertProviderCredentials(guard(operator.ID, false, v-1), p, nil, nil, v, "stale-context"); !errors.Is(e, ErrConflict) {
		t.Fatal("captured-version fence", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_console_users SET role='viewer' WHERE id=$1`, operator.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.UpsertProviderCredentials(guard(operator.ID, false, v), p, nil, nil, v, "demoted"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("live demotion", e)
	}
	if _, e = s.DeleteProviderOverride(guard(operator.ID, false, v), p.ID, v, "demoted-delete"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("live demotion delete", e)
	}
	trial, e := s.ObserveTrial(ctx, trialClaims("network-network-terminal"), strings.Repeat("e", 64), "activate")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id=$1`, trial.LicenseID); e != nil {
		t.Fatal(e)
	}
	terminal := WithEntitlementGrantVersion(guard("bootstrap_admin", false, v), v, trial.LicenseID, "provider_network")
	if _, e = s.UpsertProviderCredentials(terminal, p, nil, nil, v, "terminal-network"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("terminal trial bypass", e)
	}
	scalar := config.Provider{ID: "free-scalar", Protocol: "openai", BaseURL: "https://example.invalid"}
	if _, e = s.UpsertProviderCredentials(guard("bootstrap_admin", true, v), scalar, nil, nil, v, "free-legacy"); e != nil {
		t.Fatal("legacy free", e)
	}
}
