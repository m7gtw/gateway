package sso

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/sessionkey"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"golang.org/x/oauth2"
)

const namedOIDCPrefix = "/api/v1/admin/auth/oidc/"

type namedOIDCSlot struct {
	mu      sync.Mutex
	runtime atomic.Pointer[oidcRuntime]
	capture atomic.Pointer[namedOIDCCapture]
}
type namedOIDCAuthority struct {
	provider            config.NamedOIDCProvider
	generation, version int64
	fingerprint         string
	runtime             *oidcRuntime
}

func (m *module) namedOIDCControl(ctx context.Context, id string) (*config.Config, config.NamedOIDCProvider, int64, int64, error) {
	var zero config.NamedOIDCProvider
	if !config.ValidNamedOIDCID(id) || m.h.Store() == nil {
		return nil, zero, 0, 0, store.ErrOIDCProviderNotFound
	}
	for attempt := 0; attempt < 2; attempt++ {
		if e := ctx.Err(); e != nil {
			return nil, zero, 0, 0, e
		}
		c := m.h.Running()
		v, e := m.h.ControlVersion(c)
		if e != nil {
			return nil, zero, 0, 0, e
		}
		if !c.Features["oidc_providers"] || !c.Features["oidc_login"] || !c.Features["ui"] || !c.Features["console_users"] {
			return nil, zero, 0, 0, store.ErrOIDCProviderNotFound
		}
		var p config.NamedOIDCProvider
		found := false
		for _, item := range c.Admin.OIDCProviders {
			if item.ID == id {
				p = item
				found = true
				break
			}
		}
		if !found || p.Disabled || !config.NamedOIDCProviderEnabled(p, c.Features) {
			return nil, zero, 0, 0, store.ErrOIDCProviderNotFound
		}
		generation, current, e := m.h.Store().NamedOIDCGeneration(ctx, id, config.NamedOIDCProvidersFingerprint(m.h.Base().Admin.OIDCProviders), config.NamedOIDCAuthenticationFingerprint(p, c.Features))
		if e != nil {
			return nil, zero, 0, 0, e
		}
		if current == v {
			return c, p, generation, v, nil
		}
		if e = m.h.RefreshPromptControl(ctx); e != nil {
			return nil, zero, 0, 0, e
		}
	}
	return nil, zero, 0, 0, store.ErrConflict
}
func namedOIDCFingerprint(p config.NamedOIDCProvider, generation int64, secret string, groups bool) string {
	raw, _ := json.Marshal([]any{"named-oidc/v1", p.ID, generation, config.NamedOIDCSecurityFingerprint(p), secret, groups})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}
func (m *module) getNamedOIDC(ctx context.Context, id string) (namedOIDCAuthority, error) {
	var out namedOIDCAuthority
	c, p, g, v, e := m.namedOIDCControl(ctx, id)
	if e != nil {
		return out, e
	}
	capture, entry, e := m.namedOIDCIdentity(p, g, c.Features["oidc_group_policy"])
	if e != nil {
		return out, e
	}
	secret, fp := capture.secret, capture.fingerprint
	rt := entry.runtime.Load()
	if rt == nil || rt.fingerprint != fp {
		if !entry.mu.TryLock() {
			return out, errors.New("named OIDC initialization busy")
		}
		defer entry.mu.Unlock()
		rt = entry.runtime.Load()
		if rt == nil || rt.fingerprint != fp {
			rt, e = buildOIDCRuntime(ctx, &p.OIDC, fp, []string{oidc.ScopeOpenID}, c.Features["oidc_group_policy"], secret, true)
			if e != nil {
				return out, e
			}
			_, latest, gen, _, e := m.namedOIDCControl(ctx, id)
			if e != nil || gen != g || config.NamedOIDCSecurityFingerprint(latest) != config.NamedOIDCSecurityFingerprint(p) {
				return out, store.ErrOIDCProviderAuthority
			}
			entry.runtime.Store(rt)
		}
	}
	return namedOIDCAuthority{p, g, v, fp, rt}, nil
}
func (m *module) namedOIDCCurrent(ctx context.Context, a namedOIDCAuthority) error {
	c, p, g, _, e := m.namedOIDCControl(ctx, a.provider.ID)
	if e != nil {
		return e
	}
	capture, _, captureErr := m.namedOIDCIdentity(p, g, c.Features["oidc_group_policy"])
	if captureErr != nil {
		return captureErr
	}
	if g != a.generation || capture.fingerprint != a.fingerprint {
		return store.ErrOIDCProviderAuthority
	}
	return nil
}
func namedOIDCCookie(p config.NamedOIDCProvider, value string, remove bool) *http.Cookie {
	age := 300
	if remove {
		age = -1
	}
	return &http.Cookie{Name: "gateway_oidc_" + p.ID, Value: value, Path: namedOIDCPrefix + p.ID, HttpOnly: true, Secure: !p.AllowLoopbackHTTP, SameSite: http.SameSiteLaxMode, MaxAge: age}
} // #nosec G124 -- explicit loopback development only
type namedOIDCFlow struct {
	oidcFlow
	OriginRequestID  string `json:"origin_request_id,omitempty"`
	OriginTraceID    string `json:"origin_trace_id,omitempty"`
	OriginSpanID     string `json:"origin_span_id,omitempty"`
	OriginTraceFlags string `json:"origin_trace_flags,omitempty"`
}

func captureNamedOIDCFlow(r *http.Request, flow oidcFlow) namedOIDCFlow {
	out := namedOIDCFlow{oidcFlow: flow}
	span := telemetry.FromContext(r.Context())
	if _, _, _, ok := telemetry.ParseTraceparent(span.Traceparent()); !ok || !safeRequestID.MatchString(span.RequestID) {
		return out
	}
	out.OriginRequestID = span.RequestID
	out.OriginTraceID = span.TraceID
	out.OriginSpanID = span.SpanID
	out.OriginTraceFlags = span.Flags
	return out
}
func sealNamedOIDC(c *config.Config, p config.NamedOIDCProvider, flow namedOIDCFlow) (string, error) {
	a, e := sessionkey.AEAD(c.SessionSigningKey(), "gateway-named-oidc-state:")
	if e != nil {
		return "", e
	}
	nonce := make([]byte, a.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return "", e
	}
	raw, _ := json.Marshal(flow)
	return base64.RawURLEncoding.EncodeToString(a.Seal(nonce, nonce, raw, []byte(p.ID+"\x00"+p.RedirectURL))), nil
}
func openNamedOIDC(c *config.Config, p config.NamedOIDCProvider, value string) (namedOIDCFlow, error) {
	var flow namedOIDCFlow
	if len(value) > 3500 {
		return flow, errors.New("invalid named state")
	}
	raw, e := base64.RawURLEncoding.DecodeString(value)
	if e != nil {
		return flow, e
	}
	raw, e = sessionkey.OpenAEAD(c, "gateway-named-oidc-state:", raw, []byte(p.ID+"\x00"+p.RedirectURL), time.Now())
	if e != nil {
		return flow, e
	}
	e = json.Unmarshal(raw, &flow)
	return flow, e
}
func (m *module) namedOIDCFailure(w http.ResponseWriter, r *http.Request, e error) {
	if errors.Is(e, store.ErrOIDCProviderNotFound) {
		m.h.Problem(w, 404, "not_found", "Named OIDC provider is unavailable")
		return
	}
	m.h.Fail(w, r, 503, "oidc_unavailable", "Named identity provider unavailable", e)
}
func namedOIDCOrigin(r *http.Request, p config.NamedOIDCProvider) bool {
	u, e := url.Parse(p.RedirectURL)
	return e == nil && u.Host == r.Host
}
func (m *module) namedOIDCStart(w http.ResponseWriter, r *http.Request) {
	if !m.h.AdminEnabled(w, r) {
		return
	}
	if !m.h.SameOrigin(r) {
		m.h.Problem(w, 403, "forbidden", "Cross-site login initiation rejected")
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	// Resolve declared availability before the separate assurance authority;
	// missing/disabled named IDs retain their established indistinguishable 404.
	if _, _, _, _, e := m.namedOIDCControl(ctx, r.PathValue("id")); e != nil {
		m.namedOIDCFailure(w, r, e)
		return
	}
	mfa, ok := m.federatedMFAStart(w, r.WithContext(ctx), r.PathValue("id"))
	if !ok {
		return
	}
	a, e := m.getNamedOIDC(ctx, r.PathValue("id"))
	if e != nil {
		m.namedOIDCFailure(w, r, e)
		return
	}
	if !namedOIDCOrigin(r, a.provider) {
		m.h.Problem(w, 400, "invalid_origin", "OIDC origin does not match redirect")
		return
	}
	flow := oidcFlow{MFAEpoch: mfaEpochPointer(mfa), State: corekit.RandomHex(24), Nonce: corekit.RandomHex(24), Verifier: oauth2.GenerateVerifier(), Fingerprint: a.fingerprint, Expires: time.Now().Add(5 * time.Minute).Unix()}
	value, e := sealNamedOIDC(m.h.Config(r), a.provider, captureNamedOIDCFlow(r, flow))
	if e != nil {
		m.h.Fail(w, r, 500, "internal_error", "Could not initiate login", e)
		return
	}
	if e = m.namedOIDCCurrent(ctx, a); e != nil {
		m.namedOIDCFailure(w, r, e)
		return
	}
	http.SetCookie(w, namedOIDCCookie(a.provider, value, false))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, a.runtime.oauth.AuthCodeURL(flow.State, append([]oauth2.AuthCodeOption{oidc.Nonce(flow.Nonce), oauth2.S256ChallengeOption(flow.Verifier)}, federatedMFAOptions(mfa)...)...), 302)
}
func (m *module) namedOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if !m.h.AdminEnabled(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	fail := func(stage string, cause error) {
		m.logNamedOIDCFailure(r, r.PathValue("id"), stage, cause)
		if strings.Contains(r.Header.Get("Accept"), "text/html") {
			http.Redirect(w, r, "/ui/#login=failed", 303)
		} else {
			m.h.Problem(w, 401, "oidc_login_failed", "Federated login failed; restart sign-in")
		}
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	c, p, g, _, e := m.namedOIDCControl(ctx, r.PathValue("id"))
	if e != nil {
		fail("control", e)
		return
	}
	if !namedOIDCOrigin(r, p) {
		fail("origin", nil)
		return
	}
	cookie, e := r.Cookie("gateway_oidc_" + p.ID)
	http.SetCookie(w, namedOIDCCookie(p, "", true))
	if e != nil || r.URL.Query().Get("error") != "" {
		fail("authorization_response", e)
		return
	}
	query := r.URL.Query()
	for _, key := range []string{"state", "code", "iss"} {
		if values, exists := query[key]; exists && (len(values) != 1 || values[0] == "") {
			fail("callback_parameters", nil)
			return
		}
	}
	flow, e := openNamedOIDC(c, p, cookie.Value)
	state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
	if e != nil || flow.Expires < time.Now().Unix() || flow.Expires > time.Now().Add(5*time.Minute).Unix()+5 || state == "" || code == "" || len(code) > 4096 || subtle.ConstantTimeCompare([]byte(flow.State), []byte(state)) != 1 {
		fail("flow", e)
		return
	}
	a, e := m.getNamedOIDC(ctx, p.ID)
	if e != nil || a.generation != g || a.fingerprint != flow.Fingerprint {
		fail("runtime_capture", e)
		return
	}
	if !namedOIDCCallbackIssuer(r.URL.Query(), a.provider.IssuerURL, a.runtime.authorizationResponseIssuer) {
		fail("authorization_issuer", nil)
		return
	}
	if e = m.namedOIDCCurrent(ctx, a); e != nil {
		fail("current_before_exchange", e)
		return
	}
	mfa, guarded, mfaErr := m.federatedMFAControl(ctx, p.ID)
	if mfaErr != nil || !federatedMFAFlowMatches(flow.MFAEpoch, mfa) {
		fail("mfa_authority", mfaErr)
		return
	}
	ctx = guarded
	m.recordNamedOIDCOrigin(r, a.provider.ID, flow)
	select {
	case a.runtime.exchangeLimit <- struct{}{}:
		defer func() { <-a.runtime.exchangeLimit }()
	default:
		// gateway:problem-policy bounded named token exchange capacity
		m.h.Problem(w, 503, "oidc_busy", "Too many federated logins; restart sign-in")
		return
	} // gateway:problem-policy bounded named login capacity
	started, e := m.h.Store().OIDCSessionClock(ctx)
	if e != nil {
		fail("session_clock", e)
		return
	}
	if e = m.namedOIDCCurrent(ctx, a); e != nil {
		fail("current_before_token", e)
		return
	}
	token, e := a.runtime.oauth.Exchange(oidc.ClientContext(ctx, a.runtime.client), code, oauth2.VerifierOption(flow.Verifier))
	if e != nil {
		fail("token_exchange", e)
		return
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		fail("token_response", nil)
		return
	}
	if e = validateNamedOIDCTokenClaims(raw, p.ClientID); e != nil {
		fail("audience_claims", e)
		return
	}
	uid, e := verifyOIDCSubject(ctx, a.runtime, &p.OIDC, raw, flow.Nonce, nil, nil, oidcMFARequirement(mfa))
	if e != nil {
		fail("identity_assertion", e)
		return
	}
	ctx = store.WithFederatedMFAProof(ctx, mfa, true)
	user, e := m.h.IdentityRepository().GetActiveConsoleUser(m.h.CustomRoleContext(ctx), uid)
	if e != nil || !m.h.CustomRoleUserAllowed(c, user) || !m.h.ConsoleRoleEnabled(c, user.Role) || (m.h.ScopedConsoleRole(user.Role) && (!c.Features["team_scoped_console"] || len(user.TeamIDs) == 0 || user.Role == "team_admin" && !c.Features["team_admin_console"])) {
		fail("local_user", e)
		return
	}
	if e = m.namedOIDCCurrent(ctx, a); e != nil {
		fail("current_before_record", e)
		return
	}
	expiry := time.Now().Add(8 * time.Hour)
	marker, e := m.recordNamedOIDCSession(ctx, a, raw, uid, started, expiry)
	if e != nil {
		fail("session_record", e)
		return
	}
	if e = m.namedOIDCCurrent(ctx, a); e != nil {
		fail("current_after_record", e)
		return
	}
	marker, e = m.finishFederatedMFAMarker(ctx, mfa, marker)
	if e != nil {
		fail("mfa_authority", e)
		return
	}
	if m.h.NativeSSOHandoff(w, r, c, eehooks.SSOLogin{Principal: uid, Subject: user.Role, Inner: marker, Expiry: expiry, Secure: !p.AllowLoopbackHTTP}) {
		return
	}
	payload := fmt.Sprintf("%d.%s.%s", expiry.Unix(), marker, corekit.RandomHex(24))
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: m.h.SignSession(payload, c), Path: "/", HttpOnly: true, Secure: !p.AllowLoopbackHTTP, SameSite: http.SameSiteStrictMode, Expires: expiry, MaxAge: 8 * 3600}) // #nosec G124 -- Secure except for an explicitly configured loopback HTTP development provider
	http.Redirect(w, r, "/ui", 303)
}
func namedOIDCIssuerKey(p config.NamedOIDCProvider, generation int64) string {
	return oidcHash("named-oidc/v1\x00" + p.ID + "\x00" + strconv.FormatInt(generation, 10) + "\x00" + p.IssuerURL + "\x00" + p.ClientID)
}
func (m *module) recordNamedOIDCSession(ctx context.Context, a namedOIDCAuthority, raw, uid string, started, expiry time.Time) (string, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || len(raw) > 16<<10 {
		return "", errOIDCLogoutToken
	}
	body, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return "", e
	}
	claims, e := oidcStrictObject(body)
	if e != nil {
		return "", e
	}
	sub, ok := oidcIdentifier(claims["sub"], 255)
	if !ok || !verifiedNamedIssuer(a.provider, claims["iss"]) || a.provider.SubjectUsers[sub] != uid {
		return "", errOIDCLogoutToken
	}
	issued, e := namedOIDCSessionIssuedAt(claims["iat"], time.Now())
	if e != nil {
		return "", e
	}
	sid := ""
	if v, exists := claims["sid"]; exists {
		sid, ok = oidcIdentifier(v, 512)
		if !ok {
			return "", errOIDCLogoutToken
		}
	}
	id := corekit.RandomHex(24)
	current, _, generation, version, checkErr := m.namedOIDCControl(ctx, a.provider.ID)
	if checkErr != nil || generation != a.generation {
		return "", store.ErrOIDCProviderAuthority
	}
	guarded := store.WithOIDCProviderContext(m.h.CustomRoleContext(ctx), current, version, m.h.Base().Admin.OIDCProviders)
	e = m.h.Store().CreateNamedOIDCFederatedSession(guarded, a.provider.ID, a.generation, sub, store.OIDCFederatedSession{SessionHash: oidcHash(id), IssuerKey: namedOIDCIssuerKey(a.provider, a.generation), TrustFingerprint: a.fingerprint, UserID: uid, SubjectHash: oidcHash(sub), SIDHash: oidcHashOptional(sid), TokenIssuedAt: time.Unix(issued, 0), CallbackStartedAt: started, ExpiresAt: expiry})
	if e != nil {
		return "", e
	}
	return "oidcn:" + a.provider.ID + ":" + strconv.FormatInt(a.generation, 10) + ":" + a.fingerprint + ":" + id, nil
}
func (m *module) namedOIDCSessionUserID(r *http.Request, marker string) (string, bool) {
	parts := strings.Split(marker, ":")
	if len(parts) != 5 || parts[0] != "oidcn" || len(parts[4]) != 48 || len(parts[3]) != 32 {
		return "", false
	}
	if _, e := hex.DecodeString(parts[4]); e != nil {
		return "", false
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 2*time.Second)
	defer cancel()
	c, p, g, _, e := m.namedOIDCControl(ctx, parts[1])
	if e != nil {
		// A database that did not answer is a 503, not a signed-out
		// session; a provider that is gone keeps its 401.
		m.h.SessionLookupFailed(r, e)
		return "", false
	}
	if strconv.FormatInt(g, 10) != parts[2] {
		return "", false
	}
	capture, _, e := m.namedOIDCIdentity(p, g, c.Features["oidc_group_policy"])
	if e != nil || capture.fingerprint != parts[3] {
		return "", false
	}
	uid, e := m.h.Store().OIDCFederatedSessionUser(ctx, oidcHash(parts[4]), namedOIDCIssuerKey(p, g), parts[3])
	if e != nil {
		m.h.SessionLookupFailed(r, e)
		return "", false
	}
	for _, user := range p.SubjectUsers {
		if uid == user {
			return uid, true
		}
	}
	return "", false
}
func (m *module) namedOIDCRPLogout(r *http.Request, marker string) string {
	if !m.h.Config(r).Features["oidc_rp_logout"] {
		return ""
	}
	if _, ok := m.namedOIDCSessionUserID(r, marker); !ok {
		return ""
	}
	parts := strings.Split(marker, ":")
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 8*time.Second)
	defer cancel()
	a, e := m.getNamedOIDC(ctx, parts[1])
	if e != nil || a.runtime.endSession == "" {
		return ""
	}
	q := url.Values{"client_id": {a.provider.ClientID}}
	if a.provider.PostLogoutRedirectURL != "" {
		q.Set("post_logout_redirect_uri", a.provider.PostLogoutRedirectURL)
	}
	return a.runtime.endSession + "?" + q.Encode()
}
func (m *module) namedOIDCBackchannel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	closeInput := func() {
		r.Close = true
		w.Header().Set("Connection", "close")
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	}
	if !m.h.Config(r).Features["oidc_backchannel_logout"] {
		closeInput()
		m.h.Problem(w, 404, "feature_disabled", "Backchannel logout disabled")
		return
	}
	// timeout-policy:outbound the identity provider's callback: reading its body and verifying its token against the provider's keys
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	select {
	case m.st().oidcLogoutLimit <- struct{}{}:
		defer func() { <-m.st().oidcLogoutLimit }()
	default:
		closeInput()
		// gateway:problem-policy bounded named backchannel admission
		m.h.Problem(w, 503, "oidc_busy", "Too many logout callbacks")
		return
	} // gateway:problem-policy bounded callback admission
	ctrl := http.NewResponseController(w)
	deadline, _ := ctx.Deadline()
	if e := ctrl.SetReadDeadline(deadline); e != nil {
		m.h.Fail(w, r, 503, "oidc_unavailable", "Logout transport unavailable", e)
		return
	}
	complete := false
	defer func() {
		if complete {
			_ = ctrl.SetReadDeadline(time.Time{})
		} else {
			closeInput()
		}
	}()
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/x-www-form-urlencoded" {
		m.h.Problem(w, 400, "invalid_request", "Invalid logout request")
		return
	}
	body, e := io.ReadAll(io.LimitReader(r.Body, 20<<10+1))
	if e != nil || len(body) > 20<<10 {
		m.h.Problem(w, 400, "invalid_request", "Invalid logout request")
		return
	}
	complete = true
	form, e := url.ParseQuery(string(body))
	if e != nil || len(form) != 1 || len(form["logout_token"]) != 1 {
		m.h.Problem(w, 400, "invalid_request", "Invalid logout request")
		return
	}
	a, e := m.getNamedOIDC(ctx, r.PathValue("id"))
	if e != nil {
		m.namedOIDCFailure(w, r, e)
		return
	}
	event, e := verifyOIDCLogout(ctx, a.runtime, &a.provider.OIDC, form.Get("logout_token"))
	if e != nil {
		m.h.Problem(w, 400, "invalid_request", "Invalid logout request")
		return
	}
	event.IssuerKey = namedOIDCIssuerKey(a.provider, a.generation)
	if e = m.namedOIDCCurrent(ctx, a); e != nil {
		m.namedOIDCFailure(w, r, e)
		return
	}
	if e = m.h.Store().ApplyNamedOIDCLogout(ctx, a.provider.ID, config.NamedOIDCProvidersFingerprint(m.h.Base().Admin.OIDCProviders), a.generation, event); e != nil {
		if errors.Is(e, store.ErrOIDCLogoutReplay) || errors.Is(e, store.ErrOIDCLogoutInvalid) {
			m.h.Problem(w, 400, "invalid_request", "Invalid logout request")
		} else {
			m.h.Fail(w, r, 503, "storage_unavailable", "Logout could not be applied", e)
		}
		return
	}
	m.h.Log().InfoContext(ctx, "oidc_backchannel_logout", "provider_id", a.provider.ID)
	w.WriteHeader(200)
}

// Named discovery and token clients propagate the admitted request context only.
func namedOIDCTraceRequest(r *http.Request) *http.Request {
	parent := telemetry.FromContext(r.Context())
	if _, _, _, ok := telemetry.ParseTraceparent(parent.Traceparent()); !ok {
		return r
	}
	child := parent.Child()
	out := r.Clone(telemetry.ContextWithSpan(r.Context(), child))
	out.Header.Set("traceparent", child.Traceparent())
	if child.RequestID != "" {
		out.Header.Set("X-Request-Id", child.RequestID)
	}
	return out
}

// Discovery is cached per profile. JWKS verification owns the current bounded
// login context so cancellation/correlation cannot inherit another login.
type contextOIDCKeySet struct {
	url    string
	client *http.Client
}

func (k contextOIDCKeySet) VerifySignature(ctx context.Context, jwt string) ([]byte, error) {
	return oidc.NewRemoteKeySet(oidc.ClientContext(ctx, k.client), k.url).VerifySignature(ctx, jwt)
}

func namedOIDCCallbackIssuer(q url.Values, issuer string, required bool) bool {
	v, exists := q["iss"]
	if !exists {
		return !required
	}
	return len(v) == 1 && v[0] == issuer
}
func validateNamedOIDCTokenClaims(raw, client string) error {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || len(raw) > 16<<10 {
		return errOIDCLogoutToken
	}
	body, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return errOIDCLogoutToken
	}
	claims, e := oidcStrictObject(body)
	if e != nil {
		return e
	}
	switch aud := claims["aud"].(type) {
	case string:
		if aud != client {
			return errOIDCLogoutToken
		}
	case []any:
		if len(aud) != 1 || aud[0] != client {
			return errOIDCLogoutToken
		}
	default:
		return errOIDCLogoutToken
	}
	if azp, exists := claims["azp"]; exists {
		if value, ok := azp.(string); !ok || value != client {
			return errOIDCLogoutToken
		}
	}
	return nil
}

type namedOIDCCapture struct {
	key, fingerprint, secret string
	generation               int64
}

func (m *module) namedOIDCIdentity(p config.NamedOIDCProvider, generation int64, groups bool) (*namedOIDCCapture, *namedOIDCSlot, error) {
	var entry *namedOIDCSlot
	for i, v := range m.h.Base().Admin.OIDCProviders {
		if v.ID == p.ID && i < len(m.st().namedOIDCSlots) {
			entry = &m.st().namedOIDCSlots[i]
			break
		}
	}
	if entry == nil {
		return nil, nil, store.ErrOIDCProviderAuthority
	}
	key := config.NamedOIDCSecurityFingerprint(p) + ":" + strconv.FormatInt(generation, 10) + ":" + strconv.FormatBool(groups)
	if value := entry.capture.Load(); value != nil && value.generation > generation {
		return nil, nil, store.ErrOIDCProviderAuthority
	}
	if value := entry.capture.Load(); value != nil && value.key == key {
		return value, entry, nil
	}
	if !entry.mu.TryLock() {
		return nil, nil, errors.New("named OIDC capture busy")
	}
	defer entry.mu.Unlock()
	if value := entry.capture.Load(); value != nil && value.generation > generation {
		return nil, nil, store.ErrOIDCProviderAuthority
	}
	if value := entry.capture.Load(); value != nil && value.key == key {
		return value, entry, nil
	}
	secret := config.Secret(p.ClientSecretEnv)
	if len(secret) < 8 {
		return nil, nil, store.ErrOIDCProviderAuthority
	}
	value := &namedOIDCCapture{key, namedOIDCFingerprint(p, generation, secret, groups), secret, generation}
	entry.capture.Store(value)
	return value, entry, nil
}

func (m *module) recordNamedOIDCOrigin(r *http.Request, provider string, flow namedOIDCFlow) {
	if !safeRequestID.MatchString(flow.OriginRequestID) {
		return
	}
	origin := telemetry.SpanContext{TraceID: flow.OriginTraceID, SpanID: flow.OriginSpanID, Flags: flow.OriginTraceFlags}
	if _, _, _, ok := telemetry.ParseTraceparent(origin.Traceparent()); !ok {
		return
	}
	m.h.Log().InfoContext(r.Context(), "oidc_callback_origin", "provider_id", provider, "origin_request_id", flow.OriginRequestID, "origin_trace_id", origin.TraceID, "origin_span_id", origin.SpanID)
}

func verifiedNamedIssuer(p config.NamedOIDCProvider, claim any) bool {
	issuer, ok := claim.(string)
	return ok && verifiedOIDCIssuer(p.IssuerURL, issuer, true)
}
