package store

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"sort"
)

type EntitlementPlanView = identityrepo.EntitlementPlanView
type TeamEntitlementView = identityrepo.TeamEntitlementView
type EntitlementCatalog = identityrepo.EntitlementCatalog

func (s *Store) Entitlements(ctx context.Context, base config.PlanEntitlementsConfig) (EntitlementCatalog, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return EntitlementCatalog{}, err
	}
	defer tx.Rollback(ctx)
	result, err := entitlementsInTx(ctx, tx, base)
	if err != nil {
		return result, err
	}
	return result, tx.Commit(ctx)
}
func entitlementsInTx(ctx context.Context, tx pgx.Tx, base config.PlanEntitlementsConfig) (EntitlementCatalog, error) {
	out := EntitlementCatalog{FeatureCatalog: config.FeaturePlanCatalog(), BaseFingerprint: base.Fingerprint(), Rights: config.EntitlementRights(), Plans: []EntitlementPlanView{}, TeamBindings: []TeamEntitlementView{}}
	plans, bindings := map[string]EntitlementPlanView{}, map[string]TeamEntitlementView{}
	for _, p := range base.Plans {
		p.Rights = append([]string{}, p.Rights...)
		plans[p.ID] = EntitlementPlanView{EntitlementPlan: p, Source: "yaml"}
	}
	for _, b := range base.TeamBindings {
		bindings[b.TeamID] = TeamEntitlementView{TeamPlanBinding: b, Source: "yaml"}
	}
	rows, err := tx.Query(ctx, `SELECT id,body,is_override,version FROM gateway_entitlement_plans ORDER BY id LIMIT 101`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		var raw []byte
		var override bool
		var version int64
		if err = rows.Scan(&id, &raw, &override, &version); err != nil {
			rows.Close()
			return out, err
		}
		p, ok := plans[id]
		if override {
			// Decode into fresh storage: JSON may reuse a slice from the YAML
			// plan and corrupt the immutable base on read or rollback.
			p.EntitlementPlan = config.EntitlementPlan{}
			if err = json.Unmarshal(raw, &p.EntitlementPlan); err != nil {
				rows.Close()
				return out, err
			}
			p.Source = "console"
		} else if !ok {
			p.EntitlementPlan = config.EntitlementPlan{ID: id, Name: id, Rights: []string{}, Disabled: true}
			p.Source = "none"
		}
		p.Version = version
		plans[id] = p
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	// Retained bindings still configure admission and need to be visible
	// to the global administrators who can revert them.
	rows, err = tx.Query(ctx, `SELECT team_id,body,is_override,version FROM gateway_team_entitlements ORDER BY team_id LIMIT 5001`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		var raw []byte
		var override bool
		var version int64
		if err = rows.Scan(&id, &raw, &override, &version); err != nil {
			rows.Close()
			return out, err
		}
		b, ok := bindings[id]
		if override {
			if err = json.Unmarshal(raw, &b.TeamPlanBinding); err != nil {
				rows.Close()
				return out, err
			}
			b.Source = "console"
		} else if !ok {
			b.TeamPlanBinding = config.TeamPlanBinding{TeamID: id, Disabled: true}
			b.Source = "none"
		}
		b.Version = version
		bindings[id] = b
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if len(plans) > config.MaxEntitlementPlans || len(bindings) > config.MaxEntitlementBindings {
		return out, fmt.Errorf("entitlement catalog capacity exceeded")
	}
	for _, p := range plans {
		if p.Rights == nil {
			p.Rights = []string{}
		}
		out.Plans = append(out.Plans, p)
	}
	for _, b := range bindings {
		out.TeamBindings = append(out.TeamBindings, b)
	}
	sort.Slice(out.Plans, func(i, j int) bool { return out.Plans[i].ID < out.Plans[j].ID })
	sort.Slice(out.TeamBindings, func(i, j int) bool { return out.TeamBindings[i].TeamID < out.TeamBindings[j].TeamID })
	if base.OrganizationCeilings {
		out.OrganizationBindings, err = organizationEntitlementsInTx(ctx, tx, base)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// Persisted JSON is an untrusted boundary even though normal writes validate
// it. The membership operator alone also matches object keys and scalar strings.
// Keep the finite array contract and identity coherent before granting a right.
const validEntitlementRightsSQL = `(NOT (binding ? 'disabled') OR jsonb_typeof(binding->'disabled')='boolean')
 AND (NOT (body ? 'disabled') OR jsonb_typeof(body->'disabled')='boolean')
 AND jsonb_typeof(binding->'team_id')='string'
 AND jsonb_typeof(binding->'plan_id')='string'
 AND jsonb_typeof(body->'id')='string'
 AND jsonb_typeof(body->'rights')='array' AND (
 SELECT count(*)=count(DISTINCT value) AND count(*)<=cardinality($5::text[]) AND
 coalesce(bool_and(jsonb_typeof(value)='string' AND value#>>'{}'=ANY($5::text[])),true)
 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(body->'rights')='array' THEN body->'rights' ELSE '[]'::jsonb END)
)`

// The team, effective binding and effective plan are read in one MVCC statement.
// No entitlement result is cached between requests or inferred from JWT claims.
func (s *Store) TeamEntitled(ctx context.Context, base config.PlanEntitlementsConfig, teamID, right string) (bool, error) {
	if !config.ValidEntitlementRight(right) {
		return false, nil
	}
	allowed, err := entitledResourceTeams(ctx, s.pool, []string{teamID}, base, right)
	return len(allowed) == 1, err
}
