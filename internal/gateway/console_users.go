package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

var safeConsoleUserID = lazyregexp.New(`^usr_[a-f0-9]{32}$`)

func (s *Server) consoleUsersEnabled(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	if session.Role != "admin" && !organizationAdminRouteAllowed(session, r) {
		problem(w, 403, "role_forbidden", "Console user management requires an administrator")
		return adminSession{}, false
	}
	if !s.current(r).Features["console_users"] {
		problem(w, 404, "feature_disabled", "Console user management is disabled")
		return adminSession{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Console user storage unavailable", errNoStorage)
		return adminSession{}, false
	}
	return session, true
}

func (s *Server) listConsoleUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.consoleUsersEnabled(w, r, false); !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	users, err := s.store.ListConsoleUsers(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Console users unavailable", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": users})
}

func (s *Server) createConsoleUser(w http.ResponseWriter, r *http.Request) {
	session, ok := s.consoleUsersEnabled(w, r, true)
	if !ok {
		return
	}
	var input struct {
		Name           string             `json:"name"`
		Role           string             `json:"role"`
		TeamIDs        []string           `json:"team_ids"`
		Memberships    []store.Membership `json:"memberships"`
		OrganizationID *string            `json:"organization_id"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	name, valid := s.validateConsoleUser(w, r, input.Name, input.Role, input.TeamIDs)
	if !valid {
		return
	}
	roles, valid := s.membershipRoles(w, r, input.Role, input.TeamIDs, input.Memberships)
	if !valid {
		return
	}
	ctx, ok := s.userOrganizationContext(w, r, session, input.Role, input.OrganizationID)
	if !ok {
		return
	}
	secret := "gw_console_" + corekit.RandomHex(32)
	digest := sha256.Sum256([]byte(secret))
	ctx, cancel := s.adminStoreContext(ctx, 3*time.Second)
	defer cancel()
	user, err := s.store.CreateConsoleUserWithRoles(ctx, name, input.Role, input.TeamIDs, roles, digest[:], corekit.ConsoleActor(session), requestIDOf(r))
	if errors.Is(err, store.ErrOrganizationScope) {
		problem(w, 403, "organization_forbidden", "Users of an organization have team-scoped roles and only that organization's teams")
		return
	}
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 400, "invalid_team", "Team viewer membership requires active teams")
		return
	}
	if errors.Is(err, store.ErrIdentityExists) {
		problem(w, 409, "credential_collision", "Generated credential collision; retry")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Console user could not be created", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(map[string]any{"user": user, "secret": secret})
}

func (s *Server) validateConsoleUser(w http.ResponseWriter, r *http.Request, name, role string, teamIDs []string) (string, bool) {
	name = strings.TrimSpace(name)
	if len(name) < 2 || len(name) > 128 || strings.ContainsAny(name, "\r\n\x00") || !consoleRoleEnabled(s.current(r), role) {
		problem(w, 400, "invalid_console_user", "Name or role is invalid")
		return "", false
	}
	if (role == "team_viewer" || role == "user") && !s.current(r).Features["team_scoped_console"] {
		problem(w, 404, "feature_disabled", "Team-scoped console access is disabled")
		return "", false
	}
	if role == "team_admin" && !s.current(r).Features["team_admin_console"] {
		problem(w, 404, "feature_disabled", "Team administrator access is disabled")
		return "", false
	}
	if (corekit.ScopedConsoleRole(role) && (len(teamIDs) == 0 || len(teamIDs) > 20)) || (!corekit.ScopedConsoleRole(role) && len(teamIDs) != 0) {
		problem(w, 400, "invalid_console_user", "Scoped roles require 1–20 teams; global roles cannot have memberships")
		return "", false
	}
	seenTeams := map[string]bool{}
	for _, id := range teamIDs {
		if !corekit.SafeIdentityID.MatchString(id) || seenTeams[id] {
			problem(w, 400, "invalid_console_user", "Team IDs must be unique active team identifiers")
			return "", false
		}
		seenTeams[id] = true
	}
	return name, true
}

func (s *Server) updateConsoleUser(w http.ResponseWriter, r *http.Request) {
	session, ok := s.consoleUsersEnabled(w, r, true)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !safeConsoleUserID.MatchString(id) {
		problem(w, 400, "invalid_console_user", "Invalid user ID")
		return
	}
	var input struct {
		Version        *int64             `json:"version"`
		Name           string             `json:"name"`
		Role           string             `json:"role"`
		TeamIDs        []string           `json:"team_ids"`
		Memberships    []store.Membership `json:"memberships"`
		OrganizationID *string            `json:"organization_id"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 {
		problem(w, 400, "invalid_console_user", "Version is required")
		return
	}
	name, valid := s.validateConsoleUser(w, r, input.Name, input.Role, input.TeamIDs)
	if !valid {
		return
	}
	roles, valid := s.membershipRoles(w, r, input.Role, input.TeamIDs, input.Memberships)
	if !valid {
		return
	}
	if session.OrganizationID != "" && id == session.UserID {
		problem(w, 403, "own_role", "An organization admin cannot edit its own user")
		return
	}
	// An update without organization_id keeps the stored one, also for an
	// org_admin (the store refuses an org_admin without one).
	ctx, ok := r.Context(), true
	if input.OrganizationID != nil || input.Role != "org_admin" || session.OrganizationID != "" {
		ctx, ok = s.userOrganizationContext(w, r, session, input.Role, input.OrganizationID)
	}
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(ctx, 3*time.Second)
	defer cancel()
	if s.current(r).Features["idp_team_sync"] {
		ctx = store.WithIdPTeamSync(ctx)
	}
	ctx = lastAdministratorGuard(ctx, s.current(r))
	user, err := s.store.UpdateConsoleUserWithRoles(ctx, id, name, input.Role, input.TeamIDs, roles, *input.Version, corekit.ConsoleActor(session), requestIDOf(r))
	if errors.Is(err, store.ErrLastAdministrator) {
		refuseLastAdministrator(w)
		return
	}
	if errors.Is(err, store.ErrOrganizationScope) {
		problem(w, 403, "organization_forbidden", "Users of an organization have team-scoped roles and only that organization's teams")
		return
	}
	if errors.Is(err, store.ErrConsoleUserNotFound) {
		problem(w, 404, "console_user_not_found", "User not found or disabled")
		return
	}
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 400, "invalid_team", "Membership requires active teams")
		return
	}
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "User changed; refresh and retry")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Console user could not be updated", err)
		return
	}
	s.forgetUnknownKeys()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(user)
}

func (s *Server) disableConsoleUser(w http.ResponseWriter, r *http.Request) {
	session, ok := s.consoleUsersEnabled(w, r, true)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !safeConsoleUserID.MatchString(id) {
		problem(w, 400, "invalid_console_user", "Invalid user ID")
		return
	}
	if session.OrganizationID != "" && id == session.UserID {
		problem(w, 403, "own_role", "An organization admin cannot disable its own user")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	err := s.store.DisableConsoleUser(lastAdministratorGuard(ctx, s.current(r)), id, corekit.ConsoleActor(session), requestIDOf(r))
	if errors.Is(err, store.ErrLastAdministrator) {
		refuseLastAdministrator(w)
		return
	}
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "console_user_not_found", "User not found or already disabled")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Console user could not be disabled", err)
		return
	}
	s.forgetUnknownKeys()
	w.WriteHeader(204)
}

// membershipRoles validates explicit per-team roles. They exist only under
// membership_roles; the rule is the Enterprise module's (ee/teamconsole).
func (s *Server) membershipRoles(w http.ResponseWriter, r *http.Request, role string, teamIDs []string, memberships []store.Membership) (map[string]string, bool) {
	if memberships == nil {
		return nil, true
	}
	if !s.current(r).Features["membership_roles"] {
		problem(w, 400, "feature_disabled", "Per-membership roles are disabled")
		return nil, false
	}
	if eehooks.MembershipRoles == nil {
		problem(w, 400, "feature_disabled", "Per-membership roles are disabled")
		return nil, false
	}
	roles, ok := eehooks.MembershipRoles(role, teamIDs, memberships)
	if !ok {
		problem(w, 400, "invalid_membership", "Each membership must reference a listed team once, with role member or admin; admin is only for team administrators")
		return nil, false
	}
	return roles, true
}

// userOrganizationContext applies the organization rules of a user write:
// an organization admin grants only team-scoped roles, in its own
// organization (a different organization_id is refused, never followed);
// a global administrator may place a user in an organization, and must for
// org_admin. Only team-scoped roles and org_admin carry an organization; an
// empty organization_id clears it (also with the flag off, so single-tenant
// edits are never blocked by an earlier placement). The store checks the
// stored target again in its transaction.
func (s *Server) userOrganizationContext(w http.ResponseWriter, r *http.Request, session adminSession, role string, organizationID *string) (context.Context, bool) {
	ctx := r.Context()
	c := s.current(r)
	if session.OrganizationID != "" {
		if !corekit.ScopedConsoleRole(role) || organizationID != nil && *organizationID != session.OrganizationID {
			problem(w, 403, "organization_forbidden", "An organization admin grants only team-scoped roles in its own organization")
			return ctx, false
		}
		return ctx, true
	}
	if organizationID == nil {
		if role == "org_admin" {
			problem(w, 400, "invalid_console_user", "org_admin needs organization_id")
			return ctx, false
		}
		return ctx, true
	}
	if *organizationID == "" {
		if role == "org_admin" {
			problem(w, 400, "invalid_console_user", "org_admin needs organization_id")
			return ctx, false
		}
		return store.WithUserOrganization(ctx, ""), true
	}
	if !corekit.OrganizationAdminsEnabled(c) || !organizationRef.MatchString(*organizationID) || !corekit.ScopedConsoleRole(role) && role != "org_admin" {
		problem(w, 400, "invalid_console_user", "organization_id needs organization_admins, a valid organization and a team-scoped role or org_admin")
		return ctx, false
	}
	return store.WithUserOrganization(ctx, *organizationID), true
}
