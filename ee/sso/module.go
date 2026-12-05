// Package sso is the Enterprise single sign-on of the console, under the
// m7gtw Enterprise License: OIDC (the default provider, named
// providers and their management, back-channel and RP-initiated logout),
// SAML (login, encrypted assertions, single logout and its settings),
// just-in-time provisioning and federated MFA. The core reaches a federated
// session, the logout targets and the session epoch guard through
// internal/eehooks.
package sso

import (
	"errors"
	"net/http"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// module is single sign-on on one gateway: the host it runs on. Its state
// (provider runtimes, admission counters) is the host's, kept here.
type module struct{ h eehooks.SSOHost }

// state is what single sign-on keeps per gateway between requests.
type state struct {
	samlAdmissionMu       sync.Mutex
	samlCallbacksInFlight int
	samlRefresh           singleflight.Group // one shared control refresh for lagging SAML reads
	samlRefreshRetryAt    atomic.Int64       // unix nanos; no SAML-triggered refresh before this after a failure
	oidcLogoutLimit       chan struct{}
	namedOIDCSlots        [config.MaxNamedOIDCProviders]namedOIDCSlot
	oidcMu                sync.Mutex
	oidcRuntime           atomic.Pointer[oidcRuntime]
}

// states holds one state per host, made at its first use: a gateway that
// never serves a federated sign-in keeps none.
var states sync.Map // eehooks.SSOHost -> *state

func (m *module) st() *state {
	if v, ok := states.Load(m.h); ok {
		return v.(*state)
	}
	v, _ := states.LoadOrStore(m.h, &state{oidcLogoutLimit: make(chan struct{}, 4)})
	return v.(*state)
}

var errNoStorage = errors.New("no database configured")

const adminCookie = eehooks.AdminCookie

var (
	safeRequestID     = lazyregexp.New(`^[A-Za-z0-9._:-]{1,128}$`)
	safeConsoleUserID = lazyregexp.New(`^usr_[a-f0-9]{32}$`)
)

func lowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.SSORoute {
		return eehooks.SSORoute{Pattern: pattern, Handler: func(h eehooks.SSOHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.SSORoutes = append(eehooks.SSORoutes,
		route("GET /api/admin/security/federated-mfa", func(m *module) http.HandlerFunc { return m.federatedMFAGet }),
		route("PUT /api/admin/security/federated-mfa", func(m *module) http.HandlerFunc { return m.federatedMFAPut }),
		route("DELETE /api/admin/security/federated-mfa", func(m *module) http.HandlerFunc { return m.federatedMFADelete }),
		route("POST /api/admin/security/federated-mfa/adopt-base", func(m *module) http.HandlerFunc { return m.federatedMFAAdopt }),
		route("POST /api/admin/users/{id}/approve", func(m *module) http.HandlerFunc { return m.decideJITUser(true) }),
		route("POST /api/admin/users/{id}/reject", func(m *module) http.HandlerFunc { return m.decideJITUser(false) }),
		route("GET /api/admin/auth/providers", func(m *module) http.HandlerFunc { return m.oidcProviders }),
		route("GET /api/admin/auth/oidc/start", func(m *module) http.HandlerFunc { return m.oidcStart }),
		route("GET /api/admin/auth/oidc/callback", func(m *module) http.HandlerFunc { return m.oidcCallback }),
		route("GET /api/admin/auth/oidc/{id}/start", func(m *module) http.HandlerFunc { return m.namedOIDCStart }),
		route("GET /api/admin/auth/oidc/{id}/callback", func(m *module) http.HandlerFunc { return m.namedOIDCCallback }),
		route("POST /api/admin/auth/oidc/{id}/backchannel-logout", func(m *module) http.HandlerFunc { return m.namedOIDCBackchannel }),
		route("GET /api/admin/oidc-providers", func(m *module) http.HandlerFunc { return m.oidcProvidersGet }),
		route("GET /api/admin/oidc-providers/{id}", func(m *module) http.HandlerFunc { return m.oidcProvidersGet }),
		route("PUT /api/admin/oidc-providers/{id}", func(m *module) http.HandlerFunc { return m.oidcProvidersPut }),
		route("DELETE /api/admin/oidc-providers/{id}", func(m *module) http.HandlerFunc { return m.oidcProvidersDelete }),
		route("POST /api/admin/oidc-providers/adopt-base", func(m *module) http.HandlerFunc { return m.oidcProvidersAdopt }),
		route("GET /api/admin/saml/start", func(m *module) http.HandlerFunc { return m.samlStart }),
		route("GET /api/admin/saml/metadata", func(m *module) http.HandlerFunc { return m.samlMetadata }),
		route("POST /api/admin/saml/callback", func(m *module) http.HandlerFunc { return m.samlCallback }),
		route("GET /api/admin/saml/slo", func(m *module) http.HandlerFunc { return m.samlLogoutCallback }),
		route("POST /api/admin/saml/slo", func(m *module) http.HandlerFunc { return m.samlLogoutCallback }),
		route("GET /api/admin/saml/settings", func(m *module) http.HandlerFunc { return m.samlSettings }),
		route("PUT /api/admin/saml/settings", func(m *module) http.HandlerFunc { return m.putSAMLSettings }),
		route("DELETE /api/admin/saml/settings", func(m *module) http.HandlerFunc { return m.deleteSAMLSettings }),
		route("POST /api/admin/auth/oidc/backchannel-logout", func(m *module) http.HandlerFunc { return m.oidcBackchannelLogout }),
	)
}
