package sso

import (
	"context"
	"net/url"
	"strings"
	"time"

	"net/http"
)

// rpLogoutURL returns the identity provider's end-session URL for a federated
// session, or "" when the local logout is all there is to do. The local
// cookie is always cleared first; this only adds the provider hop. No ID
// token is kept in the session, so the request is identified by client_id.
func (m *module) rpLogoutURL(r *http.Request) string {
	c := m.h.Config(r)
	if !c.Features["oidc_rp_logout"] || !c.Features["oidc_login"] {
		return ""
	}
	cookie, err := r.Cookie(adminCookie)
	if err != nil {
		return ""
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 4 {
		return ""
	}
	// Only an authenticated local session may select a federated logout target.
	if _, _, ok := m.h.Session(r); !ok {
		return ""
	}
	inner, ok := m.unwrapFederatedMFAMarker(r, parts[1])
	if !ok {
		return ""
	}
	parts[1] = inner
	if !strings.HasPrefix(parts[1], "oidc") {
		return ""
	}
	if strings.HasPrefix(parts[1], "oidcn:") {
		return m.namedOIDCRPLogout(r, parts[1])
	}
	if c.Admin.OIDC == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	runtime, err := m.getOIDC(ctx, c)
	if err != nil || runtime.endSession == "" {
		return ""
	}
	q := url.Values{"client_id": {c.Admin.OIDC.ClientID}}
	if c.Admin.OIDC.PostLogoutRedirectURL != "" {
		q.Set("post_logout_redirect_uri", c.Admin.OIDC.PostLogoutRedirectURL)
	}
	return runtime.endSession + "?" + q.Encode()
}
