package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Native console MFA: the first factor (token, OIDC, SAML) opens
// only a restricted pending flow when the identity has a confirmed factor,
// a reset latch or a policy requirement. The flow carries no administrative
// authority; only completion issues the normal session cookie, wrapped with
// the principal's current MFA epoch and the method used.

const (
	mfaPendingCookie    = "gateway_mfa_pending"
	mfaChallengeHeader  = "X-MFA-Challenge"
	nativeMarkerPrefix  = "lmfa1:"
	nativeMethodTOTP    = "totp"
	nativeMethodPasskey = "webauthn"
	nativeMethodCode    = "recovery"
)

var errNativeMFAUnavailable = errors.New("native MFA is required but unavailable")

type nativeMarker struct {
	epoch  int64
	method string
	inner  string
}

func wrapNativeMarker(epoch int64, method, inner string) string {
	return nativeMarkerPrefix + strconv.FormatInt(epoch, 10) + ":" + method + ":" + base64.RawURLEncoding.EncodeToString([]byte(inner))
}

func parseNativeMarker(s string) (nativeMarker, bool) {
	if !strings.HasPrefix(s, nativeMarkerPrefix) || len(s) > 6000 {
		return nativeMarker{}, false
	}
	p := strings.Split(s[len(nativeMarkerPrefix):], ":")
	if len(p) != 3 {
		return nativeMarker{}, false
	}
	epoch, err := strconv.ParseInt(p[0], 10, 64)
	if err != nil || epoch < 0 || strconv.FormatInt(epoch, 10) != p[0] {
		return nativeMarker{}, false
	}
	if p[1] != nativeMethodTOTP && p[1] != nativeMethodPasskey && p[1] != nativeMethodCode {
		return nativeMarker{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(p[2])
	if err != nil || len(raw) == 0 || strings.HasPrefix(string(raw), nativeMarkerPrefix) || strings.ContainsAny(string(raw), ".") {
		return nativeMarker{}, false
	}
	return nativeMarker{epoch: epoch, method: p[1], inner: string(raw)}, true
}

// nativePrincipal names the MFA principal and its requirement subject for a
// resolved console identity.
func nativePrincipal(userID, role string) (string, string) {
	if userID != "" {
		return userID, role
	}
	if role == "viewer" {
		return config.LocalMFAPrincipalSharedViewer, config.LocalMFAPrincipalSharedViewer
	}
	return config.LocalMFAPrincipalSharedAdmin, config.LocalMFAPrincipalSharedAdmin
}

// nativeSessionDecision is the pure admission rule for a session cookie.
// A wrapped session needs the live epoch and an enrolled, unlatched
// principal with the runtime switch on. An unwrapped session needs an
// identity that is neither enrolled, latched nor required, and that was
// issued after the last time it became protected, so restoring a weaker
// policy never revives an older cookie.
func nativeSessionDecision(flagOn, required bool, st store.NativeMFAState, marker *nativeMarker, issuedAt time.Time) bool {
	if marker != nil {
		return flagOn && st.Exists && marker.epoch == st.Epoch && st.Enrolled && !st.Latched
	}
	if st.Enrolled || st.Latched || required {
		return false
	}
	if st.UnprotectedNotBefore != nil && issuedAt.Before(ceilSecond(*st.UnprotectedNotBefore)) {
		return false
	}
	if st.RequirementNotBefore != nil && issuedAt.Before(ceilSecond(*st.RequirementNotBefore)) {
		return false
	}
	return true
}

// ceilSecond rounds a protection instant up: issue times are whole seconds,
// so a cookie issued in the same second just before the event never passes.
func ceilSecond(t time.Time) time.Time {
	if f := t.Truncate(time.Second); !f.Equal(t) {
		return f.Add(time.Second)
	}
	return t
}

func (s *Server) nativeMFAState(ctx context.Context, principal, subject string) (store.NativeMFAState, error) {
	if s.store == nil {
		return store.NativeMFAState{}, errNoStorage
	}
	ctx, cancel := s.adminStoreContext(ctx, 2*time.Second)
	defer cancel()
	return s.store.NativeMFAState(ctx, principal, subject)
}

// nativeMFAAdmits is consulted on every session read. Without storage (only
// hermetic unit servers) no native state can exist, so only unwrapped
// sessions of unrequired identities pass.
func (s *Server) nativeMFAAdmits(r *http.Request, c *config.Config, principal, subject string, marker *nativeMarker, issuedAt time.Time) bool {
	policy := c.LocalMFAPolicy()
	required := policy.Requires(principal, subject)
	if s.store == nil {
		return marker == nil && !required
	}
	st, err := s.nativeMFAState(r.Context(), principal, subject)
	if err != nil {
		if u := usageFor(r); u != nil {
			u.mfaStateUnavailable = err
		}
		return false
	}
	return nativeSessionDecision(c.Features["local_mfa"], required, st, marker, issuedAt)
}

// nativeLoginStart describes a successful first factor before any cookie.
type nativeLoginStart struct {
	principal, subject, inner string
	expiry                    time.Time
	secure                    bool
}

type nativeLoginNeed struct {
	stage         string
	verify        []string
	enroll        []string
	flowCookie    *http.Cookie
	challenge     string
	expiresAt     time.Time
	principalKind string
}

func (s *Server) nativeVerifyMethods(c *config.Config, st store.NativeMFAState) []string {
	out := []string{}
	if st.TOTP && c.LocalMFAMethodOn("local_totp") {
		out = append(out, nativeMethodTOTP)
	}
	if st.Passkeys > 0 && c.LocalMFAMethodOn("local_webauthn") && c.Admin.LocalMFAWebAuthnTrust().Configured() {
		out = append(out, nativeMethodPasskey)
	}
	if st.RecoveryRemaining > 0 && c.LocalMFAMethodOn("local_mfa_recovery") {
		out = append(out, nativeMethodCode)
	}
	return out
}

func (s *Server) nativeEnrollMethods(c *config.Config) []string {
	out := []string{}
	if c.LocalMFAMethodOn("local_totp") {
		if _, err := c.ProviderSecretRing(); err == nil {
			out = append(out, nativeMethodTOTP)
		}
	}
	if c.LocalMFAMethodOn("local_webauthn") && c.Admin.LocalMFAWebAuthnTrust().Configured() {
		if _, err := c.ProviderSecretRing(); err == nil {
			out = append(out, nativeMethodPasskey)
		}
	}
	return out
}

func pendingBinding(value string) []byte {
	sum := sha256.Sum256([]byte("gateway-native-mfa-pending\x00" + value))
	return sum[:]
}

func sessionFlowBinding(principal, csrf string) []byte {
	sum := sha256.Sum256([]byte("gateway-native-mfa-session\x00" + principal + "\x00" + csrf))
	return sum[:]
}

// pendingChallenge derives the response-only challenge CSRF from the opaque
// pending cookie, so a reload can recover it without storing it.
func pendingChallenge(c *config.Config, cookie string) string {
	key := c.SessionSigningKey()
	if len(key) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, derivedSessionKey(key, "gateway-native-mfa-challenge:"))
	_, _ = mac.Write([]byte(cookie))
	return hex.EncodeToString(mac.Sum(nil))
}

// beginNativeMFA decides whether a successful first factor needs MFA. It
// returns nil when the normal session may be issued. An error means the
// identity requires MFA that cannot run: the sign-in must be refused.
func (s *Server) beginNativeMFA(ctx context.Context, c *config.Config, start nativeLoginStart) (*nativeLoginNeed, error) {
	policy := c.LocalMFAPolicy()
	required := policy.Requires(start.principal, start.subject)
	if s.store == nil {
		if required {
			return nil, errNativeMFAUnavailable
		}
		return nil, nil
	}
	st, err := s.nativeMFAState(ctx, start.principal, start.subject)
	if err != nil {
		return nil, err
	}
	if !st.Enrolled && !st.Latched && !required {
		return nil, nil
	}
	if !c.Features["local_mfa"] {
		return nil, errNativeMFAUnavailable
	}
	need := &nativeLoginNeed{stage: "verify", principalKind: "user"}
	if start.userIDless() {
		need.principalKind = "shared"
	}
	switch {
	case st.Latched:
		need.stage = "ticket"
		need.enroll = s.nativeEnrollMethods(c)
	case st.Enrolled:
		need.verify = s.nativeVerifyMethods(c, st)
	default:
		need.stage = "enroll"
		need.enroll = s.nativeEnrollMethods(c)
	}
	if (need.stage == "verify" && len(need.verify) == 0) || (need.stage != "verify" && len(need.enroll) == 0) {
		return nil, errNativeMFAUnavailable
	}
	if !st.Exists {
		if err = s.store.EnsureNativeMFAPrincipal(ctx, start.principal); err != nil {
			return nil, err
		}
		if st, err = s.nativeMFAState(ctx, start.principal, start.subject); err != nil {
			return nil, err
		}
	}
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return nil, err
	}
	value := base64.RawURLEncoding.EncodeToString(raw)
	challenge := pendingChallenge(c, value)
	if challenge == "" {
		return nil, errors.New("session signing key unavailable")
	}
	d := policy.Durations()
	expiry := start.expiry.Unix()
	if err = s.store.CreateNativeMFAFlow(ctx, store.NativeMFAFlow{BindingHash: pendingBinding(value), Kind: "login", Principal: start.principal, Epoch: st.Epoch, Stage: need.stage, ChallengeHash: oneTimeHash("challenge", challenge), InnerMarker: start.inner, SessionExpiry: expiry, CookieSecure: start.secure}, d.Challenge, policy.MaxPendingPerUser, policy.MaxPendingTotal); err != nil {
		return nil, err
	}
	need.challenge = challenge
	need.expiresAt = time.Now().Add(d.Challenge).UTC().Truncate(time.Second)
	need.flowCookie = &http.Cookie{Name: mfaPendingCookie, Value: value, Path: "/api/", HttpOnly: true, Secure: start.secure, SameSite: http.SameSiteStrictMode, MaxAge: int(d.Challenge.Seconds())} // #nosec G124 -- HttpOnly and SameSite=Strict; Secure follows the first factor's own cookie policy
	return need, nil
}

func (n nativeLoginStart) userIDless() bool {
	return n.principal == config.LocalMFAPrincipalSharedAdmin || n.principal == config.LocalMFAPrincipalSharedViewer
}

func (n *nativeLoginNeed) view() map[string]any {
	methods := n.verify
	if n.stage != "verify" {
		methods = []string{}
	}
	return map[string]any{"authenticated": false, "stage": n.stage, "purpose": "login", "methods": methods, "enroll_methods": nonNilStrings(n.enroll), "expires_at": n.expiresAt, "challenge_csrf_token": n.challenge, "principal_kind": n.principalKind}
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// writeNativeMFAPending answers a token login that awaits MFA: 202, no
// session cookie, no role or permission.
func writeNativeMFAPending(w http.ResponseWriter, need *nativeLoginNeed) {
	http.SetCookie(w, need.flowCookie)
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteJSON(w, http.StatusAccepted, need.view())
}

func nativeMFAProblem(w http.ResponseWriter, r *http.Request, s *Server, err error) {
	if errors.Is(err, errNativeMFAUnavailable) {
		// gateway:problem-policy an enrolled or required identity never falls back to one factor
		problem(w, 403, "native_mfa_unavailable", "This identity requires console MFA, but no usable method is enabled; ask an administrator")
		return
	}
	if errors.Is(err, store.ErrNativeMFACapacity) {
		// gateway:problem-policy the bounded pending-flow table is full: an expected admission refusal, not a fault to log
		problem(w, 503, "mfa_capacity", "Too many pending MFA sign-ins; retry later")
		return
	}
	if errors.Is(err, store.ErrNativeMFAStale) {
		problem(w, 409, "mfa_state_changed", "MFA state changed; start again")
		return
	}
	if errors.Is(err, store.ErrNativeMFANotEnrolled) {
		problem(w, 409, "mfa_not_enrolled", "No confirmed factor exists")
		return
	}
	s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
}

// nativeSSOHandoff runs the native MFA decision for a federated callback.
// It returns true when the callback has been answered (pending flow or a
// refusal), false when the caller should issue its normal cookie.
func (s *Server) nativeSSOHandoff(w http.ResponseWriter, r *http.Request, c *config.Config, start nativeLoginStart) bool {
	need, err := s.beginNativeMFA(r.Context(), c, start)
	if err == nil && need == nil {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		if s.log != nil {
			s.log.WarnContext(r.Context(), "native_mfa_sso_refused", "request_id", requestIDOf(r), "reason", nativeMFAReason(err))
		}
		http.Redirect(w, r, "/ui/#login=mfa_unavailable", http.StatusSeeOther)
		return true
	}
	http.SetCookie(w, need.flowCookie)
	http.Redirect(w, r, "/ui/#login=mfa", http.StatusSeeOther)
	return true
}

func nativeMFAReason(err error) string {
	switch {
	case errors.Is(err, errNativeMFAUnavailable):
		return "method_unavailable"
	case errors.Is(err, store.ErrNativeMFACapacity):
		return "capacity"
	}
	return "state_unavailable"
}

// pendingLogin resolves the restricted pending flow of this browser.
// The challenge header is required for writes; reads (/session) may omit it.
func (s *Server) pendingLogin(r *http.Request, needChallenge bool) (store.NativeMFAFlow, string, bool) {
	cookie, err := r.Cookie(mfaPendingCookie)
	if err != nil || len(cookie.Value) != 43 || s.store == nil {
		return store.NativeMFAFlow{}, "", false
	}
	if _, err = base64.RawURLEncoding.DecodeString(cookie.Value); err != nil {
		return store.NativeMFAFlow{}, "", false
	}
	c := s.current(r)
	challenge := pendingChallenge(c, cookie.Value)
	if needChallenge && (challenge == "" || subtle.ConstantTimeCompare([]byte(challenge), []byte(r.Header.Get(mfaChallengeHeader))) != 1) {
		return store.NativeMFAFlow{}, "", false
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 2*time.Second)
	defer cancel()
	flow, err := s.store.NativeMFAFlow(ctx, pendingBinding(cookie.Value))
	if err != nil || flow.Kind != "login" || subtle.ConstantTimeCompare(flow.ChallengeHash, oneTimeHash("challenge", challenge)) != 1 {
		return store.NativeMFAFlow{}, "", false
	}
	return flow, challenge, true
}

func clearPendingCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: mfaPendingCookie, Value: "", Path: "/api/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: -1}) // #nosec G124 -- clears the pending cookie with its own attributes
}

// pendingView reports a pending flow for GET /session after a reload.
func (s *Server) pendingView(r *http.Request, flow store.NativeMFAFlow, challenge string) map[string]any {
	c := s.current(r)
	need := &nativeLoginNeed{stage: flow.Stage, challenge: challenge, expiresAt: flow.ExpiresAt.UTC().Truncate(time.Second), principalKind: "user"}
	if strings.HasPrefix(flow.Principal, "shared:") {
		need.principalKind = "shared"
	}
	if st, err := s.nativeMFAState(r.Context(), flow.Principal, ""); err == nil {
		if flow.Stage == "verify" {
			need.verify = s.nativeVerifyMethods(c, st)
		}
	}
	if flow.Stage != "verify" {
		need.enroll = s.nativeEnrollMethods(c)
	}
	return need.view()
}

// issueNativeSession turns a completed proof into the normal session
// cookie. The payload keeps the original first-factor marker inside the
// native wrapper, so every later read still checks that identity live.
func (s *Server) issueNativeSession(w http.ResponseWriter, c *config.Config, inner string, expiryUnix int64, epoch int64, method, csrf string, secure bool) {
	payload := fmt.Sprintf("%d.%s.%s", expiryUnix, wrapNativeMarker(epoch, method, inner), csrf)
	value := s.signSession(payload, c)
	if inner == "admin" || inner == "viewer" {
		value = s.signSharedSession(payload, c, inner)
	}
	expiry := time.Unix(expiryUnix, 0)
	maxAge := int(time.Until(expiry).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: value, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, Expires: expiry, MaxAge: maxAge}) // #nosec G124 -- HttpOnly and SameSite=Strict; Secure follows the first factor's cookie policy
}

// nativeBearerAllowed refuses the shared-token Bearer path for a protected
// shared principal: a token alone is one factor.
func (s *Server) nativeBearerAllowed(r *http.Request, c *config.Config, role string) bool {
	principal, subject := nativePrincipal("", role)
	required := c.LocalMFAPolicy().Requires(principal, subject)
	if s.store == nil {
		return !required
	}
	st, err := s.nativeMFAState(r.Context(), principal, subject)
	if err != nil {
		if u := usageFor(r); u != nil {
			u.mfaStateUnavailable = err
		}
		return false
	}
	return !st.Enrolled && !st.Latched && !required
}

// nativeRequirementSubjects is the set of subjects the effective policy
// requires, recorded in SQL so a later relaxation cannot revive sessions.
func nativeRequirementSubjects(p config.LocalMFAPolicy) map[string]bool {
	out := map[string]bool{config.LocalMFAPrincipalSharedAdmin: p.ProtectBootstrap, config.LocalMFAPrincipalSharedViewer: p.ProtectSharedViewer}
	for _, r := range p.RequiredRoles {
		out[r] = true
	}
	return out
}
