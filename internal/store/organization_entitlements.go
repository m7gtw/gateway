package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
)

type OrganizationEntitlementView = identityrepo.OrganizationEntitlementView

func migrateOrganizationEntitlements(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_organization_entitlements(
 organization_id TEXT PRIMARY KEY REFERENCES gateway_organizations(id), body JSONB,
 is_override BOOLEAN NOT NULL, version BIGINT NOT NULL CHECK(version>0),
 CHECK((is_override AND body IS NOT NULL AND jsonb_typeof(body)='object') OR (NOT is_override AND body IS NULL)));
 INSERT INTO gateway_schema_migrations(version) VALUES(103)`)
	return err
}

func organizationEntitlementsInTx(ctx context.Context, tx pgx.Tx, base config.PlanEntitlementsConfig) ([]OrganizationEntitlementView, error) {
	bindings := map[string]OrganizationEntitlementView{}
	for _, b := range base.OrganizationBindings {
		bindings[b.OrganizationID] = OrganizationEntitlementView{OrganizationPlanBinding: b, Source: "yaml"}
	}
	rows, err := tx.Query(ctx, `SELECT organization_id,body,is_override,version FROM gateway_organization_entitlements ORDER BY organization_id LIMIT 5001`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		var override bool
		var version int64
		if err = rows.Scan(&id, &raw, &override, &version); err != nil {
			return nil, err
		}
		b, exists := bindings[id]
		if override {
			b.OrganizationPlanBinding = config.OrganizationPlanBinding{}
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(raw, &fields); err != nil || fields == nil {
				return nil, fmt.Errorf("invalid stored organization entitlement")
			}
			for key, value := range fields {
				if key != "organization_id" && key != "plan_id" && key != "disabled" {
					return nil, fmt.Errorf("noncanonical stored organization entitlement")
				}
				if key == "disabled" && !bytes.Equal(value, []byte("true")) && !bytes.Equal(value, []byte("false")) {
					return nil, fmt.Errorf("invalid stored organization entitlement state")
				}
			}
			if err = json.Unmarshal(raw, &b.OrganizationPlanBinding); err != nil {
				return nil, err
			}
			if b.OrganizationID != id || b.Validate() != nil {
				return nil, fmt.Errorf("invalid stored organization entitlement")
			}
			b.Source = "console"
		} else if !exists {
			b.OrganizationPlanBinding = config.OrganizationPlanBinding{OrganizationID: id, Disabled: true}
			b.Source = "none"
		}
		b.Version = version
		bindings[id] = b
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(bindings) > config.MaxEntitlementBindings {
		return nil, ErrEntitlementLimit
	}
	out := make([]OrganizationEntitlementView, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OrganizationID < out[j].OrganizationID })
	return out, nil
}

// Lock identity before organization before the catalog lock. Organization
// deletion takes the same row lock; plan writes never acquire it in reverse.
func (s *Store) SetOrganizationEntitlement(ctx context.Context, base config.PlanEntitlementsConfig, in config.OrganizationPlanBinding, expected int64, revert bool, userID, requestID string) (int64, error) {
	if !base.OrganizationCeilings {
		return 0, ErrEntitlementUnavailable
	}
	if expected < 0 || !config.ValidEntitlementTeamID(in.OrganizationID) {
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
	if err = tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_organizations WHERE id=$1 FOR UPDATE`, in.OrganizationID).Scan(&active); errors.Is(err, pgx.ErrNoRows) {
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
	for _, b := range catalog.OrganizationBindings {
		if b.OrganizationID == in.OrganizationID {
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
		ids := make([]string, 0, len(base.OrganizationBindings))
		for _, b := range base.OrganizationBindings {
			ids = append(ids, b.OrganizationID)
		}
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_organization_entitlements WHERE NOT(organization_id=ANY($1::text[]))`, ids).Scan(&count); err != nil {
			return 0, err
		}
		if count+len(base.OrganizationBindings) >= config.MaxEntitlementBindings {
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
	beforeRights, afterRights := config.EntitlementRights(), config.EntitlementRights()
	for _, b := range catalog.OrganizationBindings {
		if b.OrganizationID == in.OrganizationID && b.Source != "none" {
			beforeRights = assignedPlanRights(catalog.Plans, b.PlanID, b.Disabled)
		}
	}
	if revert {
		for _, b := range base.OrganizationBindings {
			if b.OrganizationID == in.OrganizationID {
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
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_organization_entitlements(organization_id,body,is_override,version) VALUES($1,$2,$3,$4) ON CONFLICT(organization_id) DO UPDATE SET body=EXCLUDED.body,is_override=EXCLUDED.is_override,version=EXCLUDED.version`, in.OrganizationID, raw, !revert, version); err != nil {
		return 0, err
	}
	action := "organization_entitlement.set"
	if revert {
		if err = checkLastPlanBindingRemoval(ctx, tx, base); err != nil {
			return 0, err
		}
		action = "organization_entitlement.revert"
	}
	if err = entitlementAudit(ctx, tx, action, in.OrganizationID, requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// OrganizationFeatureRights is what an organization's own plan includes: the
// rights of the enabled plan its enabled binding names, read in one
// snapshot. Rows belong to the organization they were recorded in, so this
// plan, as it is now, governs a read of them made through the organization
// (an organization administrator reading what a team recorded there before
// it moved away): no team's plan can, the team's plan is another
// organization's by then. Once plan enforcement is configured, an
// organization without an enabled plan has no rights for these reads.
func (s *Store) OrganizationFeatureRights(ctx context.Context, base config.PlanEntitlementsConfig, organization string) (map[string]bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rights, err := organizationFeatureRights(ctx, tx, base, organization)
	if err != nil {
		return nil, err
	}
	return rights, tx.Commit(ctx)
}

func organizationFeatureRights(ctx context.Context, tx pgx.Tx, base config.PlanEntitlementsConfig, organization string) (map[string]bool, error) {
	rights := map[string]bool{}
	if organization == "" {
		return rights, nil
	}
	var active bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_organizations WHERE id=$1 AND deleted_at IS NULL)`, organization).Scan(&active)
	if err != nil || !active {
		return rights, err
	}
	unbound, err := plansUnbound(ctx, tx, base)
	if err != nil {
		return nil, err
	}
	if unbound {
		for _, right := range config.EntitlementRights() {
			rights[right] = true
		}
		return rights, nil
	}
	if !base.OrganizationCeilings {
		return rights, nil
	}
	catalog, err := entitlementsInTx(ctx, tx, base)
	if err != nil {
		return nil, err
	}
	for _, binding := range catalog.OrganizationBindings {
		if binding.OrganizationID != organization || binding.Disabled || binding.Source == "none" {
			continue
		}
		for _, plan := range catalog.Plans {
			if plan.ID == binding.PlanID && !plan.Disabled {
				for _, right := range plan.Rights {
					rights[right] = true
				}
			}
		}
	}
	return rights, nil
}

// ScopedPlanRights keeps both halves of an organization administrator's
// projection on one snapshot, including the first and last binding.
func (s *Store) ScopedPlanRights(ctx context.Context, base config.PlanEntitlementsConfig, teams []string, organization string) (map[string][]string, map[string]bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	teamRights, err := teamFeatureAccess(ctx, tx, base, teams)
	if err != nil {
		return nil, nil, err
	}
	orgRights, err := organizationFeatureRights(ctx, tx, base, organization)
	if err != nil {
		return nil, nil, err
	}
	return teamRights, orgRights, tx.Commit(ctx)
}
