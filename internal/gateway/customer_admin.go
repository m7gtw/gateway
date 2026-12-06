package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Team-scoped customer administration. Global administrators
// manage every team's customers and viewers read them; a team
// administrator manages only the customers of the teams it administers; a
// scoped customer credential (an operator backend's server-side secret,
// flag customer_portal_credentials) reads or manages only its own team's
// customers and reaches no other control-plane route. Every write is
// authorized again inside its store transaction.

// customerCredentialRole is the session role of a scoped credential. It is
// not a console role: no user can hold it and consolePermissions has none.
const customerCredentialRole = "customer_credential"

var customerCredentialRoutePermissions = map[string]string{
	"GET /api/admin/customer-portal/credentials":              "customer_credentials:manage",
	"POST /api/admin/customer-portal/credentials":             "customer_credentials:manage",
	"POST /api/admin/customer-portal/credentials/{id}/revoke": "customer_credentials:manage",
}

func init() {
	for route, permission := range customerCredentialRoutePermissions {
		controlRoutePermissions[route] = permission
	}
}

// customerCredentialRoute: the routes a scoped credential may reach, the
// customer record, usage and approval routes. Credential and trust
// management stay with people.
func customerCredentialRoute(pattern string) bool {
	p := controlRoutePermissions[pattern]
	return (p == "customers:read" || p == "customers:manage") && strings.Contains(pattern, " /api/admin/customer-portal") && !strings.Contains(pattern, "/trusted-keys/")
}

// customerCredentialSession authenticates a scoped credential presented as
// a Bearer value, live, on a customer route only.
func (s *Server) customerCredentialSession(r *http.Request, token string) (adminSession, bool) {
	c := s.current(r)
	if !c.Features["customer_portal"] || !c.Features["customer_portal_credentials"] || s.store == nil || !customerCredentialRoute(r.Pattern) {
		return adminSession{}, false
	}
	client, now := bearerClient(r), time.Now()
	// The right credential is always admitted, as for the shared token: the
	// failure limit only slows wrong guesses, so nobody sharing the client
	// address can lock the backend out.
	// A customer backend's lookup, before any console session exists:
	// the unreserved share, not the console's.
	ctx, cancel := s.requestStoreContext(r.Context(), 2*time.Second)
	if corekit.OrganizationAdminsEnabled(c) {
		ctx = store.WithOrganizationAdmins(ctx)
	}
	cred, err := s.store.CustomerCredentialByToken(ctx, token, c.Features["membership_roles"])
	cancel()
	if err != nil {
		if _, limited := s.bearerFailures.blocked(client, now); limited {
			s.metrics.AdminBearerFailure("rate_limited")
			return adminSession{}, false
		}
		if errors.Is(err, store.ErrCustomerNotFound) {
			s.bearerFailures.fail(client, now)
			s.bearerRejected(r, client, "invalid")
		} else {
			// A database that did not answer makes the caller answer 503
			// (refuseSession), never a 401 the backend would read as a
			// revoked credential.
			s.noteSessionStorage(r, err)
			if s.log != nil {
				// gateway:problem-logged the caller answers 503 or 401; the storage cause is logged here once
				s.log.WarnContext(r.Context(), "customer_credential_lookup_failed", "request_id", requestIDOf(r), "error", err.Error())
			}
		}
		return adminSession{}, false
	}
	session := adminSession{Role: customerCredentialRole, Bearer: true, CredentialID: cred.ID, CredentialAccess: cred.Access, TeamIDs: []string{cred.TeamID}, AdminTeamIDs: []string{}}
	if cred.Access == "manage" {
		session.AdminTeamIDs = []string{cred.TeamID}
	}
	return session, true
}

// runCustomerCredentialSweep revokes, once a minute, the customer
// credentials whose issuer lost the administration of their team (the live
// check already refuses them at every use; this records the revocation for
// credentials nobody presents). It runs whatever the flags, so a
// credential never revives when they are turned on again.
func (s *Server) runCustomerCredentialSweep(ctx context.Context) {
	if s.store == nil {
		return
	}
	bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	defer cancel()
	if corekit.OrganizationAdminsEnabled(s.config.Load()) {
		bounded = store.WithOrganizationAdmins(bounded)
	}
	n, err := s.store.RevokeOrphanedCustomerCredentials(bounded, s.config.Load().Features["membership_roles"])
	if err != nil {
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "customer_credential_sweep_failed", "error", err.Error())
		}
		return
	}
	if n > 0 {
		s.log.InfoContext(ctx, "customer_credentials_revoked", "reason", "issuer_lost", "count", n)
	}
}

// customerAccess is what a session may do with customer records.
type customerAccess struct {
	allRead, allWrite bool
	read, write       map[string]bool
	credential        bool
	person            bool
}

func (a customerAccess) canRead(team string) bool  { return a.allRead || a.read[team] }
func (a customerAccess) canWrite(team string) bool { return a.allWrite || a.write[team] }
func (a customerAccess) anyWrite() bool            { return a.allWrite || len(a.write) > 0 }

// readTeams is nil for global readers, else the readable teams.
func (a customerAccess) readTeams() []string {
	if a.allRead {
		return nil
	}
	out := []string{}
	for team := range a.read {
		out = append(out, team)
	}
	return out
}

func (s *Server) customerAccessOf(r *http.Request) customerAccess {
	session, _ := s.readSession(r)
	a := customerAccess{read: map[string]bool{}, write: map[string]bool{}}
	switch {
	case session.CredentialID != "":
		a.credential = true
		for _, team := range session.TeamIDs {
			a.read[team] = true
		}
		for _, team := range session.AdminTeamIDs {
			a.write[team] = true
		}
	case session.Role == "admin":
		a.allRead, a.allWrite, a.person = true, true, true
	case session.Role == "viewer":
		a.allRead = true
	case session.Role == "team_admin":
		a.person = true
		for _, team := range corekit.KeyAdminTeams(s.current(r), session) {
			a.read[team], a.write[team] = true, true
		}
	}
	return a
}

// customerTeamForbidden answers a team outside the session's scope.
func customerTeamForbidden(w http.ResponseWriter) {
	problem(w, 403, "team_forbidden", "This operator team's customers are outside this session's scope")
}

func (s *Server) customerCredentialsReady(w http.ResponseWriter, r *http.Request, write bool) (customerAccess, bool) {
	a, ok := s.customerReady(w, r, write)
	if !ok {
		return a, false
	}
	if !s.current(r).Features["customer_portal_credentials"] {
		problem(w, 404, "feature_disabled", "Customer credentials are disabled")
		return a, false
	}
	if !a.person {
		problem(w, 403, "role_forbidden", "Customer credentials are issued by a global or team administrator")
		return a, false
	}
	return a, true
}

func (s *Server) listCustomerCredentials(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerCredentialsReady(w, r, false)
	if !ok {
		return
	}
	teams := a.readTeams()
	if team := r.URL.Query().Get("team"); team != "" {
		if !a.canRead(team) {
			customerTeamForbidden(w)
			return
		}
		teams = []string{team}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.CustomerCredentials(ctx, teams)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Customer credentials unavailable", err)
		return
	}
	adminJSONResponse(w, map[string]any{"items": items})
}

func (s *Server) createCustomerCredential(w http.ResponseWriter, r *http.Request) {
	a, ok := s.customerCredentialsReady(w, r, true)
	if !ok {
		return
	}
	var input struct {
		Team      string     `json:"team"`
		Name      string     `json:"name"`
		Access    string     `json:"access"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if !decodeAdminJSON(w, r, &input, 2048) {
		return
	}
	if !config.ValidTeamID(input.Team) {
		problem(w, 422, "invalid_customer", "team must be an operator team id")
		return
	}
	if input.Access == "" {
		input.Access = "manage"
	}
	if !a.canWrite(input.Team) {
		customerTeamForbidden(w)
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	cred, secret, err := s.store.CreateCustomerCredential(ctx, input.Team, input.Name, input.Access, input.ExpiresAt, requestIDOf(r))
	if errors.Is(err, store.ErrCustomerCredentialLimit) {
		problem(w, 409, "credential_limit", "This team already holds 100 active customer credentials; revoke one first")
		return
	}
	if errors.Is(err, store.ErrCustomerInvalid) {
		problem(w, 422, "invalid_customer", "name 1-120 characters on one line, access read or manage, expires_at in the future and within 1095 days")
		return
	}
	if err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"credential": cred, "secret": secret})
}

func (s *Server) revokeCustomerCredential(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.customerCredentialsReady(w, r, true); !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	cred, err := s.store.RevokeCustomerCredential(ctx, r.PathValue("id"), requestIDOf(r))
	if err != nil {
		s.customerStoreError(w, r, err)
		return
	}
	adminJSONResponse(w, cred)
}
