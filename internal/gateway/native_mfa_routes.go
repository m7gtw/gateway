package gateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) nativeMFARoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/mfa", s.nativeMFAStatus)
	mux.HandleFunc("POST /api/admin/mfa/challenge", s.nativeMFAChallenge)
	mux.HandleFunc("POST /api/admin/mfa/cancel", s.nativeMFACancel)
	mux.HandleFunc("POST /api/admin/mfa/verify", s.nativeMFAVerify)
	mux.HandleFunc("POST /api/admin/mfa/enrollment-ticket", s.nativeMFATicket)
	mux.HandleFunc("POST /api/admin/mfa/totp/begin", s.nativeTOTPBegin)
	mux.HandleFunc("POST /api/admin/mfa/totp/confirm", s.nativeTOTPConfirm)
	mux.HandleFunc("DELETE /api/admin/mfa/totp", s.nativeTOTPRemove)
	mux.HandleFunc("POST /api/admin/mfa/webauthn/register/options", s.nativeWebAuthnRegisterOptions)
	mux.HandleFunc("POST /api/admin/mfa/webauthn/register/finish", s.nativeWebAuthnRegisterFinish)
	mux.HandleFunc("POST /api/admin/mfa/webauthn/authenticate/options", s.nativeWebAuthnLoginOptions)
	mux.HandleFunc("POST /api/admin/mfa/webauthn/authenticate/finish", s.nativeWebAuthnLoginFinish)
	mux.HandleFunc("DELETE /api/admin/mfa/passkeys/{id}", s.nativePasskeyRemove)
	mux.HandleFunc("POST /api/admin/mfa/recovery-codes", s.nativeRecoveryRegenerate)
	mux.HandleFunc("GET /api/admin/users/{id}/mfa", s.nativeMFAUserStatus)
	mux.HandleFunc("POST /api/admin/users/{id}/mfa/reset", s.nativeMFAUserReset)
	mux.HandleFunc("GET /api/admin/security/local-mfa", s.localMFAPolicyGet)
	mux.HandleFunc("PUT /api/admin/security/local-mfa", s.localMFAPolicyPut)
	mux.HandleFunc("DELETE /api/admin/security/local-mfa", s.localMFAPolicyDelete)
}

// mfaCtx is either a restricted pending sign-in (login) or an existing
// authenticated session managing its own factors. Neither grants roles.
type mfaCtx struct {
	login     bool
	flow      store.NativeMFAFlow
	binding   []byte
	principal string
	subject   string
	session   adminSession
	state     store.NativeMFAState
	c         *config.Config
	account   string
}

// mfaContext resolves the caller. With the challenge header it is the
// pending flow of this browser in one of the given stages; otherwise it is
// the current authenticated browser session (never a Bearer call).
func (s *Server) mfaContext(w http.ResponseWriter, r *http.Request, allowLogin, allowSession bool, stages ...string) (*mfaCtx, bool) {
	if !s.adminEnabled(w, r) {
		return nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	c := s.current(r)
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Console MFA storage unavailable", errNoStorage)
		return nil, false
	}
	x := &mfaCtx{c: c}
	if r.Header.Get(mfaChallengeHeader) != "" {
		if !allowLogin {
			problem(w, 403, "mfa_flow_forbidden", "This action requires an authenticated console session")
			return nil, false
		}
		if !s.sameOrigin(r) {
			problem(w, 403, "forbidden", "Origin check failed")
			return nil, false
		}
		flow, _, ok := s.pendingLogin(r, true)
		if !ok {
			problem(w, 401, "mfa_flow_invalid", "The MFA sign-in expired or is invalid; sign in again")
			return nil, false
		}
		allowed := len(stages) == 0
		for _, st := range stages {
			allowed = allowed || flow.Stage == st
		}
		if !allowed {
			problem(w, 409, "mfa_stage", "This MFA step is not available at the current stage")
			return nil, false
		}
		x.login, x.flow, x.binding, x.principal = true, flow, flow.BindingHash, flow.Principal
	} else {
		if !allowSession {
			problem(w, 401, "mfa_flow_invalid", "The MFA sign-in expired or is invalid; sign in again")
			return nil, false
		}
		write := r.Method != http.MethodGet
		if !s.requireSession(w, r, write) {
			return nil, false
		}
		session, _ := s.readSession(r)
		if session.Bearer {
			problem(w, 403, "mfa_browser_required", "Console MFA is managed from a browser session")
			return nil, false
		}
		x.session = session
		x.principal, x.subject = nativePrincipal(session.UserID, sessionMFARole(session))
		x.binding = sessionFlowBinding(x.principal, session.CSRF)
	}
	if !c.Features["local_mfa"] && (x.login || r.Method != http.MethodGet) {
		problem(w, 403, "native_mfa_unavailable", "Native console MFA is disabled")
		return nil, false
	}
	st, err := s.nativeMFAState(r.Context(), x.principal, x.subject)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return nil, false
	}
	if x.login && (!st.Exists || st.Epoch != x.flow.Epoch) {
		_ = s.store.CancelNativeMFAFlow(r.Context(), x.binding)
		clearPendingCookie(w, x.flow.CookieSecure)
		problem(w, 401, "mfa_flow_invalid", "The MFA sign-in expired or is invalid; sign in again")
		return nil, false
	}
	x.state = st
	x.account = s.nativeAccountName(r.Context(), x.principal)
	return x, true
}

func (s *Server) nativeAccountName(ctx context.Context, principal string) string {
	switch principal {
	case config.LocalMFAPrincipalSharedAdmin:
		return "shared-admin"
	case config.LocalMFAPrincipalSharedViewer:
		return "shared-viewer"
	}
	if repo := s.identityRepository(); repo != nil {
		ctx, cancel := s.adminStoreContext(ctx, 2*time.Second)
		defer cancel()
		if u, err := repo.GetActiveConsoleUser(ctx, principal); err == nil && validMFAAccount(u.Name) {
			return u.Name
		}
	}
	return principal
}

func validMFAAccount(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == ':' {
			return false
		}
	}
	return true
}

func (x *mfaCtx) reloadState(s *Server, ctx context.Context) error {
	st, err := s.nativeMFAState(ctx, x.principal, x.subject)
	if err == nil {
		x.state = st
	}
	return err
}

// mfaAttempt reserves one verification attempt in the shared SQL window.
func (s *Server) mfaAttempt(w http.ResponseWriter, r *http.Request, x *mfaCtx) bool {
	if !x.state.Exists {
		if err := s.store.EnsureNativeMFAPrincipal(r.Context(), x.principal); err != nil {
			s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
			return false
		}
		if err := x.reloadState(s, r.Context()); err != nil {
			s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
			return false
		}
	}
	p := x.c.LocalMFAPolicy()
	d := p.Durations()
	ok, retry, err := s.store.ReserveNativeMFAAttempt(r.Context(), x.principal, p.MaxAttempts, d.AttemptWindow, d.Lockout)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return false
	}
	if !ok {
		s.nativeMFALog(r, x, "native_mfa_locked", "", "attempts")
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
		problem(w, 429, "mfa_locked", "Too many MFA attempts; retry later")
		return false
	}
	return true
}

func (s *Server) nativeMFALog(r *http.Request, x *mfaCtx, event, method, reason string) {
	if s.log == nil {
		return
	}
	purpose := "manage"
	if x.login {
		purpose = "login"
	}
	args := []any{"request_id", requestIDOf(r), "principal", x.principal, "purpose", purpose}
	if method != "" {
		args = append(args, "method", method)
	}
	if reason != "" {
		args = append(args, "reason", reason)
		s.log.WarnContext(r.Context(), event, args...)
		return
	}
	s.log.InfoContext(r.Context(), event, args...)
}

func (s *Server) mfaRejected(w http.ResponseWriter, r *http.Request, x *mfaCtx, method string) {
	s.nativeMFALog(r, x, "native_mfa_failed", method, "invalid_proof")
	problem(w, 401, "invalid_mfa_proof", "The MFA code or credential was not accepted")
}

// mfaProven finishes a successful proof: a login flow becomes the normal
// session; a session flow receives one fresh-action credit.
func (s *Server) mfaProven(w http.ResponseWriter, r *http.Request, x *mfaCtx, method string, extra map[string]any) {
	_ = s.store.ClearNativeMFAFailures(r.Context(), x.principal)
	if x.login {
		flow, epoch, err := s.store.FinishNativeMFALogin(r.Context(), x.binding)
		if err != nil {
			clearPendingCookie(w, x.flow.CookieSecure)
			problem(w, 401, "mfa_flow_invalid", "The MFA sign-in expired or is invalid; sign in again")
			return
		}
		csrf := corekit.RandomHex(24)
		s.issueNativeSession(w, x.c, flow.InnerMarker, flow.SessionExpiry, epoch, method, csrf, flow.CookieSecure)
		clearPendingCookie(w, flow.CookieSecure)
		s.nativeMFALog(r, x, "native_mfa_verified", method, "")
		out := map[string]any{"authenticated": true, "csrf_token": csrf, "mfa_method": method}
		for k, v := range extra {
			out[k] = v
		}
		adminJSONResponse(w, out)
		return
	}
	p := x.c.LocalMFAPolicy()
	if err := s.ensureSessionFlow(r.Context(), x, nil, ""); err != nil {
		nativeMFAProblem(w, r, s, err)
		return
	}
	if err := s.store.GrantNativeMFACredit(r.Context(), x.binding, x.principal, x.state.Epoch, p.Durations().FreshProof); err != nil {
		nativeMFAProblem(w, r, s, err)
		return
	}
	s.nativeMFALog(r, x, "native_mfa_verified", method, "")
	out := map[string]any{"verified": true, "purpose": "manage", "credit_expires_at": time.Now().Add(p.Durations().FreshProof).UTC().Truncate(time.Second)}
	for k, v := range extra {
		out[k] = v
	}
	adminJSONResponse(w, out)
}

func (s *Server) ensureSessionFlow(ctx context.Context, x *mfaCtx, ceremony []byte, kind string) error {
	if x.login {
		return nil
	}
	p := x.c.LocalMFAPolicy()
	ttl := p.Durations().Challenge
	return s.store.CreateNativeMFAFlow(ctx, store.NativeMFAFlow{BindingHash: x.binding, Kind: "session", Principal: x.principal, Epoch: x.state.Epoch, Stage: "session", CeremonyKind: kind, Ceremony: ceremony}, ttl, p.MaxPendingPerUser, p.MaxPendingTotal)
}

// mfaFreshProof requires and spends one fresh-action credit of a session.
func (s *Server) mfaFreshProof(w http.ResponseWriter, r *http.Request, x *mfaCtx) bool {
	ok, err := s.store.ConsumeNativeMFACredit(r.Context(), x.binding, x.principal, x.state.Epoch)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return false
	}
	if !ok {
		problem(w, 403, "fresh_proof_required", "Verify a current factor, then confirm this change")
		return false
	}
	return true
}

func (s *Server) reissueAfterChange(w http.ResponseWriter, r *http.Request, x *mfaCtx, epoch int64, method string) {
	secure := r.TLS != nil || !x.c.Admin.AllowInsecureHTTP
	s.issueNativeSession(w, x.c, x.session.NativeInner, x.session.SessionExpiry, epoch, method, x.session.CSRF, secure)
}

func (s *Server) nativeMFAStatus(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, false, true)
	if !ok {
		return
	}
	factors, err := s.store.NativeMFAFactors(r.Context(), x.principal, "", false)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	var totp any
	passkeys := []store.NativeMFAFactor{}
	for _, f := range factors {
		if f.Kind == "totp" {
			v := f
			totp = v
		} else {
			passkeys = append(passkeys, f)
		}
	}
	p := x.c.LocalMFAPolicy()
	adminJSONResponse(w, map[string]any{
		"enabled": x.c.Features["local_mfa"], "methods": map[string]bool{"totp": x.c.LocalMFAMethodOn("local_totp"), "webauthn": x.c.LocalMFAMethodOn("local_webauthn") && x.c.Admin.LocalMFAWebAuthnTrust().Configured(), "recovery": x.c.LocalMFAMethodOn("local_mfa_recovery")},
		"principal_kind": map[bool]string{true: "shared", false: "user"}[x.session.UserID == ""], "required": p.Requires(x.principal, x.subject), "enrolled": x.state.Enrolled,
		"session_method": x.session.MFAMethod, "totp": totp, "passkeys": passkeys, "recovery_remaining": x.state.RecoveryRemaining,
		"limits": map[string]int{"max_passkeys": p.MaxPasskeys, "recovery_code_count": p.RecoveryCodeCount}, "verify_methods": s.nativeVerifyMethods(x.c, x.state), "enroll_methods": s.nativeEnrollMethods(x.c),
	})
}

// nativeMFAChallenge opens the session flow used for a fresh-action proof.
// It never performs the sensitive action itself.
func (s *Server) nativeMFAChallenge(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, false, true)
	if !ok {
		return
	}
	var in struct {
		Purpose string `json:"purpose"`
	}
	raw, ok := readAdminJSONObject(w, r, 256)
	if !ok || !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	if in.Purpose != "manage" {
		problem(w, 400, "invalid_request", "purpose must be manage")
		return
	}
	if !x.state.Enrolled {
		problem(w, 409, "mfa_not_enrolled", "No confirmed factor exists to verify")
		return
	}
	if err := s.ensureSessionFlow(r.Context(), x, nil, ""); err != nil {
		nativeMFAProblem(w, r, s, err)
		return
	}
	adminJSONResponse(w, map[string]any{"purpose": "manage", "methods": s.nativeVerifyMethods(x.c, x.state), "expires_at": time.Now().Add(x.c.LocalMFAPolicy().Durations().Challenge).UTC().Truncate(time.Second)})
}

func (s *Server) nativeMFACancel(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, true, false)
	if !ok {
		return
	}
	if err := s.store.CancelNativeMFAFlow(r.Context(), x.binding); err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	clearPendingCookie(w, x.flow.CookieSecure)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) nativeMFAVerify(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, true, true, "verify")
	if !ok {
		return
	}
	var in struct {
		Method string `json:"method"`
		Code   string `json:"code"`
	}
	raw, ok := readAdminJSONObject(w, r, 512)
	if !ok || !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	switch in.Method {
	case nativeMethodTOTP:
		if !x.c.LocalMFAMethodOn("local_totp") || !x.state.TOTP {
			problem(w, 403, "mfa_method_unavailable", "Authenticator-app verification is not available")
			return
		}
		if !s.mfaAttempt(w, r, x) {
			return
		}
		factors, err := s.store.NativeMFAFactors(r.Context(), x.principal, "totp", true)
		if err != nil || len(factors) != 1 {
			s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
			return
		}
		f := factors[0]
		secret, err := openNativeFactor(x.c, x.principal, f.ID, "totp", f.Ciphertext)
		if err != nil {
			s.fail(w, r, 503, "mfa_unavailable", "Stored factor cannot be read with the current keyring", err)
			return
		}
		step, match := totpMatch(secret, f.Algorithm, f.Digits, f.Period, *x.c.LocalMFAPolicy().TOTP.SkewSteps, in.Code, nativeMFANow())
		clear(secret)
		if !match {
			s.mfaRejected(w, r, x, nativeMethodTOTP)
			return
		}
		consumed, err := s.store.ConsumeNativeTOTPStep(r.Context(), x.principal, f.ID, step)
		if err != nil {
			s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
			return
		}
		if !consumed {
			s.nativeMFALog(r, x, "native_mfa_failed", nativeMethodTOTP, "replayed_step")
			problem(w, 401, "invalid_mfa_proof", "The MFA code or credential was not accepted")
			return
		}
		s.mfaProven(w, r, x, nativeMethodTOTP, nil)
	case nativeMethodCode:
		if !x.c.LocalMFAMethodOn("local_mfa_recovery") {
			problem(w, 403, "mfa_method_unavailable", "Recovery codes are not available")
			return
		}
		if !s.mfaAttempt(w, r, x) {
			return
		}
		if !canonicalOneTime(recoveryCodePrefix, in.Code) {
			s.mfaRejected(w, r, x, nativeMethodCode)
			return
		}
		used, err := s.store.ConsumeNativeRecoveryCode(r.Context(), x.principal, oneTimeHash("recovery", in.Code), requestIDOf(r))
		if err != nil {
			s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
			return
		}
		if !used {
			s.mfaRejected(w, r, x, nativeMethodCode)
			return
		}
		s.mfaProven(w, r, x, nativeMethodCode, map[string]any{"recovery_remaining": max(x.state.RecoveryRemaining-1, 0)})
	default:
		problem(w, 400, "invalid_request", "method must be totp or recovery; passkeys use the WebAuthn routes")
	}
}

func (s *Server) nativeMFATicket(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, true, false, "ticket")
	if !ok {
		return
	}
	var in struct {
		Ticket string `json:"ticket"`
	}
	raw, ok := readAdminJSONObject(w, r, 256)
	if !ok || !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	if !s.mfaAttempt(w, r, x) {
		return
	}
	valid := false
	if canonicalOneTime(ticketPrefix, in.Ticket) {
		var err error
		if valid, err = s.store.AcceptNativeMFATicket(r.Context(), x.binding, x.principal, x.flow.Epoch, oneTimeHash("ticket", in.Ticket)); err != nil {
			s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
			return
		}
	}
	if !valid {
		s.nativeMFALog(r, x, "native_mfa_failed", "", "invalid_ticket")
		problem(w, 401, "invalid_enrollment_ticket", "The enrollment ticket was not accepted")
		return
	}
	_ = s.store.ClearNativeMFAFailures(r.Context(), x.principal)
	x.flow.Stage = "enroll"
	cookie, _ := r.Cookie(mfaPendingCookie)
	adminJSONResponse(w, s.pendingView(r, x.flow, pendingChallenge(x.c, cookie.Value)))
}

// mfaEnrollAllowed admits a new factor: the pending enroll stage, or an
// authenticated session (a fresh proof when a factor already exists).
func (s *Server) mfaEnrollAllowed(w http.ResponseWriter, r *http.Request, x *mfaCtx) bool {
	if x.login {
		// A sign-in may only create the first factor; once any factor
		// exists, a sibling pending flow can no longer add one.
		if x.state.Enrolled {
			problem(w, 409, "mfa_state_changed", "A factor is already enrolled; sign in again to verify it")
			return false
		}
		return true
	}
	if x.state.Enrolled {
		return s.mfaFreshProof(w, r, x)
	}
	return true
}

func nativeFactorLabel(kind, principal, id string) string {
	return "native-mfa:v1:" + kind + ":" + principal + ":" + id
}
func sealNativeFactor(c *config.Config, principal, id, kind string, plain []byte) ([]byte, error) {
	ring, err := c.ProviderSecretRing()
	if err != nil {
		return nil, err
	}
	return ring.Seal(nativeFactorLabel(kind, principal, id), plain)
}
func openNativeFactor(c *config.Config, principal, id, kind string, sealed []byte) ([]byte, error) {
	ring, err := c.ProviderSecretRing()
	if err != nil {
		return nil, err
	}
	return ring.Open(nativeFactorLabel(kind, principal, id), sealed)
}

func (s *Server) nativeTOTPBegin(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, true, true, "enroll")
	if !ok {
		return
	}
	if _, ok = readAdminJSONObject(w, r, 64); !ok {
		return
	}
	if !x.c.LocalMFAMethodOn("local_totp") {
		problem(w, 403, "mfa_method_unavailable", "Authenticator-app enrollment is disabled")
		return
	}
	if x.state.TOTP {
		problem(w, 409, "totp_exists", "An authenticator app is already enrolled; remove it first")
		return
	}
	if !s.mfaEnrollAllowed(w, r, x) {
		return
	}
	if err := s.store.EnsureNativeMFAPrincipal(r.Context(), x.principal); err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	p := x.c.LocalMFAPolicy()
	secret, err := newTOTPSecret()
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot create an authenticator secret", err)
		return
	}
	defer clear(secret)
	id := store.NewNativeMFAFactorID()
	sealed, err := sealNativeFactor(x.c, x.principal, id, "totp", secret)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Authenticator enrollment requires the provider encryption key", err)
		return
	}
	if err = s.store.BeginNativeTOTP(r.Context(), x.principal, id, "Authenticator app", sealed, p.TOTP.Algorithm, p.TOTP.Digits, p.TOTP.PeriodSeconds); err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	uri := totpProvisioningURI(p.TOTP.Issuer, x.account, secret, p.TOTP.Algorithm, p.TOTP.Digits, p.TOTP.PeriodSeconds)
	qrURI, err := totpQRDataURI(uri)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot render the provisioning code", err)
		return
	}
	adminJSONResponse(w, map[string]any{"factor_id": id, "secret": totpBase32.EncodeToString(secret), "otpauth_uri": uri, "qr_data_uri": qrURI, "issuer": p.TOTP.Issuer, "account": x.account, "algorithm": p.TOTP.Algorithm, "digits": p.TOTP.Digits, "period_seconds": p.TOTP.PeriodSeconds, "expires_at": time.Now().Add(p.Durations().Challenge).UTC().Truncate(time.Second)})
}

// initialRecovery creates the first recovery batch with the first factor.
func initialRecovery(c *config.Config, firstFactor bool) ([]string, [][]byte, error) {
	if !firstFactor || !c.LocalMFAMethodOn("local_mfa_recovery") {
		return nil, nil, nil
	}
	return newRecoveryCodes(c.LocalMFAPolicy().RecoveryCodeCount)
}

func (s *Server) nativeTOTPConfirm(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, true, true, "enroll")
	if !ok {
		return
	}
	var in struct {
		FactorID string `json:"factor_id"`
		Code     string `json:"code"`
	}
	raw, ok := readAdminJSONObject(w, r, 512)
	if !ok || !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	if !x.c.LocalMFAMethodOn("local_totp") {
		problem(w, 403, "mfa_method_unavailable", "Authenticator-app enrollment is disabled")
		return
	}
	if !s.mfaAttempt(w, r, x) {
		return
	}
	p := x.c.LocalMFAPolicy()
	f, err := s.store.PendingNativeTOTP(r.Context(), x.principal, in.FactorID, p.Durations().Challenge)
	if errors.Is(err, store.ErrNativeMFANotFound) {
		problem(w, 404, "mfa_enrollment_not_found", "Start authenticator enrollment again")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	secret, err := openNativeFactor(x.c, x.principal, f.ID, "totp", f.Ciphertext)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Pending factor cannot be read with the current keyring", err)
		return
	}
	step, match := totpMatch(secret, f.Algorithm, f.Digits, f.Period, *p.TOTP.SkewSteps, in.Code, nativeMFANow())
	clear(secret)
	if !match {
		s.mfaRejected(w, r, x, nativeMethodTOTP)
		return
	}
	codes, hashes, err := initialRecovery(x.c, !x.state.Enrolled)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot create recovery codes", err)
		return
	}
	s.finishActivation(w, r, x, store.NativeMFAActivation{Principal: x.principal, Epoch: x.state.Epoch, FactorID: f.ID, TOTPStep: step, RecoveryHashes: hashes}, nativeMethodTOTP, codes)
}

// finishActivation commits a new factor, then completes the pending login or
// reissues the managing session under the now-protected identity.
func (s *Server) finishActivation(w http.ResponseWriter, r *http.Request, x *mfaCtx, a store.NativeMFAActivation, method string, codes []string) {
	a.ClearLatch = x.login && x.state.Latched
	a.LoginEnroll = x.login
	a.MaxPasskeys = x.c.LocalMFAPolicy().MaxPasskeys
	a.Actor, a.RequestID = x.principal, requestIDOf(r)
	if !x.login {
		a.Actor = corekit.ConsoleActor(x.session)
	}
	if _, err := s.store.ActivateNativeMFAFactor(r.Context(), a); err != nil {
		switch {
		case errors.Is(err, store.ErrNativeMFALimit):
			problem(w, 409, "mfa_factor_limit", "The factor limit for this identity is reached")
		case errors.Is(err, store.ErrNativeMFADuplicate):
			problem(w, 409, "mfa_duplicate_credential", "This passkey is already registered")
		case errors.Is(err, store.ErrNativeMFAStale):
			problem(w, 409, "mfa_state_changed", "MFA state changed; start again")
		default:
			s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		}
		return
	}
	extra := map[string]any{"activated": method}
	if codes != nil {
		extra["recovery_codes"] = codes
	}
	if x.login {
		s.mfaProven(w, r, x, method, extra)
		return
	}
	_ = s.store.ClearNativeMFAFailures(r.Context(), x.principal)
	s.reissueAfterChange(w, r, x, x.state.Epoch, method)
	s.nativeMFALog(r, x, "native_mfa_enrolled", method, "")
	adminJSONResponse(w, extra)
}

// removalAllowed refuses to remove the last factor of a required identity.
func removalAllowed(w http.ResponseWriter, x *mfaCtx, kind string) bool {
	remaining := x.state.Passkeys
	if kind == "webauthn" {
		remaining--
		if x.state.TOTP {
			remaining++
		}
	} else if !x.state.TOTP {
		problem(w, 404, "mfa_factor_not_found", "No authenticator app is enrolled")
		return false
	}
	if remaining <= 0 && x.c.LocalMFAPolicy().Requires(x.principal, x.subject) {
		problem(w, 409, "mfa_required", "Policy requires MFA for this identity; enroll another factor first")
		return false
	}
	return true
}

func (s *Server) removeNativeFactor(w http.ResponseWriter, r *http.Request, x *mfaCtx, id, kind string) {
	epoch, remaining, err := s.store.RemoveNativeMFAFactor(r.Context(), x.principal, id, kind, x.state.Epoch, corekit.ConsoleActor(x.session), requestIDOf(r))
	if errors.Is(err, store.ErrNativeMFANotFound) {
		problem(w, 404, "mfa_factor_not_found", "Factor not found")
		return
	}
	if err != nil {
		nativeMFAProblem(w, r, s, err)
		return
	}
	s.nativeMFALog(r, x, "native_mfa_removed", kind, "")
	if remaining > 0 {
		s.reissueAfterChange(w, r, x, epoch, x.session.MFAMethod)
		adminJSONResponse(w, map[string]any{"removed": id, "signed_out": false})
		return
	}
	// The last factor is gone: this proven session ends and the next sign-in
	// uses the first factor alone (the identity is not required).
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: "", Path: "/", HttpOnly: true, Secure: r.TLS != nil || !x.c.Admin.AllowInsecureHTTP, SameSite: http.SameSiteStrictMode, MaxAge: -1}) // #nosec G124 -- clears the session cookie
	adminJSONResponse(w, map[string]any{"removed": id, "signed_out": true})
}

func (s *Server) nativeTOTPRemove(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, false, true)
	if !ok || !removalAllowed(w, x, "totp") {
		return
	}
	factors, err := s.store.NativeMFAFactors(r.Context(), x.principal, "totp", false)
	if err != nil || len(factors) != 1 {
		problem(w, 404, "mfa_factor_not_found", "No authenticator app is enrolled")
		return
	}
	if !s.mfaFreshProof(w, r, x) {
		return
	}
	s.removeNativeFactor(w, r, x, factors[0].ID, "totp")
}

func (s *Server) nativePasskeyRemove(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, false, true)
	if !ok {
		return
	}
	id := r.PathValue("id")
	factors, err := s.store.NativeMFAFactors(r.Context(), x.principal, "webauthn", false)
	if err != nil {
		s.fail(w, r, 503, "mfa_unavailable", "Console MFA state unavailable", err)
		return
	}
	owned := false
	for _, f := range factors {
		owned = owned || f.ID == id
	}
	if !owned {
		problem(w, 404, "mfa_factor_not_found", "Passkey not found")
		return
	}
	if !removalAllowed(w, x, "webauthn") || !s.mfaFreshProof(w, r, x) {
		return
	}
	s.removeNativeFactor(w, r, x, id, "webauthn")
}

func (s *Server) nativeRecoveryRegenerate(w http.ResponseWriter, r *http.Request) {
	x, ok := s.mfaContext(w, r, false, true)
	if !ok {
		return
	}
	if _, ok = readAdminJSONObject(w, r, 64); !ok {
		return
	}
	if !x.c.LocalMFAMethodOn("local_mfa_recovery") {
		problem(w, 403, "mfa_method_unavailable", "Recovery codes are disabled")
		return
	}
	if !x.state.Enrolled {
		problem(w, 409, "mfa_not_enrolled", "Enroll a factor before creating recovery codes")
		return
	}
	if !s.mfaFreshProof(w, r, x) {
		return
	}
	codes, hashes, err := newRecoveryCodes(x.c.LocalMFAPolicy().RecoveryCodeCount)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot create recovery codes", err)
		return
	}
	if err = s.store.ReplaceNativeRecoveryCodes(r.Context(), x.principal, x.state.Epoch, hashes, corekit.ConsoleActor(x.session), requestIDOf(r)); err != nil {
		nativeMFAProblem(w, r, s, err)
		return
	}
	adminJSONResponse(w, map[string]any{"recovery_codes": codes})
}
