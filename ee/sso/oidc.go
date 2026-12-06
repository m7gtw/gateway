package sso

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/sessionkey"
	"github.com/m7gtw/gateway/internal/store"
	"golang.org/x/oauth2"
)

const oidcStateCookie = "gateway_oidc_state"
const oidcFlowPath = "/api/v1/admin/auth/oidc"

type oidcRuntime struct {
	named         bool
	enforceGroups bool
	groupPolicy   *config.OIDCGroupPolicy
	fingerprint   string
	oauth         oauth2.Config
	verifier      *oidc.IDTokenVerifier
	client        *http.Client
	exchangeLimit chan struct{}
	// endSession is the discovered RP-initiated logout endpoint, kept only
	// when its origin is trusted like every other OIDC endpoint.
	endSession                  string
	authorizationResponseIssuer bool
}

func oidcFingerprint(o *config.OIDC) string {
	if o == nil {
		return ""
	}
	values := []any{o.IssuerURL, o.ClientID, o.RedirectURL, o.AllowedEndpointOrigins, o.AllowLoopbackHTTP, o.SubjectUsers, config.Secret(o.ClientSecretEnv)}
	// Preserve fingerprints of deployments that have never enabled an epoch.
	if o.SessionEpoch != "" {
		values = append(values, "session_epoch", o.SessionEpoch)
	}
	data, _ := json.Marshal(values)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:16])
}

// A cookie records the authentication method and trust configuration, while the
// active role/memberships are still fetched from PostgreSQL on each request.
func (m *module) oidcSessionUserID(r *http.Request, marker string) (string, bool) {
	c := m.h.Config(r)
	if !c.Features["oidc_login"] || c.Features["oidc_backchannel_logout"] || c.Admin.OIDC == nil {
		return "", false
	}
	p := strings.Split(marker, ":")
	if len(p) != 3 || p[0] != "oidc" || p[1] != oidcConfigFingerprint(c) {
		return "", false
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 2*time.Second)
	defer cancel()
	ok, e := m.oidcFederatedUser(ctx, c, p[2])
	if ok {
		return p[2], true
	}
	// A database that did not answer is a 503, not a signed-out session.
	m.h.SessionLookupFailed(r, e)
	return "", false
}

// oidcFederatedUser reports whether a local user may hold a federated
// session: mapped in YAML or, with scim, linked by the identity provider.
// Without the SCIM branch every provisioned user would lose the session on the
// first request after sign-in.
//
// The error is the lookup's failure, for SessionLookupFailed: a database that
// did not answer is not a user without a session.
func (m *module) oidcFederatedUser(ctx context.Context, c *config.Config, userID string) (bool, error) {
	for _, id := range c.Admin.OIDC.SubjectUsers {
		if id == userID {
			return true, nil
		}
	}
	ok, err := m.federatedJITSession(ctx, c, "oidc", userID)
	if ok || store.Unavailable(err) {
		return ok, err
	}
	if !c.Features["scim"] || m.h.IdentityRepository() == nil {
		return false, nil
	}
	_, err = m.h.IdentityRepository().SCIMUserByID(ctx, userID)
	return err == nil, err
}

// oidcSubjectUser resolves a verified subject with the same precedence as
// sign-in: the SCIM link first, then the static map.
func (m *module) oidcSubjectUser(ctx context.Context, c *config.Config, subject string) string {
	if c.Features["scim"] && m.h.IdentityRepository() != nil {
		if id, err := m.h.IdentityRepository().SCIMUserIDByExternalID(ctx, subject); err == nil {
			return id
		}
	}
	if id := c.Admin.OIDC.SubjectUsers[subject]; id != "" {
		return id
	}
	// An approved JIT link resolves like the others, so backchannel logout
	// and later sign-ins find the user. A pending or rejected one
	// does not: sign-in reports it through the provisioning step.
	if id, err := m.h.FederatedLinkUser(ctx, c, "oidc", c.Admin.OIDC.IssuerURL, subject); err == nil && id != "" {
		return id
	}
	return ""
}

func (m *module) oidcProviders(w http.ResponseWriter, r *http.Request) {
	if !m.h.AdminEnabled(w, r) {
		return
	}
	providers := []map[string]string{}
	if c := m.h.Config(r); c.Features["saml_login"] && c.Admin.SAML != nil && m.h.Store() != nil {
		providers = append(providers, map[string]string{"id": "saml", "label": c.Admin.SAML.Effective().Label, "login_url": samlPrefix + "/start"})
	}
	c := m.h.Config(r)
	// unavailable counts the configured providers whose state could not be
	// read: the page says single sign-on is unavailable instead of quietly
	// dropping their buttons. A provider that is off or gone
	// (ErrOIDCProviderNotFound) is left out without a word, as before.
	unavailable := 0
	if c.Features["oidc_providers"] {
		// The sign-in page, unauthenticated: the unreserved share, not
		// the console's.
		ctx, cancel := m.h.RequestStoreContext(r.Context(), 2*time.Second)
		defer cancel()
		for _, p := range c.Admin.OIDCProviders {
			if p.Disabled || !config.NamedOIDCProviderEnabled(p, c.Features) {
				continue
			}
			_, active, _, _, e := m.namedOIDCControl(ctx, p.ID)
			switch {
			case e == nil:
				providers = append(providers, map[string]string{"id": active.ID, "label": active.Label, "login_url": namedOIDCPrefix + active.ID + "/start"})
			case !errors.Is(e, store.ErrOIDCProviderNotFound):
				unavailable++
				m.h.Log().WarnContext(r.Context(), "oidc_provider_state_unavailable", "request_id", m.h.RequestID(r), "provider", p.ID, "error", e)
			}
		}
	}
	if c.Features["oidc_login"] && c.Admin.OIDC != nil {
		providers = append(providers, map[string]string{"id": "oidc", "label": c.Admin.OIDC.Label, "login_url": oidcFlowPath + "/start"})
	}
	w.Header().Set("Content-Type", "application/json")
	// token_login and personal_tokens tell the login screen which token
	// field to offer. Both are already public: a failed sign-in says
	// the same, and neither names a user or reveals a secret.
	body := map[string]any{"providers": providers, "token_login": c.Admin.TokenLoginEnabled(), "personal_tokens": c.Features["console_users"]}
	if unavailable > 0 {
		body["sso_unavailable"] = unavailable
	}
	_ = json.NewEncoder(w).Encode(body)
}

type oidcTransport struct {
	base     http.RoundTripper
	origins  map[string]bool
	loopback bool
	named    bool
}

func (t oidcTransport) allowed(raw string) bool {
	u, e := config.OIDCURL(raw, t.loopback)
	return e == nil && t.origins[u.Scheme+"://"+u.Host]
}
func (t oidcTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.named {
		r = namedOIDCTraceRequest(r)
	}
	// OAuth token requests contain credentials. Never send to a discovery-provided
	// destination unless its exact origin was explicitly trusted by the operator.
	if !t.allowed(strings.SplitN(r.URL.String(), "?", 2)[0]) {
		return nil, errors.New("untrusted OIDC endpoint")
	}
	response, err := t.base.RoundTrip(r)
	if err != nil {
		// Keep the cause (DNS, TLS, refused, timeout) for the operator's log;
		// none of these errors carries a credential.
		return nil, fmt.Errorf("OIDC transport failed: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
	if err != nil || len(body) > 1<<20 {
		return nil, errors.New("OIDC response exceeds limit")
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	return response, nil
}
func (m *module) getOIDC(ctx context.Context, c *config.Config) (*oidcRuntime, error) {
	o := c.Admin.OIDC
	if !c.Features["oidc_login"] || o == nil {
		return nil, errors.New("OIDC disabled")
	}
	if c.Features["oidc_group_policy"] && c.ValidateOIDCGroups() != nil {
		return nil, errors.New("OIDC group policy unavailable")
	}
	fp := oidcConfigFingerprint(c)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	// The ready runtime is read without the lock: concurrent logins and
	// back-channel logouts must not see "busy" just because another request
	// holds the lock for a moment.
	if rt := m.st().oidcRuntime.Load(); rt != nil && rt.fingerprint == fp {
		return rt, nil
	}
	// Discovery is a single admitted operation. Reject contention immediately:
	// waiting on a mutex must not create an unbounded, uncancellable login queue.
	if !m.st().oidcMu.TryLock() {
		return nil, errors.New("OIDC initialization busy; retry sign-in")
	}
	defer m.st().oidcMu.Unlock()
	if rt := m.st().oidcRuntime.Load(); rt != nil && rt.fingerprint == fp {
		return rt, nil
	}
	runtime, err := buildOIDCRuntime(ctx, o, fp, oidcScopes(c), c.Features["oidc_group_policy"], config.Secret(o.ClientSecretEnv), false)
	if err != nil {
		return nil, err
	}
	m.st().oidcRuntime.Store(runtime)
	return runtime, nil
}

func buildOIDCRuntime(ctx context.Context, o *config.OIDC, fp string, scopes []string, enforceGroups bool, secret string, named bool) (*oidcRuntime, error) {
	if named {
		if e := config.ValidateNamedOIDCVendorTrust(*o); e != nil {
			return nil, e
		}
	}
	issuer, err := config.OIDCURL(o.IssuerURL, o.AllowLoopbackHTTP)
	if err != nil {
		return nil, err
	}
	origins := map[string]bool{issuer.Scheme + "://" + issuer.Host: true}
	for _, raw := range o.AllowedEndpointOrigins {
		u, e := config.OIDCURL(raw, o.AllowLoopbackHTTP)
		if e != nil {
			return nil, e
		}
		origins[u.Scheme+"://"+u.Host] = true
	}
	transport := oidcTransport{base: http.DefaultTransport, origins: origins, loopback: o.AllowLoopbackHTTP, named: named}
	// timeout-policy:outbound each call to the identity provider (discovery, keys, token exchange) has its own bound
	client := &http.Client{Timeout: 8 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), o.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery unavailable: %w", err)
	}
	endpoint := provider.Endpoint()
	var discovery struct {
		JWKSURI                     string `json:"jwks_uri"`
		EndSession                  string `json:"end_session_endpoint"`
		AuthorizationResponseIssuer bool   `json:"authorization_response_iss_parameter_supported"`
	}
	if provider.Claims(&discovery) != nil || !transport.allowed(endpoint.AuthURL) || !transport.allowed(endpoint.TokenURL) || !transport.allowed(discovery.JWKSURI) {
		return nil, errors.New("OIDC discovery has untrusted endpoints")
	}
	endpoint.AuthStyle = oauth2.AuthStyleInParams
	runtime := &oidcRuntime{named: named, fingerprint: fp, client: client, exchangeLimit: make(chan struct{}, 4), oauth: oauth2.Config{ClientID: o.ClientID, ClientSecret: secret, RedirectURL: o.RedirectURL, Endpoint: endpoint, Scopes: scopes}, verifier: provider.VerifierContext(oidc.ClientContext(context.Background(), client), &oidc.Config{ClientID: o.ClientID, SupportedSigningAlgs: []string{"RS256", "ES256", "PS256"}})}
	runtime.authorizationResponseIssuer = discovery.AuthorizationResponseIssuer
	if named {
		runtime.verifier = oidc.NewVerifier(o.IssuerURL, contextOIDCKeySet{discovery.JWKSURI, client}, &oidc.Config{ClientID: o.ClientID, SupportedSigningAlgs: []string{"RS256", "ES256", "PS256"}})
	}
	if enforceGroups {
		runtime.enforceGroups = true
		runtime.groupPolicy = config.CloneOIDCGroupPolicy(o.GroupPolicy)
	}
	if discovery.EndSession != "" && transport.allowed(discovery.EndSession) {
		runtime.endSession = discovery.EndSession
	}
	return runtime, nil
}

type oidcFlow struct {
	State       string `json:"state"`
	Nonce       string `json:"nonce"`
	Verifier    string `json:"verifier"`
	Fingerprint string `json:"fingerprint"`
	Expires     int64  `json:"expires"`
	MFAEpoch    *int64 `json:"mfa_epoch,omitempty"`
}

func oidcAEAD(c *config.Config) (cipher.AEAD, error) {
	return sessionkey.AEAD(c.SessionSigningKey(), "gateway-oidc-state:")
}
func sealOIDC(c *config.Config, flow oidcFlow) (string, error) {
	a, err := oidcAEAD(c)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", err
	}
	body, _ := json.Marshal(flow)
	return base64.RawURLEncoding.EncodeToString(a.Seal(nonce, nonce, body, []byte(c.Admin.OIDC.RedirectURL))), nil
}
func openOIDC(c *config.Config, value string) (oidcFlow, error) {
	var flow oidcFlow
	if len(value) > 3000 {
		return flow, errors.New("invalid state")
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return flow, err
	}
	body, err := sessionkey.OpenAEAD(c, "gateway-oidc-state:", raw, []byte(c.Admin.OIDC.RedirectURL), time.Now())
	if err != nil {
		return flow, err
	}
	err = json.Unmarshal(body, &flow)
	return flow, err
}
func (m *module) oidcEnabled(w http.ResponseWriter, r *http.Request) bool {
	if !m.h.AdminEnabled(w, r) {
		return false
	}
	c := m.h.Config(r)
	if !c.Features["oidc_login"] || c.Admin.OIDC == nil {
		m.h.Problem(w, 404, "feature_disabled", "OIDC login disabled")
		return false
	}
	redirect, err := url.Parse(c.Admin.OIDC.RedirectURL)
	if err != nil || redirect.Host != r.Host {
		m.h.Problem(w, 400, "invalid_origin", "OIDC origin does not match configured redirect")
		return false
	}
	return true
}
func oidcFlowCookie(c *config.Config, value string, remove bool) *http.Cookie {
	maxAge := 300
	if remove {
		maxAge = -1
	}
	return &http.Cookie{Name: oidcStateCookie, Value: value, Path: oidcFlowPath, HttpOnly: true, Secure: !c.Admin.OIDC.AllowLoopbackHTTP, SameSite: http.SameSiteLaxMode, MaxAge: maxAge} // #nosec G124 -- HttpOnly and SameSite=Lax for the IdP redirect; Secure is dropped only for an allowed loopback
}
func (m *module) oidcStart(w http.ResponseWriter, r *http.Request) {
	if !m.oidcEnabled(w, r) {
		return
	}
	if !m.h.SameOrigin(r) {
		m.h.Problem(w, 403, "forbidden", "Cross-site login initiation rejected")
		return
	}
	c := m.h.Config(r)
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	mfa, ok := m.federatedMFAStart(w, r.WithContext(ctx), "oidc")
	if !ok {
		return
	}
	m.oidcStartAuthorized(w, r.WithContext(ctx), c, mfa)
}

// oidcStartAuthorized continues a start only after the serving handler
// captured live SQL assurance authority; hermetic tests pass that authority
// explicitly instead of bypassing the gate.
func (m *module) oidcStartAuthorized(w http.ResponseWriter, r *http.Request, c *config.Config, mfa store.FederatedMFAAuthority) {
	runtime, err := m.getOIDC(r.Context(), c)
	if err != nil {
		m.h.FailAs(w, r, "oidc_unavailable", 503, "oidc_unavailable", "Identity provider unavailable or misconfigured", err)
		return
	}
	m.oidcProtocolStart(w, r, c, runtime, mfa)
}

// oidcProtocolStart constructs protocol state only after the serving handler
// captured live SQL assurance authority. Keeping this operation separate also
// permits hermetic PKCE/cookie/replay checks without bypassing that gate.
func (m *module) oidcProtocolStart(w http.ResponseWriter, r *http.Request, c *config.Config, runtime *oidcRuntime, mfa store.FederatedMFAAuthority) {
	flow := oidcFlow{MFAEpoch: mfaEpochPointer(mfa), State: corekit.RandomHex(24), Nonce: corekit.RandomHex(24), Verifier: oauth2.GenerateVerifier(), Fingerprint: runtime.fingerprint, Expires: time.Now().Add(5 * time.Minute).Unix()}
	sealed, err := sealOIDC(c, flow)
	if err != nil {
		m.h.Fail(w, r, 500, "internal_error", "Could not initiate login", err)
		return
	}
	http.SetCookie(w, oidcFlowCookie(c, sealed, false))
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, runtime.oauth.AuthCodeURL(flow.State, append([]oauth2.AuthCodeOption{oidc.Nonce(flow.Nonce), oauth2.S256ChallengeOption(flow.Verifier)}, federatedMFAOptions(mfa)...)...), http.StatusFound) // #nosec G710 -- the configured provider's authorization endpoint; state, nonce and verifier are generated here and the MFA hints come from configuration, nothing from the request
}

func (m *module) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if !m.oidcEnabled(w, r) {
		return
	}
	c := m.h.Config(r)
	w.Header().Set("Referrer-Policy", "no-referrer")
	// A claim cookie lives for one federated sign-in, whatever its outcome.
	if _, e := r.Cookie(eehooks.InvitationClaimCookie); e == nil {
		m.h.ClearInvitationClaim(w)
	}
	cookie, err := r.Cookie(oidcStateCookie)
	// Consume browser binding on both success and error. The IdP must atomically
	// redeem each authorization code once; no replica-local replay cache exists.
	http.SetCookie(w, oidcFlowCookie(c, "", true))
	fail := func() {
		// A browser lands here from the identity provider; a JSON body would
		// strand the person on the callback URL. The fragment carries no detail
		// (state, group or subject), so nothing about the failure leaks.
		if strings.Contains(r.Header.Get("Accept"), "text/html") {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/ui/#login=failed", http.StatusSeeOther)
			return
		}
		m.h.Problem(w, 401, "oidc_login_failed", "Federated login failed; restart sign-in")
	}
	if err != nil || r.URL.Query().Get("error") != "" {
		fail()
		return
	}
	flow, err := openOIDC(c, cookie.Value)
	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	if err != nil || flow.Expires < time.Now().Unix() || flow.Expires > time.Now().Add(5*time.Minute).Unix()+5 || flow.Fingerprint != oidcConfigFingerprint(c) || state == "" || code == "" || len(code) > 4096 || subtle.ConstantTimeCompare([]byte(flow.State), []byte(state)) != 1 {
		fail()
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	mfa, guarded, mfaErr := m.federatedMFAControl(ctx, "oidc")
	if mfaErr != nil || !federatedMFAFlowMatches(flow.MFAEpoch, mfa) {
		m.h.Log().WarnContext(ctx, "oidc_login_failed", "stage", "mfa_authority")
		fail()
		return
	}
	m.oidcCallbackAuthorized(w, r, c, guarded, flow, code, mfa, fail)
}

// oidcCallbackAuthorized runs the exchange and session issuance after the
// flow binding and the live SQL assurance authority were both verified.
func (m *module) oidcCallbackAuthorized(w http.ResponseWriter, r *http.Request, c *config.Config, ctx context.Context, flow oidcFlow, code string, mfa store.FederatedMFAAuthority, fail func()) {
	var federatedStarted time.Time
	if c.Features["oidc_backchannel_logout"] {
		if m.h.IdentityRepository() == nil {
			fail()
			return
		}
		var err error
		federatedStarted, err = m.h.IdentityRepository().OIDCSessionClock(ctx)
		if err != nil {
			fail()
			return
		}
	}
	runtime, err := m.getOIDC(ctx, c)
	if err != nil {
		m.h.Log().WarnContext(r.Context(), "oidc_login_failed", "request_id", m.h.RequestID(r), "stage", "discovery", "error", err)
		fail()
		return
	}
	select {
	case runtime.exchangeLimit <- struct{}{}:
		defer func() { <-runtime.exchangeLimit }()
	default:
		// gateway:problem-policy bounded federated login capacity is exhausted
		m.h.Problem(w, 503, "oidc_busy", "Too many federated logins; restart sign-in")
		return
	}
	token, err := runtime.oauth.Exchange(oidc.ClientContext(ctx, runtime.client), code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		m.h.Log().WarnContext(r.Context(), "oidc_login_failed", append([]any{"request_id", m.h.RequestID(r), "stage", "token_exchange"}, oidcExchangeCause(err)...)...)
		fail()
		return
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		m.h.Log().WarnContext(r.Context(), "oidc_login_failed", "request_id", m.h.RequestID(r), "stage", "token_exchange", "error", "token response has no id_token")
		fail()
		return
	}
	pending := false
	provision := func(id *oidc.IDToken) (string, error) {
		email, groups := oidcJITClaims(id, c.Admin.JIT.Effective().OIDCGroupsClaim)
		userID, waiting, err := m.federatedJITUser(store.WithFederatedMFAProof(ctx, mfa, true), c, "oidc", id.Issuer, id.Subject, email, groups, m.h.RequestID(r))
		pending = waiting
		return userID, err
	}
	if !c.Features["federated_jit"] || c.Admin.JIT == nil {
		provision = nil
	}
	if c.Features["invitation_email"] {
		// An SSO-only invitation opened in this browser provisions
		// the invited user before JIT is considered.
		jit := provision
		provision = func(id *oidc.IDToken) (string, error) {
			email, asserted := oidcInvitationEmail(id)
			if userID, handled, err := m.h.ClaimSSOInvitation(store.WithFederatedMFAProof(ctx, mfa, true), w, r, c, "oidc", id.Issuer, id.Subject, email, asserted); handled {
				return userID, err
			}
			if jit == nil {
				return "", eehooks.ErrNotProvisioned
			}
			return jit(id)
		}
	}
	userID, err := verifyOIDCSubject(ctx, runtime, c.Admin.OIDC, raw, flow.Nonce, func(subject string) string { return m.oidcSubjectUser(ctx, c, subject) }, provision, oidcMFARequirement(mfa))
	if err != nil {
		m.h.Log().WarnContext(r.Context(), "oidc_login_failed", "request_id", m.h.RequestID(r), "stage", "id_token", "error", err)
		fail()
		return
	}
	if m.h.IdentityRepository() == nil {
		fail()
		return
	}
	ctx = store.WithFederatedMFAProof(ctx, mfa, true)
	// IdP groups to team membership before the team checks below, so
	// a removed group never survives into this session.
	if c.Features["idp_team_sync"] {
		e := syncLoginTeams(m.h, ctx, c, userID, "oidc", func(m config.IdPTeamSync) []string { return oidcGroupsFromToken(raw, m.OIDCGroupsClaim) }, m.h.RequestID(r))
		if e != nil {
			m.h.Log().WarnContext(r.Context(), "oidc_login_failed", "request_id", m.h.RequestID(r), "stage", "idp_team_sync", "error", e)
			fail()
			return
		}
	}
	user, err := m.h.IdentityRepository().GetActiveConsoleUser(m.h.CustomRoleContext(ctx), userID)
	if errors.Is(err, store.ErrIdentityNotFound) && pending {
		// The identity was accepted and waits for an administrator: say so,
		// without the reason any other refusal would reveal.
		if strings.Contains(r.Header.Get("Accept"), "text/html") {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/ui/#login=pending", http.StatusSeeOther)
			return
		}
		m.h.Problem(w, 403, "jit_pending", "Your account waits for administrator approval")
		return
	}
	if err != nil || !m.h.CustomRoleUserAllowed(c, user) || !c.Features["console_users"] || !m.h.ConsoleRoleEnabled(c, user.Role) || (m.h.ScopedConsoleRole(user.Role) && (!c.Features["team_scoped_console"] || len(user.TeamIDs) == 0 || (user.Role == "team_admin" && !c.Features["team_admin_console"]))) {
		fail()
		return
	}
	expiry := time.Now().Add(8 * time.Hour)
	csrf := corekit.RandomHex(24)
	ctx = store.WithFederatedMFAProof(ctx, mfa, true)
	marker := "oidc:" + runtime.fingerprint + ":" + userID
	if c.Features["oidc_backchannel_logout"] {
		marker, err = m.recordVerifiedOIDCSession(ctx, c, raw, userID, federatedStarted, expiry)
		if err != nil {
			fail()
			return
		}
	}
	marker, err = m.finishFederatedMFAMarker(ctx, mfa, marker)
	if err != nil {
		fail()
		return
	}
	if m.h.NativeSSOHandoff(w, r, c, eehooks.SSOLogin{Principal: userID, Subject: user.Role, Inner: marker, Expiry: expiry, Secure: !c.Admin.OIDC.AllowLoopbackHTTP}) {
		return
	}
	payload := fmt.Sprintf("%d.%s.%s", expiry.Unix(), marker, csrf)
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: m.h.SignSession(payload, c), Path: "/", HttpOnly: true, Secure: !c.Admin.OIDC.AllowLoopbackHTTP, SameSite: http.SameSiteStrictMode, Expires: expiry, MaxAge: 8 * 3600}) // #nosec G124 -- HttpOnly and SameSite=Strict; Secure is dropped only for an allowed loopback
	http.Redirect(w, r, "/ui", http.StatusSeeOther)
}

// oidcExchangeCause describes a failed code exchange for the log. A token
// endpoint error keeps only its status and OAuth error code: the raw body is
// left out because a provider may echo request parameters in it.
func oidcExchangeCause(err error) []any {
	var response *oauth2.RetrieveError
	if errors.As(err, &response) {
		status := 0
		if response.Response != nil {
			status = response.Response.StatusCode
		}
		code := "oauth_error"
		switch response.ErrorCode {
		case "invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type", "invalid_scope", "access_denied", "server_error", "temporarily_unavailable":
			code = response.ErrorCode
		}
		return []any{"status", status, "error_code", code}
	}
	code := "transport_unavailable"
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		code = "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		code = "deadline"
	case errors.As(err, &network) && network.Timeout():
		code = "timeout"
	}
	return []any{"error", code}
}

// verifyOIDCSubject lets only a verified immutable issuer+subject identity
// cross into local authorization. It prefers a SCIM link (externalId = sub)
// over the static map: once the identity provider provisions a subject,
// disabling it there must win over a stale YAML entry. A nil linked uses the
// static map alone.
func verifyOIDCSubject(ctx context.Context, runtime *oidcRuntime, o *config.OIDC, raw, nonce string, linked func(string) string, provision func(*oidc.IDToken) (string, error), mfa ...*config.OIDCMFAProof) (string, error) {
	id, err := runtime.verifier.Verify(ctx, raw)
	if err != nil {
		// The verifier's error names the failed check (signature, expiry,
		// audience), never the token itself.
		return "", fmt.Errorf("invalid identity assertion: %w", err)
	}
	if !verifiedOIDCIssuer(o.IssuerURL, id.Issuer, runtime.named) || id.Subject == "" || nonce == "" || subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(nonce)) != 1 {
		return "", errors.New("invalid identity assertion")
	}
	if runtime.named {
		if vendor, tenant := config.NamedOIDCVendor(o.IssuerURL); vendor == "microsoft" {
			var claims map[string]any
			if id.Claims(&claims) != nil || tenant == "" || claims["tid"] != tenant {
				return "", errors.New("invalid identity assertion")
			}
		}
	}
	if len(mfa) > 0 {
		if e := verifyOIDCMFAProof(raw, mfa[0], time.Now()); e != nil {
			return "", e
		}
	}
	userID := ""
	if linked != nil {
		userID = linked(id.Subject)
	}
	if userID == "" {
		userID = o.SubjectUsers[id.Subject]
	}
	// The group policy gates sign-in before a JIT user may be created.
	if runtime.enforceGroups {
		if err := verifyOIDCGroupAssertion(id, runtime.groupPolicy); err != nil {
			return "", err
		}
	}
	if userID == "" && provision != nil {
		var err error
		if userID, err = provision(id); err != nil {
			return "", err
		}
	}
	if userID == "" {
		return "", eehooks.ErrNotProvisioned
	}
	return userID, nil
}

// oidcJITClaims reads the verified e-mail and the groups a JIT allowlist may
// match. An e-mail counts only with email_verified true; a malformed groups
// claim counts as none, so it can only narrow, never widen, admission.
func oidcJITClaims(id *oidc.IDToken, groupsClaim string) (string, []string) {
	var claims map[string]any
	if id.Claims(&claims) != nil {
		return "", nil
	}
	email, _ := claims["email"].(string)
	if verified, _ := claims["email_verified"].(bool); !verified || len(email) > 320 {
		email = ""
	}
	var groups []string
	if list, ok := claims[groupsClaim].([]any); ok && len(list) <= 128 {
		for _, item := range list {
			group, ok := item.(string)
			if !ok || !config.ValidOIDCGroupName(group) {
				return email, nil
			}
			groups = append(groups, group)
		}
	}
	return email, groups
}

// Called only after cryptographic verification (or while recording that verified
// assertion). The bare Google issuer is not an alias for generic/legacy trust.
func verifiedOIDCIssuer(expected, actual string, named bool) bool {
	return expected == actual || named && expected == config.GoogleOIDCIssuer && actual == "accounts.google.com"
}
