package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Member override approval requests. Anyone who manages a
// team's customers (a team administrator, a managing customer credential,
// a global administrator) may request an override for a member; a person
// other than the requester who administers the team decides it. With
// customer_portal.require_override_approval only global administrators keep
// the direct override write. Request and decision notify the alert
// channels subscribed to customer_override_requested and
// customer_override_decided.

var customerOverrideRoutePermissions = map[string]string{
	"GET /api/admin/customer-portal/override-requests":                                          "customers:read",
	"POST /api/admin/customer-portal/organizations/{team}/{org}/members/{id}/override-requests": "customers:manage",
	"POST /api/admin/customer-portal/override-requests/{id}/approve":                            "customer_overrides:approve",
	"POST /api/admin/customer-portal/override-requests/{id}/deny":                               "customer_overrides:approve",
}

func init() {
	for route, permission := range customerOverrideRoutePermissions {
		controlRoutePermissions[route] = permission
	}
}

// customerDirectOverrideAllowed: with require_override_approval only a
// global administrator sets or clears an override directly.
func customerDirectOverrideAllowed(w http.ResponseWriter, c *config.Config, a customerAccess) bool {
	if c.CustomerPortal.RequireOverrideApproval && !a.allWrite {
		problem(w, 403, "approval_required", "Member overrides need an approval request (customer_portal.require_override_approval)")
		return false
	}
	return true
}

func (s *Server) customerRequestError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrCustomerRequestPending):
		problem(w, 409, "request_pending", "This member already has a pending override request")
	case errors.Is(err, store.ErrCustomerRequestClosed):
		problem(w, 409, "request_closed", "The request was already decided, has lapsed, or its override expiry has passed")
	case errors.Is(err, store.ErrCustomerSelfApproval):
		problem(w, 403, "self_approval", "The requester cannot decide its own request")
	default:
		s.customerStoreError(w, r, err)
	}
}

func (s *Server) listCustomerOverrideRequests(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	teams := a.readTeams()
	if team := q.Get("team"); team != "" {
		if !a.canRead(team) {
			customerTeamForbidden(w)
			return
		}
		teams = []string{team}
	}
	org, state := q.Get("org"), q.Get("state")
	if org != "" && !config.ValidCustomerID(org) || state != "" && state != "pending" && state != "approved" && state != "denied" && state != "expired" {
		problem(w, 400, "invalid_filter", "org must be a customer organization id; state pending, approved, denied or expired")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.CustomerOverrideRequests(ctx, teams, org, state)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Override requests unavailable", err)
		return
	}
	adminJSONResponse(w, map[string]any{"items": items})
}

func (s *Server) createCustomerOverrideRequest(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerReady(w, r, true)
	if !ok {
		return
	}
	if !a.canWrite(r.PathValue("team")) {
		customerTeamForbidden(w)
		return
	}
	var input struct {
		BudgetUSD string    `json:"budget_usd"`
		ExpiresAt time.Time `json:"expires_at"`
		Reason    string    `json:"reason"`
		// BudgetPeriod: the budget window the override would replace.
		BudgetPeriod string `json:"budget_period"`
	}
	if !decodeAdminJSON(w, r, &input, 2048) {
		return
	}
	if !s.customerOverridePeriodAllowed(w, r, input.BudgetPeriod) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := s.store.RequestCustomerOverride(ctx, r.PathValue("team"), r.PathValue("org"), r.PathValue("id"), store.CustomerOverride{BudgetUSD: input.BudgetUSD, ExpiresAt: input.ExpiresAt, Reason: input.Reason, BudgetPeriod: input.BudgetPeriod}, s.current(r).CustomerPortal.OverrideRequestTTL(), requestIDOf(r))
	if err != nil {
		s.customerRequestError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	writeCustomerJSON(w, out)
}

func (s *Server) approveCustomerOverrideRequest(w http.ResponseWriter, r *http.Request) {
	s.decideCustomerOverrideRequest(w, r, true)
}

func (s *Server) denyCustomerOverrideRequest(w http.ResponseWriter, r *http.Request) {
	s.decideCustomerOverrideRequest(w, r, false)
}

func (s *Server) decideCustomerOverrideRequest(w http.ResponseWriter, r *http.Request, approve bool) {
	a, ok := s.customerReady(w, r, true)
	if !ok {
		return
	}
	if !a.person {
		problem(w, 403, "role_forbidden", "Override requests are decided by a global or team administrator")
		return
	}
	var input struct {
		Note string `json:"note"`
	}
	if !decodeAdminJSON(w, r, &input, 1024) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	// The store authorizes the request's team and refuses self-approval.
	out, err := s.store.DecideCustomerOverride(ctx, r.PathValue("id"), approve, input.Note, requestIDOf(r))
	if err != nil {
		s.customerRequestError(w, r, err)
		return
	}
	adminJSONResponse(w, out)
}

func writeCustomerJSON(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
}
