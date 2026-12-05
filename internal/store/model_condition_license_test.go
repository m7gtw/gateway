package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"strings"
	"testing"
)

func TestTargetWhenModelLicenseAndLiveOperatorPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	operator, e := s.CreateConsoleUser(ctx, "Model operator", "operator", nil, []byte(strings.Repeat("o", 32)), "bootstrap_admin", "create-operator")
	if e != nil {
		t.Fatal(e)
	}
	var version int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); e != nil {
		t.Fatal(e)
	}
	model := config.Model{ID: "test_model", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "openai", Model: "exact"}}}
	version, e = s.UpsertModel(ctx, model, version, "seed-model")
	if e != nil {
		t.Fatal(e)
	}
	guard := func(actor string, v int64, before, after, deny bool) context.Context {
		c := WithAuditActor(ctx, actor)
		c = WithEntitlementGrantGuard(c, func(_, actions []string) error {
			if deny && slices.Contains(actions, "conditional_routing") {
				return ErrEntitlementLicense
			}
			return nil
		})
		return WithTargetConditionMutation(WithEntitlementGrantVersion(c, v, "", "conditional_routing"), v, before, after)
	}
	version, e = s.UpsertModel(guard(operator.ID, version, false, false, true), model, version, "operator-legacy")
	if e != nil {
		t.Fatal("operatorlegacydenied", e)
	}
	conditioned := model
	conditioned.Targets = append([]config.Target{}, model.Targets...)
	conditioned.Targets[0].When = &config.TargetWhen{KeyIDs: []string{"foo/bar"}}
	if _, e = s.UpsertModel(guard(operator.ID, version, false, true, true), conditioned, version, "deny-add"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("newpredicatebypass", e)
	}
	version, e = s.UpsertModel(ctx, conditioned, version, "seed-condition")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.UpsertModel(guard(operator.ID, version, true, false, true), model, version, "deny-clear"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("removalbeforeunionbypass", e)
	}
	if _, e = s.DeleteModelOverride(guard(operator.ID, version, false, true, true), model.ID, version, false, "deny-yaml-restore"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("restorationafterunionbypass", e)
	}
	version, e = s.UpsertModel(guard(operator.ID, version, true, false, false), model, version, "authorized-clear")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_console_users SET role='viewer' WHERE id=$1`, operator.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.UpsertModel(guard(operator.ID, version, false, false, false), model, version, "demoted"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("livedemotionbypass", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_console_users SET role='operator' WHERE id=$1`, operator.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.UpsertModel(guard(operator.ID, version-1, false, false, false), model, version, "stale-free"); !errors.Is(e, ErrConflict) {
		t.Fatal("unconditionalversionfence", e)
	}
	trial, e := s.ObserveTrial(ctx, trialClaims("condition-model-terminal"), strings.Repeat("d", 64), "activate")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id=$1`, trial.LicenseID); e != nil {
		t.Fatal(e)
	}
	terminal := WithEntitlementGrantVersion(guard(operator.ID, version, false, true, false), version, trial.LicenseID, "conditional_routing")
	if _, e = s.UpsertModel(terminal, conditioned, version, "terminal"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("terminaltrialbypass", e)
	}
	var actual int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&actual); e != nil || actual != version {
		t.Fatal("deniedwritechangedstate", actual, version, e)
	}
}

func WithTargetConditionMutation(ctx context.Context, version int64, before, after bool) context.Context {
	return WithModelPolicyMutation(ctx, version, ModelPolicyPresence{ConditionalRouting: before}, ModelPolicyPresence{ConditionalRouting: after})
}
