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

// Administration of native console MFA: the mutable policy and a
// named user's safe status/reset. Both are global-administrator actions under
// native_mfa:manage; neither bypasses anybody's factor.

func (s *Server) nativeMFAAdminReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	if session.Role != "admin" {
		problem(w, 403, "role_forbidden", "Native MFA management requires a global administrator")
		return session, false
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Native MFA management accepts no query parameters")
		return session, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Native MFA storage unavailable", errNoStorage)
		return session, false
	}
	return session, true
}

func (s *Server) localMFAPolicyGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.nativeMFAAdminReady(w, r, false); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Native MFA policy refresh unavailable", err)
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	base := s.base.Admin.LocalMFABase()
	baseFingerprint := config.LocalMFAPolicyFingerprint(base)
	source := c.LocalMFASource
	if source == "" {
		source = "default"
		if s.base.Admin.LocalMFA != nil {
			source = "yaml"
		}
	}
	var override any
	if c.LocalMFAOverride != nil {
		override = c.LocalMFAOverride.Effective()
	}
	trust := s.base.Admin.LocalMFAWebAuthnTrust()
	if trust.Origins == nil {
		trust.Origins = []string{}
	}
	trust.DisplayName = trust.Name()
	_, keyErr := c.ProviderSecretRing()
	adminJSONResponse(w, map[string]any{
		"version": version, "base_fingerprint": baseFingerprint, "stored_base_fingerprint": c.LocalMFAStoredBase,
		"base_mismatch": c.LocalMFAOverride != nil && c.LocalMFAStoredBase != baseFingerprint, "source": source,
		"declared": base, "override": override, "effective": c.LocalMFAPolicy(), "defaults": config.LocalMFAPolicy{}.Effective(), "limits": config.LocalMFALimits(),
		"features":                 map[string]bool{"local_mfa": c.Features["local_mfa"], "local_totp": c.Features["local_totp"], "local_webauthn": c.Features["local_webauthn"], "local_mfa_recovery": c.Features["local_mfa_recovery"]},
		"webauthn":                 map[string]any{"rp_id": trust.RPID, "origins": trust.Origins, "display_name": trust.DisplayName, "configured": trust.Configured(), "source": "yaml", "restart_required": true},
		"encryption_key_available": keyErr == nil, "restart_required": false,
	})
}

func (s *Server) localMFAPolicyPut(w http.ResponseWriter, r *http.Request) {
	s.writeLocalMFAPolicy(w, r, false)
}
func (s *Server) localMFAPolicyDelete(w http.ResponseWriter, r *http.Request) {
	s.writeLocalMFAPolicy(w, r, true)
}

func (s *Server) writeLocalMFAPolicy(w http.ResponseWriter, r *http.Request, revert bool) {
	session, ok := s.nativeMFAAdminReady(w, r, true)
	if !ok {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 8192)
	if !ok {
		return
	}
	fields, err := strictManagedCacheFields(raw)
	if err != nil {
		problem(w, 400, "invalid_local_mfa", "Policy fields must be unique canonical names")
		return
	}
	want := map[string]bool{"version": true, "expected_base_fingerprint": true}
	if !revert {
		want["local_mfa"] = true
	}
	if len(fields) != len(want) {
		problem(w, 400, "invalid_local_mfa", "version, expected_base_fingerprint and (for PUT) the complete local_mfa policy are required")
		return
	}
	for name := range fields {
		if !want[name] {
			problem(w, 400, "invalid_local_mfa", "Unexpected policy field")
			return
		}
	}
	var version int64
	var expectedBase string
	if json.Unmarshal(fields["version"], &version) != nil || version < 0 || json.Unmarshal(fields["expected_base_fingerprint"], &expectedBase) != nil || !lowerHex64(expectedBase) {
		problem(w, 400, "invalid_local_mfa", "version and expected_base_fingerprint are required")
		return
	}
	var policy *config.LocalMFAPolicy
	if !revert {
		p, err := config.DecodeLocalMFAPolicyJSON(fields["local_mfa"])
		if err != nil {
			problem(w, 400, "invalid_local_mfa", "PUT requires every canonical policy field")
			return
		}
		if err = p.Validate(); err != nil {
			problem(w, 422, "invalid_local_mfa", err.Error())
			return
		}
		p = p.Effective()
		policy = &p
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Native MFA policy refresh unavailable", err)
		return
	}
	base := s.base.Admin.LocalMFABase()
	if expectedBase != config.LocalMFAPolicyFingerprint(base) {
		problem(w, 409, "base_changed", "Native MFA YAML changed; review the current base")
		return
	}
	if s.version.Load() != version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	effective := base
	if policy != nil {
		effective = *policy
	}
	if policy != nil && !s.nativeMFAPolicySafe(w, r, session, effective) {
		return
	}
	_, err = s.store.SetLocalMFAPolicy(store.WithAuditActor(ctx, corekit.ConsoleActor(session)), policy, expectedBase, version, requestIDOf(r), nativeRequirementSubjects(effective))
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	case errors.Is(err, store.ErrNativeMFAPolicyMissing):
		problem(w, 404, "not_found", "No native MFA override exists")
		return
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Native MFA policy update unavailable", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_sync_pending", "Policy committed; refresh before retrying", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// nativeMFAPolicySafe refuses a policy that would lock the saving
// administrator out of the current console: protecting its own identity
// requires a usable enrollment method (or an existing factor).
func (s *Server) nativeMFAPolicySafe(w http.ResponseWriter, r *http.Request, session adminSession, p config.LocalMFAPolicy) bool {
	principal, subject := nativePrincipal(session.UserID, sessionMFARole(session))
	if !p.Requires(principal, subject) {
		return true
	}
	c := s.current(r)
	st, err := s.nativeMFAState(r.Context(), principal, subject)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return false
	}
	if !c.Features["local_mfa"] || (!st.Enrolled && len(s.nativeEnrollMethods(c)) == 0) {
		problem(w, 422, "invalid_local_mfa", "This policy would require MFA for your own identity without a usable method; enable local_mfa and a method first")
		return false
	}
	return true
}

func (s *Server) nativeMFATarget(w http.ResponseWriter, r *http.Request) (*userTarget, bool) {
	id := r.PathValue("id")
	if !strings.HasPrefix(id, "usr_") || len(id) > 124 {
		problem(w, 404, "not_found", "User not found")
		return nil, false
	}
	repo := s.identityRepository()
	if repo == nil {
		s.fail(w, r, 503, "storage_unavailable", "Console user storage unavailable", errNoStorage)
		return nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	u, err := repo.GetActiveConsoleUser(s.customRoleContext(ctx), id)
	if err != nil {
		problem(w, 404, "not_found", "User not found")
		return nil, false
	}
	return &userTarget{id: u.ID, role: u.Role, version: u.Version}, true
}

type userTarget struct {
	id, role string
	version  int64
}

func (s *Server) nativeMFAUserStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.nativeMFAAdminReady(w, r, false); !ok {
		return
	}
	t, ok := s.nativeMFATarget(w, r)
	if !ok {
		return
	}
	st, err := s.nativeMFAState(r.Context(), t.id, t.role)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	ticket, err := s.store.NativeMFATicketState(r.Context(), t.id)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	c := s.current(r)
	adminJSONResponse(w, map[string]any{"user_id": t.id, "version": t.version, "required": c.LocalMFAPolicy().Requires(t.id, t.role), "enrolled": st.Enrolled, "totp": st.TOTP, "passkeys": st.Passkeys, "recovery_remaining": st.RecoveryRemaining, "reset_pending": ticket.Latched, "ticket_expires_at": ticket.ExpiresAt})
}

// nativeMFAUserReset removes the target's factors, ends its sessions and
// returns a one-time enrollment ticket. The account keeps a restricted
// enrollment latch: it never becomes first-factor-only through a reset.
func (s *Server) nativeMFAUserReset(w http.ResponseWriter, r *http.Request) {
	session, ok := s.nativeMFAAdminReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Version *int64 `json:"version"`
	}
	raw, ok := readAdminJSONObject(w, r, 128)
	if !ok || !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	if in.Version == nil {
		problem(w, 400, "invalid_request", "The target user's current version is required")
		return
	}
	t, ok := s.nativeMFATarget(w, r)
	if !ok {
		return
	}
	if t.id == session.UserID {
		// Resetting one's own factors would replace them without a fresh
		// proof; self-service removal in Account security requires one.
		problem(w, 409, "mfa_self_reset", "Use Account security to change your own factors")
		return
	}
	if t.version != *in.Version {
		problem(w, 409, "version_conflict", "The user changed; reload before resetting MFA")
		return
	}
	if !s.current(r).Features["local_mfa"] {
		problem(w, 403, "native_mfa_unavailable", "Native console MFA is disabled")
		return
	}
	ticket, err := oneTimeSecret(ticketPrefix)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot create an enrollment ticket", err)
		return
	}
	expires, err := s.store.ResetNativeMFA(r.Context(), t.id, oneTimeHash("ticket", ticket), s.current(r).LocalMFAPolicy().Durations().Ticket, corekit.ConsoleActor(session), requestIDOf(r))
	if errors.Is(err, store.ErrNativeMFANotEnrolled) {
		problem(w, 409, "mfa_not_enrolled", "This user has no MFA to reset")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA reset unavailable", err)
		return
	}
	if s.log != nil {
		s.log.InfoContext(r.Context(), "native_mfa_reset", "request_id", requestIDOf(r), "principal", t.id, "actor", corekit.ConsoleActor(session))
	}
	adminJSONResponse(w, map[string]any{"user_id": t.id, "enrollment_ticket": ticket, "ticket_expires_at": expires.UTC()})
}
