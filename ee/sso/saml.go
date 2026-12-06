package sso

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/sessionkey"
	"github.com/m7gtw/gateway/internal/store"
	saml2 "github.com/russellhaering/gosaml2"
	dsig "github.com/russellhaering/goxmldsig"
)

const samlFlowCookie = "__Host-m7gtw_saml_flow"
const samlPersistentNameID = "urn:oasis:names:tc:SAML:2.0:nameid-format:persistent"

// samlFlow is the started login, sealed with AES-GCM in the browser cookie.
type samlFlow struct {
	MFAEpoch            *int64 `json:"mfa_epoch,omitempty"`
	RelayHash           string `json:"relay"`
	RequestID           string `json:"request_id"`
	Fingerprint         string `json:"fingerprint"`
	Generation          int64  `json:"generation"`
	Created             int64  `json:"created"`
	Expires             int64  `json:"expires"`
	InitiatingRequestID string `json:"initiating_request_id"`
}

func samlAEAD(c *config.Config) (cipher.AEAD, error) {
	return sessionkey.AEAD(c.SessionSigningKey(), "gateway-saml-flow:")
}
func sealSAMLFlow(c *config.Config, flow samlFlow) (string, error) {
	a, e := samlAEAD(c)
	if e != nil {
		return "", e
	}
	nonce := make([]byte, a.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return "", e
	}
	body, _ := json.Marshal(flow)
	return base64.RawURLEncoding.EncodeToString(a.Seal(nonce, nonce, body, []byte(c.Admin.SAML.ACSURL))), nil
}
func openSAMLFlow(c *config.Config, value string) (samlFlow, error) {
	var flow samlFlow
	if len(value) > 2048 {
		return flow, errSAMLAssertion
	}
	raw, e := base64.RawURLEncoding.DecodeString(value)
	if e != nil {
		return flow, e
	}
	body, e := sessionkey.OpenAEAD(c, "gateway-saml-flow:", raw, []byte(c.Admin.SAML.ACSURL), time.Now())
	if e != nil {
		return flow, e
	}
	if e = json.Unmarshal(body, &flow); e != nil || !samlID.MatchString(flow.RequestID) {
		return flow, errSAMLAssertion
	}
	return flow, nil
}

func samlRandom() (string, error) {
	raw := make([]byte, 32)
	if _, e := rand.Read(raw); e != nil {
		return "", e
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
func samlHash(domain, value string) []byte {
	sum := sha256.Sum256([]byte(domain + "\x00" + value))
	return sum[:]
}
func (m *module) samlAcquire(limit int) bool {
	m.st().samlAdmissionMu.Lock()
	defer m.st().samlAdmissionMu.Unlock()
	if m.st().samlCallbacksInFlight >= limit {
		return false
	}
	m.st().samlCallbacksInFlight++
	return true
}
func (m *module) samlRelease() {
	m.st().samlAdmissionMu.Lock()
	m.st().samlCallbacksInFlight--
	m.st().samlAdmissionMu.Unlock()
}
func samlOperationBudget(c *config.Config) time.Duration {
	limits, ok := c.Server.AppliedHTTP()
	if ok {
		return limits.ReadTimeout
	}
	if d, e := time.ParseDuration(c.Server.ReadTimeout); e == nil && d > 0 {
		return d
	}
	return config.DefaultHTTPServerLimits().ReadTimeout
}
func (m *module) samlStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" {
		m.h.Problem(w, 400, "invalid_saml_request", "SAML start accepts no parameters")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), samlOperationBudget(m.h.Running()))
	defer cancel()
	c, gen, e := m.samlControl(ctx, true)
	if e != nil {
		m.h.Fail(w, r, 503, "saml_unavailable", "SAML login state unavailable", e)
		return
	}
	if !c.Features["saml_login"] {
		m.h.Problem(w, 404, "feature_disabled", "SAML login is disabled")
		return
	}
	if c.Admin.SAML == nil {
		m.h.Fail(w, r, 503, "saml_unconfigured", "SAML login is not configured", errors.New("enabled SAML has no IdP trust configuration"))
		return
	}
	mfa, ok := m.federatedMFAStart(w, r.WithContext(ctx), "saml")
	if !ok {
		return
	}
	p := c.Admin.SAML.Effective()
	ttl, _ := time.ParseDuration(p.RequestTTL)
	relay, e := samlRandom()
	if e != nil {
		m.h.Fail(w, r, 503, "saml_unavailable", "SAML request could not be created", e)
		return
	}
	now := time.Now().UTC()
	sp := saml2.SAMLServiceProvider{IdentityProviderSSOURL: p.IDPSSOURL, IdentityProviderSSOBinding: saml2.BindingHttpRedirect, AssertionConsumerServiceURL: p.ACSURL, ServiceProviderIssuer: p.EntityID, NameIdFormat: samlPersistentNameID, Clock: dsig.NewFakeClockAt(now)}
	if mfa.Policy != nil && mfa.Policy.SAML != nil {
		p := mfa.Policy.SAML
		sp.RequestedAuthnContext = &saml2.RequestedAuthnContext{Comparison: "exact", Contexts: append([]string{}, p.AllowedAuthnContexts...)}
		sp.ForceAuthn = p.MaxAuthAgeSeconds != nil
	}
	document, e := sp.BuildAuthRequestDocumentNoSig()
	if e != nil {
		m.h.Fail(w, r, 503, "saml_unavailable", "SAML request could not be created", errSAMLAssertion)
		return
	}
	requestID := document.Root().SelectAttrValue("ID", "")
	if !samlID.MatchString(requestID) {
		m.h.Fail(w, r, 503, "saml_unavailable", "SAML request could not be created", errSAMLAssertion)
		return
	}
	target, e := sp.BuildAuthURLRedirect(relay, document)
	if e != nil {
		m.h.Fail(w, r, 503, "saml_unavailable", "SAML request could not be created", errSAMLAssertion)
		return
	}
	// The pending login lives only in this sealed cookie: an anonymous start
	// writes no shared state, so starts cannot exhaust login for other users.
	sealed, e := sealSAMLFlow(c, samlFlow{MFAEpoch: mfaEpochPointer(mfa), RelayHash: hex.EncodeToString(samlHash("relay", relay)), RequestID: requestID, Fingerprint: p.Fingerprint(), Generation: gen, Created: now.UnixNano(), Expires: now.Add(ttl).Unix(), InitiatingRequestID: m.h.RequestID(r)})
	if e != nil {
		m.h.Fail(w, r, 503, "saml_unavailable", "SAML request could not be created", e)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: samlFlowCookie, Value: sealed, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, MaxAge: int(ttl.Seconds()), Expires: now.Add(ttl)}) // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP returns by a cross-site POST
	m.h.Log().InfoContext(r.Context(), "saml_login_started", "saml_request_id", requestID)
	http.Redirect(w, r, target, http.StatusFound)
}
func (m *module) samlMetadata(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" {
		m.h.Problem(w, 400, "invalid_saml_request", "Metadata accepts no query")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), samlOperationBudget(m.h.Running()))
	defer cancel()
	c, _, e := m.samlControl(ctx, true)
	if e != nil {
		m.h.Fail(w, r, 503, "saml_unavailable", "SAML state unavailable", e)
		return
	}
	if !c.Features["saml_login"] && !c.Features["saml_management"] {
		m.h.Problem(w, 404, "feature_disabled", "SAML is disabled")
		return
	}
	if c.Admin.SAML == nil {
		m.h.Fail(w, r, 503, "saml_unconfigured", "SAML login is not configured", errors.New("enabled SAML has no IdP trust configuration"))
		return
	}
	p := c.Admin.SAML.Effective()
	type endpoint struct {
		Binding  string `xml:"Binding,attr"`
		Location string `xml:"Location,attr"`
		Index    string `xml:"index,attr,omitempty"`
		Default  string `xml:"isDefault,attr,omitempty"`
	}
	type x509Data struct {
		Certificate string `xml:"http://www.w3.org/2000/09/xmldsig# X509Certificate"`
	}
	type keyInfo struct {
		Data x509Data `xml:"http://www.w3.org/2000/09/xmldsig# X509Data"`
	}
	type method struct {
		Algorithm string `xml:"Algorithm,attr"`
	}
	type keyDescriptor struct {
		Use     string   `xml:"use,attr"`
		Info    keyInfo  `xml:"http://www.w3.org/2000/09/xmldsig# KeyInfo"`
		Methods []method `xml:"EncryptionMethod"`
	}
	type descriptor struct {
		AuthnSigned string          `xml:"AuthnRequestsSigned,attr"`
		WantSigned  string          `xml:"WantAssertionsSigned,attr"`
		Protocols   string          `xml:"protocolSupportEnumeration,attr"`
		Keys        []keyDescriptor `xml:"KeyDescriptor"`
		Logout      []endpoint      `xml:"SingleLogoutService"`
		NameID      string          `xml:"NameIDFormat"`
		Consumer    endpoint        `xml:"AssertionConsumerService"`
	}
	sp := descriptor{AuthnSigned: "false", WantSigned: "true", Protocols: samlProtocolNS, NameID: samlPersistentNameID, Consumer: endpoint{saml2.BindingHttpPost, p.ACSURL, "0", "true"}}
	// The SP certificates are published only for the features that use them:
	// every pair for encryption (the IdP may still use the previous
	// one), the current pair for signing LogoutRequest.
	if c.Features["saml_encrypted_assertions"] || samlLogoutEnabled(c) {
		pairs, e := c.SAMLSPKeyPairs(time.Now())
		if e != nil {
			m.h.Fail(w, r, 503, "saml_unavailable", "SAML service provider keys unavailable", e)
			return
		}
		info := func(pair config.SAMLKeyPair) keyInfo {
			return keyInfo{Data: x509Data{Certificate: base64.StdEncoding.EncodeToString(pair.Certificate.Raw)}}
		}
		if samlLogoutEnabled(c) {
			sp.Keys = append(sp.Keys, keyDescriptor{Use: "signing", Info: info(pairs[0])})
			sp.Logout = []endpoint{{Binding: saml2.BindingHttpRedirect, Location: p.SLOURL}, {Binding: saml2.BindingHttpPost, Location: p.SLOURL}}
		}
		if c.Features["saml_encrypted_assertions"] {
			for _, pair := range pairs {
				sp.Keys = append(sp.Keys, keyDescriptor{Use: "encryption", Info: info(pair), Methods: []method{{samlDataAES256GCM}, {samlDataAES128GCM}, {samlDataAES256CBC}, {samlDataAES128CBC}, {samlKeyRSAOAEP11}, {samlKeyRSAOAEP}}})
			}
		}
	}
	metadata := struct {
		XMLName xml.Name   `xml:"urn:oasis:names:tc:SAML:2.0:metadata EntityDescriptor"`
		ID      string     `xml:"entityID,attr"`
		SP      descriptor `xml:"SPSSODescriptor"`
	}{ID: p.EntityID, SP: sp}
	raw, e := xml.Marshal(metadata)
	if e != nil {
		m.h.Fail(w, r, 500, "saml_unavailable", "SAML metadata unavailable", errSAMLAssertion)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml; charset=utf-8")
	w.Write(append([]byte(xml.Header), raw...))
}
func (m *module) samlCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// A claim cookie lives for one federated sign-in, whatever its outcome.
	if _, e := r.Cookie(eehooks.InvitationClaimCookie); e == nil {
		m.h.ClearInvitationClaim(w)
	}
	// Gate on the committed state (samlControl below), not this replica's
	// possibly stale snapshot: a login started elsewhere must still complete.
	local := m.h.Running()
	budget := samlOperationBudget(local)
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()
	r = r.WithContext(ctx)
	failed := func(status int, reason, authnID string) {
		m.h.Log().WarnContext(ctx, "saml_login_failed", "reason", reason, "saml_request_id", authnID)
		// gateway:problem-client callback callers supply only rejected authentication status 400 401 or 403
		m.h.Problem(w, status, "saml_login_failed", "SAML login was not accepted")
	}
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" {
		failed(400, "invalid_form", "")
		return
	}
	// Only a request carrying a flow cookie sealed by this gateway may skip the
	// refresh backoff; anonymous posts without one cannot drive snapshot loads.
	backoff := true
	if cookie, e := r.Cookie(samlFlowCookie); e == nil && local.Admin.SAML != nil {
		if _, e = openSAMLFlow(local, cookie.Value); e == nil {
			backoff = false
		}
	}
	c, generation, e := m.samlControl(ctx, backoff)
	if e != nil {
		m.h.Fail(w, r, 503, "saml_unavailable", "SAML login state unavailable", e)
		return
	}
	if !c.Features["saml_login"] {
		m.h.Problem(w, 404, "feature_disabled", "SAML login is disabled")
		return
	}
	if c.Admin.SAML == nil {
		m.h.Fail(w, r, 503, "saml_unconfigured", "SAML login is not configured", errors.New("enabled SAML has no IdP trust configuration"))
		return
	}
	p := c.Admin.SAML.Effective()
	controller := http.NewResponseController(w)
	if e = controller.SetReadDeadline(time.Now().Add(budget)); e != nil {
		r.Close = true
		m.h.Fail(w, r, 503, "saml_transport_unavailable", "SAML transport cannot enforce body deadline", errors.New("body deadline unavailable"))
		return
	}
	defer controller.SetReadDeadline(time.Time{})
	r.Body = http.MaxBytesReader(w, r.Body, 4*p.MaxResponseBytes+4096)
	raw, e := io.ReadAll(r.Body)
	if e != nil {
		r.Close = true
		failed(400, "body_bounds", "")
		return
	}
	form, e := url.ParseQuery(string(raw))
	if e != nil || len(form) != 2 || len(form["SAMLResponse"]) != 1 || len(form["RelayState"]) != 1 {
		failed(400, "invalid_form", "")
		return
	}
	cookie, e := r.Cookie(samlFlowCookie)
	if e != nil {
		failed(401, "flow_required", "")
		return
	}
	flow, e := openSAMLFlow(c, cookie.Value)
	now := time.Now().UTC()
	relay := form.Get("RelayState")
	if e != nil || now.Unix() >= flow.Expires || subtle.ConstantTimeCompare([]byte(flow.RelayHash), []byte(hex.EncodeToString(samlHash("relay", relay)))) != 1 {
		failed(401, "invalid_flow", "")
		return
	}
	if flow.Generation != generation || subtle.ConstantTimeCompare([]byte(flow.Fingerprint), []byte(p.Fingerprint())) != 1 {
		failed(401, "trust_changed", flow.RequestID)
		return
	}
	// Only signature validation takes a slot: body reads are bounded by the
	// deadline and size cap, so slow senders cannot hold the shared slots.
	if !m.samlAcquire(p.MaxConcurrentCallbacks) {
		// gateway:problem-policy bounded SAML admission intentionally refuses excess callbacks
		m.h.Problem(w, 503, "saml_busy", "SAML callback capacity exhausted")
		return
	}
	// Own the slot from acquisition, including authority/flow refusals. Release
	// immediately after signature verification; the deferred guard is idempotent.
	released := false
	releaseSlot := func() {
		if !released {
			released = true
			m.samlRelease()
		}
	}
	defer releaseSlot()
	mfa, guarded, mfaErr := m.federatedMFAControl(ctx, "saml")
	if mfaErr != nil || !federatedMFAFlowMatches(flow.MFAEpoch, mfa) {
		failed(401, "mfa_authority", flow.RequestID)
		return
	}
	ctx = guarded
	var mfaPolicy *config.SAMLMFAProof
	if mfa.Policy != nil {
		mfaPolicy = mfa.Policy.SAML
	}
	decryption := samlDecryption{}
	if c.Features["saml_encrypted_assertions"] {
		// The key pairs are read when used, so a rotated secret file takes
		// effect without a restart; an unreadable key refuses encrypted
		// responses only.
		keys, keyErr := c.SAMLSPKeyPairs(now)
		if keyErr != nil {
			m.h.Log().WarnContext(ctx, "saml_sp_keys_unavailable", "saml_request_id", flow.RequestID)
		}
		decryption = samlDecryption{Enabled: keyErr == nil, Required: p.RequireEncryptedAssertions, Keys: keys}
	}
	identity, e := func() (samlIdentity, error) {
		defer releaseSlot()
		return validateSAMLResponseWith(p, form.Get("SAMLResponse"), flow.RequestID, now, decryption, mfaPolicy)
	}()
	if e != nil {
		failed(401, "invalid_assertion", flow.RequestID)
		return
	}
	ctx = store.WithFederatedMFAProof(ctx, mfa, true)
	// consume spends the request, response and assertion IDs once. A JIT
	// first login spends them before creating anything, so a replayed
	// assertion can never create a user.
	consumed := false
	consume := func() bool {
		maxAge, _ := time.ParseDuration(p.AssertionMaxAge)
		skew, _ := time.ParseDuration(p.ClockSkew)
		ttl, _ := time.ParseDuration(p.RequestTTL)
		// Rows outlive both the cookie and the assertion window, with a margin for
		// clock differences between replicas and the database.
		// The AuthnRequest ID makes the sealed flow one-shot; the Response and
		// Assertion IDs stop the same signed answer from completing another flow.
		ids := [][]byte{samlHash("request:"+p.EntityID, flow.RequestID), samlHash("response:"+p.IDPEntityID, identity.ResponseID), samlHash("assertion:"+p.IDPEntityID, identity.AssertionID)}
		if e := m.h.Store().ConsumeSAMLLogin(ctx, generation, ids, max(maxAge, ttl)+2*skew+time.Minute); e != nil {
			if errors.Is(e, store.ErrSAMLReplay) || errors.Is(e, store.ErrSAMLState) {
				failed(401, "replay_or_trust_changed", flow.RequestID)
			} else {
				m.h.Fail(w, r, 503, "saml_unavailable", "SAML login state unavailable", e)
			}
			return false
		}
		consumed = true
		return true
	}
	userID, pending := p.SubjectUsers[identity.NameID], false
	if userID == "" && c.Features["invitation_email"] {
		// A returning invited user resolves through its approved link; a
		// first sign-in may claim the SSO-only invitation this browser
		// opened. Both happen before JIT.
		id, e := m.h.FederatedLinkUser(ctx, c, "saml", p.IDPEntityID, identity.NameID)
		if e != nil {
			m.h.Fail(w, r, 503, "saml_unavailable", "Local identity unavailable", e)
			return
		}
		userID = id
		if _, err := r.Cookie(eehooks.InvitationClaimCookie); userID == "" && err == nil {
			if !consume() {
				return
			}
			j := config.JITProvisioning{}
			if c.Admin.JIT != nil {
				j = *c.Admin.JIT
			}
			email, asserted := samlInvitationEmail(identity.Attributes, j.Effective())
			id, handled, e := m.h.ClaimSSOInvitation(ctx, w, r, c, "saml", p.IDPEntityID, identity.NameID, email, asserted)
			if e != nil && !errors.Is(e, eehooks.ErrNotProvisioned) {
				m.h.Fail(w, r, 503, "saml_unavailable", "Local identity unavailable", e)
				return
			}
			// A refused claim fails the sign-in, as over OIDC: it never
			// falls through to JIT.
			if handled && id == "" {
				failed(403, "unmapped_identity", flow.RequestID)
				return
			}
			userID = id
		}
	}
	if userID == "" && c.Features["federated_jit"] && c.Admin.JIT != nil {
		if !consumed && !consume() {
			return
		}
		// The signed assertion's attributes may admit a first login.
		// The IdP must release only verified or administrator-managed e-mails,
		// or name an attribute that says so (saml_email_verified_attribute).
		j := c.Admin.JIT.Effective()
		email, groups := samlJITClaims(identity.Attributes, j.SAMLEmailAttribute, j.SAMLGroupsAttribute, j.SAMLEmailVerifiedAttribute)
		var jitErr error
		userID, pending, jitErr = m.federatedJITUser(ctx, c, "saml", p.IDPEntityID, identity.NameID, email, groups, m.h.RequestID(r))
		if jitErr != nil && !errors.Is(jitErr, eehooks.ErrNotProvisioned) {
			m.h.Fail(w, r, 503, "saml_unavailable", "Local identity unavailable", jitErr)
			return
		}
	}
	if userID == "" {
		failed(403, "unmapped_identity", flow.RequestID)
		return
	}
	if c.Features["idp_team_sync"] {
		// IdP groups to team membership before the team checks. The
		// assertion is spent first, so a replayed one can never restore an
		// old group set.
		if !consumed && !consume() {
			return
		}
		e := syncLoginTeams(m.h, ctx, c, userID, "saml", func(m config.IdPTeamSync) []string { return samlGroups(identity.Attributes, m.SAMLGroupsAttribute) }, m.h.RequestID(r))
		if e != nil {
			m.h.Fail(w, r, 503, "saml_unavailable", "Team membership could not be synchronized", e)
			return
		}
	}
	user, e := m.h.IdentityRepository().GetActiveConsoleUser(m.h.CustomRoleContext(ctx), userID)
	if e != nil {
		if errors.Is(e, store.ErrIdentityNotFound) && pending {
			m.h.Log().InfoContext(ctx, "saml_login_pending", "saml_request_id", flow.RequestID, "user_id", userID)
			m.h.Problem(w, 403, "jit_pending", "Your account waits for administrator approval")
		} else if errors.Is(e, store.ErrIdentityNotFound) {
			failed(403, "inactive_identity", flow.RequestID)
		} else {
			m.h.Fail(w, r, 503, "saml_unavailable", "Local identity unavailable", e)
		}
		return
	}
	created := time.Unix(0, flow.Created)
	if !m.h.CustomRoleUserAllowed(c, user) || user.SessionsNotBefore != nil && created.Before(*user.SessionsNotBefore) || !c.Features["console_users"] || !m.h.ConsoleRoleEnabled(c, user.Role) || m.h.ScopedConsoleRole(user.Role) && (!c.Features["team_scoped_console"] || len(user.TeamIDs) == 0 || user.Role == "team_admin" && !c.Features["team_admin_console"]) {
		failed(403, "inactive_identity", flow.RequestID)
		return
	}
	if !consumed && !consume() {
		return
	}
	expiry := now.Add(8 * time.Hour)
	if identity.SessionExpiresAt != nil && identity.SessionExpiresAt.Before(expiry) {
		expiry = *identity.SessionExpiresAt
	}
	csrf := corekit.RandomHex(24)
	marker := fmt.Sprintf("saml:%d:%s:%d:%s", generation, p.Fingerprint(), now.UnixNano(), userID)
	inner := marker
	marker, e = m.finishFederatedMFAMarker(ctx, mfa, marker)
	if e != nil {
		failed(401, "mfa_authority", flow.RequestID)
		return
	}
	// Set with the session, after the last refusal, so a failed sign-in
	// never replaces the logout data of a session that is still valid.
	m.samlSetLogoutInfo(w, c, identity, inner, expiry)
	http.SetCookie(w, &http.Cookie{Name: samlFlowCookie, Value: "", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, MaxAge: -1}) // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP returns by a cross-site POST
	if m.h.NativeSSOHandoff(w, r, c, eehooks.SSOLogin{Principal: userID, Subject: user.Role, Inner: marker, Expiry: expiry, Secure: true}) {
		return
	}
	payload := fmt.Sprintf("%d.%s.%s", expiry.Unix(), marker, csrf)
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: m.h.SignSession(payload, c), Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, Expires: expiry, MaxAge: int(expiry.Sub(now).Seconds())})
	http.SetCookie(w, &http.Cookie{Name: samlFlowCookie, Value: "", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, MaxAge: -1}) // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP returns by a cross-site POST
	m.h.Log().InfoContext(ctx, "saml_login_succeeded", "saml_request_id", flow.RequestID, "initiating_request_id", flow.InitiatingRequestID, "user_id", userID)
	http.Redirect(w, r, "/ui", http.StatusSeeOther)
}
func (m *module) samlSessionUserID(r *http.Request, marker string) (string, time.Time, bool) {
	parts := strings.Split(marker, ":")
	if len(parts) != 5 || parts[0] != "saml" {
		return "", time.Time{}, false
	}
	gen, e := strconv.ParseInt(parts[1], 10, 64)
	if e != nil || gen < 1 {
		return "", time.Time{}, false
	}
	issued, e := strconv.ParseInt(parts[3], 10, 64)
	if e != nil || issued < 0 {
		return "", time.Time{}, false
	}
	created := time.Unix(0, issued)
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 2*time.Second)
	defer cancel()
	// One row read per request; a full control refresh runs only when this
	// replica's snapshot is behind the committed control version.
	c, current, e := m.samlControl(ctx, false)
	if e != nil {
		// A database that did not answer is a 503, not a signed-out session.
		m.h.SessionLookupFailed(r, e)
		return "", time.Time{}, false
	}
	if gen != current || !c.Features["saml_login"] || c.Admin.SAML == nil || subtle.ConstantTimeCompare([]byte(parts[2]), []byte(c.Admin.SAML.Fingerprint())) != 1 {
		return "", time.Time{}, false
	}
	for _, user := range c.Admin.SAML.SubjectUsers {
		if user == parts[4] {
			return user, created, true
		}
	}
	ok, e := m.federatedJITSession(ctx, c, "saml", parts[4])
	if ok {
		return parts[4], created, true
	}
	m.h.SessionLookupFailed(r, e)
	return "", time.Time{}, false
}
