package sso

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

const oidcLogoutEventName = "http://schemas.openid.net/event/backchannel-logout"

var errOIDCLogoutToken = errors.New("invalid logout assertion")

func oidcHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
func oidcIssuerKey(o *config.OIDC) string { return oidcHash(o.IssuerURL + "\x00" + o.ClientID) }
func oidcHashOptional(value string) string {
	if value == "" {
		return ""
	}
	return oidcHash(value)
}
func oidcIdentifier(v any, max int) (string, bool) {
	s, ok := v.(string)
	if !ok || s == "" || len(s) > max || !utf8.ValidString(s) {
		return "", false
	}
	for _, r := range s {
		if r < 32 || r == 127 {
			return "", false
		}
	}
	return s, true
}
func oidcNumericDate(value any) (int64, bool) {
	n, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	v, e := strconv.ParseInt(string(n), 10, 64)
	return v, e == nil && v > 0
}

// Bounded strict decoding avoids duplicate-claim disagreements between JWT consumers.
func oidcStrictObject(raw []byte) (map[string]any, error) {
	if len(raw) > 16<<10 || !utf8.Valid(raw) {
		return nil, errOIDCLogoutToken
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	remaining := 512
	v, e := oidcStrictValue(d, 0, &remaining)
	if e != nil {
		return nil, e
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, errOIDCLogoutToken
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, errOIDCLogoutToken
	}
	return obj, nil
}
func oidcStrictValue(d *json.Decoder, depth int, remaining *int) (any, error) {
	*remaining--
	if depth > 8 || *remaining < 0 {
		return nil, errOIDCLogoutToken
	}
	value, e := d.Token()
	if e != nil {
		return nil, errOIDCLogoutToken
	}
	switch v := value.(type) {
	case json.Delim:
		switch v {
		case '{':
			obj := map[string]any{}
			for d.More() {
				key, e := d.Token()
				if e != nil {
					return nil, errOIDCLogoutToken
				}
				name, ok := key.(string)
				if !ok {
					return nil, errOIDCLogoutToken
				}
				if _, exists := obj[name]; exists {
					return nil, errOIDCLogoutToken
				}
				item, e := oidcStrictValue(d, depth+1, remaining)
				if e != nil {
					return nil, e
				}
				obj[name] = item
			}
			end, e := d.Token()
			if e != nil || end != json.Delim('}') {
				return nil, errOIDCLogoutToken
			}
			return obj, nil
		case '[':
			items := []any{}
			for d.More() {
				item, e := oidcStrictValue(d, depth+1, remaining)
				if e != nil {
					return nil, e
				}
				items = append(items, item)
			}
			end, e := d.Token()
			if e != nil || end != json.Delim(']') {
				return nil, errOIDCLogoutToken
			}
			return items, nil
		default:
			return nil, errOIDCLogoutToken
		}
	default:
		return value, nil
	}
}
func oidcLogoutPreflight(raw string) (map[string]any, error) {
	if len(raw) > 16<<10 {
		return nil, errOIDCLogoutToken
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, errOIDCLogoutToken
	}
	head, e := base64.RawURLEncoding.DecodeString(parts[0])
	if e != nil || len(head) > 2048 {
		return nil, errOIDCLogoutToken
	}
	header, e := oidcStrictObject(head)
	if e != nil {
		return nil, e
	}
	switch header["alg"] {
	case "RS256", "ES256", "PS256":
	default:
		return nil, errOIDCLogoutToken
	}
	if typ, present := header["typ"]; present {
		if typ != "JWT" && typ != "logout+jwt" && typ != "application/logout+jwt" {
			return nil, errOIDCLogoutToken
		}
	}
	for _, name := range []string{"jku", "x5u", "jwk"} {
		if _, present := header[name]; present {
			return nil, errOIDCLogoutToken
		}
	}
	payload, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return nil, errOIDCLogoutToken
	}
	return oidcStrictObject(payload)
}
func verifyOIDCLogout(ctx context.Context, runtime *oidcRuntime, o *config.OIDC, raw string) (store.OIDCLogoutEvent, error) {
	var event store.OIDCLogoutEvent
	claims, e := oidcLogoutPreflight(raw)
	if e != nil {
		return event, e
	}
	id, e := runtime.verifier.Verify(ctx, raw)
	if e != nil || id.Issuer != o.IssuerURL {
		return event, errOIDCLogoutToken
	}
	if _, present := claims["nonce"]; present {
		return event, errOIDCLogoutToken
	}
	events, ok := claims["events"].(map[string]any)
	if !ok {
		return event, errOIDCLogoutToken
	}
	if value, ok := events[oidcLogoutEventName].(map[string]any); !ok || value == nil {
		return event, errOIDCLogoutToken
	}
	sub, sid := "", ""
	if value, present := claims["sub"]; present {
		var valid bool
		sub, valid = oidcIdentifier(value, 255)
		if !valid {
			return event, errOIDCLogoutToken
		}
	}
	if value, present := claims["sid"]; present {
		var valid bool
		sid, valid = oidcIdentifier(value, 512)
		if !valid {
			return event, errOIDCLogoutToken
		}
	}
	if sub == "" && sid == "" {
		return event, errOIDCLogoutToken
	}
	jti, ok := oidcIdentifier(claims["jti"], 255)
	if !ok {
		return event, errOIDCLogoutToken
	}
	issued, ok := oidcNumericDate(claims["iat"])
	if !ok {
		return event, errOIDCLogoutToken
	}
	expiry, ok := oidcNumericDate(claims["exp"])
	if !ok {
		return event, errOIDCLogoutToken
	}
	now := time.Now().Unix()
	if issued < now-300 || issued > now+30 || expiry <= now || expiry <= issued || expiry-issued > 300 {
		return event, errOIDCLogoutToken
	}
	if value, present := claims["nbf"]; present {
		notBefore, ok := oidcNumericDate(value)
		if !ok || notBefore > now+30 {
			return event, errOIDCLogoutToken
		}
	}
	if value, present := claims["azp"]; present {
		if value != o.ClientID {
			return event, errOIDCLogoutToken
		}
	}
	event = store.OIDCLogoutEvent{IssuerKey: oidcIssuerKey(o), SubjectHash: oidcHashOptional(sub), SIDHash: oidcHashOptional(sid), JTIHash: oidcHash(jti), IssuedAt: time.Unix(issued, 0), ExpiresAt: time.Unix(expiry, 0)}
	return event, nil
}
func (m *module) oidcBackchannelLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	closeInput := func() {
		r.Close = true
		w.Header().Set("Connection", "close")
		// Bound net/http cleanup too: an unread request body must not be drained
		// indefinitely after a fast rejection has released its admission slot.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	}
	c := m.h.Config(r)
	if !c.Features["oidc_backchannel_logout"] || !c.Features["oidc_login"] || c.Admin.OIDC == nil || !c.Features["ui"] || !c.Features["console_users"] {
		closeInput()
		w.WriteHeader(404)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request"})
		return
	}
	select {
	case m.st().oidcLogoutLimit <- struct{}{}:
		defer func() { <-m.st().oidcLogoutLimit }()
	default:
		closeInput()
		// gateway:problem-policy bounded backchannel admission intentionally refuses excess callbacks
		w.WriteHeader(503)
		json.NewEncoder(w).Encode(map[string]string{"error": "temporarily_unavailable"})
		return
	}
	// timeout-policy:outbound the identity provider's callback: reading its body and verifying its token against the provider's keys
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	controller := http.NewResponseController(w)
	deadline, _ := ctx.Deadline()
	if e := controller.SetReadDeadline(deadline); e != nil {
		closeInput()
		m.h.Log().ErrorContext(r.Context(), "oidc_backchannel_logout_failed", "stage", "transport", "error", e)
		// gateway:problem-logged oidc_backchannel_logout_failed already records this stage and actual cause
		w.WriteHeader(503)
		json.NewEncoder(w).Encode(map[string]string{"error": "temporarily_unavailable"})
		return
	}
	bodyComplete := false
	defer func() {
		if bodyComplete {
			_ = controller.SetReadDeadline(time.Time{})
		}
	}()
	r = r.WithContext(ctx)
	invalid := func() { w.WriteHeader(400); json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request"}) }
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/x-www-form-urlencoded" {
		closeInput()
		invalid()
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if e = r.ParseForm(); e != nil {
		closeInput()
		invalid()
		return
	}
	bodyComplete = true
	if len(r.PostForm["logout_token"]) != 1 {
		invalid()
		return
	}
	raw := r.PostForm.Get("logout_token")
	_, e = oidcLogoutPreflight(raw)
	if e != nil {
		invalid()
		return
	}
	runtime, e := m.getOIDC(ctx, c)
	if e != nil {
		m.h.Log().ErrorContext(r.Context(), "oidc_backchannel_logout_failed", "stage", "discovery", "error", e)
		// gateway:problem-logged oidc_backchannel_logout_failed already records this stage and actual cause
		w.WriteHeader(503)
		json.NewEncoder(w).Encode(map[string]string{"error": "temporarily_unavailable"})
		return
	}
	event, e := verifyOIDCLogout(ctx, runtime, c.Admin.OIDC, raw)
	if e != nil {
		invalid()
		return
	}
	if m.h.IdentityRepository() == nil {
		m.h.Log().ErrorContext(r.Context(), "oidc_backchannel_logout_failed", "stage", "revocation", "error", errNoStorage)
		// gateway:problem-logged oidc_backchannel_logout_failed already records this stage and actual cause
		w.WriteHeader(503)
		json.NewEncoder(w).Encode(map[string]string{"error": "temporarily_unavailable"})
		return
	}
	dbctx, dbcancel := m.h.AdminStoreContext(ctx, 2*time.Second)
	e = m.h.IdentityRepository().ApplyOIDCLogout(dbctx, event)
	dbcancel()
	if e != nil {
		// A replayed or invalid token is the IdP's (or an attacker's)
		// problem: Warn. A revocation the database could not apply leaves
		// federated sessions alive: Error, with the cause.
		if errors.Is(e, store.ErrOIDCLogoutReplay) || errors.Is(e, store.ErrOIDCLogoutInvalid) {
			m.h.Log().WarnContext(r.Context(), "oidc_backchannel_logout_failed", "request_id", m.h.RequestID(r), "stage", "revocation", "error", e)
			invalid()
		} else {
			m.h.Log().ErrorContext(r.Context(), "oidc_backchannel_logout_failed", "request_id", m.h.RequestID(r), "stage", "revocation", "error", e)
			// gateway:problem-logged oidc_backchannel_logout_failed already records this stage and actual cause
			w.WriteHeader(503)
			json.NewEncoder(w).Encode(map[string]string{"error": "temporarily_unavailable"})
		}
		return
	}
	m.h.Log().InfoContext(r.Context(), "oidc_backchannel_logout", "request_id", m.h.RequestID(r))
	w.WriteHeader(200)
}
func (m *module) oidcLogoutSessionUserID(r *http.Request, marker string) (string, bool) {
	c := m.h.Config(r)
	if !c.Features["oidc_backchannel_logout"] || !c.Features["oidc_login"] || c.Admin.OIDC == nil || m.h.IdentityRepository() == nil {
		return "", false
	}
	parts := strings.Split(marker, ":")
	if len(parts) != 3 || parts[0] != "oidcs" || parts[1] != oidcConfigFingerprint(c) || len(parts[2]) != 48 {
		return "", false
	}
	if _, e := hex.DecodeString(parts[2]); e != nil {
		return "", false
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 2*time.Second)
	defer cancel()
	id, e := m.h.IdentityRepository().OIDCFederatedSessionUser(ctx, oidcHash(parts[2]), oidcIssuerKey(c.Admin.OIDC), parts[1])
	if e != nil {
		m.h.SessionLookupFailed(r, e)
		return "", false
	}
	ok, e := m.oidcFederatedUser(ctx, c, id)
	if ok {
		return id, true
	}
	m.h.SessionLookupFailed(r, e)
	return "", false
}

// recordVerifiedOIDCSession is called only after verifyOIDCSubject accepted the
// exact ID token and nonce. Reparse its signed payload strictly for the binding.
func (m *module) recordVerifiedOIDCSession(ctx context.Context, c *config.Config, raw, userID string, started, expiry time.Time) (string, error) {
	if m.h.IdentityRepository() == nil || c.Admin.OIDC == nil {
		return "", store.ErrOIDCLogoutInvalid
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || len(raw) > 16<<10 {
		return "", errOIDCLogoutToken
	}
	payload, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return "", errOIDCLogoutToken
	}
	claims, e := oidcStrictObject(payload)
	if e != nil {
		return "", e
	}
	sub, valid := oidcIdentifier(claims["sub"], 255)
	if !valid || claims["iss"] != c.Admin.OIDC.IssuerURL || m.oidcSubjectUser(ctx, c, sub) != userID {
		return "", errOIDCLogoutToken
	}
	issued, ok := oidcNumericDate(claims["iat"])
	now := time.Now().Unix()
	if !ok || issued < now-300 || issued > now+30 {
		return "", errOIDCLogoutToken
	}
	sid := ""
	if value, present := claims["sid"]; present {
		sid, valid = oidcIdentifier(value, 512)
		if !valid {
			return "", errOIDCLogoutToken
		}
	}
	sessionID := corekit.RandomHex(24)
	fingerprint := oidcConfigFingerprint(c)
	e = m.h.IdentityRepository().CreateOIDCFederatedSession(ctx, store.OIDCFederatedSession{SessionHash: oidcHash(sessionID), IssuerKey: oidcIssuerKey(c.Admin.OIDC), TrustFingerprint: fingerprint, UserID: userID, SubjectHash: oidcHash(sub), SIDHash: oidcHashOptional(sid), TokenIssuedAt: time.Unix(issued, 0), CallbackStartedAt: started, ExpiresAt: expiry})
	if e != nil {
		return "", e
	}
	return "oidcs:" + fingerprint + ":" + sessionID, nil
}
