package store

import (
	"context"
	"errors"
	"math/big"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// Budgets inside an organization (organization_admins). An
// organization admin manages quota policies (budget, TPM, TPD) and rate
// policies whose subject is a team, a managed key or a team-scoped user of
// its own organization. Each write checks, in its transaction, the stored
// organization of the policy's subject before and after the write, so a
// policy cannot be moved out of or into another organization, and never
// touches a tenant ceiling, a gateway-wide policy or a YAML policy. A
// policy whose subject later leaves the organization (a team moved by the
// global administrator) stays and keeps applying; the old organization's
// admin no longer lists or edits it, and the global administrator does.

// ErrTenantCeiling refuses an organization admin's policy that would allow
// more than its organization's tenant ceiling.
var ErrTenantCeiling = errors.New("policy exceeds the tenant ceiling")

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// migrateOrganizationBudgets (177) records the organization of a
// control-plane audit row: quota and rate policy writes on a subject of an
// organization, tenant ceilings and organization model aliases, so its
// organization admin's audit view shows them and only them.
func migrateOrganizationBudgets(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=177)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_control_audit ADD COLUMN organization_id TEXT;
CREATE INDEX gateway_control_audit_organization_idx ON gateway_control_audit(organization_id,occurred_at) WHERE organization_id IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(177)`)
	return e
}

// subjectOrganization is the stored organization of a quota or rate policy
// subject, and whether an organization admin may name it: teams (and the end
// users of a team), managed keys and team-scoped users that are not
// organization admins. A tenant names its organization but is the global
// administrator's ceiling. Anything else, or a subject not found, has none.
func subjectOrganization(ctx context.Context, q rowQuerier, subject, id string) (string, bool, error) {
	var org string
	var delegable bool
	var err error
	switch subject {
	case "team", "end_user":
		err = q.QueryRow(ctx, `SELECT organization_id,true FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR SHARE`, id).Scan(&org, &delegable)
	case "key", "key_model":
		err = q.QueryRow(ctx, `SELECT t.organization_id,true FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE k.id=$1 AND k.deleted_at IS NULL AND t.deleted_at IS NULL FOR SHARE OF k,t`, id).Scan(&org, &delegable)
	case "user":
		err = q.QueryRow(ctx, `SELECT COALESCE(organization_id,''),NOT organization_admin AND role IN ('user','team_viewer','team_admin') FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR SHARE`, id).Scan(&org, &delegable)
	case config.TenantSubject:
		return id, false, nil
	case config.MembershipSubject:
		// A user within one team: the team's organization, named
		// only when the user is a team-scoped user of that organization.
		user, team, ok := config.SplitMembership(id)
		if !ok {
			return "", false, nil
		}
		teamOrg, teamDelegable, err := subjectOrganization(ctx, q, "team", team)
		if err != nil || teamOrg == "" {
			return teamOrg, false, err
		}
		userOrg, userDelegable, err := subjectOrganization(ctx, q, "user", user)
		if err != nil {
			return "", false, err
		}
		var member bool
		if err = q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_effective_user_teams WHERE user_id=$1 AND team_id=$2)`, user, team).Scan(&member); err != nil {
			return "", false, err
		}
		return teamOrg, teamDelegable && userDelegable && member && userOrg == teamOrg, nil
	default:
		return "", false, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return org, delegable && org != "", err
}

// checkScopedSubject refuses, for an organization admin, a subject outside
// its organization or one it may not name.
func checkScopedSubject(ctx context.Context, q rowQuerier, subject, id string) error {
	scope := organizationScope(ctx)
	if scope == "" {
		return nil
	}
	org, delegable, err := subjectOrganization(ctx, q, subject, id)
	if err != nil {
		return err
	}
	if !delegable || org != scope {
		return ErrOrganizationScope
	}
	return nil
}

// organizationAdminActorTx revalidates, under lock, that the actor is still
// an active organization admin of scope, of an active organization.
func organizationAdminActorTx(ctx context.Context, tx pgx.Tx, scope string) error {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT u.organization_admin AND u.role='team_admin' AND u.organization_id=$2 AND EXISTS(SELECT 1 FROM gateway_organizations o WHERE o.id=$2 AND o.deleted_at IS NULL) FROM gateway_console_users u WHERE u.id=$1 AND u.disabled_at IS NULL FOR SHARE OF u`, auditActor(ctx), scope).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !ok {
		return ErrTeamForbidden
	}
	return err
}

// auditOrganization is the organization a control audit row of a policy
// write records: the organization of the policy's subject after the write,
// else before it. NULL when neither has one.
func auditOrganization(ctx context.Context, q rowQuerier, policies ...*policySubject) (*string, error) {
	for _, p := range policies {
		if p == nil {
			continue
		}
		org, _, err := subjectOrganization(ctx, q, p.subject, p.id)
		if err != nil {
			return nil, err
		}
		if org != "" {
			return &org, nil
		}
	}
	return nil, nil
}

// quotaAuditOrganization is auditOrganization for a quota policy whose
// subjects may be a list: the organization every listed subject
// shares, after the write, else before it; none when they span several.
func quotaAuditOrganization(ctx context.Context, q rowQuerier, policies ...*config.QuotaPolicy) (*string, error) {
	for _, p := range policies {
		if p == nil {
			continue
		}
		common := ""
		mixed := false
		for _, r := range config.QuotaPolicySubjects(*p) {
			org, _, err := subjectOrganization(ctx, q, r.Subject, r.ID)
			if err != nil {
				return nil, err
			}
			if org == "" || common != "" && org != common {
				mixed = true
				break
			}
			common = org
		}
		if !mixed && common != "" {
			return &common, nil
		}
	}
	return nil, nil
}

type policySubject struct{ subject, id string }

func rateSubject(p *config.RatePolicy) *policySubject {
	if p == nil {
		return nil
	}
	return &policySubject{p.Subject, p.SubjectID}
}

func findQuotaPolicy(policies []config.QuotaPolicy, id string) *config.QuotaPolicy {
	for i := range policies {
		if policies[i].ID == id {
			p := policies[i]
			return &p
		}
	}
	return nil
}

// checkScopedQuotaWrite enforces an organization admin's quota policy write:
// only a policy upsert or revert, never of a YAML policy, on subjects of its
// organization before and after, no per-child template, and within every
// tenant ceiling of its organization.
func checkScopedQuotaWrite(ctx context.Context, tx pgx.Tx, base config.QuotaConfig, action, id string, before, after []config.QuotaPolicy) error {
	scope := organizationScope(ctx)
	if scope == "" {
		return nil
	}
	if action != "quota.policy.upsert" && action != "quota.policy.revert" || findQuotaPolicy(base.Policies, id) != nil {
		return ErrOrganizationScope
	}
	// Every subject a policy names, each listed one included, must
	// be of the organization, before and after.
	if prev := findQuotaPolicy(before, id); prev != nil {
		for _, r := range config.QuotaPolicySubjects(*prev) {
			if err := checkScopedSubject(ctx, tx, r.Subject, r.ID); err != nil {
				return err
			}
		}
	}
	next := findQuotaPolicy(after, id)
	if next == nil {
		return nil
	}
	for _, r := range config.QuotaPolicySubjects(*next) {
		if err := checkScopedSubject(ctx, tx, r.Subject, r.ID); err != nil {
			return err
		}
	}
	if next.Child != nil {
		return ErrOrganizationScope
	}
	return TenantQuotaCeiling(after, scope, *next)
}

// TenantQuotaCeiling refuses a policy that allows more than an enabled
// tenant ceiling of org: a higher TPM or TPD, or a budget (with its
// temporary increase) above a tenant budget of the same or a longer period.
// A disabled policy limits nothing and passes.
func TenantQuotaCeiling(policies []config.QuotaPolicy, org string, p config.QuotaPolicy) error {
	if p.Disabled {
		return nil
	}
	for _, t := range policies {
		if t.Subject != config.TenantSubject || t.SubjectID != org || t.Disabled {
			continue
		}
		if t.TPM > 0 && p.TPM > t.TPM || t.TPD > 0 && p.TPD > t.TPD {
			return ErrTenantCeiling
		}
		if t.BudgetUSD == "" || p.BudgetUSD == "" || budgetPeriodRank(p.BudgetPeriod) > budgetPeriodRank(t.BudgetPeriod) {
			continue
		}
		limit, ok1 := new(big.Rat).SetString(t.BudgetUSD)
		amount, ok2 := new(big.Rat).SetString(p.BudgetUSD)
		if !ok1 || !ok2 {
			return ErrTenantCeiling
		}
		if p.TemporaryBudgetIncrease != nil {
			extra, ok := new(big.Rat).SetString(p.TemporaryBudgetIncrease.AmountUSD)
			if !ok {
				return ErrTenantCeiling
			}
			amount.Add(amount, extra)
		}
		if amount.Cmp(limit) > 0 {
			return ErrTenantCeiling
		}
	}
	return nil
}

// budgetPeriodRank orders budget periods by length; an empty period is the
// monthly default.
func budgetPeriodRank(period string) int {
	switch period {
	case "day":
		return 1
	case "week":
		return 2
	case "", "month":
		return 3
	case "quarter":
		return 4
	case "year":
		return 5
	}
	return 6
}

// checkScopedRateWrite enforces an organization admin's rate policy write:
// never a YAML policy, and subjects of its organization before and after.
func checkScopedRateWrite(ctx context.Context, tx pgx.Tx, previous, after *config.RatePolicy) error {
	scope := organizationScope(ctx)
	if scope == "" {
		return nil
	}
	if err := organizationAdminActorTx(ctx, tx, scope); err != nil {
		return err
	}
	mutation, ok := ctx.Value(ratePolicyMutationKey{}).(ratePolicyMutation)
	if !ok || mutation.base != nil {
		return ErrOrganizationScope
	}
	for _, p := range []*config.RatePolicy{previous, after} {
		if p == nil {
			continue
		}
		if err := checkScopedSubject(ctx, tx, p.Subject, p.SubjectID); err != nil {
			return err
		}
	}
	return nil
}

// OrganizationSubjects is what an organization admin's policy lists show:
// the active teams, managed keys and team-scoped users of its organization.
type OrganizationSubjects struct {
	Teams, Keys, Users map[string]bool
}

// Contains reports whether a policy subject belongs to the organization and
// may be named by its organization admin.
func (o OrganizationSubjects) Contains(subject, id string) bool {
	switch subject {
	case "team", "end_user":
		return o.Teams[id]
	case "key", "key_model":
		return o.Keys[id]
	case "user":
		return o.Users[id]
	case config.MembershipSubject:
		user, team, ok := config.SplitMembership(id)
		return ok && o.Users[user] && o.Teams[team]
	}
	return false
}

// ContainsPolicy reports whether every subject a quota policy names, each
// listed one included, belongs to the organization.
func (o OrganizationSubjects) ContainsPolicy(p config.QuotaPolicy) bool {
	for _, r := range config.QuotaPolicySubjects(p) {
		if !o.Contains(r.Subject, r.ID) {
			return false
		}
	}
	return true
}

// OrganizationPolicySubjects reads the subjects an organization admin's
// policy lists are filtered by, as stored now.
func (s *Store) OrganizationPolicySubjects(ctx context.Context, org string) (OrganizationSubjects, error) {
	out := OrganizationSubjects{Teams: map[string]bool{}, Keys: map[string]bool{}, Users: map[string]bool{}}
	for _, q := range []struct {
		sql  string
		into map[string]bool
	}{
		{`SELECT id FROM gateway_teams WHERE organization_id=$1 AND deleted_at IS NULL`, out.Teams},
		{`SELECT k.id FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE t.organization_id=$1 AND k.deleted_at IS NULL AND t.deleted_at IS NULL`, out.Keys},
		{`SELECT id FROM gateway_console_users WHERE organization_id=$1 AND disabled_at IS NULL AND NOT organization_admin AND role IN ('user','team_viewer','team_admin')`, out.Users},
	} {
		rows, err := s.pool.Query(ctx, q.sql, org)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return out, err
			}
			q.into[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return out, err
		}
	}
	return out, nil
}
