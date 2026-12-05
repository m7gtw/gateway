package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// Single sign-on (OIDC, SAML, JIT provisioning, federated MFA) lives in
// ee/sso, linked in through internal/eehooks. The core keeps what
// its own code decides: which routes are bounded control writes, the SAML
// baseline its control reconciliation records, and the session's side of a
// federated marker. A build without the module has no federated sign-in.

// errNotProvisioned is the one answer for a verified identity that has no
// local user and may not get one; the login fails generically.
var errNotProvisioned = eehooks.ErrNotProvisioned

// ssoSession resolves the federated marker of a session cookie to the
// local user it stands for; samlIssuedAt is set for a SAML session.
// Without the module a federated marker is never a valid session.
func (s *Server) ssoSession(r *http.Request, marker string) (role string, samlIssuedAt time.Time, ok bool) {
	if eehooks.SSOSession != nil {
		return eehooks.SSOSession(serverHost{s}, r, marker)
	}
	for _, prefix := range []string{"mfav1:", "oidcn:", "oidcs:", "saml:", "oidc:"} {
		if strings.HasPrefix(marker, prefix) {
			return "", time.Time{}, false
		}
	}
	return marker, time.Time{}, true
}

// ssoLogoutURL is where the browser ends the identity provider's session
// after a local logout; empty when the session has none.
func (s *Server) ssoLogoutURL(w http.ResponseWriter, r *http.Request) string {
	if eehooks.SSOLogoutURL == nil {
		return ""
	}
	return eehooks.SSOLogoutURL(serverHost{s}, w, r)
}

// CheckOIDCSessionEpoch (oidc_epoch_guard) refuses startup with a
// legacy OIDC session_epoch that would revive retired session cookies: one
// used before that is not the latest, or an empty epoch once one was
// recorded. Advancing to a never-used epoch records it as the latest. Off
// by default; the epoch stays an operator procedure without the flag.
// CheckOIDCSessionEpoch only reads; RecordOIDCSessionEpoch, called once every
// other boot step passed, records a new epoch, so a boot that fails in
// between never blocks a rollback to the previous epoch.
func CheckOIDCSessionEpoch(ctx context.Context, db *store.Store, c *config.Config) error {
	if eehooks.CheckOIDCSessionEpoch == nil {
		return nil
	}
	return eehooks.CheckOIDCSessionEpoch(ctx, db, c)
}

// RecordOIDCSessionEpoch admits the epoch again under the lock (another
// replica may have advanced since the check) and records it when new.
func RecordOIDCSessionEpoch(ctx context.Context, db *store.Store, c *config.Config, log *slog.Logger) error {
	if eehooks.RecordOIDCSessionEpoch == nil {
		return nil
	}
	return eehooks.RecordOIDCSessionEpoch(ctx, db, c, log)
}

func samlBaselineFingerprint(c *config.Config) string {
	fp := ""
	if c.Admin.SAML != nil {
		fp = c.Admin.SAML.Fingerprint()
	}
	raw, _ := json.Marshal([]any{c.Features["saml_login"], fp})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func federatedMFAMutationRoute(pattern string) bool {
	pattern = strings.Replace(pattern, " /api/v1/admin/", " /api/admin/", 1)
	switch pattern {
	case "PUT /api/admin/security/federated-mfa", "DELETE /api/admin/security/federated-mfa", "POST /api/admin/security/federated-mfa/adopt-base":
		return true
	}
	return false
}

func namedOIDCMutationRoute(pattern string) bool {
	pattern = strings.Replace(pattern, " /api/v1/admin/", " /api/admin/", 1)
	switch pattern {
	case "PUT /api/admin/oidc-providers/{id}", "DELETE /api/admin/oidc-providers/{id}", "POST /api/admin/oidc-providers/adopt-base":
		return true
	}
	return false
}
