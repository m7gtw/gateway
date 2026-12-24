package store

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
)

// Entitlement-protected reads keep user, membership, effective plan and prompt
// selection on one MVCC snapshot. Concurrent updates to locked identity/team
// rows can cause serialization failure, which the API treats as unavailable.
func beginScopedPromptRead(ctx context.Context, pool *pgxpool.Pool, entitlements bool) (pgx.Tx, error) {
	options := pgx.TxOptions{}
	if entitlements {
		options.IsoLevel = pgx.RepeatableRead
	}
	return pool.BeginTx(ctx, options)
}

// Filter the already locked memberships in one bounded query. Never load a
// global entitlement catalog for a scoped reader or make one query per team.
// Overrides take precedence; a tombstone restores YAML or denies when absent.
func entitledPromptTeams(ctx context.Context, tx pgx.Tx, teams []string, base config.PlanEntitlementsConfig) ([]string, error) {
	if !base.FeatureCeilings {
		return entitledResourceTeams(ctx, tx, teams, base, "prompt_scoped_read")
	}
	rows, err := queryEntitlementRights(ctx, tx, teams, base, []string{"prompt_scoped_read", "prompt_registry"})
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var team, right string
		if err = rows.Scan(&team, &right); err != nil {
			return nil, err
		}
		counts[team]++
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	out := []string{}
	for _, team := range teams {
		if counts[team] == 2 {
			out = append(out, team)
		}
	}
	return out, nil
}

// Resource rights are a ceiling on the already authenticated memberships. The
// two current callers are prompt reads and skill distribution grants.
type entitlementQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// These are installation-wide policy checks. Disabled bindings and bindings
// retained after an owner is trashed still configure enforcement. Only an
// entitlement change may remove that configuration.
const storedTeamPlanBinding = `EXISTS (SELECT 1 FROM gateway_team_entitlements WHERE is_override)`
const storedOrganizationPlanBinding = `EXISTS (SELECT 1 FROM gateway_organization_entitlements WHERE is_override)`

func (s *Store) PlanBindingStatus(ctx context.Context, base config.PlanEntitlementsConfig) (teamBound, organizationBound bool, err error) {
	return planBindingStatus(ctx, s.pool, base)
}

type entitlementRowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func planBindingStatus(ctx context.Context, db entitlementRowQuerier, base config.PlanEntitlementsConfig) (teamBound, organizationBound bool, err error) {
	err = db.QueryRow(ctx, `SELECT $1::boolean OR `+storedTeamPlanBinding+
		`, $2::boolean OR `+storedOrganizationPlanBinding,
		len(base.TeamBindings) != 0, len(base.OrganizationBindings) != 0).Scan(&teamBound, &organizationBound)
	return teamBound, organizationBound, err
}

func plansUnbound(ctx context.Context, db entitlementRowQuerier, base config.PlanEntitlementsConfig) (bool, error) {
	if !base.UnboundPlansInert || len(base.TeamBindings) != 0 || base.OrganizationCeilings && len(base.OrganizationBindings) != 0 {
		return false, nil
	}
	teamBound, orgBound, err := planBindingStatus(ctx, db, base)
	return !teamBound && !(base.OrganizationCeilings && orgBound), err
}

func entitledResourceTeams(ctx context.Context, tx entitlementQuerier, teams []string, base config.PlanEntitlementsConfig, right string) ([]string, error) {
	rows, err := queryEntitlementRights(ctx, tx, teams, base, []string{right})
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	allowed := []string{}
	for rows.Next() {
		var id, granted string
		if err = rows.Scan(&id, &granted); err != nil {
			return nil, err
		}
		allowed = append(allowed, id)
	}
	return allowed, rows.Err()
}

func queryEntitlementRights(ctx context.Context, tx entitlementQuerier, teams []string, base config.PlanEntitlementsConfig, rights []string) (pgx.Rows, error) {
	for _, right := range rights {
		if !config.ValidEntitlementRight(right) {
			return nil, ErrEntitlementUnavailable
		}
	}
	bindings := map[string]config.TeamPlanBinding{}
	plans := map[string]config.EntitlementPlan{}
	members := map[string]bool{}
	for _, team := range teams {
		members[team] = true
	}
	for _, binding := range base.TeamBindings {
		if members[binding.TeamID] {
			bindings[binding.TeamID] = binding
		}
	}
	for _, plan := range base.Plans {
		plans[plan.ID] = plan
	}
	bindingJSON, err := json.Marshal(bindings)
	if err != nil {
		return nil, err
	}
	planJSON, err := json.Marshal(plans)
	if err != nil {
		return nil, err
	}
	// One statement owns team, organization and both effective plan snapshots.
	memberSQL := `SELECT t.id AS team_id,t.organization_id FROM unnest($1::text[]) AS requested(team_id) JOIN gateway_teams t ON t.id=requested.team_id WHERE t.deleted_at IS NULL`
	orgCTE, orgPredicate := "", ""
	configured := storedTeamPlanBinding
	args := []any{teams, bindingJSON, planJSON, rights, config.EntitlementRights()}
	if base.OrganizationCeilings {
		configured += ` OR ` + storedOrganizationPlanBinding
		memberSQL = `SELECT t.id AS team_id,t.organization_id FROM unnest($1::text[]) AS requested(team_id) JOIN gateway_teams t ON t.id=requested.team_id JOIN gateway_organizations o ON o.id=t.organization_id AND o.deleted_at IS NULL WHERE t.deleted_at IS NULL`
		orgs := map[string]config.OrganizationPlanBinding{}
		for _, binding := range base.OrganizationBindings {
			orgs[binding.OrganizationID] = binding
		}
		raw, e := json.Marshal(orgs)
		if e != nil {
			return nil, e
		}
		args = append(args, raw)
		orgCTE = `, organization_bindings AS (
 SELECT m.team_id,m.organization_id,
 coalesce(b.is_override,false) OR ($6::jsonb ? m.organization_id) AS assigned,
 CASE WHEN coalesce(b.is_override,false) THEN b.body ELSE $6::jsonb->m.organization_id END binding
 FROM members m LEFT JOIN gateway_organization_entitlements b USING(organization_id)
 ), organization_plans AS (
 SELECT b.team_id,b.organization_id,b.assigned,b.binding,
 CASE WHEN coalesce(p.is_override,false) THEN p.body ELSE $3::jsonb->(b.binding->>'plan_id') END body
 FROM organization_bindings b LEFT JOIN gateway_entitlement_plans p ON p.id=b.binding->>'plan_id'
 )`
		orgValid := strings.ReplaceAll(validEntitlementRightsSQL, "'team_id'", "'organization_id'")
		orgValid += ` AND jsonb_typeof(binding)='object' AND NOT EXISTS (
          SELECT 1 FROM jsonb_object_keys(CASE WHEN jsonb_typeof(binding)='object' THEN binding ELSE '{}'::jsonb END) AS field(key)
          WHERE key NOT IN ('organization_id','plan_id','disabled'))`

		orgPredicate = ` AND team_id IN (SELECT team_id FROM organization_plans WHERE NOT assigned OR coalesce(
 binding->>'organization_id'=organization_id AND body->>'id'=binding->>'plan_id'
 AND coalesce(binding->'disabled','false'::jsonb)='false'::jsonb
 AND coalesce(body->'disabled','false'::jsonb)='false'::jsonb
 AND (` + orgValid + `) AND (body->'rights' @> jsonb_build_array(requested_right)),false))`
	}
	// Evaluate activation and grants in the same statement so the first
	// committed assignment closes admission for unbound teams immediately.
	predicate := `coalesce(coalesce(binding->'disabled','false'::jsonb)='false'::jsonb
 AND coalesce(body->'disabled','false'::jsonb)='false'::jsonb
 AND binding->>'team_id'=team_id AND body->>'id'=binding->>'plan_id'
 AND (` + validEntitlementRightsSQL + `)
 AND (body->'rights' @> jsonb_build_array(requested_right)),false)` + orgPredicate
	if base.UnboundPlansInert && len(base.TeamBindings) == 0 && !(base.OrganizationCeilings && len(base.OrganizationBindings) != 0) {
		predicate = `NOT (` + configured + `) OR (` + predicate + `)`
	}
	query := `WITH members AS (` + memberSQL + `), bindings AS (
 SELECT team_id, CASE WHEN coalesce(b.is_override,false) THEN b.body ELSE $2::jsonb->team_id END body
 FROM members LEFT JOIN gateway_team_entitlements b USING(team_id)
 ), plans AS (
 SELECT b.team_id, b.body AS binding,
 CASE WHEN coalesce(p.is_override,false) THEN p.body ELSE $3::jsonb->(b.body->>'plan_id') END body
 FROM bindings b LEFT JOIN gateway_entitlement_plans p ON p.id=b.body->>'plan_id'
 ), requested_rights AS (SELECT unnest($4::text[]) AS requested_right)` + orgCTE + ` SELECT team_id,requested_right FROM plans CROSS JOIN requested_rights
 WHERE ` + predicate + ` ORDER BY team_id,requested_right`
	return tx.Query(ctx, query, args...)
}

// TeamEntitlementRights is one coherent admission snapshot, never a TTL grant cache.
func (s *Store) TeamEntitlementRights(ctx context.Context, base config.PlanEntitlementsConfig, team string) ([]string, error) {
	if team == "" {
		unbound, err := plansUnbound(ctx, s.pool, base)
		if err != nil || !unbound {
			return nil, err
		}
		return config.EntitlementRights(), nil
	}
	rows, err := queryEntitlementRights(ctx, s.pool, []string{team}, base, config.EntitlementRights())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rights := []string{}
	for rows.Next() {
		var id, right string
		if err = rows.Scan(&id, &right); err != nil {
			return nil, err
		}
		rights = append(rights, right)
	}
	return rights, rows.Err()
}

func (s *Store) TeamFeatureAccess(ctx context.Context, base config.PlanEntitlementsConfig, teams []string) (map[string][]string, error) {
	return teamFeatureAccess(ctx, s.pool, base, teams)
}

func teamFeatureAccess(ctx context.Context, db entitlementQuerier, base config.PlanEntitlementsConfig, teams []string) (map[string][]string, error) {
	rows, err := queryEntitlementRights(ctx, db, teams, base, config.EntitlementRights())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for _, team := range teams {
		out[team] = []string{}
	}
	for rows.Next() {
		var team, right string
		if err = rows.Scan(&team, &right); err != nil {
			return nil, err
		}
		out[team] = append(out[team], right)
	}
	return out, rows.Err()
}
