package sso

import (
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
)

func init() {
	// The session's federated marker: the MFA proof around it first, then
	// the provider that issued it.
	eehooks.SSOSession = func(h eehooks.SSOHost, r *http.Request, marker string) (string, time.Time, bool) {
		m := &module{h: h}
		var samlIssuedAt time.Time
		role, valid := m.unwrapFederatedMFAMarker(r, marker)
		if !valid {
			return "", time.Time{}, false
		}
		switch {
		case strings.HasPrefix(role, "oidcn:"):
			role, valid = m.namedOIDCSessionUserID(r, role)
		case strings.HasPrefix(role, "oidcs:"):
			role, valid = m.oidcLogoutSessionUserID(r, role)
		case strings.HasPrefix(role, "saml:"):
			role, samlIssuedAt, valid = m.samlSessionUserID(r, role)
		case strings.HasPrefix(role, "oidc:"):
			role, valid = m.oidcSessionUserID(r, role)
		}
		if !valid {
			return "", time.Time{}, false
		}
		return role, samlIssuedAt, true
	}
	// RP-initiated OIDC logout first, then SAML Single Logout.
	eehooks.SSOLogoutURL = func(h eehooks.SSOHost, w http.ResponseWriter, r *http.Request) string {
		m := &module{h: h}
		if target := m.rpLogoutURL(r); target != "" {
			return target
		}
		return m.samlLogoutURL(w, r)
	}
}
