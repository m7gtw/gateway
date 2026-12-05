package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Bulk customer import/export and per-member erasure. An
// export is a portable document of one organization; an import writes one
// into the caller's own operator team in a single transaction. A member
// erasure is an end-user deletion job whose subject is the customer member.

var customerBulkRoutePermissions = map[string]string{
	"GET /api/admin/customer-portal/organizations/{team}/{org}/export": "customers:read",
	"POST /api/admin/customer-portal/organizations/{team}/import":      "customers:manage",
}

func init() {
	for route, permission := range customerBulkRoutePermissions {
		controlRoutePermissions[route] = permission
	}
}

// maxCustomerImportBytes bounds an import document (10,000 records).
const maxCustomerImportBytes = 8 << 20

func (s *Server) exportCustomerOrganization(w http.ResponseWriter, r *http.Request) {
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
	doc, err := s.store.ExportCustomerOrganization(ctx, r.PathValue("team"), r.PathValue("org"))
	if errors.Is(err, store.ErrCustomerNotFound) {
		problem(w, 404, "customer_not_found", "No such customer organization")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Customer records unavailable", err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="customer-organization.json"`)
	adminJSONResponse(w, doc)
}

func (s *Server) importCustomerOrganization(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, true)
	if !ok {
		return
	}
	team := r.PathValue("team")
	if !a.canWrite(team) {
		customerTeamForbidden(w)
		return
	}
	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "merge"
	}
	if mode != "merge" && mode != "create" {
		problem(w, 400, "invalid_mode", "mode must be merge or create")
		return
	}
	var doc store.CustomerExport
	r.Body = http.MaxBytesReader(w, r.Body, maxCustomerImportBytes)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&doc); err != nil {
		problem(w, 400, "invalid_request", "The body must be one customer-portal/v1 export document of at most 8 MiB")
		return
	}
	c := s.current(r)
	for _, v := range append(append(append([]store.CustomerRecord{doc.Organization}, doc.Profiles...), doc.Teams...), doc.Members...) {
		if v.BudgetPeriod != "" && !customerPeriodAllowed(c, v.BudgetPeriod) {
			problem(w, 422, "feature_disabled", "week, quarter and year need calendar_budget_periods; lifetime needs lifetime_budget_limits")
			return
		}
		if !s.customerLimitsAllowed(w, r, v.TPM, v.TPD, v.ModelAllowances) || !s.customerWindowsAllowed(w, r, v.Budgets) {
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.store.ImportCustomerOrganization(ctx, team, doc, mode, requestIDOf(r))
	if err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	adminJSONResponse(w, res)
}

// customerAutoRegister registers what an otherwise unknown customer of a
// trusted key lacks, behind configuration, and reports whether resolution
// should be retried:
//   - customer_portal.auto_register_organizations: the organization,
//     with its default member profile, under the per-team cap. Only when the
//     request would then resolve: it names no customer team (a new
//     organization has none), and no member unless members auto-register
//     too, so a refused request never leaves an organization behind.
//   - customer_portal.auto_register_members: the member, from the
//     default profile of its customer team, else of its organization.
func (s *Server) customerAutoRegister(r *http.Request, c *config.Config, team string, id store.CustomerIdentity) bool {
	registered := false
	if c.CustomerPortal.AutoRegisterOrganizations && id.Team == "" && (id.Member == "" || c.CustomerPortal.AutoRegisterMembers) {
		p := c.CustomerPortal.AutoProfile()
		ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
		created, err := s.store.AutoRegisterCustomerOrganization(ctx, team, id.Org, store.CustomerAutoOrganization{Budget: store.CustomerBudget{BudgetUSD: p.OrganizationBudgetUSD, BudgetPeriod: p.OrganizationBudgetPeriod}, Profile: store.CustomerRecord{ID: p.ID, CustomerBudget: store.CustomerBudget{BudgetUSD: p.BudgetUSD, BudgetPeriod: p.BudgetPeriod}}, Max: c.CustomerPortal.MaxAutoOrganizationsOrDefault()}, requestIDOf(r))
		cancel()
		// The request is then refused as unknown; the operator sees why:
		// the cap, or a registration that could not be written (a timeout
		// behind other first requests of the team, storage trouble).
		switch {
		case err == nil || s.log == nil || errors.Is(err, store.ErrCustomerUnknown) || errors.Is(err, store.ErrCustomerInvalid):
		case errors.Is(err, store.ErrCustomerAutoCap):
			s.log.WarnContext(r.Context(), "customer_auto_register_capped", "request_id", requestIDOf(r), "team", team, "max_auto_organizations", c.CustomerPortal.MaxAutoOrganizationsOrDefault())
		default:
			cause := "storage"
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				cause = "timeout"
			}
			s.log.WarnContext(r.Context(), "customer_auto_register_failed", "request_id", requestIDOf(r), "team", team, "cause", cause)
		}
		registered = created && err == nil
	}
	if !c.CustomerPortal.AutoRegisterMembers || id.Member == "" {
		return registered
	}
	ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
	defer cancel()
	_, err := s.store.AutoRegisterCustomerMember(ctx, team, id.Org, id.Team, id.Member, requestIDOf(r))
	return registered || err == nil
}

// customerErasureRequest handles the customer member form of an end-user
// deletion request (customer_org and customer_member instead of end_user).
func (s *Server) customerErasureRequest(w http.ResponseWriter, r *http.Request, team, org, member string, dryRun, confirm bool) {
	if !s.current(r).Features["customer_portal"] {
		problem(w, 422, "customer_portal_disabled", "Customer member erasure requires the customer portal")
		return
	}
	if !config.ValidCustomerID(org) || !config.ValidCustomerID(member) {
		problem(w, 400, "invalid_customer", "customer_org and customer_member are customer IDs (1-64 of A-Z a-z 0-9 . _ @ : -)")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if dryRun {
		counts, err := s.store.CountCustomerMemberData(ctx, team, org, member)
		if err != nil {
			s.endUserDeletionProblem(w, r, err)
			return
		}
		if err = s.store.AuditEndUserDryRun(ctx, team, requestIDOf(r), counts.UsageEvents); err != nil {
			s.endUserDeletionProblem(w, r, err)
			return
		}
		holds, err := s.store.ActiveLegalHolds(ctx)
		if err != nil {
			s.endUserDeletionProblem(w, r, err)
			return
		}
		corekit.WriteManagedJSON(w, 200, map[string]any{"dry_run": true, "team": team, "subject": "customer_member", "customer_org": org, "counts": counts, "blocked_by_legal_hold": holds > 0})
		return
	}
	if !confirm {
		problem(w, 400, "confirmation_required", "Set confirm to true to erase this member; run with dry_run first to see the counts")
		return
	}
	session, _ := s.readSession(r)
	job, created, err := s.store.RequestCustomerMemberErasure(ctx, session.UserID, team, org, member, requestIDOf(r))
	if err != nil {
		s.endUserDeletionProblem(w, r, err)
		return
	}
	job = s.drainEndUserDeletion(ctx, job, 5*time.Second)
	if created {
		corekit.WriteManagedJSON(w, 201, job)
		return
	}
	corekit.WriteManagedJSON(w, 200, job)
}
