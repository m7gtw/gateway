package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"strings"
	"testing"
)

func TestPassthroughModelPolicyLicenseAndLiveOperatorPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	operator, e := s.CreateConsoleUser(ctx, "Native action operator", "operator", nil, []byte(strings.Repeat("p", 32)), "bootstrap_admin", "create-op")
	if e != nil {
		t.Fatal(e)
	}
	var v int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&v); e != nil {
		t.Fatal(e)
	}
	p := config.Model{ID: "native-action", Capabilities: []string{"passthrough"}, Targets: []config.Target{{Provider: "openai", Model: "reported"}}, Passthrough: &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/action", UsageProfile: "none"}}
	guard := func(actor string, version int64, before, after ModelPolicyPresence, denied string) context.Context {
		c := WithEntitlementGrantGuard(WithAuditActor(ctx, actor), func(_, actions []string) error {
			if slices.Contains(actions, denied) {
				return ErrEntitlementLicense
			}
			return nil
		})
		return WithModelPolicyMutation(WithEntitlementGrantVersion(c, version, "", denied), version, before, after)
	}
	parent := ModelPolicyPresence{Passthrough: true}
	metered := ModelPolicyPresence{Passthrough: true, PassthroughUsage: true}
	empty := ModelPolicyPresence{}
	if _, e = s.UpsertModel(guard(operator.ID, v, empty, parent, "provider_passthrough"), p, v, "denied-add"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("add", e)
	}
	v, e = s.UpsertModel(guard(operator.ID, v, empty, parent, ""), p, v, "free-operator")
	if e != nil {
		t.Fatal(e)
	}
	normal := config.Model{ID: p.ID, Capabilities: []string{"chat"}, Targets: p.Targets}
	for _, next := range []ModelPolicyPresence{empty, parent, metered} {
		if _, e = s.UpsertModel(guard(operator.ID, v, parent, next, "provider_passthrough"), normal, v, "deny-union"); !errors.Is(e, ErrEntitlementLicense) {
			t.Fatal("union", e)
		}
	}
	if _, e = s.DeleteModelOverride(guard(operator.ID, v, parent, empty, "provider_passthrough"), p.ID, v, false, "deny-delete"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("delete", e)
	}
	if _, e = s.UpsertModel(guard(operator.ID, v, parent, metered, "provider_passthrough_usage"), p, v, "deny-usage"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("child", e)
	}
	if _, e = s.UpsertModel(guard(operator.ID, v-1, empty, empty, ""), normal, v, "stale"); !errors.Is(e, ErrConflict) {
		t.Fatal("captured version", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_console_users SET role='viewer' WHERE id=$1`, operator.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.UpsertModel(guard(operator.ID, v, parent, parent, ""), p, v, "demoted"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("live role", e)
	}
	trial, e := s.ObserveTrial(ctx, trialClaims("passthrough-terminal"), strings.Repeat("f", 64), "activate")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id=$1`, trial.LicenseID); e != nil {
		t.Fatal(e)
	}
	terminal := WithEntitlementGrantVersion(guard("bootstrap_admin", v, parent, parent, ""), v, trial.LicenseID, "provider_passthrough")
	if _, e = s.UpsertModel(terminal, p, v, "terminal"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("terminal trial", e)
	}
	free := config.Model{ID: "free-model", Capabilities: []string{"chat"}, Targets: p.Targets}
	if _, e = s.UpsertModel(guard("bootstrap_admin", v, empty, empty, "provider_passthrough"), free, v, "free-legacy"); e != nil {
		t.Fatal("legacy", e)
	}
}
