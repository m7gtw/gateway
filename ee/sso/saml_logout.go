package sso

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/sessionkey"
	"github.com/m7gtw/gateway/internal/store"
)

// SP-initiated Single Logout (saml_single_logout). The console sign-out
// always clears the local session first; only then does the browser go to the
// IdP with a signed LogoutRequest, and the signed LogoutResponse that comes
// back only reports the IdP's outcome. IdP-initiated logout (a LogoutRequest
// sent to this gateway) is not adopted: it is refused.
const samlLogoutInfoCookie = "__Host-m7gtw_saml_slo"
const samlLogoutFlowCookie = "__Host-m7gtw_saml_logout"
const samlStatusSuccess = "urn:oasis:names:tc:SAML:2.0:status:Success"

// samlLogoutInfo is what a LogoutRequest needs about a SAML session, sealed
// in its own cookie at sign-in and bound to that session's marker. The signed
// session cookie stays unchanged.
type samlLogoutInfo struct {
	NameID       string `json:"name_id"`
	SessionIndex string `json:"session_index,omitempty"`
	MarkerHash   string `json:"marker"`
	Expires      int64  `json:"expires"`
}

// samlLogoutFlow is one started logout, sealed in the browser like a login.
type samlLogoutFlow struct {
	RequestID   string `json:"request_id"`
	RelayHash   string `json:"relay"`
	Fingerprint string `json:"fingerprint"`
	Generation  int64  `json:"generation"`
	Expires     int64  `json:"expires"`
}

func sealSAMLValue(c *config.Config, domain string, value any) (string, error) {
	a, e := sessionkey.AEAD(c.SessionSigningKey(), domain)
	if e != nil {
		return "", e
	}
	nonce := make([]byte, a.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return "", e
	}
	body, _ := json.Marshal(value)
	return base64.RawURLEncoding.EncodeToString(a.Seal(nonce, nonce, body, []byte(c.Admin.SAML.ACSURL))), nil
}

func openSAMLValue(c *config.Config, domain, sealed string, out any) error {
	if len(sealed) > 4096 || c.Admin.SAML == nil {
		return errSAMLAssertion
	}
	raw, e := base64.RawURLEncoding.DecodeString(sealed)
	if e != nil {
		return errSAMLAssertion
	}
	body, e := sessionkey.OpenAEAD(c, domain, raw, []byte(c.Admin.SAML.ACSURL), time.Now())
	if e != nil || json.Unmarshal(body, out) != nil {
		return errSAMLAssertion
	}
	return nil
}

func samlLogoutEnabled(c *config.Config) bool {
	return c.Features["saml_single_logout"] && c.Features["saml_login"] && c.Admin.SAML != nil && c.Admin.SAML.SingleLogoutConfigured()
}

// samlSetLogoutInfo seals the session's NameID and SessionIndex next to the
// session cookie when Single Logout is on.
func (m *module) samlSetLogoutInfo(w http.ResponseWriter, c *config.Config, identity samlIdentity, marker string, expiry time.Time) {
	if !samlLogoutEnabled(c) {
		return
	}
	sealed, e := sealSAMLValue(c, "gateway-saml-slo-info:", samlLogoutInfo{NameID: identity.NameID, SessionIndex: identity.SessionIndex, MarkerHash: hex.EncodeToString(samlHash("slo-marker", marker)), Expires: expiry.Unix()})
	if e != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: samlLogoutInfoCookie, Value: sealed, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: expiry, MaxAge: int(time.Until(expiry).Seconds())})
}

func clearSAMLCookie(w http.ResponseWriter, name string, mode http.SameSite) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", Secure: true, HttpOnly: true, SameSite: mode, MaxAge: -1}) // #nosec G124 -- clears a cookie with the SameSite mode it was set with (None for the IdP's cross-site POST)
}

// samlLogoutURL returns the IdP redirect for the session being signed out,
// or "" when this is not a current SAML session with Single Logout on. The
// caller has already cleared the local session cookie.
func (m *module) samlLogoutURL(w http.ResponseWriter, r *http.Request) string {
	infoCookie, infoErr := r.Cookie(samlLogoutInfoCookie)
	if infoErr == nil {
		clearSAMLCookie(w, samlLogoutInfoCookie, http.SameSiteStrictMode)
	}
	c := m.h.Config(r)
	if !samlLogoutEnabled(c) || infoErr != nil {
		return ""
	}
	cookie, e := r.Cookie(adminCookie)
	if e != nil {
		return ""
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 4 {
		return ""
	}
	if _, _, ok := m.h.Session(r); !ok {
		return ""
	}
	inner, ok := m.unwrapFederatedMFAMarker(r, parts[1])
	if !ok || !strings.HasPrefix(inner, "saml:") {
		return ""
	}
	if _, _, ok := m.samlSessionUserID(r, inner); !ok {
		return ""
	}
	var info samlLogoutInfo
	now := time.Now().UTC()
	if openSAMLValue(c, "gateway-saml-slo-info:", infoCookie.Value, &info) != nil || now.Unix() >= info.Expires || subtle.ConstantTimeCompare([]byte(info.MarkerHash), []byte(hex.EncodeToString(samlHash("slo-marker", inner)))) != 1 || info.NameID == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(r.Context(), samlOperationBudget(c))
	defer cancel()
	current, generation, e := m.samlControl(ctx, true)
	if e != nil || !samlLogoutEnabled(current) {
		return ""
	}
	p := current.Admin.SAML.Effective()
	keys, e := current.SAMLSPKeyPairs(now)
	if e != nil {
		m.h.Log().WarnContext(ctx, "saml_logout_unavailable", "reason", "sp_keys")
		return ""
	}
	relay, e := samlRandom()
	if e != nil {
		return ""
	}
	requestID := "_slo_" + corekit.RandomHex(20)
	target, e := samlLogoutRedirect(p, keys[0], requestID, relay, info, now)
	if e != nil {
		m.h.Log().WarnContext(ctx, "saml_logout_unavailable", "reason", "request")
		return ""
	}
	ttl, _ := time.ParseDuration(p.RequestTTL)
	sealed, e := sealSAMLValue(current, "gateway-saml-logout-flow:", samlLogoutFlow{RequestID: requestID, RelayHash: hex.EncodeToString(samlHash("logout-relay", relay)), Fingerprint: p.Fingerprint(), Generation: generation, Expires: now.Add(ttl).Unix()})
	if e != nil {
		return ""
	}
	http.SetCookie(w, &http.Cookie{Name: samlLogoutFlowCookie, Value: sealed, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, MaxAge: int(ttl.Seconds()), Expires: now.Add(ttl)}) // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP returns by a cross-site POST
	m.h.Log().InfoContext(ctx, "saml_logout_started", "saml_request_id", requestID)
	return target
}

// samlLogoutRedirect builds the HTTP-Redirect binding: the deflated request,
// RelayState and SigAlg, signed with RSA-SHA256 over their exact encoded
// octets (SAML bindings 3.4.4.1).
func samlLogoutRedirect(p config.SAMLSettings, key config.SAMLKeyPair, requestID, relay string, info samlLogoutInfo, now time.Time) (string, error) {
	esc := func(v string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(v))
		return b.String()
	}
	body := `<samlp:LogoutRequest xmlns:samlp="` + samlProtocolNS + `" xmlns:saml="` + samlAssertionNS + `" ID="` + requestID + `" Version="2.0" IssueInstant="` + now.Format(time.RFC3339) + `" Destination="` + esc(p.IDPSLOURL) + `"><saml:Issuer>` + esc(p.EntityID) + `</saml:Issuer><saml:NameID Format="` + samlPersistentNameID + `">` + esc(info.NameID) + `</saml:NameID>`
	if info.SessionIndex != "" {
		body += `<samlp:SessionIndex>` + esc(info.SessionIndex) + `</samlp:SessionIndex>`
	}
	body += `</samlp:LogoutRequest>`
	var deflated bytes.Buffer
	writer, e := flate.NewWriter(&deflated, flate.BestCompression)
	if e != nil {
		return "", e
	}
	if _, e = writer.Write([]byte(body)); e != nil {
		return "", e
	}
	if e = writer.Close(); e != nil {
		return "", e
	}
	signed := "SAMLRequest=" + url.QueryEscape(base64.StdEncoding.EncodeToString(deflated.Bytes())) + "&RelayState=" + url.QueryEscape(relay) + "&SigAlg=" + url.QueryEscape(samlRSA256)
	digest := sha256.Sum256([]byte(signed))
	signature, e := rsa.SignPKCS1v15(rand.Reader, key.Key, crypto.SHA256, digest[:])
	if e != nil {
		return "", e
	}
	return p.IDPSLOURL + "?" + signed + "&Signature=" + url.QueryEscape(base64.StdEncoding.EncodeToString(signature)), nil
}

// samlRedirectSignature is the detached query signature of the Redirect
// binding: the exact octets that were signed, the algorithm and the value.
type samlRedirectSignature struct {
	signed    string
	algorithm string
	value     []byte
}

// samlLogoutCallback receives the IdP's LogoutResponse on slo_url, over the
// HTTP-Redirect (GET, query signature) or HTTP-POST (enveloped signature)
// binding. The local session was already gone before the browser left.
func (m *module) samlLogoutCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	local := m.h.Running()
	if !local.Features["saml_single_logout"] {
		m.h.Problem(w, 404, "feature_disabled", "SAML Single Logout is disabled")
		return
	}
	budget := samlOperationBudget(local)
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()
	r = r.WithContext(ctx)
	failed := func(status int, reason, requestID string) {
		m.h.Log().WarnContext(ctx, "saml_logout_failed", "reason", reason, "saml_request_id", requestID)
		// gateway:problem-client logout callers supply only rejected status 400 or 401
		m.h.Problem(w, status, "saml_logout_failed", "SAML logout response was not accepted")
	}
	var encoded, relay string
	var detached *samlRedirectSignature
	switch r.Method {
	case http.MethodGet:
		values, ok := samlRawQuery(r.URL.RawQuery)
		if !ok {
			failed(400, "invalid_query", "")
			return
		}
		if _, idp := values["SAMLRequest"]; idp {
			failed(400, "idp_initiated_not_supported", "")
			return
		}
		raw := func(k string) string { return values[k] }
		if len(values) != 4 || raw("SAMLResponse") == "" || raw("SigAlg") == "" || raw("Signature") == "" || raw("RelayState") == "" {
			failed(400, "invalid_query", "")
			return
		}
		unescaped := map[string]string{}
		for k, v := range values {
			// Path unescaping keeps a raw "+" of base64 that an IdP did not
			// percent-encode; no value here may contain a space.
			u, e := url.PathUnescape(v)
			if e != nil {
				failed(400, "invalid_query", "")
				return
			}
			unescaped[k] = u
		}
		signature, e := base64.StdEncoding.DecodeString(unescaped["Signature"])
		if e != nil {
			failed(400, "invalid_query", "")
			return
		}
		detached = &samlRedirectSignature{signed: "SAMLResponse=" + raw("SAMLResponse") + "&RelayState=" + raw("RelayState") + "&SigAlg=" + raw("SigAlg"), algorithm: unescaped["SigAlg"], value: signature}
		encoded, relay = unescaped["SAMLResponse"], unescaped["RelayState"]
	case http.MethodPost:
		media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if e != nil || media != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" {
			failed(400, "invalid_form", "")
			return
		}
		limit := config.SAMLDefaults().MaxResponseBytes
		if local.Admin.SAML != nil {
			limit = local.Admin.SAML.Effective().MaxResponseBytes
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4*limit+4096)
		body, e := io.ReadAll(r.Body)
		if e != nil {
			r.Close = true
			failed(400, "body_bounds", "")
			return
		}
		form, e := url.ParseQuery(string(body))
		if e != nil || len(form["SAMLRequest"]) != 0 {
			failed(400, "idp_initiated_not_supported", "")
			return
		}
		if len(form) != 2 || len(form["SAMLResponse"]) != 1 || len(form["RelayState"]) != 1 {
			failed(400, "invalid_form", "")
			return
		}
		encoded, relay = form.Get("SAMLResponse"), form.Get("RelayState")
	default:
		m.h.Problem(w, 405, "method_not_allowed", "Use GET or POST")
		return
	}
	cookie, e := r.Cookie(samlLogoutFlowCookie)
	if e != nil {
		failed(401, "flow_required", "")
		return
	}
	c, generation, e := m.samlControl(ctx, true)
	if e != nil {
		m.h.Fail(w, r, 503, "saml_unavailable", "SAML logout state unavailable", e)
		return
	}
	if !samlLogoutEnabled(c) {
		m.h.Problem(w, 404, "feature_disabled", "SAML Single Logout is disabled")
		return
	}
	p := c.Admin.SAML.Effective()
	var flow samlLogoutFlow
	now := time.Now().UTC()
	if openSAMLValue(c, "gateway-saml-logout-flow:", cookie.Value, &flow) != nil || !samlID.MatchString(flow.RequestID) || now.Unix() >= flow.Expires || subtle.ConstantTimeCompare([]byte(flow.RelayHash), []byte(hex.EncodeToString(samlHash("logout-relay", relay)))) != 1 {
		failed(401, "invalid_flow", "")
		return
	}
	if flow.Generation != generation || subtle.ConstantTimeCompare([]byte(flow.Fingerprint), []byte(p.Fingerprint())) != 1 {
		failed(401, "trust_changed", flow.RequestID)
		return
	}
	if !m.samlAcquire(p.MaxConcurrentCallbacks) {
		// gateway:problem-policy bounded SAML admission intentionally refuses excess callbacks
		m.h.Problem(w, 503, "saml_busy", "SAML callback capacity exhausted")
		return
	}
	status, responseID, e := func() (string, string, error) {
		defer m.samlRelease()
		return validateSAMLLogoutResponse(p, encoded, flow.RequestID, now, detached)
	}()
	if e != nil {
		failed(401, "invalid_logout_response", flow.RequestID)
		return
	}
	maxAge, _ := time.ParseDuration(p.AssertionMaxAge)
	skew, _ := time.ParseDuration(p.ClockSkew)
	ttl, _ := time.ParseDuration(p.RequestTTL)
	ids := [][]byte{samlHash("logout-request:"+p.EntityID, flow.RequestID), samlHash("logout-response:"+p.IDPEntityID, responseID)}
	if e := m.h.Store().ConsumeSAMLLogin(ctx, generation, ids, max(maxAge, ttl)+2*skew+time.Minute); e != nil {
		if errors.Is(e, store.ErrSAMLReplay) || errors.Is(e, store.ErrSAMLState) {
			failed(401, "replay_or_trust_changed", flow.RequestID)
		} else {
			m.h.Fail(w, r, 503, "saml_unavailable", "SAML logout state unavailable", e)
		}
		return
	}
	clearSAMLCookie(w, samlLogoutFlowCookie, http.SameSiteNoneMode)
	outcome := "success"
	if status != samlStatusSuccess {
		// The IdP kept its own session; the local one ended before the
		// redirect, so the console is signed out either way.
		outcome = "idp_refused"
	}
	m.h.Log().InfoContext(ctx, "saml_logout_completed", "saml_request_id", flow.RequestID, "outcome", outcome)
	http.Redirect(w, r, "/ui", http.StatusSeeOther)
}

// samlRawQuery splits a query without decoding it, so the signed octets stay
// exactly as received. Repeated or empty keys are refused.
func samlRawQuery(raw string) (map[string]string, bool) {
	if raw == "" || len(raw) > 64<<10 {
		return nil, false
	}
	out := map[string]string{}
	for _, part := range strings.Split(raw, "&") {
		k, v, _ := strings.Cut(part, "=")
		if k == "" {
			return nil, false
		}
		if _, seen := out[k]; seen {
			return nil, false
		}
		out[k] = v
	}
	return out, true
}

// validateSAMLLogoutResponse checks a LogoutResponse against the pinned IdP
// certificates: signature (query or enveloped), version, issuer, destination,
// InResponseTo and issue time. It returns the top-level status code.
func validateSAMLLogoutResponse(p config.SAMLSettings, encoded, requestID string, now time.Time, detached *samlRedirectSignature) (string, string, error) {
	p = p.Effective()
	fail := func() (string, string, error) { return "", "", errSAMLAssertion }
	if len(encoded) > int(p.MaxResponseBytes)*2 || !samlID.MatchString(requestID) {
		return fail()
	}
	encoded = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, encoded)
	raw, e := base64.StdEncoding.DecodeString(encoded)
	if e != nil || base64.StdEncoding.EncodeToString(raw) != encoded {
		return fail()
	}
	if detached != nil {
		// The Redirect binding deflates the message.
		inflated, e := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(raw)), p.MaxResponseBytes+1))
		if e != nil || int64(len(inflated)) > p.MaxResponseBytes {
			return fail()
		}
		raw = inflated
	}
	profile := samlLogoutResponsePost
	if detached != nil {
		profile = samlLogoutResponseRedirect
	}
	doc, e := samlScan(raw, p, profile)
	if e != nil {
		return fail()
	}
	root := doc.Root()
	certs, e := samlCertificates(p, now)
	if e != nil {
		return fail()
	}
	skew, _ := time.ParseDuration(p.ClockSkew)
	maxAge, _ := time.ParseDuration(p.AssertionMaxAge)
	if detached != nil {
		if detached.algorithm != samlRSA256 {
			return fail()
		}
		digest := sha256.Sum256([]byte(detached.signed))
		verified := false
		for _, cert := range certs {
			if key, ok := cert.PublicKey.(*rsa.PublicKey); ok && rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], detached.value) == nil {
				verified = true
				break
			}
		}
		if !verified {
			return fail()
		}
	} else {
		if samlCheckSignature(root, certs) != nil {
			return fail()
		}
		if _, signed, e := samlSigningCertificate(root, certs, now.Add(-skew)); e != nil {
			return fail()
		} else {
			root = signed
		}
	}
	if root.SelectAttrValue("Version", "") != "2.0" || root.SelectAttrValue("InResponseTo", "") != requestID || root.SelectAttrValue("Destination", "") != p.SLOURL || !samlID.MatchString(root.SelectAttrValue("ID", "")) {
		return fail()
	}
	issuer, e := samlOne(root, samlAssertionNS, "Issuer")
	if e != nil || issuer.Text() != p.IDPEntityID {
		return fail()
	}
	issued, e := samlTime(root.SelectAttrValue("IssueInstant", ""))
	if e != nil || issued.After(now.Add(skew)) || issued.Before(now.Add(-maxAge-skew)) {
		return fail()
	}
	status, e := samlOne(root, samlProtocolNS, "Status")
	if e != nil {
		return fail()
	}
	code, e := samlOne(status, samlProtocolNS, "StatusCode")
	if e != nil || code.SelectAttrValue("Value", "") == "" {
		return fail()
	}
	return code.SelectAttrValue("Value", ""), root.SelectAttrValue("ID", ""), nil
}
