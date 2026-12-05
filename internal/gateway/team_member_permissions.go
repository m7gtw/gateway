package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Team member permissions: a team delegates key actions to its
// plain members. The database decides each action inside the transaction
// that writes the key, so these routes only read and replace the list.

// memberKeyRoutes are the key routes a plain member may reach; the store
// refuses unless the key's team delegates the action.
var memberKeyRoutes = map[string]bool{
	"PUT /api/admin/keys/{id}/tags":                       true,
	"POST /api/admin/keys/{id}/rotation-schedule":         true,
	"POST /api/admin/keys/{id}/rotation-schedule/confirm": true,
	"DELETE /api/admin/keys/{id}/rotation-schedule":       true,

	"POST /api/admin/keys":             true,
	"POST /api/admin/keys/{id}/rotate": true,
	"POST /api/admin/keys/{id}/revoke": true,
	"DELETE /api/admin/keys/{id}":      true,
}

func memberKeyRoute(role string, r *http.Request) bool {
	return (role == "user" || role == "team_viewer") && memberKeyRoutes[r.Pattern]
}

func (s *Server) getTeamMemberPermissions(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "team_management", false) {
		return
	}
	session, _ := s.readSession(r)
	id := r.PathValue("id")
	if corekit.ScopedConsoleRole(session.Role) && !corekit.ContainsString(session.TeamIDs, id) {
		problem(w, 404, "identity_not_found", "Identity not found")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	actions, err := s.store.TeamMemberPermissions(ctx, id)
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "identity_not_found", "Identity not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Team storage unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"team_id": id, "member_permissions": actions, "available": store.MemberKeyActions})
}

func (s *Server) putTeamMemberPermissions(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "team_management", true) {
		return
	}
	var in struct {
		MemberPermissions []string `json:"member_permissions"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	seen := map[string]bool{}
	actions := []string{}
	for _, a := range in.MemberPermissions {
		if !corekit.ContainsString(store.MemberKeyActions, a) || seen[a] {
			problem(w, 400, "invalid_permissions", "Use keys:create, keys:rotate, keys:revoke or keys:delete, each once")
			return
		}
		seen[a] = true
		actions = append(actions, a)
	}
	session, _ := s.readSession(r)
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	id := r.PathValue("id")
	err := s.store.SetTeamMemberPermissions(ctx, id, actions, requestIDOf(r), session.UserID)
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "identity_not_found", "Identity not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Team storage unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"team_id": id, "member_permissions": actions, "available": store.MemberKeyActions})
}

// memberKeyActions lists, for a scoped session, the teams that delegate key
// actions to it, so the console shows only what will be allowed.
func (s *Server) memberKeyActions(r *http.Request, session adminSession) map[string][]string {
	out := map[string][]string{}
	if s.store == nil || session.UserID == "" || !s.current(r).Features["team_management"] {
		return out
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if got, err := s.store.MemberKeyActions(ctx, session.UserID); err == nil {
		out = got
		if session.CustomRoleID != "" {
			for team, actions := range out {
				kept := []string{}
				for _, a := range actions {
					if customPermission(session, a) {
						kept = append(kept, a)
					}
				}
				out[team] = kept
			}
		}
	}
	return out
}

// notDelegated answers a member of the key's team whose team does not
// delegate the action: the key is visible to them, so 403, not 404.
func notDelegated(w http.ResponseWriter, err error) bool {
	if errors.Is(err, store.ErrCustomRoleDenied) {
		problem(w, 403, "custom_role_forbidden", "Your custom role does not permit this key action")
		return true
	}
	if !errors.Is(err, store.ErrActionNotDelegated) {
		return false
	}
	problem(w, 403, "action_not_delegated", "Your team does not delegate this key action to members")
	return true
}
