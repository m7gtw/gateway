package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Disable and trash. reversible_disable adds disable and enable for
// managed keys and teams, and enable for console users (whose delete
// already disables). trash_restore adds restore from the recycle bin
// inside trash.retention_days: a deleted key comes back with a new secret,
// a deleted team without the keys deleted with it, a disabled user as an
// enable. Every action is audited and respects the organization scope.

func (s *Server) trashRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/admin/keys/{id}/disable", s.disableKey(true))
	mux.HandleFunc("POST /api/admin/keys/{id}/enable", s.disableKey(false))
	mux.HandleFunc("POST /api/admin/teams/{id}/disable", s.disableTeam(true))
	mux.HandleFunc("POST /api/admin/teams/{id}/enable", s.disableTeam(false))
	mux.HandleFunc("POST /api/admin/users/{id}/enable", s.enableConsoleUser)
	mux.HandleFunc("POST /api/admin/recycle-bin/{kind}/{id}/restore", s.restoreFromBin)
}

func (s *Server) disableKey(disabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.identityEnabled(w, r, "reversible_disable", true) {
			return
		}
		id := r.PathValue("id")
		if len(id) > 64 || !(strings.HasPrefix(id, "vk_") || strings.HasPrefix(id, "sa_")) {
			problem(w, 400, "invalid_key", "Invalid managed key ID")
			return
		}
		session, _ := s.readSession(r)
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		err := s.store.SetManagedKeyDisabled(ctx, id, disabled, requestIDOf(r), session.UserID)
		// The key's authentication changes at once on this replica.
		s.forgetUnknownKeys()
		if notDelegated(w, err) {
			return
		}
		switch {
		case errors.Is(err, store.ErrIdentityNotFound):
			problem(w, 404, "key_not_found", "Managed key not found")
		case errors.Is(err, store.ErrDisableState):
			problem(w, 409, "key_state", "The key is already in that state, or revoked")
		case errors.Is(err, store.ErrDisableScope):
			problem(w, 403, "disabled_by_wider_scope", "A global or organization administrator disabled this key; only an administrator of that scope can enable it")
		case err != nil:
			s.fail(w, r, 503, "storage_unavailable", "Key could not be changed", err)
		default:
			event := "key_disabled"
			if !disabled {
				event = "key_enabled"
			}
			s.recordAlertEvent(s.current(r), event, id, map[string]string{"actor": corekit.ConsoleActor(session), "request_id": requestIDOf(r)}, time.Minute)
			w.WriteHeader(204)
		}
	}
}

func (s *Server) disableTeam(disabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.identityEnabled(w, r, "reversible_disable", true) {
			return
		}
		if !s.current(r).Features["team_management"] {
			problem(w, 404, "feature_disabled", "Team management is disabled")
			return
		}
		id := r.PathValue("id")
		if !corekit.SafeIdentityID.MatchString(id) {
			problem(w, 400, "invalid_team", "Invalid team ID")
			return
		}
		session, _ := s.readSession(r)
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		err := s.store.SetTeamDisabled(ctx, id, disabled, requestIDOf(r), session.UserID)
		s.forgetUnknownKeys()
		switch {
		case errors.Is(err, store.ErrIdentityDeclared):
			problem(w, 409, "yaml_owned", "YAML teams must be changed by the operator")
		case errors.Is(err, store.ErrIdentityNotFound):
			problem(w, 404, "team_not_found", "Team not found")
		case errors.Is(err, store.ErrDisableState):
			problem(w, 409, "team_state", "The team is already in that state")
		case errors.Is(err, store.ErrDisableScope):
			problem(w, 403, "disabled_by_wider_scope", "A global administrator disabled this team; only a global administrator can enable it")
		case err != nil:
			s.fail(w, r, 503, "storage_unavailable", "Team could not be changed", err)
		default:
			w.WriteHeader(204)
		}
	}
}

func (s *Server) enableConsoleUser(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "reversible_disable", true) {
		return
	}
	s.enableUser(w, r, 0)
}

func (s *Server) enableUser(w http.ResponseWriter, r *http.Request, window time.Duration) {
	if !s.current(r).Features["console_users"] {
		problem(w, 404, "feature_disabled", "Console users are disabled")
		return
	}
	id := r.PathValue("id")
	if !safeConsoleUserID.MatchString(id) {
		problem(w, 400, "invalid_console_user", "Invalid user ID")
		return
	}
	session, _ := s.readSession(r)
	if session.OrganizationID != "" && id == session.UserID {
		problem(w, 403, "own_role", "An organization admin cannot change its own user")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	err := s.store.EnableConsoleUser(ctx, id, window, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "console_user_not_found", "Disabled user not found")
	case errors.Is(err, store.ErrRestoreSCIMUser):
		problem(w, 409, "scim_managed", "This user is managed by SCIM; enable it in the identity provider")
	case errors.Is(err, store.ErrRestoreJITUser):
		problem(w, 409, "jit_pending", "This user awaits a JIT decision; approve or reject it")
	case errors.Is(err, store.ErrRestoreExpired):
		problem(w, 409, "restore_window_passed", "The restore window has passed; the tombstone stays for audit")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "User could not be enabled", err)
	default:
		w.WriteHeader(204)
	}
}

// restoreFromBin restores one tombstone. Only a global admin, or an
// organization admin inside its organization, reaches it (recycle_bin:restore).
func (s *Server) restoreFromBin(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "trash_restore", true) {
		return
	}
	c := s.current(r)
	if !c.Features["recycle_bin"] {
		problem(w, 404, "feature_disabled", "Recycle bin is disabled")
		return
	}
	window := c.Trash.Window()
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	switch r.PathValue("kind") {
	case "key":
		if len(id) > 64 || !(strings.HasPrefix(id, "vk_") || strings.HasPrefix(id, "sa_")) {
			problem(w, 400, "invalid_key", "Invalid managed key ID")
			return
		}
		secret := "gw_" + corekit.RandomHex(32)
		digest := sha256.Sum256([]byte(secret))
		k, err := s.store.RestoreManagedKey(ctx, id, digest[:], window, requestIDOf(r))
		s.forgetUnknownKeys()
		if s.restoreProblem(w, r, err) {
			return
		}
		// Shown once, like a new key; the old secret never works again.
		w.Header().Set("Cache-Control", "no-store")
		corekit.WriteJSON(w, 200, map[string]any{"key": k, "secret": secret})
	case "team":
		if !corekit.SafeIdentityID.MatchString(id) {
			problem(w, 400, "invalid_team", "Invalid team ID")
			return
		}
		err := s.store.RestoreTeam(ctx, id, window, requestIDOf(r))
		s.forgetUnknownKeys()
		if s.restoreProblem(w, r, err) {
			return
		}
		w.WriteHeader(204)
	case "user":
		s.enableUser(w, r, window)
	default:
		problem(w, 400, "invalid_kind", "kind is key, team or user; workloads are not restorable")
	}
}

func (s *Server) restoreProblem(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "tombstone_not_found", "Nothing to restore with that ID")
	case errors.Is(err, store.ErrRestoreExpired):
		problem(w, 409, "restore_window_passed", "The restore window has passed; the tombstone stays for audit")
	case errors.Is(err, store.ErrRestoreRevoked):
		problem(w, 409, "key_revoked", "The key was revoked before it was deleted; revoke is final")
	case errors.Is(err, store.ErrRestoreBlocked):
		problem(w, 409, "parent_deleted", "Restore its team or organization first")
	case errors.Is(err, store.ErrIdentityDeclared):
		problem(w, 409, "yaml_owned", "YAML teams must be changed by the operator")
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "name_taken", "A live object already uses that name")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Restore failed", err)
	}
	return true
}
