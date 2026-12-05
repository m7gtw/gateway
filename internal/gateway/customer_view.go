package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// Customer identity for evaluation runs and the self-service customer
// view.

var customerViewRoutePermissions = map[string]string{
	"POST /api/admin/customer-portal/organizations/{team}/{org}/view-tokens": "customers:manage",
	"POST /api/admin/customer-portal/view-tokens/{team}/{id}/revoke":         "customers:manage",
}

func init() {
	for route, permission := range customerViewRoutePermissions {
		controlRoutePermissions[route] = permission
	}
}

// evalRunCustomer checks the customer an evaluation run is charged to: the
// customer portal is on, the session manages that team's customers, and
// the customer is registered and enabled.
func (s *Server) evalRunCustomer(w http.ResponseWriter, r *http.Request, team string, id store.CustomerIdentity) (store.CustomerIdentity, bool) {
	if !s.current(r).Features["customer_portal"] {
		problem(w, 422, "customer_portal_disabled", "A run's customer needs the customer portal")
		return id, false
	}
	if !s.customerAccessOf(r).canWrite(team) {
		customerTeamForbidden(w)
		return id, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	resolved, err := s.store.ResolveCustomer(ctx, team, id)
	switch {
	case errors.Is(err, store.ErrCustomerUnknown), errors.Is(err, store.ErrCustomerMismatch):
		problem(w, 422, "customer_unknown", "The run's customer is not registered for the dataset's team")
		return id, false
	case errors.Is(err, store.ErrCustomerDisabled):
		problem(w, 403, "customer_disabled", "The customer is disabled")
		return id, false
	case err != nil:
		s.fail(w, r, 503, "customer_unavailable", "Customer records unavailable", err)
		return id, false
	}
	return resolved, true
}

func (s *Server) customerSelfServiceReady(w http.ResponseWriter, r *http.Request) bool {
	if !s.current(r).Features["customer_self_service"] {
		problem(w, 404, "feature_disabled", "The self-service customer view is disabled")
		return false
	}
	return true
}

// mintCustomerViewToken issues a read-only view token for an organization
// or one member; its link is given to that customer.
func (s *Server) mintCustomerViewToken(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, true)
	if !ok || !s.customerSelfServiceReady(w, r) {
		return
	}
	team := r.PathValue("team")
	if !a.canWrite(team) {
		customerTeamForbidden(w)
		return
	}
	var input struct {
		Member     string `json:"member"`
		TTLMinutes int    `json:"ttl_minutes"`
	}
	if !decodeAdminJSON(w, r, &input, 1024) {
		return
	}
	c := s.current(r)
	if input.TTLMinutes == 0 {
		input.TTLMinutes = 60
	}
	if input.TTLMinutes < 1 || input.TTLMinutes > c.CustomerPortal.ViewTokenMaxMinutesOrDefault() {
		problem(w, 422, "invalid_customer", "ttl_minutes must be 1 to customer_portal.view_token_max_minutes")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, token, err := s.store.MintCustomerViewToken(ctx, team, r.PathValue("org"), input.Member, time.Duration(input.TTLMinutes)*time.Minute, requestIDOf(r))
	if errors.Is(err, store.ErrCustomerCredentialLimit) {
		problem(w, 409, "view_token_limit", "This organization already has 1,000 live view tokens")
		return
	}
	if err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	writeCustomerJSON(w, map[string]any{"view_token": v, "token": token, "path": "/customer-view#token=" + token})
}

func (s *Server) revokeCustomerViewToken(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, true)
	if !ok || !s.customerSelfServiceReady(w, r) {
		return
	}
	team := r.PathValue("team")
	if !a.canWrite(team) {
		customerTeamForbidden(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.RevokeCustomerViewToken(ctx, team, r.PathValue("id"), requestIDOf(r)); err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// customerView answers a view token holder with its own scope only: the
// ceiling and committed spend of the organization or member and its usage
// by UTC day over the last 30 days (at most 366 with from and to).
func (s *Server) customerView(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	c := s.current(r)
	if !c.Features["customer_portal"] || !c.Features["customer_self_service"] {
		problem(w, 404, "feature_disabled", "The self-service customer view is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "The customer view requires PostgreSQL", errNoStorage)
		return
	}
	token, ok := bearerToken(r)
	client, now := bearerClient(r), time.Now()
	if !ok || !strings.HasPrefix(token, store.CustomerViewTokenPrefix) {
		problem(w, 401, "unauthorized", "A customer view token is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	// A valid token is always admitted; the limit only slows wrong ones.
	v, err := s.store.CustomerViewByToken(ctx, token)
	if errors.Is(err, store.ErrCustomerNotFound) {
		if _, limited := s.bearerFailures.blocked(client, now); limited {
			problem(w, 429, "rate_limited", "Too many invalid view tokens from this address; retry later")
			return
		}
		s.bearerFailures.fail(client, now)
		problem(w, 401, "unauthorized", "The view link is invalid, expired or revoked")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Customer view unavailable", err)
		return
	}
	view, err := s.store.CustomerSelfViewOf(ctx, v)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Customer view unavailable", err)
		return
	}
	to := time.Now().UTC()
	from := to.AddDate(0, 0, -30)
	report, err := s.store.CustomerUsage(ctx, store.CustomerUsageFilter{From: from, To: to, Team: v.TeamID, Org: v.OrgID, Member: v.Member, By: "day", BudgetCharges: s.current(r).Features["budget_charge_reports"]})
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Customer usage unavailable", err)
		return
	}
	// The report names no operator team, key or other member.
	type day struct {
		Day           *time.Time `json:"day"`
		Requests      int64      `json:"requests"`
		InputTokens   int64      `json:"input_tokens"`
		OutputTokens  int64      `json:"output_tokens"`
		EstimatedUSD  string     `json:"estimated_usd"`
		NotValued     int64      `json:"not_valued"`
		TokensUnknown int64      `json:"tokens_unknown"`
		// BudgetCharge is what the budgets took.
		BudgetCharge *store.BudgetChargeSummary `json:"budget_charge,omitempty"`
	}
	days := []day{}
	for _, row := range report.Rows {
		days = append(days, day{Day: row.Day, Requests: row.Requests, InputTokens: row.InputTokens, OutputTokens: row.OutputTokens, EstimatedUSD: row.EstimatedUSD, NotValued: row.NotValued + row.ValuedPartial + row.ValuedUnknown, TokensUnknown: row.TokensUnknown, BudgetCharge: row.BudgetCharge})
	}
	adminJSONResponse(w, map[string]any{"view": view, "from": from, "to": to, "usage": days, "truncated": report.Truncated})
}

// serveCustomerView serves the console's read-only customer view page; the
// token travels in the URL fragment, never to the server in a URL.
func (s *Server) serveCustomerView(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	c := s.current(r)
	if !c.Features["customer_portal"] || !c.Features["customer_self_service"] || !c.Features["ui"] {
		problem(w, 404, "feature_disabled", "The self-service customer view is disabled")
		return
	}
	copy := r.Clone(r.Context())
	u := *r.URL
	u.Path = "/ui"
	copy.URL = &u
	s.serveUI(w, copy)
}
