package gateway

import (
	"context"
	"encoding/csv"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Customer portal. A request names a customer with the
// X-Gateway-Customer-* headers; they are honored only from a key marked as
// trusted to assert customer identity (YAML customer_portal.trusted_keys or
// a stored trust entry), and only for customers registered under that
// key's own team. Everything else that names a customer is refused before
// any provider call, so a customer ceiling is never silently skipped.

// customerRoutePermissions are the customer portal's console rights: the
// records are global-administrator data; viewers read them.
var customerRoutePermissions = map[string]string{
	"GET /api/admin/customer-portal":                                                     "customers:read",
	"PUT /api/admin/customer-portal/trusted-keys/{key_id}":                               "customers:manage",
	"DELETE /api/admin/customer-portal/trusted-keys/{key_id}":                            "customers:manage",
	"GET /api/admin/customer-portal/organizations":                                       "customers:read",
	"GET /api/admin/customer-portal/organizations/{team}/{org}":                          "customers:read",
	"PUT /api/admin/customer-portal/organizations/{team}/{org}":                          "customers:manage",
	"DELETE /api/admin/customer-portal/organizations/{team}/{org}":                       "customers:manage",
	"PUT /api/admin/customer-portal/organizations/{team}/{org}/{kind}/{id}":              "customers:manage",
	"DELETE /api/admin/customer-portal/organizations/{team}/{org}/{kind}/{id}":           "customers:manage",
	"PUT /api/admin/customer-portal/organizations/{team}/{org}/members/{id}/override":    "customers:manage",
	"DELETE /api/admin/customer-portal/organizations/{team}/{org}/members/{id}/override": "customers:manage",
	"GET /api/admin/customer-portal/usage":                                               "customers:read",
}

func init() {
	for route, permission := range customerRoutePermissions {
		controlRoutePermissions[route] = permission
	}
}

// captureCustomer resolves the request's customer once. It runs at the
// start of captureAttribution, so every route that attributes and reserves
// quota also resolves the customer first.
func (s *Server) captureCustomer(w http.ResponseWriter, r *http.Request) bool {
	u := usageFor(r)
	if u != nil && u.customerCaptured {
		return true
	}
	if k, _ := r.Context().Value(internalCallerKey{}).(*config.Key); k != nil {
		// An internal call never reads headers: it inherits the customer of
		// the client request it serves (same team), the customer its batch
		// or evaluation run was created for, or has none.
		if u != nil {
			if parent, ok := r.Context().Value(attributionParentKey{}).(attributionParent); ok && parent.team == u.team {
				u.customer = parent.customer
			} else if job, ok := r.Context().Value(internalCustomerKey{}).(internalCustomer); ok && job.team == u.team && job.identity.Org != "" {
				if !s.admitInternalCustomer(w, r, job) {
					return false
				}
				u.customer = job.identity
			}
			u.customerCaptured = true
		}
		return true
	}
	c := s.current(r)
	if !c.Features["customer_portal"] {
		if customerNamed(r) {
			problem(w, 422, "customer_portal_disabled", "Customer identity headers require the customer portal; provider was not called")
			return false
		}
		if u != nil {
			u.customerCaptured = true
		}
		return true
	}
	if u == nil {
		s.fail(w, r, 503, "customer_unavailable", "Usage context is unavailable", errNoUsageContext)
		return false
	}
	resolved, ok := s.resolveRequestCustomer(w, r, c, u.keyID, u.team)
	if !ok {
		return false
	}
	u.customer = resolved
	u.customerCaptured = true
	return true
}

func customerNamed(r *http.Request) bool {
	return r.Header.Get(config.CustomerOrgHeader) != "" || r.Header.Get(config.CustomerTeamHeader) != "" || r.Header.Get(config.CustomerMemberHeader) != ""
}

// resolveRequestCustomer checks a client request's customer headers against
// the key's trust and the stored records of its team (the flag is on). It
// writes the refusal and reports false, or returns the resolved identity
// (empty when the request names none).
func (s *Server) resolveRequestCustomer(w http.ResponseWriter, r *http.Request, c *config.Config, keyID, team string) (store.CustomerIdentity, bool) {
	id := store.CustomerIdentity{Org: r.Header.Get(config.CustomerOrgHeader), Team: r.Header.Get(config.CustomerTeamHeader), Member: r.Header.Get(config.CustomerMemberHeader)}
	named := id.Org != "" || id.Team != "" || id.Member != ""
	if named && (s.store == nil || s.quota != nil) {
		// Customer ceilings are accounted only by the PostgreSQL ledger.
		s.fail(w, r, 503, "customer_unavailable", "The customer portal requires the PostgreSQL store", errNoStorage)
		return id, false
	}
	trusted, require, err := s.customerTrust(r, c, keyID, team)
	if err != nil {
		s.failAs(w, r, "customer_trust_failed", 503, "customer_unavailable", "Customer trust unavailable; provider was not called", err)
		return id, false
	}
	if !named {
		if require {
			problem(w, 422, "customer_identity_required", "This key must name a customer organization in "+config.CustomerOrgHeader)
			return id, false
		}
		return store.CustomerIdentity{}, true
	}
	if !trusted {
		problem(w, 403, "customer_identity_not_trusted", "This key is not trusted to assert customer identity")
		return id, false
	}
	if id.Org == "" {
		problem(w, 422, "customer_org_required", config.CustomerOrgHeader+" is required with a customer team or member")
		return id, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
	resolved, err := s.store.ResolveCustomer(ctx, team, id)
	cancel()
	// An unknown member of a registered organization may be
	// registered from its default profile, behind configuration.
	if errors.Is(err, store.ErrCustomerUnknown) && s.customerAutoRegister(r, c, team, id) {
		ctx, cancel = context.WithTimeout(r.Context(), 1500*time.Millisecond)
		resolved, err = s.store.ResolveCustomer(ctx, team, id)
		cancel()
	}
	switch {
	case errors.Is(err, store.ErrCustomerUnknown):
		problem(w, 422, "customer_unknown", "The customer organization, team or member is not registered for this team")
		return id, false
	case errors.Is(err, store.ErrCustomerMismatch):
		problem(w, 422, "customer_team_mismatch", "The member belongs to another customer team")
		return id, false
	case errors.Is(err, store.ErrCustomerDisabled):
		problem(w, 403, "customer_disabled", "The customer is disabled")
		return id, false
	case err != nil:
		s.failAs(w, r, "customer_resolution_failed", 503, "customer_unavailable", "Customer records unavailable; provider was not called", err)
		return id, false
	}
	return resolved, true
}

// internalCustomerKey carries the customer a batch's lines or an
// evaluation run's model calls are charged to.
type internalCustomerKey struct{}

type internalCustomer struct {
	team     string
	identity store.CustomerIdentity
	// trustKey, when set, must still be trusted for the customer's team on
	// every call (a batch created by a trusted key); an evaluation run was
	// named by a console administrator and has none.
	trustKey string
}

func withInternalCustomer(ctx context.Context, team string, identity store.CustomerIdentity, trustKey string) context.Context {
	if identity.Org == "" {
		return ctx
	}
	return context.WithValue(ctx, internalCustomerKey{}, internalCustomer{team: team, identity: identity, trustKey: trustKey})
}

// admitInternalCustomer refuses a job's call when the customer portal was
// turned off or the creating key lost its trust since the job started.
func (s *Server) admitInternalCustomer(w http.ResponseWriter, r *http.Request, job internalCustomer) bool {
	c := s.current(r)
	if !c.Features["customer_portal"] {
		problem(w, 422, "customer_portal_disabled", "This job names a customer and the customer portal is off; provider was not called")
		return false
	}
	if job.trustKey == "" {
		return true
	}
	trusted, _, err := s.customerTrust(r, c, job.trustKey, job.team)
	if err != nil {
		s.failAs(w, r, "customer_trust_failed", 503, "customer_unavailable", "Customer trust unavailable; provider was not called", err)
		return false
	}
	if !trusted {
		problem(w, 403, "customer_identity_not_trusted", "The key that created this batch is no longer trusted to name a customer")
		return false
	}
	return true
}

// customerTrust reports whether a key is trusted to assert customer
// identity, from the YAML or, with storage, the stored entries of its team.
func (s *Server) customerTrust(r *http.Request, c *config.Config, keyID, team string) (bool, bool, error) {
	if keyID == "" {
		return false, false, nil
	}
	if entry, ok := c.CustomerPortal.TrustedKey(keyID); ok {
		return true, entry.RequireIdentity, nil
	}
	if s.store == nil {
		return false, false, nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
	defer cancel()
	return s.store.CustomerKeyTrust(ctx, keyID, team)
}

// admitBatchCustomer resolves the customer a batch's lines are charged to:
// the creating key's customer headers, checked like a client
// request's. A key that requires identity must name one.
func (s *Server) admitBatchCustomer(w http.ResponseWriter, r *http.Request, k *config.Key) (store.CustomerIdentity, bool) {
	c := s.current(r)
	if !c.Features["customer_portal"] {
		if customerNamed(r) {
			problem(w, 422, "customer_portal_disabled", "Customer identity headers require the customer portal")
			return store.CustomerIdentity{}, false
		}
		return store.CustomerIdentity{}, true
	}
	return s.resolveRequestCustomer(w, r, c, k.ID, k.Team)
}

// customerQuotaError maps a reservation refusal of a customer level that
// changed after the request was resolved.
func customerQuotaError(w http.ResponseWriter, e error) bool {
	switch {
	case errors.Is(e, store.ErrCustomerUnknown), errors.Is(e, store.ErrCustomerMismatch):
		problem(w, 422, "customer_unknown", "The customer changed while the request was admitted; provider was not called")
	case errors.Is(e, store.ErrCustomerDisabled):
		problem(w, 403, "customer_disabled", "The customer is disabled")
	case errors.Is(e, store.ErrCustomerWindowsDisabled):
		// Several stored windows are never enforced as one.
		problem(w, 422, "customer_budget_windows_disabled", "This customer holds several budget windows and customer_budget_windows is off; provider was not called")
	default:
		return false
	}
	return true
}

// customerReady checks the session, the flag and storage, and returns the
// session's customer scope. A write needs a session that may write some
// team; each handler then checks the record's own team.
func (s *Server) customerReady(w http.ResponseWriter, r *http.Request, write bool) (customerAccess, bool) {
	if !s.requireSession(w, r, write) {
		return customerAccess{}, false
	}
	if !s.current(r).Features["customer_portal"] {
		problem(w, 404, "feature_disabled", "The customer portal is disabled")
		return customerAccess{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "The customer portal requires PostgreSQL", errNoStorage)
		return customerAccess{}, false
	}
	a := s.customerAccessOf(r)
	if write && !a.anyWrite() {
		problem(w, 403, "role_forbidden", "Customer records require a global administrator, a team administrator of the team or a managing customer credential")
		return a, false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return a, true
}

func (s *Server) customerStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrCustomerInvalid):
		problem(w, 422, "invalid_customer", "Invalid customer record: IDs 1-64 of A-Z a-z 0-9 . _ @ : -, names up to 120 characters, budget_usd a positive decimal with up to six places, budgets up to four windows with distinct periods that agree with budget_usd, alert_thresholds up to five unique 1-100, an override expiring within 366 days for a budget window the member has")
	case errors.Is(err, store.ErrCustomerNotFound):
		problem(w, 404, "customer_not_found", "No such customer record (or a referenced team or profile is missing)")
	case errors.Is(err, store.ErrCustomerExists):
		problem(w, 409, "customer_exists", "The record exists; send its version to replace it")
	case errors.Is(err, store.ErrCustomerInUse):
		problem(w, 409, "customer_in_use", "Members or defaults still reference this record")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "The record changed; reload before saving")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "team_forbidden", "This operator team's customers are outside this session's scope")
	default:
		s.failAs(w, r, "customer_write_failed", 503, "storage_unavailable", "Customer storage unavailable", err)
	}
}

// customerLimitsAllowed checks the token ceilings and allowances against
// the flags that enforce them and the configured aliases, so a stored
// limit is never silently unenforced.
func (s *Server) customerLimitsAllowed(w http.ResponseWriter, r *http.Request, tpm, tpd int64, allowances []store.CustomerModelAllowance) bool {
	c := s.current(r)
	if tpm > 0 && !c.Features["tpm_limits"] || tpd > 0 && !(c.Features["tpd_limits"] && c.Features["tpm_limits"]) {
		problem(w, 422, "feature_disabled", "tpm needs tpm_limits; tpd needs tpd_limits and tpm_limits")
		return false
	}
	for _, a := range allowances {
		if a.BudgetPeriod != "" && !customerPeriodAllowed(c, a.BudgetPeriod) {
			problem(w, 422, "feature_disabled", "week, quarter and year need calendar_budget_periods; lifetime needs lifetime_budget_limits")
			return false
		}
		for _, alias := range []string{a.Model, a.FallbackModel} {
			if alias == "" {
				continue
			}
			if m, _ := c.ResolveModel(alias); m == nil {
				problem(w, 422, "invalid_customer", "model_allowances[].model and fallback_model must be configured model aliases")
				return false
			}
		}
		// An allowance names the configured model itself, never another
		// client name (alias_of) of it, so every name of the model counts.
		for _, m := range c.Models {
			if m.ID == a.Model && m.IsAlias() {
				problem(w, 422, "invalid_customer", "model_allowances[].model must name the model, not an alias_of name ("+m.AliasOf+")")
				return false
			}
		}
	}
	return true
}

// customerPeriodAllowed: week, quarter and year need calendar budgets and
// lifetime needs lifetime budgets, as for quota policies.
func customerPeriodAllowed(c *config.Config, period string) bool {
	return !config.ExtendedQuotaBudgetPeriod(period) && !config.LifetimeQuotaBudgetPeriod(period) || config.ExtendedQuotaBudgetPeriod(period) && c.Features["calendar_budget_periods"] || config.LifetimeQuotaBudgetPeriod(period) && c.Features["lifetime_budget_limits"]
}

func (s *Server) getCustomerPortal(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, false)
	if !ok {
		return
	}
	c := s.current(r)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	stored, err := s.store.CustomerTrustedKeys(ctx, a.readTeams())
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Customer trust unavailable", err)
		return
	}
	keys := []store.CustomerTrustedKey{}
	for _, k := range c.CustomerPortal.TrustedKeys {
		team := ""
		for _, key := range c.Keys {
			if key.ID == k.KeyID {
				team = key.Team
			}
		}
		if a.canRead(team) {
			keys = append(keys, store.CustomerTrustedKey{KeyID: k.KeyID, TeamID: team, RequireIdentity: k.RequireIdentity, Source: "yaml"})
		}
	}
	for _, k := range stored {
		if a.canRead(k.TeamID) {
			keys = append(keys, k)
		}
	}
	adminJSONResponse(w, map[string]any{
		"trusted_keys":             keys,
		"headers":                  map[string]string{"org": config.CustomerOrgHeader, "team": config.CustomerTeamHeader, "member": config.CustomerMemberHeader},
		"default_alert_thresholds": store.DefaultCustomerAlertThresholds,
		"budget_periods":           config.MoneyQuotaBudgetPeriods(),
		// Whether overrides need an approval request, and how
		// long a pending request may be decided.
		// The boot settings under the YAML block's name and leaf names,
		// effective values.
		"customer_portal": map[string]any{
			"require_override_approval":  c.CustomerPortal.RequireOverrideApproval,
			"override_request_ttl_hours": int(c.CustomerPortal.OverrideRequestTTL() / time.Hour),
			"auto_register_members":      c.CustomerPortal.AutoRegisterMembers,
			"view_token_max_minutes":     c.CustomerPortal.ViewTokenMaxMinutesOrDefault(),
			// Organization auto-registration, effective values.
			"auto_register_organizations": c.CustomerPortal.AutoRegisterOrganizations,
			"max_auto_organizations":      c.CustomerPortal.MaxAutoOrganizationsOrDefault(),
			"auto_organization_profile":   c.CustomerPortal.AutoProfile(),
		},
		// How many budget windows one level may carry (more than one
		// needs customer_budget_windows).
		"max_budget_windows": store.MaxCustomerBudgetWindows,
	})
}

func (s *Server) putCustomerTrustedKey(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, true)
	if !ok {
		return
	}
	var input struct {
		RequireIdentity bool `json:"require_identity"`
	}
	if !decodeAdminJSON(w, r, &input, 1024) {
		return
	}
	keyID := r.PathValue("key_id")
	c := s.current(r)
	if _, ok := c.CustomerPortal.TrustedKey(keyID); ok {
		problem(w, 409, "yaml_owned", "This key is trusted in the YAML; change it there")
		return
	}
	yamlTeam := ""
	for _, key := range c.Keys {
		if key.ID == keyID {
			yamlTeam = key.Team
		}
	}
	// The store checks the managed key's team; a YAML key's is known here.
	if yamlTeam != "" && !a.canWrite(yamlTeam) {
		customerTeamForbidden(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	team, err := s.store.PutCustomerTrustedKey(ctx, keyID, yamlTeam, input.RequireIdentity, requestIDOf(r))
	if err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	adminJSONResponse(w, store.CustomerTrustedKey{KeyID: keyID, TeamID: team, RequireIdentity: input.RequireIdentity, Source: "console"})
}

func (s *Server) deleteCustomerTrustedKey(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.customerReady(w, r, true); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.DeleteCustomerTrustedKey(ctx, r.PathValue("key_id"), requestIDOf(r)); err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listCustomerOrganizations(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, false)
	if !ok {
		return
	}
	team := r.URL.Query().Get("team")
	if team != "" && !config.ValidTeamID(team) {
		problem(w, 400, "invalid_team", "team must be a team id")
		return
	}
	if team != "" && !a.canRead(team) {
		customerTeamForbidden(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var items []store.CustomerRecord
	var truncated bool
	var err error
	if scope := a.readTeams(); scope != nil {
		items, truncated, err = s.store.CustomerOrganizations(ctx, team, scope)
	} else {
		items, truncated, err = s.store.CustomerOrganizations(ctx, team)
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Customer records unavailable", err)
		return
	}
	adminJSONResponse(w, map[string]any{"items": items, "truncated": truncated})
}

func (s *Server) getCustomerOrganization(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, false)
	if !ok {
		return
	}
	if !a.canRead(r.PathValue("team")) {
		customerTeamForbidden(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	detail, err := s.store.CustomerOrganization(ctx, r.PathValue("team"), r.PathValue("org"))
	if errors.Is(err, store.ErrCustomerNotFound) {
		problem(w, 404, "customer_not_found", "No such customer organization")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Customer records unavailable", err)
		return
	}
	// Member search and sort, applied to the organization's members
	// only (the session was already checked for this team).
	q := r.URL.Query()
	members, ok := customerMemberView(detail.Members, q.Get("member_q"), q.Get("member_sort"), q.Get("member_order"))
	if !ok {
		problem(w, 400, "invalid_member_query", "member_q is at most 120 characters; member_sort is id, name, budget, committed or utilization; member_order is asc or desc")
		return
	}
	detail.Members = members
	adminJSONResponse(w, detail)
}

var customerKinds = map[string]string{"teams": store.CustomerKindTeam, "members": store.CustomerKindMember, "profiles": store.CustomerKindProfile}

func (s *Server) putCustomerOrganization(w http.ResponseWriter, r *http.Request) {
	s.putCustomerRecord(w, r, store.CustomerKindOrg, r.PathValue("org"))
}

func (s *Server) putCustomerChild(w http.ResponseWriter, r *http.Request) {
	kind, ok := customerKinds[r.PathValue("kind")]
	if !ok {
		problem(w, 404, "not_found", "Use teams, members or profiles")
		return
	}
	s.putCustomerRecord(w, r, kind, r.PathValue("id"))
}

func (s *Server) putCustomerRecord(w http.ResponseWriter, r *http.Request, kind, id string) {
	a, ok := s.customerReady(w, r, true)
	if !ok {
		return
	}
	if !a.canWrite(r.PathValue("team")) {
		customerTeamForbidden(w)
		return
	}
	var input struct {
		Version         *int64 `json:"version"`
		Name            string `json:"name"`
		CustomerTeam    string `json:"customer_team"`
		ProfileID       string `json:"profile_id"`
		BudgetUSD       string `json:"budget_usd"`
		BudgetPeriod    string `json:"budget_period"`
		SoftBudget      bool   `json:"soft_budget"`
		AlertThresholds []int  `json:"alert_thresholds"`
		Disabled        bool   `json:"disabled"`
		TPM             int64  `json:"tpm"`
		TPD             int64  `json:"tpd"`
		// ModelAllowances: hard USD allowances per model alias,
		// each optionally falling back to a cheaper alias when exhausted.
		ModelAllowances []store.CustomerModelAllowance `json:"model_allowances"`
		// Budgets: up to four budget windows with distinct periods.
		// Several entries are the whole list (a budget_usd beside them must
		// be their first window's); one entry beside a different budget_usd
		// is settled against the stored record (store.normalizeCustomerWindows).
		Budgets []store.CustomerBudgetWindow `json:"budgets"`
	}
	if !decodeAdminJSON(w, r, &input, 16384) {
		return
	}
	if !s.customerWindowsAllowed(w, r, input.Budgets) {
		return
	}
	if !s.customerLimitsAllowed(w, r, input.TPM, input.TPD, input.ModelAllowances) {
		return
	}
	if input.CustomerTeam != "" && kind != store.CustomerKindMember {
		problem(w, 422, "invalid_customer", "Only a member has a customer_team")
		return
	}
	if input.BudgetPeriod != "" && !customerPeriodAllowed(s.current(r), input.BudgetPeriod) {
		problem(w, 422, "feature_disabled", "week, quarter and year need calendar_budget_periods; lifetime needs lifetime_budget_limits")
		return
	}
	v := store.CustomerRecord{TeamID: r.PathValue("team"), OrgID: r.PathValue("org"), Kind: kind, ID: id, Name: input.Name, CustomerTeam: input.CustomerTeam, ProfileID: input.ProfileID, CustomerBudget: store.CustomerBudget{BudgetUSD: input.BudgetUSD, BudgetPeriod: input.BudgetPeriod, SoftBudget: input.SoftBudget, AlertThresholds: input.AlertThresholds, Budgets: input.Budgets}, Disabled: input.Disabled, TPM: input.TPM, TPD: input.TPD, ModelAllowances: input.ModelAllowances}
	if input.Version != nil && *input.Version < 1 {
		problem(w, 400, "invalid_version", "version must be a positive integer, or omitted to create")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := s.store.PutCustomerRecord(ctx, v, input.Version, requestIDOf(r))
	if err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	adminJSONResponse(w, out)
}

func customerVersionParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	n, err := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	if err != nil || n < 1 {
		problem(w, 400, "invalid_version", "version is required as a positive integer")
		return 0, false
	}
	return n, true
}

func (s *Server) deleteCustomerOrganization(w http.ResponseWriter, r *http.Request) {
	s.deleteCustomerRecord(w, r, store.CustomerKindOrg, r.PathValue("org"))
}

func (s *Server) deleteCustomerChild(w http.ResponseWriter, r *http.Request) {
	kind, ok := customerKinds[r.PathValue("kind")]
	if !ok {
		problem(w, 404, "not_found", "Use teams, members or profiles")
		return
	}
	s.deleteCustomerRecord(w, r, kind, r.PathValue("id"))
}

func (s *Server) deleteCustomerRecord(w http.ResponseWriter, r *http.Request, kind, id string) {
	a, ok := s.customerReady(w, r, true)
	if !ok {
		return
	}
	if !a.canWrite(r.PathValue("team")) {
		customerTeamForbidden(w)
		return
	}
	version, ok := customerVersionParam(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.DeleteCustomerRecord(ctx, r.PathValue("team"), r.PathValue("org"), kind, id, version, requestIDOf(r)); err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) putCustomerOverride(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, true)
	if !ok {
		return
	}
	if !a.canWrite(r.PathValue("team")) {
		customerTeamForbidden(w)
		return
	}
	if !customerDirectOverrideAllowed(w, s.current(r), a) {
		return
	}
	var input struct {
		Version   int64     `json:"version"`
		BudgetUSD string    `json:"budget_usd"`
		ExpiresAt time.Time `json:"expires_at"`
		Reason    string    `json:"reason"`
		// BudgetPeriod: the budget window the override replaces;
		// omitted, the member's first window.
		BudgetPeriod string `json:"budget_period"`
	}
	if !decodeAdminJSON(w, r, &input, 2048) {
		return
	}
	if !s.customerOverridePeriodAllowed(w, r, input.BudgetPeriod) {
		return
	}
	if input.Version < 1 {
		problem(w, 400, "invalid_version", "version (the member's) is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := s.store.SetCustomerOverride(ctx, r.PathValue("team"), r.PathValue("org"), r.PathValue("id"), &store.CustomerOverride{BudgetUSD: input.BudgetUSD, ExpiresAt: input.ExpiresAt, Reason: input.Reason, BudgetPeriod: input.BudgetPeriod}, input.Version, requestIDOf(r))
	if err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	adminJSONResponse(w, out)
}

func (s *Server) deleteCustomerOverride(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, true)
	if !ok {
		return
	}
	if !a.canWrite(r.PathValue("team")) {
		customerTeamForbidden(w)
		return
	}
	if !customerDirectOverrideAllowed(w, s.current(r), a) {
		return
	}
	version, ok := customerVersionParam(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := s.store.SetCustomerOverride(ctx, r.PathValue("team"), r.PathValue("org"), r.PathValue("id"), nil, version, requestIDOf(r))
	if err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	adminJSONResponse(w, out)
}

func (s *Server) customerUsage(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	now := time.Now().UTC()
	f := store.CustomerUsageFilter{From: now.AddDate(0, 0, -30), To: now, Team: q.Get("team"), Org: q.Get("org"), By: q.Get("by")}
	if f.By == "" {
		f.By = "org"
	}
	for name, target := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				problem(w, 400, "invalid_range", "from and to must be RFC 3339 times")
				return
			}
			*target = t.UTC()
		}
	}
	if !f.From.Before(f.To) || f.To.Sub(f.From) > 366*24*time.Hour {
		problem(w, 400, "invalid_range", "from must precede to by at most 366 days")
		return
	}
	if !config.ValidTeamID(f.Team) || f.Org != "" && !config.ValidCustomerID(f.Org) {
		problem(w, 400, "invalid_filter", "team (a team id) is required; org must be a customer organization id")
		return
	}
	if !a.canRead(f.Team) {
		customerTeamForbidden(w)
		return
	}
	if !customerUsageGroups[f.By] {
		problem(w, 400, "invalid_group", "by must be org, team, member, day, model or day,model")
		return
	}
	format := q.Get("format")
	if format != "" && format != "json" && format != "csv" {
		problem(w, 400, "invalid_format", "format must be json or csv")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	f.BudgetCharges = s.current(r).Features["budget_charge_reports"]
	report, err := s.store.CustomerUsage(ctx, f)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Customer usage unavailable", err)
		return
	}
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="customer-usage.csv"`)
		out := csv.NewWriter(w)
		// The model column is present only in the groupings by model,
		// so the other exports keep their columns.
		byModel := f.By == "model" || f.By == "day,model"
		header := []string{"org", "customer_team", "member", "day", "requests", "input_tokens", "output_tokens", "estimated_usd", "valued_known", "valued_partial", "valued_unknown", "not_valued", "tokens_unknown", "valued_covered"}
		if byModel {
			header = append(header[:4], append([]string{"model"}, header[4:]...)...)
		}
		if f.BudgetCharges {
			header = append(header, budgetChargeCSVHeader...)
		}
		_ = out.Write(header)
		for _, row := range report.Rows {
			day := ""
			if row.Day != nil {
				day = row.Day.UTC().Format("2006-01-02")
			}
			lead := []string{corekit.CsvSafe(row.Org), corekit.CsvSafe(row.CustomerTeam), corekit.CsvSafe(row.Member), day}
			if byModel {
				lead = append(lead, corekit.CsvSafe(row.Model))
			}
			_ = out.Write(append(append(lead, strconv.FormatInt(row.Requests, 10), strconv.FormatInt(row.InputTokens, 10), strconv.FormatInt(row.OutputTokens, 10), row.EstimatedUSD, strconv.FormatInt(row.ValuedKnown, 10), strconv.FormatInt(row.ValuedPartial, 10), strconv.FormatInt(row.ValuedUnknown, 10), strconv.FormatInt(row.NotValued, 10), strconv.FormatInt(row.TokensUnknown, 10), strconv.FormatInt(row.ValuedCovered, 10)), budgetChargeCSV(row.BudgetCharge)...))
		}
		_ = out.Write([]string{"#truncated=" + strconv.FormatBool(report.Truncated)})
		out.Flush()
		return
	}
	adminJSONResponse(w, report)
}
