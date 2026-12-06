package sso

import (
	"context"
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// federatedJITUser resolves the local user of a verified federated identity
// without a static or SCIM link, creating it on a first login when the
// identity is on the allowlist. The user has the user role and no
// teams; pending reports that it waits for an administrator. A rejected or
// disabled identity resolves to its user, which the active-user check denies.
func (m *module) federatedJITUser(ctx context.Context, c *config.Config, protocol, issuer, subject, verifiedEmail string, groups []string, requestID string) (string, bool, error) {
	repo := m.h.IdentityRepository()
	if !c.Features["federated_jit"] || c.Admin.JIT == nil || repo == nil {
		return "", false, eehooks.ErrNotProvisioned
	}
	id, state, err := repo.FederatedUser(ctx, protocol, issuer, subject)
	if err == nil && m.h.Store() != nil {
		// A link made by an invitation is not JIT's to resolve.
		if _, _, origin, e := m.h.Store().FederatedLinkOrigin(ctx, protocol, issuer, subject); e != nil || origin != "jit" {
			return "", false, eehooks.ErrNotProvisioned
		}
	}
	if err == nil {
		return id, state == "pending", nil
	}
	if !errors.Is(err, store.ErrIdentityNotFound) {
		return "", false, err
	}
	j := c.Admin.JIT.Effective()
	if !j.Admits(verifiedEmail, groups) {
		return "", false, eehooks.ErrNotProvisioned
	}
	name := verifiedEmail
	if name == "" {
		name = protocol + ":" + subject
	}
	for utf8.RuneCountInString(name) > 128 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	if m.h.OrganizationAdmins(c) {
		// Route the user to the organization that lists its domain.
		ctx = store.WithOrganizationAdmins(ctx)
	}
	id, created, err := repo.CreateFederatedUser(ctx, protocol, issuer, subject, name, verifiedEmail, *j.RequireApproval, j.MaxPending, requestID)
	if errors.Is(err, store.ErrJITPendingLimit) {
		m.h.Log().WarnContext(ctx, "jit_pending_limit", "request_id", requestID, "protocol", protocol)
		return "", false, eehooks.ErrNotProvisioned
	}
	if err != nil {
		return "", false, err
	}
	if !created { // a concurrent first login created it: read its state
		_, state, err = repo.FederatedUser(ctx, protocol, issuer, subject)
		return id, state == "pending", err
	}
	m.h.Log().InfoContext(ctx, "jit_user_created", "request_id", requestID, "protocol", protocol, "user_id", id, "pending", *j.RequireApproval)
	return id, *j.RequireApproval, nil
}

// federatedJITSession keeps the session of an approved JIT user valid after
// sign-in, as the static map and the SCIM link do for theirs.
func (m *module) federatedJITSession(ctx context.Context, c *config.Config, protocol, userID string) (bool, error) {
	if !m.h.FederatedLinks(c) || m.h.IdentityRepository() == nil {
		return false, nil
	}
	if m.h.Store() != nil {
		origin, err := m.h.Store().FederatedSessionOrigin(ctx, protocol, userID)
		return err == nil && m.h.FederatedOriginEnabled(c, origin), err
	}
	ok, err := m.h.IdentityRepository().FederatedSessionUser(ctx, protocol, userID)
	return err == nil && ok && c.Features["federated_jit"], err
}

// decideJITUser approves or rejects a pending JIT user. Approval enables it
// with the user role and no teams; teams and any other role are assigned in
// the console as for every user. Rejection keeps it disabled for good.
func (m *module) decideJITUser(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !m.h.ConsoleUsers(w, r, true) {
			return
		}
		if !m.h.Config(r).Features["federated_jit"] {
			m.h.Problem(w, 404, "feature_disabled", "JIT provisioning is disabled")
			return
		}
		id := r.PathValue("id")
		if !safeConsoleUserID.MatchString(id) {
			m.h.Problem(w, 400, "invalid_console_user", "Invalid user ID")
			return
		}
		ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
		defer cancel()
		err := m.h.IdentityRepository().DecideFederatedUser(ctx, id, approve, m.h.ConsoleActor(r), m.h.RequestID(r))
		if errors.Is(err, store.ErrJITNotPending) {
			m.h.Problem(w, 409, "jit_not_pending", "User is not waiting for JIT approval")
			return
		}
		if err != nil {
			m.h.Fail(w, r, 503, "storage_unavailable", "JIT decision could not be saved", err)
			return
		}
		w.WriteHeader(204)
	}
}
