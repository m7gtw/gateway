package gateway

import (
	"context"
	"errors"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Budgets inside an organization (organization_admins). An
// organization admin lists, creates, edits and deletes quota policies
// (budget, TPM, TPD) and rate policies whose subject is a team, a managed
// key or a team-scoped user of its organization, through the global
// administrator's routes. The handlers refuse other subjects early; each
// store transaction checks the stored organization of the subject before
// and after the write, and a quota policy against the tenant ceilings.

// sessionOrganization is the organization of an organization admin's
// session, empty for every other session.
func sessionOrganization(r *http.Request) string {
	if session, ok := r.Context().Value(adminSessionContextKey{}).(adminSession); ok {
		return session.OrganizationID
	}
	return ""
}

// scopedQuotaSubject is a quota policy subject an organization admin may name.
func scopedQuotaSubject(subject string) bool {
	return subject == "team" || subject == "key" || subject == "user" || subject == config.MembershipSubject || subject == config.QuotaSubjectListSubject
}

// scopedRateSubject is a rate policy subject an organization admin may name.
func scopedRateSubject(subject string) bool {
	return subject == "team" || subject == "key" || subject == "key_model" || subject == "end_user"
}

// organizationBudgetProblem answers the organization-scope refusals of a
// policy write; false when err is not one of them.
func organizationBudgetProblem(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, store.ErrOrganizationScope):
		problem(w, 403, "organization_forbidden", "The policy or its subject is outside your organization, or is a tenant ceiling, a gateway-wide or a YAML policy")
	case errors.Is(err, store.ErrTenantCeiling):
		problem(w, 422, "exceeds_tenant_ceiling", "The policy allows more than a tenant ceiling of your organization")
	default:
		return false
	}
	return true
}

// tenantRateCeiling refuses an organization admin's rate policy that admits
// more requests per minute than an enabled tenant rate ceiling of org. A
// model-window profile counts its requests per window as a per-minute rate.
func tenantRateCeiling(policies []config.RatePolicy, org string, p config.RatePolicy) error {
	if p.Disabled {
		return nil
	}
	for _, t := range policies {
		if t.Subject != config.TenantSubject || t.SubjectID != org || t.Disabled || t.RPM < 1 {
			continue
		}
		if p.RPM > t.RPM {
			return store.ErrTenantCeiling
		}
		if p.IsModelRatePolicy() {
			if window := p.RateWindowDuration(); window > 0 && int64(p.RequestsPerWindow)*60 > int64(t.RPM)*int64(window.Seconds()) {
				return store.ErrTenantCeiling
			}
		}
	}
	return nil
}

// baseRatePolicy reports a rate policy declared in YAML.
func (s *Server) baseRatePolicy(id string) bool {
	for _, p := range s.base.RatePolicies {
		if p.ID == id {
			return true
		}
	}
	return false
}

// organizationBudgets is an organization admin's view of the policies it
// manages: those whose subject belongs to its organization now, with the
// versions its writes carry.
func (s *Server) organizationBudgets(ctx context.Context, c *config.Config, org string, quotas []config.QuotaPolicy, quotaVersion int64, fingerprint string) (map[string]any, error) {
	subjects, err := s.store.OrganizationPolicySubjects(ctx, org)
	if err != nil {
		return nil, err
	}
	ownQuotas := []config.QuotaPolicy{}
	for _, p := range quotas {
		if subjects.ContainsPolicy(p) {
			ownQuotas = append(ownQuotas, p)
		}
	}
	ownRates := []config.RatePolicy{}
	for _, p := range c.RatePolicies {
		if subjects.Contains(p.Subject, p.SubjectID) {
			ownRates = append(ownRates, p)
		}
	}
	// YAML rate policies are the operator's: listed, never editable here.
	readOnlyRates := []string{}
	for _, p := range s.base.RatePolicies {
		if subjects.Contains(p.Subject, p.SubjectID) {
			readOnlyRates = append(readOnlyRates, p.ID)
		}
	}
	return map[string]any{
		"rate_read_only":         readOnlyRates,
		"quota_policies":         ownQuotas,
		"quota_version":          quotaVersion,
		"base_fingerprint":       fingerprint,
		"rate_policies":          ownRates,
		"configuration_version":  s.version.Load(),
		"quota_management":       c.Features["quota_management"],
		"rate_policy_management": c.Features["rate_policy_management"],
	}, nil
}
