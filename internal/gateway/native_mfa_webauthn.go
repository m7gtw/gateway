package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Passkeys as a second factor for a known principal. The relying
// party and origins are boot trust; there is no discoverable or passwordless
// login route, and request Host/forwarded headers never select trust.

const maxWebAuthnBody = 64 << 10

type nativeWebAuthnUser struct {
	handle        []byte
	name, display string
	creds         []webauthn.Credential
}

func (u nativeWebAuthnUser) WebAuthnID() []byte                         { return u.handle }
func (u nativeWebAuthnUser) WebAuthnName() string                       { return u.name }
func (u nativeWebAuthnUser) WebAuthnDisplayName() string                { return u.display }
func (u nativeWebAuthnUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func nativeRelyingParty(c *config.Config) (*webauthn.WebAuthn, error) {
	trust := c.Admin.LocalMFAWebAuthnTrust()
	if !trust.Configured() || !c.LocalMFAMethodOn("local_webauthn") {
		return nil, errNativeMFAUnavailable
	}
	return webauthn.New(&webauthn.Config{RPID: trust.RPID, RPDisplayName: trust.Name(), RPOrigins: trust.Origins,
		AuthenticatorSelection: protocol.AuthenticatorSelection{ResidentKey: protocol.ResidentKeyRequirementDiscouraged, UserVerification: protocol.VerificationRequired},
		// timeout-policy:fixed WebAuthn ceremony validity windows handed to the library (the W3C recommended 5 minutes), not a bound on any step
		Timeouts: webauthn.TimeoutsConfig{Login: webauthn.TimeoutConfig{Enforce: true, Timeout: 5 * time.Minute, TimeoutUVD: 5 * time.Minute}, Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: 5 * time.Minute, TimeoutUVD: 5 * time.Minute}}})
}

type passkeyRecord struct {
	id   string
	cred webauthn.Credential
}

// nativeWebAuthnUser loads the principal's passkeys; each credential is
// decrypted with its own factor-bound associated data.
func (s *Server) nativeWebAuthnUser(r *http.Request, x *mfaCtx) (nativeWebAuthnUser, []passkeyRecord, error) {
	if !x.state.Exists || len(x.state.UserHandle) != 32 {
		if err := s.store.EnsureNativeMFAPrincipal(r.Context(), x.principal); err != nil {
			return nativeWebAuthnUser{}, nil, err
		}
		if err := x.reloadState(s, r.Context()); err != nil {
			return nativeWebAuthnUser{}, nil, err
		}
	}
	factors, err := s.store.NativeMFAFactors(r.Context(), x.principal, "webauthn", true)
	if err != nil {
		return nativeWebAuthnUser{}, nil, err
	}
	u := nativeWebAuthnUser{handle: x.state.UserHandle, name: x.account, display: x.account}
	records := []passkeyRecord{}
	for _, f := range factors {
		plain, err := openNativeFactor(x.c, x.principal, f.ID, "webauthn", f.Ciphertext)
		if err != nil {
			return u, nil, err
		}
		var cred webauthn.Credential
		err = json.Unmarshal(plain, &cred)
		clear(plain)
		if err != nil {
			return u, nil, errors.New("stored passkey is unreadable")
		}
		u.creds = append(u.creds, cred)
		records = append(records, passkeyRecord{id: f.ID, cred: cred})
	}
	return u, records, nil
}

func readWebAuthnBody(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, bool) {
	raw, ok := readAdminJSONObjectDepth(w, r, maxWebAuthnBody, 8)
	if !ok {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		problem(w, 400, "invalid_request", "A JSON object is required")
		return nil, false
	}
	return fields, true
}

func (s *Server) webAuthnUnavailable(w http.ResponseWriter) {
	problem(w, 403, "mfa_method_unavailable", "Passkeys are not enabled for this console")
}

// webAuthnFailure keeps parser and verification errors out of responses
// and logs: only a finite reason is recorded.
func (s *Server) webAuthnFailure(w http.ResponseWriter, r *http.Request, x *mfaCtx) {
	s.nativeMFALog(r, x, "native_mfa_failed", nativeMethodPasskey, "invalid_proof")
	problem(w, 401, "invalid_mfa_proof", "The MFA code or credential was not accepted")
}

func (s *Server) nativeWebAuthnRegisterOptions(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, true, true, "enroll")
	if !ok {
		return
	}
	if _, ok = readWebAuthnBody(w, r); !ok {
		return
	}
	rp, err := nativeRelyingParty(x.c)
	if err != nil {
		s.webAuthnUnavailable(w)
		return
	}
	if _, err = x.c.ProviderSecretRing(); err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Passkey enrollment requires the provider encryption key", err)
		return
	}
	if x.state.Passkeys >= x.c.LocalMFAPolicy().MaxPasskeys {
		problem(w, 409, "mfa_factor_limit", "The passkey limit for this identity is reached")
		return
	}
	if !s.mfaEnrollAllowed(w, r, x) {
		return
	}
	user, records, err := s.nativeWebAuthnUser(r, x)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	exclude := []protocol.CredentialDescriptor{}
	for _, rec := range records {
		exclude = append(exclude, rec.cred.Descriptor())
	}
	creation, session, err := rp.BeginRegistration(user, webauthn.WithExclusions(exclude), webauthn.WithConveyancePreference(protocol.PreferNoAttestation))
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot create passkey options", err)
		return
	}
	if !s.storeCeremony(w, r, x, session, "webauthn_register") {
		return
	}
	adminJSONResponse(w, creation)
}

func (s *Server) storeCeremony(w http.ResponseWriter, r *http.Request, x *mfaCtx, session *webauthn.SessionData, kind string) bool {
	raw, err := json.Marshal(session)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot store passkey ceremony", err)
		return false
	}
	if x.login {
		err = s.store.SetNativeMFAFlowCeremony(r.Context(), x.binding, x.principal, x.flow.Epoch, kind, raw)
	} else {
		err = s.ensureSessionFlow(r.Context(), x, raw, kind)
	}
	if err != nil {
		nativeMFAProblem(w, r, s, err)
		return false
	}
	return true
}

func (s *Server) takeCeremony(w http.ResponseWriter, r *http.Request, x *mfaCtx, kind string) (webauthn.SessionData, bool) {
	var session webauthn.SessionData
	epoch := x.state.Epoch
	if x.login {
		epoch = x.flow.Epoch
	}
	raw, err := s.store.TakeNativeMFACeremony(r.Context(), x.binding, x.principal, epoch, kind)
	if err != nil || json.Unmarshal(raw, &session) != nil {
		problem(w, 409, "mfa_ceremony_missing", "Start the passkey prompt again")
		return session, false
	}
	return session, true
}

func credentialBody(fields map[string]json.RawMessage) ([]byte, bool) {
	raw := fields["credential"]
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, false
	}
	return raw, true
}

func (s *Server) nativeWebAuthnRegisterFinish(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, true, true, "enroll")
	if !ok {
		return
	}
	fields, ok := readWebAuthnBody(w, r)
	if !ok {
		return
	}
	for k := range fields {
		if k != "credential" && k != "name" {
			problem(w, 400, "invalid_request", "Only credential and name are accepted")
			return
		}
	}
	name := "Passkey"
	if raw, present := fields["name"]; present {
		if json.Unmarshal(raw, &name) != nil || !validFactorName(name) {
			problem(w, 400, "invalid_request", "name requires 1..80 bytes without controls")
			return
		}
	}
	body, ok := credentialBody(fields)
	if !ok {
		problem(w, 400, "invalid_request", "credential is required")
		return
	}
	rp, err := nativeRelyingParty(x.c)
	if err != nil {
		s.webAuthnUnavailable(w)
		return
	}
	if !s.mfaAttempt(w, r, x) {
		return
	}
	session, ok := s.takeCeremony(w, r, x, "webauthn_register")
	if !ok {
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(body)
	if err != nil {
		s.webAuthnFailure(w, r, x)
		return
	}
	user, _, err := s.nativeWebAuthnUser(r, x)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	cred, err := rp.CreateCredential(user, session, parsed)
	if err != nil || !cred.Flags.UserPresent || !cred.Flags.UserVerified {
		s.webAuthnFailure(w, r, x)
		return
	}
	plain, err := json.Marshal(cred)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot store passkey", err)
		return
	}
	id := store.NewNativeMFAFactorID()
	sealed, err := sealNativeFactor(x.c, x.principal, id, "webauthn", plain)
	clear(plain)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Passkey enrollment requires the provider encryption key", err)
		return
	}
	codes, hashes, err := initialRecovery(x.c, !x.state.Enrolled)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot create recovery codes", err)
		return
	}
	idHash := sha256.Sum256(cred.ID)
	s.finishActivation(w, r, x, store.NativeMFAActivation{Principal: x.principal, Epoch: x.state.Epoch, WebAuthn: &store.NativeWebAuthnCredential{ID: id, Name: name, Ciphertext: sealed, CredentialIDHash: idHash[:], SignCount: int64(cred.Authenticator.SignCount)}, RecoveryHashes: hashes}, nativeMethodPasskey, codes)
}

func validFactorName(name string) bool {
	if name == "" || len(name) > 80 || strings.TrimSpace(name) != name {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (s *Server) nativeWebAuthnLoginOptions(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, true, true, "verify")
	if !ok {
		return
	}
	if _, ok = readWebAuthnBody(w, r); !ok {
		return
	}
	rp, err := nativeRelyingParty(x.c)
	if err != nil || x.state.Passkeys == 0 {
		s.webAuthnUnavailable(w)
		return
	}
	user, _, err := s.nativeWebAuthnUser(r, x)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	assertion, session, err := rp.BeginLogin(user)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot create passkey options", err)
		return
	}
	if !s.storeCeremony(w, r, x, session, "webauthn_login") {
		return
	}
	adminJSONResponse(w, assertion)
}

func (s *Server) nativeWebAuthnLoginFinish(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, true, true, "verify")
	if !ok {
		return
	}
	fields, ok := readWebAuthnBody(w, r)
	if !ok {
		return
	}
	body, ok := credentialBody(fields)
	if !ok || len(fields) != 1 {
		problem(w, 400, "invalid_request", "Only credential is accepted")
		return
	}
	rp, err := nativeRelyingParty(x.c)
	if err != nil {
		s.webAuthnUnavailable(w)
		return
	}
	if !s.mfaAttempt(w, r, x) {
		return
	}
	session, ok := s.takeCeremony(w, r, x, "webauthn_login")
	if !ok {
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		s.webAuthnFailure(w, r, x)
		return
	}
	user, records, err := s.nativeWebAuthnUser(r, x)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	cred, err := rp.ValidateLogin(user, session, parsed)
	if err != nil || cred.Authenticator.CloneWarning || !cred.Flags.UserVerified {
		s.webAuthnFailure(w, r, x)
		return
	}
	id := ""
	for _, rec := range records {
		if bytes.Equal(rec.cred.ID, cred.ID) {
			id = rec.id
		}
	}
	if id == "" {
		s.webAuthnFailure(w, r, x)
		return
	}
	updated, err := s.store.UpdateNativeWebAuthnUse(r.Context(), x.principal, id, int64(cred.Authenticator.SignCount))
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	if !updated {
		s.nativeMFALog(r, x, "native_mfa_failed", nativeMethodPasskey, "counter_regression")
		problem(w, 401, "invalid_mfa_proof", "The MFA code or credential was not accepted")
		return
	}
	s.mfaProven(w, r, x, nativeMethodPasskey, nil)
}
