package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
)

var ErrEntitlementReferenced = identityrepo.ErrEntitlementReferenced
var ErrEntitlementLimit = identityrepo.ErrEntitlementLimit
var ErrEntitlementUnavailable = identityrepo.ErrEntitlementUnavailable

func entitlementWrite(ctx context.Context, tx pgx.Tx, userID string) error {
	role, err := authorizeScopedKey(ctx, tx, userID, "")
	if err != nil {
		return err
	}
	if role != "admin" {
		return ErrTeamForbidden
	}
	// Bootstrap and named writers share the same live-authority fence.
	_, err = tx.Exec(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`)
	return err
}
func entitlementLock(ctx context.Context, tx pgx.Tx) error {
	// All catalog writers, including boot adoption and feature transitions, use
	// control before the catalog advisory lock; never acquire it in reverse.
	if _, err := tx.Exec(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(714662125)`)
	return err
}
func entitlementAudit(ctx context.Context, tx pgx.Tx, action, id, requestID string, version int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, id, auditActor(ctx), requestID, version)
	return err
}
func (s *Store) SetEntitlementPlan(ctx context.Context, base config.PlanEntitlementsConfig, in config.EntitlementPlan, expected int64, revert bool, userID, requestID string) (int64, error) {
	if expected < 0 || !config.ValidEntitlementID(in.ID) {
		return 0, ErrConflict
	}
	if !revert {
		if err := in.Validate(); err != nil {
			return 0, err
		}
		in.Rights = append([]string{}, in.Rights...)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err = entitlementWrite(ctx, tx, userID); err != nil {
		return 0, err
	}
	if err = entitlementLock(ctx, tx); err != nil {
		return 0, err
	}
	// Dormant organization assignments still protect their referenced plans.
	catalogBase := base
	catalogBase.OrganizationCeilings = true
	catalog, err := entitlementsInTx(ctx, tx, catalogBase)
	if err != nil {
		return 0, err
	}
	var version int64
	var overriding, found bool
	for _, p := range catalog.Plans {
		if p.ID == in.ID {
			version = p.Version
			overriding = p.Source == "console"
			found = true
		}
	}
	if version != expected {
		return version, ErrConflict
	}
	if revert && !overriding {
		return version, ErrIdentityNotFound
	}
	if !found && len(catalog.Plans) >= config.MaxEntitlementPlans {
		return version, ErrEntitlementLimit
	}
	hasBase := false
	for _, p := range base.Plans {
		if p.ID == in.ID {
			hasBase = true
		}
	}
	if revert && !hasBase {
		for _, binding := range catalog.TeamBindings {
			if binding.Source != "none" && binding.PlanID == in.ID {
				return version, ErrEntitlementReferenced
			}
		}
		for _, binding := range catalog.OrganizationBindings {
			if binding.Source != "none" && binding.PlanID == in.ID {
				return version, ErrEntitlementReferenced
			}
		}

	}
	var beforeRights, afterRights []string
	for _, p := range catalog.Plans {
		if p.ID == in.ID && p.Source != "none" {
			beforeRights = activePlanRights(p.EntitlementPlan)
		}
	}
	if revert {
		for _, p := range base.Plans {
			if p.ID == in.ID {
				afterRights = activePlanRights(p)
			}
		}
	} else {
		afterRights = activePlanRights(in)
	}
	if err = checkEntitlementGrant(ctx, tx, beforeRights, afterRights); err != nil {
		return version, err
	}
	var raw any
	if !revert {
		encoded, e := json.Marshal(in)
		if e != nil {
			return 0, e
		}
		raw = encoded
	}
	version++
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_entitlement_plans(id,body,is_override,version) VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,is_override=EXCLUDED.is_override,version=EXCLUDED.version`, in.ID, raw, !revert, version); err != nil {
		return 0, err
	}
	action := "entitlement_plan.set"
	if revert {
		action = "entitlement_plan.revert"
	}
	if err = entitlementAudit(ctx, tx, action, in.ID, requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
func (s *Store) SetTeamEntitlement(ctx context.Context, base config.PlanEntitlementsConfig, in config.TeamPlanBinding, expected int64, revert bool, userID, requestID string) (int64, error) {
	if expected < 0 || !config.ValidEntitlementTeamID(in.TeamID) {
		return 0, ErrConflict
	}
	if !revert {
		if err := in.Validate(); err != nil {
			return 0, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err = entitlementWrite(ctx, tx, userID); err != nil {
		return 0, err
	}
	var active bool
	if err = tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_teams WHERE id=$1 FOR UPDATE`, in.TeamID).Scan(&active); errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrIdentityNotFound
	} else if err != nil {
		return 0, err
	}
	if !active && !revert {
		return 0, ErrIdentityNotFound
	}
	if err = entitlementLock(ctx, tx); err != nil {
		return 0, err
	}
	catalog, err := entitlementsInTx(ctx, tx, base)
	if err != nil {
		return 0, err
	}
	var version int64
	var overriding, found bool
	for _, b := range catalog.TeamBindings {
		if b.TeamID == in.TeamID {
			version = b.Version
			overriding = b.Source == "console"
			found = true
		}
	}
	if version != expected {
		return version, ErrConflict
	}
	if revert && !overriding {
		return version, ErrIdentityNotFound
	}
	if !found {
		// Tombstones and deleted teams still consume capacity to bound persistent state.
		ids := make([]string, 0, len(base.TeamBindings))
		for _, b := range base.TeamBindings {
			ids = append(ids, b.TeamID)
		}
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_team_entitlements WHERE NOT(team_id=ANY($1::text[]))`, ids).Scan(&count); err != nil {
			return 0, err
		}
		if count+len(base.TeamBindings) >= config.MaxEntitlementBindings {
			return version, ErrEntitlementLimit
		}
	}
	if !revert {
		available := false
		for _, p := range catalog.Plans {
			if p.ID == in.PlanID && p.Source != "none" && (!p.Disabled || in.Disabled) {
				available = true
			}
		}
		if !available {
			return version, ErrEntitlementUnavailable
		}
	}
	var beforeRights, afterRights []string
	for _, b := range catalog.TeamBindings {
		if b.TeamID == in.TeamID && b.Source != "none" {
			beforeRights = assignedPlanRights(catalog.Plans, b.PlanID, b.Disabled)
		}
	}
	if revert {
		for _, b := range base.TeamBindings {
			if b.TeamID == in.TeamID {
				afterRights = assignedPlanRights(catalog.Plans, b.PlanID, b.Disabled)
			}
		}
	} else {
		afterRights = assignedPlanRights(catalog.Plans, in.PlanID, in.Disabled)
	}
	if err = checkEntitlementGrant(ctx, tx, beforeRights, afterRights); err != nil {
		return version, err
	}
	var raw any
	if !revert {
		encoded, e := json.Marshal(in)
		if e != nil {
			return 0, e
		}
		raw = encoded
	}
	version++
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_team_entitlements(team_id,body,is_override,version) VALUES($1,$2,$3,$4) ON CONFLICT(team_id) DO UPDATE SET body=EXCLUDED.body,is_override=EXCLUDED.is_override,version=EXCLUDED.version`, in.TeamID, raw, !revert, version); err != nil {
		return 0, err
	}
	action := "team_entitlement.set"
	if revert {
		if err = checkLastPlanBindingRemoval(ctx, tx, base); err != nil {
			return 0, err
		}
		action = "team_entitlement.revert"
	}
	if err = entitlementAudit(ctx, tx, action, in.TeamID, requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
