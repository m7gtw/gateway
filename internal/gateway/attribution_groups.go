package gateway

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"strconv"
	"time"
)

// Governed attribution groups. captureAttribution runs once per
// inference request, after identity, team and model admission and before
// the durable receipt, quota reservation or upstream call. The result is
// immutable for the request: the receipt, the reservation and the usage
// event carry the same group, rule, source and rule set version.

type attributionParentKey struct{}

type attributionParent struct {
	team        string
	attribution config.Attribution
	customer    store.CustomerIdentity
}

// attributionRuleSet returns the effective rule set. The YAML base is
// adopted when no version exists, and otherwise at most once per process:
// when the effective version came from YAML and this process's YAML
// differs. Requests never keep retrying an adoption, so replicas on
// different YAML during a rolling change cannot alternate versions.
func (s *Server) attributionRuleSet(ctx context.Context) (*store.AttributionRuleSet, error) {
	if s.store == nil {
		return nil, errNoStorage
	}
	set, err := s.store.CurrentAttributionRuleSet(ctx)
	base := s.base.AttributionGroups
	missing := errors.Is(err, store.ErrAttributionRuleSetMissing)
	if missing || err == nil && !s.attributionAdopted.Load() && set.Source == "yaml" && set.Fingerprint != config.AttributionGroupPolicyFingerprint(base) {
		_, err = s.store.AdoptAttributionBase(ctx, base, s.base.Quotas)
		var reference *store.AttributionReferenceError
		if errors.As(err, &reference) {
			s.log.WarnContext(ctx, "attribution_base_not_adopted", "reason", "drops_budgeted_group")
			err = nil
		}
		if err != nil {
			return nil, err
		}
		s.attributionAdopted.Store(true)
		set, err = s.store.CurrentAttributionRuleSet(ctx)
		if err == nil && set.Source == "yaml" && set.Fingerprint != config.AttributionGroupPolicyFingerprint(base) {
			// A body an earlier version already held is never adopted
			// again; returning to it is an explicit revert.
			s.log.WarnContext(ctx, "attribution_base_not_adopted", "reason", "base_previously_held")
		}
	} else if err == nil {
		s.attributionAdopted.Store(true)
	}
	return set, err
}

func (s *Server) captureAttribution(w http.ResponseWriter, r *http.Request) bool {
	// The customer is resolved first, on every path that
	// attributes, so a quota reservation always sees it.
	if !s.captureCustomer(w, r) {
		return false
	}
	u := usageFor(r)
	if u != nil && u.attributionCaptured {
		return true
	}
	c := s.current(r)
	if !c.Features["attribution_groups"] {
		if u != nil {
			u.attributionCaptured = true
		}
		return true
	}
	if u == nil {
		s.fail(w, r, 503, "attribution_unavailable", "Usage context is unavailable", errNoUsageContext)
		return false
	}
	if k, _ := r.Context().Value(internalCallerKey{}).(*config.Key); k != nil {
		// An internal call made while serving a captured client request of
		// the same team carries that capture. A moderation guardrail without
		// one records none rather than refusing (it is never budgeted).
		// Every other internal call (batch lines, evaluations, routing
		// helpers before the parent captured) is resolved like a request.
		if parent, ok := r.Context().Value(attributionParentKey{}).(attributionParent); ok && parent.team == u.team {
			u.attribution = parent.attribution
			u.attributionCaptured = true
			return true
		}
		if k.GuardrailCall {
			u.attributionCaptured = true
			return true
		}
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "attribution_rules", 1500*time.Millisecond)
	set, err := s.attributionRuleSet(ctx)
	cancel()
	if err != nil {
		s.failAs(w, r, "attribution_failed", 503, "attribution_unavailable", "Attribution rules unavailable; provider was not called", err)
		return false
	}
	a, err := set.Policy.Resolve(u.team, u.keyID, u.model)
	if errors.Is(err, config.ErrAttributionUnmatched) {
		// The refusal's own usage event records that it was evaluated.
		u.attribution = config.Attribution{Source: config.AttributionSourceUnmatched, Version: set.Version}
		u.attributionCaptured = true
		problem(w, 422, "attribution_group_required", "This team requires every request to match an attribution rule; none matched this key and model")
		return false
	}
	a.Version = set.Version
	u.attribution = a
	u.attributionCaptured = true
	return true
}

// applyAttribution copies the captured attribution into a usage event.
func applyAttribution(e *store.UsageEvent, u *usageState) {
	if u == nil {
		return
	}
	e.CustomerOrg, e.CustomerTeam, e.CustomerMember = u.customer.Org, u.customer.Team, u.customer.Member
	if u.attribution.Source == "" {
		return
	}
	e.AttributionGroup, e.AttributionRule, e.AttributionVersion, e.AttributionSource = u.attribution.Group, u.attribution.Rule, u.attribution.Version, u.attribution.Source
}

func (s *Server) attributionReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["attribution_groups"] {
		problem(w, 404, "feature_disabled", "Attribution groups are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Attribution groups require PostgreSQL", errNoStorage)
		return false
	}
	if write {
		session, _ := s.readSession(r)
		if session.Role != "admin" {
			problem(w, 403, "role_forbidden", "Attribution rules require a global administrator")
			return false
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) attributionResponse(w http.ResponseWriter, r *http.Request, set *store.AttributionRuleSet) {
	base := config.AttributionGroupPolicyFingerprint(s.base.AttributionGroups)
	// Enabled group budgets whose group this version does not define never
	// match a request; they are listed so an operator can fix them.
	orphaned := []string{}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	catalog, err := s.store.QuotaCatalog(ctx, s.current(r).Quotas)
	if err == nil {
		for _, p := range catalog.Policies {
			if p.Subject == config.QuotaGroupSubject && !p.Disabled && set.Policy.GroupTeam(p.SubjectID) == "" {
				orphaned = append(orphaned, p.ID)
			}
		}
	}
	adminJSONResponse(w, map[string]any{
		"orphaned_group_policies": orphaned,
		// The quota catalog could not be read (storage, base mismatch):
		// an empty list then proves nothing.
		"orphaned_group_policies_unknown": err != nil,
		"version":                         set.Version,
		"source":                          set.Source,
		"fingerprint":                     set.Fingerprint,
		"policy":                          set.Policy,
		"created_at":                      set.CreatedAt,
		"base_fingerprint":                base,
		"base_differs":                    set.Fingerprint != base,
		"group_kinds":                     config.AttributionGroupKinds,
	})
}

func (s *Server) getAttributionGroups(w http.ResponseWriter, r *http.Request) {
	if !s.attributionReady(w, r, false) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	set, err := s.attributionRuleSet(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Attribution rules unavailable", err)
		return
	}
	s.attributionResponse(w, r, set)
}

func (s *Server) putAttributionGroups(w http.ResponseWriter, r *http.Request) {
	s.writeAttributionGroups(w, r, true)
}

func (s *Server) revertAttributionGroups(w http.ResponseWriter, r *http.Request) {
	s.writeAttributionGroups(w, r, false)
}

func (s *Server) writeAttributionGroups(w http.ResponseWriter, r *http.Request, publish bool) {
	if !s.attributionReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64           `json:"version"`
		Policy  *json.RawMessage `json:"policy"`
	}
	if !decodeAdminJSON(w, r, &input, 2*config.MaxAttributionPolicyBytes+4096) {
		return
	}
	if input.Version == nil || *input.Version < 0 || publish && input.Policy == nil || !publish && input.Policy != nil {
		problem(w, 400, "invalid_policy", "version is required; only PUT accepts a policy")
		return
	}
	policy := config.AttributionGroupPolicy{}
	source := "yaml"
	if publish {
		source = "console"
		decoder := json.NewDecoder(bytes.NewReader(*input.Policy))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&policy); err != nil {
			problem(w, 400, "invalid_policy", "Policy must be an object with groups, rules and teams and no unknown fields")
			return
		}
		if policy.Groups == nil {
			policy.Groups = []config.AttributionGroup{}
		}
	} else {
		policy = s.base.AttributionGroups
	}
	if err := config.ValidateAttributionGroupPolicy(policy); err != nil {
		problem(w, 422, "invalid_policy", err.Error())
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if _, err := s.attributionRuleSet(ctx); err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Attribution rules unavailable", err)
		return
	}
	_, err := s.store.PublishAttributionRuleSet(ctx, s.current(r).Quotas, policy, source, *input.Version, requestIDOf(r))
	var reference *store.AttributionReferenceError
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Attribution rules changed; reload before saving")
		return
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "role_forbidden", "Global administrator role required")
		return
	case errors.As(err, &reference):
		problem(w, 409, "group_in_use", reference.Error())
		return
	case errors.Is(err, store.ErrQuotaBaseMismatch):
		problem(w, 409, "quota_base_mismatch", "Quota YAML changed; adopt the quota base before changing attribution groups")
		return
	case err != nil:
		s.failAs(w, r, "attribution_write_failed", 503, "storage_unavailable", "Attribution rules write failed", err)
		return
	}
	set, err := s.store.CurrentAttributionRuleSet(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Committed rules await refresh; reload", err)
		return
	}
	s.attributionResponse(w, r, set)
}

func (s *Server) attributionGroupVersions(w http.ResponseWriter, r *http.Request) {
	if !s.attributionReady(w, r, false) {
		return
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > store.MaxAttributionVersionList {
			problem(w, 400, "invalid_limit", "limit must be 1-200")
			return
		}
		limit = n
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if v := r.URL.Query().Get("version"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			problem(w, 400, "invalid_version", "version must be a positive integer")
			return
		}
		set, err := s.store.AttributionRuleSetVersion(ctx, n)
		if errors.Is(err, store.ErrAttributionVersionNotFound) {
			problem(w, 404, "version_not_found", "No such attribution rule set version")
			return
		}
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Attribution history unavailable", err)
			return
		}
		adminJSONResponse(w, set)
		return
	}
	items, err := s.store.AttributionRuleSetHistory(ctx, limit)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Attribution history unavailable", err)
		return
	}
	adminJSONResponse(w, map[string]any{"items": items})
}

func attributionReportFilter(w http.ResponseWriter, r *http.Request) (store.AttributionReportFilter, bool) {
	q := r.URL.Query()
	now := time.Now().UTC()
	f := store.AttributionReportFilter{From: now.AddDate(0, 0, -30), To: now, Team: q.Get("team")}
	for name, target := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				problem(w, 400, "invalid_range", "from and to must be RFC 3339 times")
				return f, false
			}
			*target = t.UTC()
		}
	}
	if !f.From.Before(f.To) || f.To.Sub(f.From) > 366*24*time.Hour {
		problem(w, 400, "invalid_range", "from must precede to by at most 366 days")
		return f, false
	}
	if f.Team != "" && !config.ValidTeamID(f.Team) {
		problem(w, 400, "invalid_team", "team must be a team id")
		return f, false
	}
	return f, true
}

func (s *Server) attributionGroupReport(w http.ResponseWriter, r *http.Request) {
	if !s.attributionReady(w, r, false) {
		return
	}
	f, ok := attributionReportFilter(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	f.BudgetCharges = s.current(r).Features["budget_charge_reports"]
	report, err := s.store.AttributionGroupReport(ctx, f)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Attribution report unavailable", err)
		return
	}
	format := r.URL.Query().Get("format")
	if format != "" && format != "json" && format != "csv" {
		problem(w, 400, "invalid_format", "format must be json or csv")
		return
	}
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="attribution-groups.csv"`)
		out := csv.NewWriter(w)
		header := []string{"team", "group", "source", "requests", "input_tokens", "output_tokens", "estimated_usd", "valued_known", "valued_partial", "valued_unknown", "not_valued", "tokens_unknown", "rule_versions", "valued_covered"}
		if f.BudgetCharges {
			header = append(header, budgetChargeCSVHeader...)
		}
		_ = out.Write(header)
		for _, g := range report.Groups {
			_ = out.Write(append([]string{corekit.CsvSafe(g.Team), corekit.CsvSafe(g.Group), g.Source, strconv.FormatInt(g.Requests, 10), strconv.FormatInt(g.InputTokens, 10), strconv.FormatInt(g.OutputTokens, 10), g.EstimatedUSD, strconv.FormatInt(g.ValuedKnown, 10), strconv.FormatInt(g.ValuedPartial, 10), strconv.FormatInt(g.ValuedUnknown, 10), strconv.FormatInt(g.NotValued, 10), strconv.FormatInt(g.TokensUnknown, 10), strconv.FormatInt(g.RuleVersionsCount, 10), strconv.FormatInt(g.ValuedCovered, 10)}, budgetChargeCSV(g.BudgetCharge)...))
		}
		c := report.Coverage
		_ = out.Write([]string{"#coverage", "events=" + strconv.FormatInt(c.Events, 10), "by_rule=" + strconv.FormatInt(c.ByRule, 10), "team_default=" + strconv.FormatInt(c.TeamDefault, 10), "unmatched=" + strconv.FormatInt(c.Unmatched, 10), "not_evaluated=" + strconv.FormatInt(c.NotEvaluated, 10), "truncated=" + strconv.FormatBool(report.Truncated)})
		out.Flush()
		return
	}
	adminJSONResponse(w, report)
}
