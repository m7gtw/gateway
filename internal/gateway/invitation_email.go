package gateway

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Invitations by e-mail (invitation_email). Delivery settings come from
// admin.invitation_email in YAML or from one versioned console override; the
// network trust stays boot-only. A message carries only the single-use link
// (the token is in the URL fragment), never a credential or key. With console
// SSO configured an invitation is SSO-only: opening it sets a short sealed
// claim cookie and the invitee's first federated sign-in creates the invited
// user and links that identity, so no console token is ever issued.

const (
	invitationEmailPasswordLabel = "invitation-email:password"
	invitationClaimCookie        = eehooks.InvitationClaimCookie
	invitationClaimTTL           = 15 * time.Minute
	invitationEmailTimeout       = 20 * time.Second
)

var errInvitationEmailUnconfigured = errors.New("invitation e-mail delivery is not configured")

func (s *Server) invitationEmailRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/invitation-email", s.getInvitationEmail)
	mux.HandleFunc("PUT /api/admin/invitation-email", s.putInvitationEmail)
	mux.HandleFunc("DELETE /api/admin/invitation-email", s.deleteInvitationEmail)
	mux.HandleFunc("POST /api/admin/invitation-email/test", s.testInvitationEmail)
}

// federatedLinks reports whether some stored federated identity links (JIT
// or invitation) may resolve a sign-in and keep its session.
func federatedLinks(c *config.Config) bool {
	return c.Features["federated_jit"] || c.Features["invitation_email"]
}

// federatedOriginEnabled: each feature honors only the links it created, so
// turning one on never revives users the other one's flag cut off.
func federatedOriginEnabled(c *config.Config, origin string) bool {
	return origin == "jit" && c.Features["federated_jit"] || origin == "invitation" && c.Features["invitation_email"]
}

// federatedLinkUser resolves an approved federated link whose origin is
// enabled; "" otherwise.
func (s *Server) federatedLinkUser(ctx context.Context, c *config.Config, protocol, issuer, subject string) (string, error) {
	if !federatedLinks(c) {
		return "", nil
	}
	if s.store == nil {
		// Only JIT has a non-PostgreSQL path, and it refuses explicitly.
		if !c.Features["federated_jit"] || s.identityRepository() == nil {
			return "", nil
		}
		id, state, err := s.identityRepository().FederatedUser(ctx, protocol, issuer, subject)
		if err != nil || state != "approved" {
			return "", nil
		}
		return id, nil
	}
	id, state, origin, err := s.store.FederatedLinkOrigin(ctx, protocol, issuer, subject)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if state != "approved" || !federatedOriginEnabled(c, origin) {
		return "", nil
	}
	return id, nil
}

// invitationDigest separates SSO-only tokens from ordinary ones, so a binary
// without SSO-only support (an older replica during a rollback) can never
// redeem one for a console token.
func invitationDigest(token string, ssoOnly bool) []byte {
	if ssoOnly {
		return sha256Sum("sso-invitation:v1:" + token)
	}
	return sha256Sum(token)
}

// invitationSSOOnly reports whether new invitations only pre-provision a
// user who then signs in through the console's OIDC or SAML login.
func invitationSSOOnly(c *config.Config) bool {
	return c.Features["invitation_email"] && (c.Features["oidc_login"] && c.Admin.OIDC != nil || c.Features["saml_login"] && c.Admin.SAML != nil)
}

func (s *Server) invitationTrust() config.InvitationEmail {
	if s.base.Admin.InvitationEmail == nil {
		return config.InvitationEmail{}
	}
	return *config.CloneInvitationEmail(s.base.Admin.InvitationEmail)
}

// invitationDelivery resolves the effective settings and password, and
// their source: console, yaml or none.
func (s *Server) invitationDelivery(ctx context.Context) (config.InvitationEmail, string, string, *store.InvitationEmailRecord, error) {
	rec, err := s.store.InvitationEmailSettings(ctx)
	if err != nil {
		return config.InvitationEmail{}, "", "", nil, err
	}
	trust := s.invitationTrust()
	if rec.Body != nil {
		var e config.InvitationEmail
		if err := json.Unmarshal(rec.Body, &e); err != nil {
			return e, "", "console", rec, errors.New("stored invitation e-mail settings are malformed")
		}
		password := ""
		if len(rec.PasswordCiphertext) > 0 {
			if password, err = decryptProviderSecret(s.base, invitationEmailPasswordLabel, rec.PasswordCiphertext); err != nil {
				return e, "", "console", rec, errors.New("stored SMTP password cannot be decrypted")
			}
		}
		return e, password, "console", rec, nil
	}
	if trust.Host == "" {
		return config.InvitationEmail{}, "", "none", rec, nil
	}
	return trust, config.Secret(trust.PasswordEnv), "yaml", rec, nil
}

type invitationEmailView struct {
	Host               string `json:"host"`
	Port               int    `json:"port"`
	TLS                string `json:"tls"`
	Username           string `json:"username"`
	From               string `json:"from"`
	ConsoleURL         string `json:"console_url"`
	DefaultExpiryHours int    `json:"default_expiry_hours"`
	PasswordConfigured bool   `json:"password_configured"`
}

func viewInvitationEmail(e config.InvitationEmail, password bool) *invitationEmailView {
	if e.Host == "" {
		return nil
	}
	return &invitationEmailView{Host: e.Host, Port: e.Port, TLS: e.EffectiveTLS(), Username: e.Username, From: e.From, ConsoleURL: e.ConsoleURL, DefaultExpiryHours: e.ExpiryHours(), PasswordConfigured: password}
}

func (s *Server) invitationEmailReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	session, ok := s.consoleUsersEnabled(w, r, write)
	if !ok {
		return session, false
	}
	if !s.current(r).Features["invitation_email"] {
		problem(w, 404, "feature_disabled", "Invitation e-mail is disabled")
		return session, false
	}
	return session, true
}

func (s *Server) writeInvitationEmail(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	e, password, source, rec, err := s.invitationDelivery(ctx)
	if rec == nil {
		s.fail(w, r, 503, "storage_unavailable", "Invitation e-mail settings unavailable", err)
		return
	}
	trust := s.invitationTrust()
	body := map[string]any{
		"version":   rec.Version,
		"source":    source,
		"effective": viewInvitationEmail(e, password != ""),
		"base":      viewInvitationEmail(trust, config.Secret(trust.PasswordEnv) != ""),
		"trust": map[string]any{
			"allow_plaintext_loopback": trust.AllowPlaintextLoopback,
			"allowed_private_cidrs":    append([]string{}, trust.AllowedPrivateCIDRs...),
			"require_verified_email":   trust.VerifiedEmailRequired(),
		},
		"sso_only": invitationSSOOnly(s.current(r)),
		"note":     "Settings apply on every replica at the next send; the password is write-only.",
	}
	if err != nil {
		body["error"] = err.Error()
	} else if source != "none" {
		if verr := e.ValidateDelivery(trust); verr != nil {
			body["error"] = verr.Error()
		}
	}
	if rec.Version > 0 {
		body["updated_by"], body["updated_at"] = rec.UpdatedBy, rec.UpdatedAt
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, body)
}

func (s *Server) getInvitationEmail(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.invitationEmailReady(w, r, false); !ok {
		return
	}
	s.writeInvitationEmail(w, r)
}

var invitationEmailFields = map[string]map[string]bool{"version": nil, "host": nil, "port": nil, "tls": nil, "username": nil, "from": nil, "console_url": nil, "default_expiry_hours": nil, "password": nil, "clear_password": nil}

func (s *Server) putInvitationEmail(w http.ResponseWriter, r *http.Request) {
	session, ok := s.invitationEmailReady(w, r, true)
	if !ok {
		return
	}
	var body struct {
		Version            *int64 `json:"version"`
		Host               string `json:"host"`
		Port               int    `json:"port"`
		TLS                string `json:"tls"`
		Username           string `json:"username"`
		From               string `json:"from"`
		ConsoleURL         string `json:"console_url"`
		DefaultExpiryHours int    `json:"default_expiry_hours"`
		Password           string `json:"password"`
		ClearPassword      bool   `json:"clear_password"`
	}
	if !decodeCanonical(w, r, &body, invitationEmailFields) {
		return
	}
	if body.Version == nil || *body.Version < 0 {
		problem(w, 400, "invalid_invitation_email", "Send the current version")
		return
	}
	if body.Password != "" && body.ClearPassword {
		problem(w, 400, "invalid_invitation_email", "Set or clear the password, not both")
		return
	}
	if len(body.Password) > 1024 || strings.ContainsAny(body.Password, "\x00\r\n") {
		problem(w, 400, "invalid_invitation_email", "The password must be at most 1024 characters without line breaks")
		return
	}
	e := config.InvitationEmail{Host: strings.TrimSpace(body.Host), Port: body.Port, TLS: body.TLS, Username: body.Username, From: strings.TrimSpace(body.From), ConsoleURL: strings.TrimRight(strings.TrimSpace(body.ConsoleURL), "/"), DefaultExpiryHours: body.DefaultExpiryHours}
	if err := e.ValidateDelivery(s.invitationTrust()); err != nil {
		problem(w, 400, "invalid_invitation_email", err.Error())
		return
	}
	raw, err := json.Marshal(e)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot encode invitation e-mail settings", err)
		return
	}
	var ciphertext []byte
	if body.Password != "" {
		if ciphertext, err = encryptProviderSecret(s.base, invitationEmailPasswordLabel, body.Password); err != nil {
			s.fail(w, r, 503, "encryption_unavailable", "Control-plane encryption key unavailable", err)
			return
		}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	keep := body.Password == "" && !body.ClearPassword
	if keep {
		// A stored password follows only its own destination: changing where
		// it would be sent requires typing it again, so it cannot be steered
		// to another server.
		current, err := s.store.InvitationEmailSettings(ctx)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Invitation e-mail settings unavailable", err)
			return
		}
		if current.Version != *body.Version {
			problem(w, 409, "version_conflict", "Settings changed; reload before saving")
			return
		}
		if current.Body != nil && len(current.PasswordCiphertext) > 0 {
			var previous config.InvitationEmail
			if json.Unmarshal(current.Body, &previous) != nil || previous.Host != e.Host || previous.Port != e.Port || previous.EffectiveTLS() != e.EffectiveTLS() || previous.Username != e.Username {
				problem(w, 400, "password_required", "Enter the password again when changing the host, port, TLS mode or username, or clear it")
				return
			}
		}
	}
	if _, err = s.store.SetInvitationEmailSettings(ctx, raw, ciphertext, keep, *body.Version, corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.invitationEmailProblem(w, r, err)
		return
	}
	s.writeInvitationEmail(w, r)
}

func (s *Server) deleteInvitationEmail(w http.ResponseWriter, r *http.Request) {
	session, ok := s.invitationEmailReady(w, r, true)
	if !ok {
		return
	}
	var body struct {
		Version *int64 `json:"version"`
	}
	if !decodeCanonical(w, r, &body, map[string]map[string]bool{"version": nil}) {
		return
	}
	if body.Version == nil || *body.Version < 0 {
		problem(w, 400, "invalid_invitation_email", "Send the current version")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if _, err := s.store.SetInvitationEmailSettings(ctx, nil, nil, false, *body.Version, corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.invitationEmailProblem(w, r, err)
		return
	}
	s.writeInvitationEmail(w, r)
}

func (s *Server) invitationEmailProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Settings changed; reload before saving")
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "override_not_found", "Invitation e-mail already follows the YAML base")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Invitation e-mail settings could not be saved", err)
	}
}

// testInvitationEmail sends a fixed message without any link or secret to
// one address with the saved effective settings.
func (s *Server) testInvitationEmail(w http.ResponseWriter, r *http.Request) {
	session, ok := s.invitationEmailReady(w, r, true)
	if !ok {
		return
	}
	var body struct {
		To string `json:"to"`
	}
	if !decodeCanonical(w, r, &body, map[string]map[string]bool{"to": nil}) {
		return
	}
	to, ok := bareAddress(body.To)
	if !ok {
		problem(w, 400, "invalid_invitation_email", "Send one e-mail address in to")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), invitationEmailTimeout)
	defer cancel()
	text := "This is a test message from the m7gtw console. Invitation e-mail delivery works with the saved settings.\r\n\r\nNo action is needed."
	class, err := s.sendInvitationMessage(ctx, to, "m7gtw: invitation e-mail test", text, "test")
	if errors.Is(err, errInvitationEmailUnconfigured) {
		problem(w, 409, "invitation_email_not_configured", "Configure invitation e-mail before testing it")
		return
	}
	if err != nil && class == "" {
		s.fail(w, r, 503, "storage_unavailable", "Invitation e-mail settings unavailable", err)
		return
	}
	s.log.InfoContext(r.Context(), "invitation_email_test", "request_id", requestIDOf(r), "actor", corekit.ConsoleActor(session), "delivered", class == "", "error_class", class)
	if class != "" {
		corekit.WriteJSON(w, 200, map[string]any{"delivered": false, "error_class": class})
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"delivered": true})
}

// bareAddress accepts exactly one address without a display name.
func bareAddress(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	a, err := mail.ParseAddress(raw)
	if err != nil || a.Name != "" || a.Address != raw || len(raw) > 320 || len(raw) < 3 {
		return "", false
	}
	return a.Address, true
}

// sendInvitationMessage delivers one plain-text message. class is empty on
// success, or the failure class (destination_rejected, tls_required,
// settings_invalid, upstream_rejected, upstream_retryable, timeout,
// network); err without class is a storage or settings read failure.
func (s *Server) sendInvitationMessage(ctx context.Context, to, subject, text, kind string) (string, error) {
	e, password, source, _, err := s.invitationDelivery(ctx)
	if err != nil {
		return "settings_invalid", err
	}
	if source == "none" {
		return "", errInvitationEmailUnconfigured
	}
	trust := s.invitationTrust()
	if err := e.ValidateDelivery(trust); err != nil {
		return "settings_invalid", err
	}
	from, _ := mail.ParseAddress(e.From)
	domain := "gateway.invalid"
	if at := strings.LastIndexByte(from.Address, '@'); at > 0 {
		domain = from.Address[at+1:]
	}
	span := telemetry.FromContext(ctx)
	correlation := ""
	if span.RequestID != "" {
		correlation = "X-Request-Id: " + headerSafe(span.RequestID) + "\r\n"
	}
	message := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\nAuto-Submitted: auto-generated\r\nX-Gateway-Message: %s\r\n%s\r\n%s\r\n",
		headerSafe(from.String()), headerSafe(to), headerSafe(subject), time.Now().UTC().Format(time.RFC1123Z), corekit.RandomHex(16), headerSafe(domain), headerSafe(kind), correlation, text)
	mode := e.EffectiveTLS()
	target := smtpTarget{Host: e.Host, Port: strconv.Itoa(e.Port), Mode: mode, Username: e.Username, Password: password, From: from.Address, To: []string{to},
		Policy: mcpclient.NetworkPolicy{AllowedPrivateCIDRs: trust.AllowedPrivateCIDRs, AllowLoopbackHTTP: trust.AllowPlaintextLoopback}, RootCAs: s.smtpRootCAs}
	err = smtpDeliver(ctx, target, []byte(message), invitationEmailTimeout)
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, errSMTPDestination):
		return "destination_rejected", err
	case errors.Is(err, errSMTPTLSRequired):
		return "tls_required", err
	default:
		var verify *tls.CertificateVerificationError
		var record tls.RecordHeaderError
		if errors.As(err, &verify) || errors.As(err, &record) {
			return "tls_failed", err
		}
		return smtpFailure(err).ErrorClass, err
	}
}

// invitationMessage writes the body of an invitation. It never includes a
// credential: only the single-use link, the role and the expiry.
func invitationMessage(inv store.Invitation, link string, sso bool) string {
	var b strings.Builder
	name := strings.NewReplacer("\r", " ", "\n", " ").Replace(inv.Name)
	fmt.Fprintf(&b, "Hello %s,\r\n\r\nYou are invited to the m7gtw console with the role %s.\r\n\r\n", name, inv.Role)
	if sso {
		b.WriteString("Open this link, then sign in with your organization's single sign-on. Your account is created at that first sign-in; no password or token is sent to you.\r\n\r\n")
	} else {
		b.WriteString("Open this link to accept the invitation and receive your personal console token:\r\n\r\n")
	}
	fmt.Fprintf(&b, "%s\r\n\r\nThe link works once and expires at %s UTC. Do not forward this message: anyone with the link can accept the invitation.\r\n\r\nIf you did not expect this invitation, ignore this message.\r\n", link, inv.ExpiresAt.UTC().Format("2006-01-02 15:04"))
	return b.String()
}

// emailInvitation sends a freshly created invitation and records the
// outcome. A failed delivery revokes the invitation.
func (s *Server) emailInvitation(ctx context.Context, inv store.Invitation, token, actor, requestID string) (string, error) {
	e, _, _, _, err := s.invitationDelivery(ctx)
	class := ""
	if err == nil {
		link := strings.TrimRight(e.ConsoleURL, "/") + "/ui/#invite=" + token
		class, err = s.sendInvitationMessage(ctx, inv.Email, "Your invitation to the m7gtw console", invitationMessage(inv, link, inv.SSOOnly), "invitation")
		if class == "" && err != nil {
			class = "settings_invalid"
		}
	} else {
		class = "settings_invalid"
	}
	// Record with a fresh deadline: the send may have used most of ctx.
	recordCtx, cancel := s.adminStoreContext(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if recErr := s.store.RecordInvitationEmail(recordCtx, inv.ID, class == "", actor, requestID); recErr != nil {
		return class, recErr
	}
	if class != "" {
		s.log.WarnContext(ctx, "invitation_email_failed", "request_id", requestID, "invitation_id", inv.ID, "error_class", class)
		return class, nil
	}
	s.log.InfoContext(ctx, "invitation_email_sent", "request_id", requestID, "invitation_id", inv.ID)
	return "", nil
}

// StartInvitationExpiry records expired invitations in the audit trail
// once a minute while invitation_email is on.
func (s *Server) StartInvitationExpiry(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(s.log, "invitationExpiry")
		for {
			s.runInvitationExpiry(ctx)
			timer := time.NewTimer(time.Minute)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return done
}

func (s *Server) runInvitationExpiry(parent context.Context) {
	if s.store == nil || !s.config.Load().Features["invitation_email"] {
		return
	}
	ctx, cancel := s.backgroundStoreContext(parent, 10*time.Second)
	defer cancel()
	requestID := "invitation-expiry-" + corekit.RandomHex(8)
	for range 10 {
		n, err := s.store.AuditExpiredInvitations(ctx, 500, requestID)
		if err != nil {
			if ctx.Err() == nil {
				s.log.WarnContext(ctx, "invitation_expiry_audit_failed", "request_id", requestID, "error", err)
			}
			return
		}
		if n < 500 {
			return
		}
	}
}

// sealInvitationClaim binds the browser that opened an SSO-only invitation
// to its token digest for invitationClaimTTL.
func sealInvitationClaim(c *config.Config, digest []byte, now time.Time) (string, error) {
	a, err := sessionAEAD(c.SessionSigningKey(), "invitation-claim:v1")
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	plain := binary.BigEndian.AppendUint64(append([]byte{}, digest...), uint64(now.Add(invitationClaimTTL).Unix())) // #nosec G115 -- a current Unix time, positive
	return base64.RawURLEncoding.EncodeToString(a.Seal(nonce, nonce, plain, []byte(invitationClaimCookie))), nil
}

func openInvitationClaim(c *config.Config, value string, now time.Time) ([]byte, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(value) > 512 {
		return nil, false
	}
	for _, key := range c.SessionVerificationKeys(now) {
		a, err := sessionAEAD(key, "invitation-claim:v1")
		if err != nil || len(raw) < a.NonceSize() {
			continue
		}
		plain, err := a.Open(nil, raw[:a.NonceSize()], raw[a.NonceSize():], []byte(invitationClaimCookie))
		if err != nil || len(plain) != 40 {
			continue
		}
		if int64(binary.BigEndian.Uint64(plain[32:])) <= now.Unix() { // #nosec G115 -- authenticated plaintext this gateway wrote from a positive Unix time
			return nil, false
		}
		return plain[:32], true
	}
	return nil, false
}

func clearInvitationClaim(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: invitationClaimCookie, Value: "", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, MaxAge: -1}) // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP returns by a cross-site POST
}

// claimSSOInvitation consumes the SSO-only invitation the browser opened, if
// any, for a verified federated identity without a local user. handled is
// false when the request carries no valid claim. A refused claim fails the
// sign-in generically and keeps the invitation pending.
func (s *Server) claimSSOInvitation(ctx context.Context, w http.ResponseWriter, r *http.Request, c *config.Config, protocol, issuer, subject, verifiedEmail string, emailAsserted bool) (string, bool, error) {
	if !c.Features["invitation_email"] || s.store == nil {
		return "", false, nil
	}
	cookie, err := r.Cookie(invitationClaimCookie)
	if err != nil {
		return "", false, nil
	}
	clearInvitationClaim(w)
	digest, ok := openInvitationClaim(c, cookie.Value, time.Now())
	if !ok {
		return "", true, errNotProvisioned
	}
	if len(issuer) > 1024 || len(subject) > 1024 {
		return "", true, errNotProvisioned
	}
	unusable := sha256Sum("gw_console_" + corekit.RandomHex(32))
	if trust := s.invitationTrust(); trust.VerifiedEmailRequired() {
		// require_verified_email (default true): the link plus a
		// federated sign-in without a verified e-mail is never enough.
		ctx = store.WithRequireVerifiedEmail(ctx)
	}
	if corekit.OrganizationAdminsEnabled(c) {
		ctx = store.WithOrganizationAdmins(ctx)
	}
	user, err := s.store.AcceptInvitationFederated(ctx, digest, protocol, issuer, subject, verifiedEmail, emailAsserted, func(role string) bool { return roleAvailable(c, role) }, unusable, requestIDOf(r))
	switch {
	case err == nil:
		s.log.InfoContext(ctx, "invitation_sso_accepted", "request_id", requestIDOf(r), "protocol", protocol, "user_id", user.ID)
		return user.ID, true, nil
	case errors.Is(err, store.ErrInvitationInvalid), errors.Is(err, store.ErrInvitationRoleDisabled), errors.Is(err, store.ErrIdentityNotFound), errors.Is(err, store.ErrIdentityExists):
		s.log.WarnContext(ctx, "invitation_sso_refused", "request_id", requestIDOf(r), "protocol", protocol)
		return "", true, errNotProvisioned
	default:
		return "", true, err
	}
}
