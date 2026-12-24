package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrEntitlementLicense = errors.New("new classified plan grant requires enterprise activation")

type entitlementGrantKey struct{}
type EntitlementGrantGuard func(before, after []string) error
type entitlementGrantVersion struct {
	version    int64
	trial      string
	classified []string
}
type entitlementGrantVersionKey struct{}

func WithEntitlementGrantVersion(ctx context.Context, version int64, trial string, classified ...string) context.Context {
	return context.WithValue(ctx, entitlementGrantVersionKey{}, entitlementGrantVersion{version: version, trial: trial, classified: append([]string{}, classified...)})
}

func WithEntitlementGrantGuard(ctx context.Context, guard EntitlementGrantGuard) context.Context {
	return context.WithValue(ctx, entitlementGrantKey{}, guard)
}
func checkEntitlementGrant(ctx context.Context, tx pgx.Tx, before, after []string) error {
	if policy, ok := ctx.Value(entitlementGrantVersionKey{}).(entitlementGrantVersion); ok && classifiedGrantExpansion(before, after, policy.classified) {
		var version int64
		if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR SHARE`).Scan(&version); err != nil {
			return err
		}
		if version != policy.version {
			return ErrConflict
		}
		if policy.trial != "" {
			var status string
			if err := tx.QueryRow(ctx, `SELECT status FROM gateway_license_trials WHERE license_id=$1 FOR SHARE`, policy.trial).Scan(&status); err != nil {
				return err
			}
			if status != "valid" {
				return ErrEntitlementLicense
			}
		}
	}
	if guard, ok := ctx.Value(entitlementGrantKey{}).(EntitlementGrantGuard); ok {
		return guard(append([]string{}, before...), append([]string{}, after...))
	}
	return nil
}

// The last binding's removal restores access for previously unbound teams.
// Check the installation-wide expansion even if the removed binding held
// every right. Call under the entitlement mutation lock.
func checkLastPlanBindingRemoval(ctx context.Context, tx pgx.Tx, base config.PlanEntitlementsConfig) error {
	unbound, err := plansUnbound(ctx, tx, base)
	if err != nil || !unbound {
		return err
	}
	return checkEntitlementGrant(ctx, tx, nil, config.EntitlementRights())
}
func activePlanRights(plan config.EntitlementPlan) []string {
	if plan.Disabled {
		return nil
	}
	return plan.Rights
}
func assignedPlanRights(plans []EntitlementPlanView, id string, disabled bool) []string {
	if disabled {
		return nil
	}
	for _, p := range plans {
		if p.ID == id && p.Source != "none" {
			return activePlanRights(p.EntitlementPlan)
		}
	}
	return nil
}
func basePlanViews(base config.PlanEntitlementsConfig) []EntitlementPlanView {
	out := make([]EntitlementPlanView, 0, len(base.Plans))
	for _, p := range base.Plans {
		out = append(out, EntitlementPlanView{EntitlementPlan: p, Source: "yaml"})
	}
	return out
}

func migrateEntitlementBaseApproval(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_entitlement_base_approval(singleton BOOLEAN PRIMARY KEY DEFAULT true CHECK(singleton),fingerprint TEXT NOT NULL CHECK(fingerprint ~ '^[a-f0-9]{64}$'),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object'),feature_grants TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(feature_grants)<=512),version BIGINT NOT NULL CHECK(version>0));INSERT INTO gateway_schema_migrations(version) VALUES(104)`)
	return err
}

// YAML is a new-grant boundary too. An approved baseline survives restarts and
// expiry, while a changed baseline is compared atomically before publication.
func (s *Store) ApproveEntitlementBase(ctx context.Context, base config.PlanEntitlementsConfig, features ...string) error {
	if err := base.Validate(); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = entitlementLock(ctx, tx); err != nil {
		return err
	}
	if err = approveEntitlementBaseInTx(ctx, tx, base, "startup.entitlements", features); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type approvedEntitlementBase struct {
	config.PlanEntitlementsConfig
	OrganizationCeilings *bool `json:"organization_ceilings_enabled,omitempty"`
}

func approveEntitlementBaseInTx(ctx context.Context, tx pgx.Tx, base config.PlanEntitlementsConfig, requestID string, features []string) error {
	if err := base.Validate(); err != nil {
		return err
	}
	var err error
	var approval approvedEntitlementBase
	var priorFeatures []string
	var raw []byte
	var fingerprint string
	var version int64
	err = tx.QueryRow(ctx, `SELECT fingerprint,body,version,feature_grants FROM gateway_entitlement_base_approval WHERE singleton FOR UPDATE`).Scan(&fingerprint, &raw, &version, &priorFeatures)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &approval); err != nil {
			return err
		}
		if err = approval.Validate(); err != nil {
			return err
		}
		if approval.Fingerprint() != fingerprint {
			return ErrConflict
		}
	}
	previous := approval.PlanEntitlementsConfig
	previousOrgCeilings := slices.Contains(priorFeatures, config.OrganizationPlanEntitlementsFlag)
	if approval.OrganizationCeilings != nil {
		previousOrgCeilings = *approval.OrganizationCeilings
	}
	features = append([]string{}, features...)
	slices.Sort(features)
	priorFeatures = append([]string{}, priorFeatures...)
	slices.Sort(priorFeatures)
	if err = checkEntitlementGrant(ctx, tx, priorFeatures, features); err != nil {
		return err
	}
	if fingerprint == base.Fingerprint() && slices.Equal(priorFeatures, features) &&
		approval.OrganizationCeilings != nil && previousOrgCeilings == base.OrganizationCeilings {
		return nil
	}
	if len(raw) != 0 && base.UnboundPlansInert {
		teamBound, orgBound, err := planBindingStatus(ctx, tx, previous)
		if err != nil {
			return err
		}
		if teamBound || previousOrgCeilings && orgBound {
			if err := checkLastPlanBindingRemoval(ctx, tx, base); err != nil {
				return err
			}
		}
	}
	beforePlans := basePlanViews(previous)
	afterPlans := basePlanViews(base)
	for _, after := range base.Plans {
		var before []string
		for _, p := range previous.Plans {
			if p.ID == after.ID {
				before = activePlanRights(p)
			}
		}
		if err = checkEntitlementGrant(ctx, tx, before, activePlanRights(after)); err != nil {
			return err
		}
	}
	for _, after := range base.TeamBindings {
		var before []string
		for _, b := range previous.TeamBindings {
			if b.TeamID == after.TeamID {
				before = assignedPlanRights(beforePlans, b.PlanID, b.Disabled)
			}
		}
		if err = checkEntitlementGrant(ctx, tx, before, assignedPlanRights(afterPlans, after.PlanID, after.Disabled)); err != nil {
			return err
		}
	}
	orgIDs := map[string]bool{}
	for _, b := range previous.OrganizationBindings {
		orgIDs[b.OrganizationID] = true
	}
	for _, b := range base.OrganizationBindings {
		orgIDs[b.OrganizationID] = true
	}
	for id := range orgIDs {
		before, after := config.EntitlementRights(), config.EntitlementRights()
		for _, b := range previous.OrganizationBindings {
			if b.OrganizationID == id {
				before = assignedPlanRights(beforePlans, b.PlanID, b.Disabled)
			}
		}
		for _, b := range base.OrganizationBindings {
			if b.OrganizationID == id {
				after = assignedPlanRights(afterPlans, b.PlanID, b.Disabled)
			}
		}
		if err = checkEntitlementGrant(ctx, tx, before, after); err != nil {
			return err
		}
	}
	raw, err = json.Marshal(approvedEntitlementBase{
		PlanEntitlementsConfig: base,
		OrganizationCeilings:   &base.OrganizationCeilings,
	})
	if err != nil {
		return err
	}
	version++
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_entitlement_base_approval(singleton,fingerprint,body,version,feature_grants) VALUES(true,$1,$2,$3,$4) ON CONFLICT(singleton) DO UPDATE SET fingerprint=EXCLUDED.fingerprint,body=EXCLUDED.body,version=EXCLUDED.version,feature_grants=EXCLUDED.feature_grants`, base.Fingerprint(), raw, version, features); err != nil {
		return err
	}
	if err = entitlementAudit(ctx, tx, "entitlement_base.approve", "yaml_base", requestID, version); err != nil {
		return err
	}
	return nil
}

func classifiedGrantExpansion(before, after, classified []string) bool {
	prior := map[string]bool{}
	for _, id := range before {
		prior[id] = true
	}
	selected := map[string]bool{}
	for _, id := range classified {
		selected[id] = true
	}
	for _, id := range after {
		if !prior[id] && (len(classified) == 0 || selected[id]) {
			return true
		}
	}
	return false
}

type featureGrantCandidateKey struct{}
type featureGrantCandidate struct {
	base          *config.PlanEntitlementsConfig
	before, after []string
	features      []string
}

func WithFeatureGrantCandidate(ctx context.Context, base *config.PlanEntitlementsConfig, before, after []string, features ...string) context.Context {
	return context.WithValue(ctx, featureGrantCandidateKey{}, featureGrantCandidate{base: base, before: append([]string{}, before...), after: append([]string{}, after...), features: append([]string{}, features...)})
}
