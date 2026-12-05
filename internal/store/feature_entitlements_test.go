package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestFeatureGrantTransitionsAndYAMLApprovalPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, err := s.CreateTeam(ctx, "Grant owner", "grant-owner")
	if err != nil {
		t.Fatal(err)
	}
	permitted := true
	guard := func(before, after []string) error {
		if !permitted && slices.Contains(after, "semantic_cache") && !slices.Contains(before, "semantic_cache") {
			return ErrEntitlementLicense
		}
		return nil
	}
	ctx = WithEntitlementGrantGuard(ctx, guard)
	base := config.PlanEntitlementsConfig{OrganizationCeilings: true, Plans: []config.EntitlementPlan{{ID: "paid", Name: "Paid", Rights: []string{"semantic_cache"}}, {ID: "restricted", Name: "Restricted", Rights: []string{}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: team.ID, PlanID: "paid"}}, OrganizationBindings: []config.OrganizationPlanBinding{{OrganizationID: "org_default", PlanID: "restricted"}}}
	if err = s.ApproveEntitlementBase(ctx, base); err != nil {
		t.Fatal(err)
	}
	permitted = false
	if err = s.ApproveEntitlementBase(ctx, base); err != nil {
		t.Fatal("approved restart was blocked after expiry", err)
	}
	changed := base
	changed.OrganizationBindings = nil
	if err = s.ApproveEntitlementBase(ctx, changed); !errors.Is(err, ErrEntitlementLicense) {
		t.Fatal("removing YAML org ceiling restored classified rights", err)
	}
	var fingerprint string
	if err = s.pool.QueryRow(ctx, `SELECT fingerprint FROM gateway_entitlement_base_approval`).Scan(&fingerprint); err != nil || fingerprint != base.Fingerprint() {
		t.Fatal("rejected YAML changed approval", err)
	}
	plan := config.EntitlementPlan{ID: "new-paid", Name: "New paid", Rights: []string{"semantic_cache"}}
	if _, err = s.SetEntitlementPlan(ctx, base, plan, 0, false, "", "denied-plan"); !errors.Is(err, ErrEntitlementLicense) {
		t.Fatal("new classified plan accepted", err)
	}
	// A restrictive override is allowed, but reverting it to a broad YAML plan is a grant.
	if _, err = s.SetEntitlementPlan(ctx, base, config.EntitlementPlan{ID: "paid", Name: "Restricted override", Rights: []string{}}, 0, false, "", "restrict-plan"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetEntitlementPlan(ctx, base, config.EntitlementPlan{ID: "paid"}, 1, true, "", "revert-paid"); !errors.Is(err, ErrEntitlementLicense) {
		t.Fatal("plan revert bypassed licensing", err)
	}
	// Restore the old paid plan only while licensed, then exercise a new assignment.
	permitted = true
	if _, err = s.SetEntitlementPlan(ctx, base, config.EntitlementPlan{ID: "paid"}, 1, true, "", "licensed-revert"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetOrganizationEntitlement(ctx, base, config.OrganizationPlanBinding{OrganizationID: "org_default", PlanID: "restricted"}, 0, false, "", "restrict-org"); err != nil {
		t.Fatal(err)
	}
	permitted = false
	if _, err = s.SetOrganizationEntitlement(ctx, base, config.OrganizationPlanBinding{OrganizationID: "org_default"}, 1, true, "", "revert-org"); err != nil {
		t.Fatal("revert to equally restrictive YAML refused", err)
	}
	// Console-only assignment removal restores absence/unrestricted and is a grant.
	noOrgBase := base
	noOrgBase.OrganizationBindings = nil
	if _, err = s.SetOrganizationEntitlement(ctx, noOrgBase, config.OrganizationPlanBinding{OrganizationID: "org_default", PlanID: "restricted"}, 2, false, "", "restrict-no-yaml"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetOrganizationEntitlement(ctx, noOrgBase, config.OrganizationPlanBinding{OrganizationID: "org_default"}, 3, true, "", "remove-no-yaml"); !errors.Is(err, ErrEntitlementLicense) {
		t.Fatal("org removal restored classified rights", err)
	}
	var denied int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE request_id IN ('denied-plan','revert-paid','remove-no-yaml')`).Scan(&denied); err != nil || denied != 0 {
		t.Fatal("rejected transition left audit", err)
	}
}
func TestFeatureGrantControlVersionRefusesStaleLicensePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	var version int64
	if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	stale := WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(before, after []string) error { return nil }), version, "")
	cipher := []byte("synthetic encrypted state")
	if _, err := s.SetLicense(ctx, &cipher, version, "concurrent-license-change"); err != nil {
		t.Fatal(err)
	}
	plan := config.EntitlementPlan{ID: "new-plan", Name: "New plan", Rights: []string{"chat_completions"}}
	if _, err := s.SetEntitlementPlan(stale, config.PlanEntitlementsConfig{}, plan, 0, false, "", "stale-grant"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale activation authorized a new grant", err)
	}
	if _, err := s.TeamEntitlementRights(context.Background(), config.PlanEntitlementsConfig{}, "unknown"); err != nil {
		t.Fatal(err)
	}
}

func TestClassifiedFeatureActivationAndYAMLApprovalAreAtomicPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	permitted := false
	guard := func(before, after []string) error {
		if !permitted && slices.Contains(after, "semantic_cache") && !slices.Contains(before, "semantic_cache") {
			return ErrEntitlementLicense
		}
		return nil
	}
	base := config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "paid", Name: "Paid", Rights: []string{"semantic_cache"}}}}
	ctx = WithEntitlementGrantGuard(ctx, guard)
	ctx = WithFeatureGrantCandidate(ctx, &base, nil, nil)
	var version int64
	if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err := s.SetFeatureOverride(ctx, "plan_entitlements", &on, version, "denied-activation"); !errors.Is(err, ErrEntitlementLicense) {
		t.Fatal("activation committed before YAML admission", err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_feature_overrides WHERE id='plan_entitlements'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("denied flag persisted", err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_entitlement_base_approval`).Scan(&count); err != nil || count != 0 {
		t.Fatal("denied YAML approval persisted", err)
	}
	permitted = true
	next, err := s.SetFeatureOverride(ctx, "plan_entitlements", &on, version, "licensed-activation")
	if err != nil {
		t.Fatal(err)
	}
	permitted = false
	// Activating a classified target itself also checks the feature grant.
	activation := WithFeatureGrantCandidate(WithEntitlementGrantGuard(context.Background(), guard), &base, nil, []string{"semantic_cache"})
	if _, err = s.SetFeatureOverride(activation, "semantic_cache", &on, next, "denied-feature"); !errors.Is(err, ErrEntitlementLicense) {
		t.Fatal("classified flag bypassed grant guard", err)
	}
	// Restrictive recovery remains possible after activation expires.
	off := false
	recovery := WithFeatureGrantCandidate(WithEntitlementGrantGuard(context.Background(), guard), &base, []string{"semantic_cache"}, nil)
	if _, err = s.SetFeatureOverride(recovery, "semantic_cache", &off, next, "security-disable"); err != nil {
		t.Fatal("feature deactivation blocked", err)
	}
}
