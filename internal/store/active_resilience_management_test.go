package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"strings"
	"testing"
)

func TestActiveResiliencePolicyLicenseCASAndLiveOperatorPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	user, e := s.CreateConsoleUser(ctx, "Resilience operator", "operator", nil, []byte(strings.Repeat("r", 32)), "bootstrap_admin", "create-resilience-op")
	if e != nil {
		t.Fatal(e)
	}
	var v int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&v); e != nil {
		t.Fatal(e)
	}
	n := 3
	p := config.ResiliencyConfig{CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: &n, OpenDuration: "30s"}}
	health := p
	health.HealthChecks = &config.HealthChecksConfig{}
	shared := p
	shared.SharedCircuit = &config.SharedCircuitConfig{}
	guard := func(actor string, version int64, base ResiliencePolicyPresence, denied string) context.Context {
		c := WithEntitlementGrantGuard(WithAuditActor(ctx, actor), func(_, actions []string) error {
			if slices.Contains(actions, denied) {
				return ErrEntitlementLicense
			}
			return nil
		})
		return WithResiliencePolicyMutation(WithEntitlementGrantVersion(c, version, "", denied), version, base)
	}
	if _, e = s.SetResiliency(guard(user.ID, v, ResiliencePolicyPresence{}, "health_based_routing"), &health, v, "deny-default-health"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("explicit defaults bypass", e)
	}
	if _, e = s.SetResiliency(guard(user.ID, v, ResiliencePolicyPresence{}, "shared_circuit_breaker"), &shared, v, "deny-shared"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("shared bypass", e)
	}
	for _, value := range []config.ResiliencyConfig{{CircuitBreaker: p.CircuitBreaker, StateRetention: "24h"}, {CircuitBreaker: p.CircuitBreaker, StateTimeout: "2s"}} {
		for _, feature := range []string{"active_health_checks", "health_based_routing", "shared_circuit_breaker"} {
			if _, e = s.SetResiliency(guard(user.ID, v, ResiliencePolicyPresence{}, feature), &value, v, "deny-state"); !errors.Is(e, ErrEntitlementLicense) {
				t.Fatal("state policy bypass", feature, e)
			}
		}
	}
	v, e = s.SetResiliency(guard(user.ID, v, ResiliencePolicyPresence{}, ""), &health, v, "operator-health")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SetResiliency(guard(user.ID, v, ResiliencePolicyPresence{}, "active_health_checks"), &p, v, "deny-clear"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("before union", e)
	}
	if _, e = s.SetResiliency(guard(user.ID, v, ResiliencePolicyPresence{}, "health_based_routing"), nil, v, "deny-revert"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("DELETE union", e)
	}
	if _, e = s.SetResiliency(guard(user.ID, v-1, ResiliencePolicyPresence{}, ""), &p, v, "stale-free"); !errors.Is(e, ErrConflict) {
		t.Fatal("captured CAS", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_console_users SET role='viewer' WHERE id=$1`, user.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.SetResiliency(guard(user.ID, v, ResiliencePolicyPresence{}, ""), &p, v, "demoted"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("live role", e)
	}
	trial, e := s.ObserveTrial(ctx, trialClaims("resilience-terminal"), strings.Repeat("a", 64), "activate")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id=$1`, trial.LicenseID); e != nil {
		t.Fatal(e)
	}
	terminal := WithEntitlementGrantVersion(guard("bootstrap_admin", v, ResiliencePolicyPresence{}, ""), v, trial.LicenseID, "active_health_checks")
	if _, e = s.SetResiliency(terminal, &health, v, "terminal"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("terminal", e)
	}
	v, e = s.SetResiliency(guard("bootstrap_admin", v, ResiliencePolicyPresence{}, ""), &p, v, "clear-authorized")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SetResiliency(guard("bootstrap_admin", v, ResiliencePolicyPresence{}, "active_health_checks"), &p, v, "free-legacy"); e != nil {
		t.Fatal("legacy free", e)
	}
}
