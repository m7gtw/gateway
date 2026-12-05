package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// inviteSMTP is a local SMTP server for invitation tests: plain (no
// STARTTLS offered), starttls (offered and required) or implicit (TLS from
// the first byte). It records every command and message.
type inviteSMTP struct {
	ln       net.Listener
	tls      *tls.Config
	mode     string
	mu       sync.Mutex
	commands []string
	messages []string
	rcpt     string
}

func newInviteSMTP(t *testing.T, mode string) (*inviteSMTP, *x509.CertPool) {
	t.Helper()
	cert := httptest.NewUnstartedServer(nil)
	cert.StartTLS()
	pool := x509.NewCertPool()
	pool.AddCert(cert.Certificate())
	tlsConfig := cert.TLS.Clone()
	cert.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &inviteSMTP{ln: ln, tls: tlsConfig, mode: mode, rcpt: "250 ok"}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if mode == "implicit" {
				conn = tls.Server(conn, tlsConfig)
			}
			go f.serve(conn)
		}
	}()
	return f, pool
}

func (f *inviteSMTP) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

func (f *inviteSMTP) serve(conn net.Conn) {
	defer func() { conn.Close() }()
	r := bufio.NewReader(conn)
	write := func(s string) { conn.Write([]byte(s + "\r\n")) }
	write("220 fake")
	var data strings.Builder
	inData := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		if inData {
			if line == ".\r\n" {
				inData = false
				f.mu.Lock()
				f.messages = append(f.messages, data.String())
				f.mu.Unlock()
				data.Reset()
				write("250 queued")
				continue
			}
			data.WriteString(line)
			continue
		}
		cmd := strings.ToUpper(strings.Fields(strings.TrimSpace(line) + " x")[0])
		f.mu.Lock()
		f.commands = append(f.commands, cmd)
		rcpt := f.rcpt
		f.mu.Unlock()
		switch cmd {
		case "EHLO":
			if f.mode == "starttls" {
				write("250-fake\r\n250-STARTTLS\r\n250 AUTH PLAIN")
			} else {
				write("250-fake\r\n250 AUTH PLAIN")
			}
		case "STARTTLS":
			write("220 go ahead")
			tc := tls.Server(conn, f.tls)
			if tc.Handshake() != nil {
				return
			}
			conn = tc
			r = bufio.NewReader(conn)
		case "AUTH":
			write("235 ok")
		case "MAIL":
			write("250 ok")
		case "RCPT":
			write(rcpt)
		case "DATA":
			inData = true
			write("354 go")
		case "QUIT":
			write("221 bye")
			return
		default:
			write("250 ok")
		}
	}
}

func (f *inviteSMTP) snapshot() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.commands...), append([]string{}, f.messages...)
}

var inviteLink = regexp.MustCompile(`(https?://[^\s]+)/ui/#invite=(gw_invite_[a-f0-9]{64})`)

// Invitation e-mail with PostgreSQL: settings in the console with a
// write-only password, a test send, delivery that never shows the token to
// the administrator, strict TLS modes, revocation on a failed send, expiry
// audit and admin-only permissions.
func TestInvitationEmailSettingsAndDeliveryPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_INVITATION_CONTROL_KEY", strings.Repeat("ab", 32))
	editLiveConfig(s, func(c *config.Config) {
		c.Features["user_invitations"] = true
		c.Features["granular_rbac"] = true
		c.Storage.ProviderEncryptionKeyEnv = "TEST_INVITATION_CONTROL_KEY"
	})
	teamResp := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Mail team"}`)
	var team struct{ ID string }
	json.Unmarshal(teamResp.Body.Bytes(), &team)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn := testDBConn(t, ctx)
	plain, _ := newInviteSMTP(t, "plain")
	settings := func(port int, tlsMode, password string) string {
		return `{"version":` + strconv.FormatInt(currentInvitationEmailVersion(t, s, admin), 10) + `,"host":"127.0.0.1","port":` + strconv.Itoa(port) + `,"tls":"` + tlsMode + `","username":"mailer","from":"Gateway <gateway@example.com>","console_url":"http://127.0.0.1:8080","password":"` + password + `"}`
	}

	// Flag off: no settings, no e-mail field.
	if got := adminGet(s, "/api/v1/admin/invitation-email", admin); got.Code != 404 {
		t.Fatal("flag off settings", got.Code)
	}
	withEmail := `{"name":"Mail invitee","role":"team_viewer","team_ids":["` + team.ID + `"],"email":"invitee@example.com"}`
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/invitations", admin, csrf, withEmail); got.Code != 400 {
		t.Fatal("e-mail with flag off", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Features["invitation_email"] = true
		c.Admin.InvitationEmail = &config.InvitationEmail{AllowPlaintextLoopback: true}
	})
	if got := adminGet(s, "/api/v1/admin/invitation-email", admin); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"none"`) {
		t.Fatal("unconfigured", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/invitations", admin, csrf, withEmail); got.Code != 409 {
		t.Fatal("e-mail without settings", got.Code, got.Body.String())
	}

	// Validation: plaintext only for loopback; no unknown TLS mode.
	for _, bad := range []string{
		strings.Replace(settings(plain.port(), "plaintext", ""), `"127.0.0.1"`, `"smtp.example.com"`, 1),
		settings(plain.port(), "none", ""),
		strings.Replace(settings(plain.port(), "starttls", ""), `http://127.0.0.1:8080`, `https://gateway.example.com/?next=x`, 1),
		strings.Replace(settings(plain.port(), "starttls", ""), `"Gateway <gateway@example.com>"`, `"not an address"`, 1),
	} {
		if got := adminPut(s, "/api/v1/admin/invitation-email", admin, csrf, bad); got.Code != 400 {
			t.Fatal("invalid settings accepted", bad, got.Code, got.Body.String())
		}
	}
	const smtpPassword = "smtp-password-never-echoed"
	got := adminPut(s, "/api/v1/admin/invitation-email", admin, csrf, settings(plain.port(), "plaintext", smtpPassword))
	if got.Code != 200 || strings.Contains(got.Body.String(), smtpPassword) || !strings.Contains(got.Body.String(), `"password_configured":true`) || !strings.Contains(got.Body.String(), `"source":"console"`) {
		t.Fatal("save", got.Code, got.Body.String())
	}
	var stored []byte
	if err := conn.QueryRow(ctx, `SELECT password_ciphertext FROM gateway_invitation_email_settings WHERE id=1`).Scan(&stored); err != nil || len(stored) == 0 || strings.Contains(string(stored), smtpPassword) {
		t.Fatal("password must be stored encrypted", err)
	}
	if got := adminPut(s, "/api/v1/admin/invitation-email", admin, csrf, strings.Replace(settings(plain.port(), "plaintext", ""), `"version":1`, `"version":0`, 1)); got.Code != 409 {
		t.Fatal("stale version", got.Code, got.Body.String())
	}
	// An edit without a password keeps the stored one.
	if got := adminPut(s, "/api/v1/admin/invitation-email", admin, csrf, settings(plain.port(), "plaintext", "")); got.Code != 200 || !strings.Contains(got.Body.String(), `"password_configured":true`) {
		t.Fatal("keep password", got.Code, got.Body.String())
	}
	// The stored password never follows a new destination: changing the
	// host, port, TLS mode or username needs it typed again.
	other, _ := newInviteSMTP(t, "plain")
	if got := adminPut(s, "/api/v1/admin/invitation-email", admin, csrf, settings(other.port(), "plaintext", "")); got.Code != 400 || !strings.Contains(got.Body.String(), "password_required") {
		t.Fatal("password steered to a new destination", got.Code, got.Body.String())
	}
	if got := adminPut(s, "/api/v1/admin/invitation-email", admin, csrf, strings.Replace(settings(plain.port(), "plaintext", ""), `"username":"mailer"`, `"username":"other"`, 1)); got.Code != 400 {
		t.Fatal("password kept for another username", got.Code, got.Body.String())
	}

	// Only global administrators read, change or test the settings.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	_, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	for _, cookie := range []string{viewer, teamAdmin} {
		ownCSRF := strings.Split(cookie, ".")[2]
		if got := adminGet(s, "/api/v1/admin/invitation-email", cookie); got.Code != 403 {
			t.Fatal("non-admin read", got.Code)
		}
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/invitation-email/test", cookie, ownCSRF, `{"to":"x@example.com"}`); got.Code != 403 {
			t.Fatal("non-admin test send", got.Code)
		}
	}

	// Test send: one fixed message with no link or secret.
	got = adminProviderRequest(s, "POST", "/api/v1/admin/invitation-email/test", admin, csrf, `{"to":"ops@example.com"}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"delivered":true`) {
		t.Fatal("test send", got.Code, got.Body.String())
	}
	commands, messages := plain.snapshot()
	if len(messages) != 1 || strings.Contains(messages[0], "gw_invite_") || strings.Contains(messages[0], smtpPassword) || !strings.Contains(strings.Join(commands, ","), "AUTH") {
		t.Fatal("test message", commands, messages)
	}

	// An e-mailed invitation: the default 72h expiry, no token for the
	// administrator, the link only in the message.
	got = adminProviderRequest(s, "POST", "/api/v1/admin/invitations", admin, csrf, withEmail)
	if got.Code != 201 || strings.Contains(got.Body.String(), "gw_invite_") || !strings.Contains(got.Body.String(), `"emailed":true`) {
		t.Fatal("e-mailed invitation", got.Code, got.Body.String())
	}
	var created struct {
		Invitation struct {
			ID      string `json:"id"`
			Email   string `json:"email"`
			SSOOnly bool   `json:"sso_only"`
		} `json:"invitation"`
	}
	json.Unmarshal(got.Body.Bytes(), &created)
	_, messages = plain.snapshot()
	match := inviteLink.FindStringSubmatch(messages[1])
	if match == nil || match[1] != "http://127.0.0.1:8080" || created.Invitation.Email != "invitee@example.com" || created.Invitation.SSOOnly || strings.Contains(messages[1], "gw_console_") || !strings.Contains(messages[1], "To: invitee@example.com") {
		t.Fatal("invitation message", created, messages[1])
	}
	var hours float64
	if err := conn.QueryRow(ctx, `SELECT extract(epoch FROM expires_at-created_at)/3600 FROM gateway_console_invitations WHERE id=$1`, created.Invitation.ID).Scan(&hours); err != nil || hours < 71.9 || hours > 72.1 {
		t.Fatal("default expiry", hours, err)
	}
	accept := adminProviderRequest(s, "POST", "/api/v1/admin/invitations/accept", "", "", `{"token":"`+match[2]+`"}`)
	if accept.Code != 201 || !strings.Contains(accept.Body.String(), "gw_console_") {
		t.Fatal("accept e-mailed invitation", accept.Code, accept.Body.String())
	}

	// A refused delivery revokes the invitation it would have carried.
	plain.mu.Lock()
	plain.rcpt = "550 no such user"
	plain.mu.Unlock()
	got = adminProviderRequest(s, "POST", "/api/v1/admin/invitations", admin, csrf, strings.Replace(withEmail, "Mail invitee", "Bounced invitee", 1))
	if got.Code != 502 || !strings.Contains(got.Body.String(), "upstream_rejected") {
		t.Fatal("failed delivery", got.Code, got.Body.String())
	}
	var status string
	if err := conn.QueryRow(ctx, `SELECT CASE WHEN revoked_at IS NOT NULL THEN 'revoked' ELSE 'pending' END FROM gateway_console_invitations WHERE name='Bounced invitee'`).Scan(&status); err != nil || status != "revoked" {
		t.Fatal("bounced invitation still usable", status, err)
	}

	// STARTTLS is mandatory in starttls mode: a server without it never
	// sees the credential or an address.
	refusing, _ := newInviteSMTP(t, "plain")
	if got := adminPut(s, "/api/v1/admin/invitation-email", admin, csrf, settings(refusing.port(), "starttls", smtpPassword)); got.Code != 200 {
		t.Fatal("starttls settings", got.Code, got.Body.String())
	}
	got = adminProviderRequest(s, "POST", "/api/v1/admin/invitation-email/test", admin, csrf, `{"to":"ops@example.com"}`)
	commands, _ = refusing.snapshot()
	if !strings.Contains(got.Body.String(), `"error_class":"tls_required"`) || strings.Contains(strings.Join(commands, ","), "AUTH") || strings.Contains(strings.Join(commands, ","), "MAIL") {
		t.Fatal("starttls downgrade", got.Body.String(), commands)
	}
	// STARTTLS and implicit TLS deliver with a trusted certificate, and an
	// untrusted one fails as tls_failed.
	for _, mode := range []string{"starttls", "implicit"} {
		server, pool := newInviteSMTP(t, mode)
		if got := adminPut(s, "/api/v1/admin/invitation-email", admin, csrf, settings(server.port(), mode, smtpPassword)); got.Code != 200 {
			t.Fatal(mode, "settings", got.Code, got.Body.String())
		}
		s.smtpRootCAs = nil
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/invitation-email/test", admin, csrf, `{"to":"ops@example.com"}`); !strings.Contains(got.Body.String(), `"error_class":"tls_failed"`) {
			t.Fatal(mode, "untrusted certificate", got.Body.String())
		}
		s.smtpRootCAs = pool
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/invitation-email/test", admin, csrf, `{"to":"ops@example.com"}`); !strings.Contains(got.Body.String(), `"delivered":true`) {
			t.Fatal(mode, "trusted delivery", got.Body.String())
		}
		if _, messages := server.snapshot(); len(messages) != 1 {
			t.Fatal(mode, "message count", len(messages))
		}
	}
	s.smtpRootCAs = nil

	// Expiry is recorded once in the audit trail.
	if _, err := conn.Exec(ctx, `UPDATE gateway_console_invitations SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 second' WHERE name='Mail invitee' OR accepted_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	s.runInvitationExpiry(ctx)
	s.runInvitationExpiry(ctx)
	var expired int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='invitation.expire'`).Scan(&expired); err != nil || expired != 0 {
		// Every unaccepted row here was revoked, so none expires.
		t.Fatal("revoked invitations must not expire", expired, err)
	}
	pending := adminProviderRequest(s, "POST", "/api/v1/admin/invitations", admin, csrf, `{"name":"Link invitee","role":"team_viewer","team_ids":["`+team.ID+`"]}`)
	if pending.Code != 201 || !strings.Contains(pending.Body.String(), "gw_invite_") {
		t.Fatal("link invitation with the default expiry", pending.Code, pending.Body.String())
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_console_invitations SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 second' WHERE name='Link invitee'`); err != nil {
		t.Fatal(err)
	}
	s.runInvitationExpiry(ctx)
	s.runInvitationExpiry(ctx)
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='invitation.expire'`).Scan(&expired); err != nil || expired != 1 {
		t.Fatal("expiry audit", expired, err)
	}
	var actions []string
	if err := conn.QueryRow(ctx, `SELECT array_agg(DISTINCT action ORDER BY action) FROM gateway_identity_audit WHERE action LIKE 'invitation%'`).Scan(&actions); err != nil || strings.Join(actions, ",") != "invitation.accept,invitation.create,invitation.email_failed,invitation.email_sent,invitation.expire,invitation_email.update" {
		t.Fatal("audit actions", actions, err)
	}

	// Revert returns to the YAML base (none here).
	version := currentInvitationEmailVersion(t, s, admin)
	if got := adminDeleteBody(s, "/api/v1/admin/invitation-email", admin, csrf, `{"version":`+strconv.FormatInt(version, 10)+`}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"none"`) {
		t.Fatal("revert", got.Code, got.Body.String())
	}
}

func currentInvitationEmailVersion(t *testing.T, s *Server, admin string) int64 {
	t.Helper()
	got := adminGet(s, "/api/v1/admin/invitation-email", admin)
	var v struct {
		Version int64 `json:"version"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil {
		t.Fatal("settings read", got.Code, got.Body.String())
	}
	return v.Version
}

func adminPut(s *Server, path, cookie, csrf, body string) *httptest.ResponseRecorder {
	return adminProviderRequest(s, "PUT", path, cookie, csrf, body)
}

func adminDeleteBody(s *Server, path, cookie, csrf, body string) *httptest.ResponseRecorder {
	return adminProviderRequest(s, "DELETE", path, cookie, csrf, body)
}

// With console OIDC configured: an invitation only pre-provisions the
// user. Accepting the link issues no token, only a short claim cookie; the
// next OIDC sign-in creates the invited user with the invited role and team
// and links that identity, which later sign-ins resolve without JIT.
func TestInvitationSSOPreprovisionOIDCPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	t.Setenv("TEST_OWNERSHIP_DATABASE_URL", databaseURL)
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	s.SetStore(db, 0)
	gatewaytest.InitFederatedMFAAuthority(t, s)
	c := s.config.Load()
	for _, flag := range []string{"user_invitations", "invitation_email", "granular_rbac", "team_scoped_console", "team_management", "identity_management", "usage_analytics", "request_logs"} {
		c.Features[flag] = true
	}
	c.Admin.OIDC.SubjectUsers = map[string]string{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	team, err := db.CreateTeam(ctx, "SSO team", "sso-team")
	if err != nil {
		t.Fatal(err)
	}
	if !invitationSSOOnly(c) {
		t.Fatal("OIDC login configured must make invitations SSO-only")
	}
	issue := func(name, email string) string {
		token := "gw_invite_" + corekit.RandomHex(32)
		if _, _, err := db.CreateInvitationDelivered(ctx, "inv_"+corekit.RandomHex(12), name, "user", []string{team.ID}, nil, invitationDigest(token, true), time.Now().Add(time.Hour), "", 0, storeDelivery(email, true), "admin", "issue-"+name); err != nil {
			t.Fatal(err)
		}
		return token
	}
	claim := func(token string) *http.Cookie {
		w := adminProviderRequest(s, "POST", "http://localhost:8080/api/v1/admin/invitations/accept", "", "", `{"token":"`+token+`"}`)
		if w.Code != 202 || strings.Contains(w.Body.String(), "gw_console_") || !strings.Contains(w.Body.String(), "sso_required") {
			t.Fatal("SSO-only accept", w.Code, w.Body.String())
		}
		for _, ck := range w.Result().Cookies() {
			if ck.Name == invitationClaimCookie && ck.HttpOnly && ck.Secure {
				return ck
			}
		}
		t.Fatal("no claim cookie")
		return nil
	}
	login := func(code string, cookie *http.Cookie) *httptest.ResponseRecorder {
		handler := s.Handler()
		start := httptest.NewRecorder()
		handler.ServeHTTP(start, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil))
		location, _ := url.Parse(start.Header().Get("Location"))
		f.Nonce, f.Challenge = location.Query().Get("nonce"), location.Query().Get("code_challenge")
		r := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/callback?code="+code+"&state="+location.Query().Get("state"), nil)
		r.AddCookie(start.Result().Cookies()[0])
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	// No claim: an unknown subject is refused and nothing is created.
	f.Extra = map[string]any{"sub": "ana", "email": "ana@example.com", "email_verified": true}
	if w := login("no-claim", nil); w.Code != 401 {
		t.Fatal("unknown subject without a claim", w.Code)
	}
	// A claim whose verified e-mail differs from the invited address is
	// refused and the invitation stays pending.
	token := issue("Ana Invited", "ana@example.com")
	cookie := claim(token)
	f.Extra = map[string]any{"sub": "eve", "email": "eve@example.com", "email_verified": true}
	if w := login("wrong-mail", cookie); w.Code != 401 {
		t.Fatal("mismatched e-mail", w.Code)
	}
	// An e-mail the IdP sends but does not verify is refused too.
	f.Extra = map[string]any{"sub": "eve", "email": "ana@example.com", "email_verified": false}
	if w := login("unverified-mail", cookie); w.Code != 401 {
		t.Fatal("unverified e-mail", w.Code)
	}
	// A forged claim is refused.
	if w := login("forged", &http.Cookie{Name: invitationClaimCookie, Value: "AAAA" + cookie.Value[4:]}); w.Code != 401 {
		t.Fatal("forged claim", w.Code)
	}
	f.Extra = map[string]any{"sub": "ana", "email": "ana@example.com", "email_verified": true}
	w := login("claim", claim(token))
	if w.Code != 303 || w.Header().Get("Location") != "/ui" {
		t.Fatal("claimed sign-in", w.Code, w.Body.String())
	}
	cleared := false
	for _, ck := range w.Result().Cookies() {
		cleared = cleared || ck.Name == invitationClaimCookie && ck.MaxAge < 0
	}
	if !cleared {
		t.Fatal("the claim cookie must be cleared by the callback")
	}
	// The SSO-only token is stored under its own digest: an older binary's
	// plain lookup cannot redeem it.
	var plain int
	if err := testDBConn(t, ctx).QueryRow(ctx, `SELECT count(*) FROM gateway_console_invitations WHERE token_sha256=$1`, sha256Sum(token)).Scan(&plain); err != nil || plain != 0 {
		t.Fatal("SSO-only digest", plain, err)
	}
	users, err := db.ListConsoleUsers(ctx)
	if err != nil || len(users) != 1 || users[0].Role != "user" || len(users[0].TeamIDs) != 1 || users[0].TeamIDs[0] != team.ID || users[0].Name != "Ana Invited" {
		t.Fatal("invited user", users, err)
	}
	var origin string
	if err := testDBConn(t, ctx).QueryRow(ctx, `SELECT origin FROM gateway_federated_identities WHERE protocol='oidc' AND subject='ana'`).Scan(&origin); err != nil || origin != "invitation" {
		t.Fatal("federated link", origin, err)
	}
	// Single use, and later sign-ins resolve through the link without JIT.
	if w2 := adminProviderRequest(s, "POST", "http://localhost:8080/api/v1/admin/invitations/accept", "", "", `{"token":"`+token+`"}`); w2.Code != 410 {
		t.Fatal("replayed invitation", w2.Code, w2.Body.String())
	}
	if w := login("again", nil); w.Code != 303 {
		t.Fatal("returning invited user", w.Code, w.Body.String())
	}
	// Without invitation_email the link no longer signs in, even with JIT
	// on: each feature honors only the links it created.
	c.Features["invitation_email"] = false
	c.Features["federated_jit"] = true
	c.Admin.JIT = &config.JITProvisioning{AllowedEmailDomains: []string{"other.org"}}
	if w := login("flag-off", nil); w.Code != 401 {
		t.Fatal("invitation link honored by JIT", w.Code)
	}
	// And an approved JIT link is not revived by invitation_email alone.
	jitUser, _, err := db.CreateFederatedUser(ctx, "oidc", f.Server.URL, "jit-carl", "carl@other.org", "carl@other.org", false, 10, "jit-carl")
	if err != nil {
		t.Fatal(err)
	}
	current, err := db.GetActiveConsoleUser(ctx, jitUser)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateConsoleUser(ctx, jitUser, current.Name, "user", []string{team.ID}, current.Version, "admin", "jit-carl-team"); err != nil {
		t.Fatal(err)
	}
	f.Extra = map[string]any{"sub": "jit-carl"}
	if w := login("jit-on", nil); w.Code != 303 {
		t.Fatal("JIT link with JIT on", w.Code, w.Body.String())
	}
	c.Features["federated_jit"], c.Features["invitation_email"] = false, true
	if w := login("jit-off", nil); w.Code != 401 {
		t.Fatal("JIT link revived by invitation_email", w.Code)
	}
}

func storeDelivery(email string, sso bool) store.InvitationDelivery {
	return store.InvitationDelivery{Email: email, SSOOnly: sso}
}

// Over SAML: the claim cookie survives the IdP's cross-site POST, the
// first assertion creates the invited user and a refused claim neither
// creates a user nor spends the invitation.
func TestInvitationSSOPreprovisionSAMLPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	c := f.Server.config.Load()
	for _, flag := range []string{"user_invitations", "invitation_email", "granular_rbac", "team_scoped_console", "team_management", "identity_management", "usage_analytics", "request_logs", "federated_jit"} {
		c.Features[flag] = true
	}
	// JIT would admit any example.com e-mail: a refused claim must not
	// fall through to it.
	c.Admin.JIT = &config.JITProvisioning{AllowedEmailDomains: []string{"example.com"}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	team, err := f.DB.CreateTeam(ctx, "SAML invite team", "saml-invite-team")
	if err != nil {
		t.Fatal(err)
	}
	if !invitationSSOOnly(c) {
		t.Fatal("SAML login configured must make invitations SSO-only")
	}
	token := "gw_invite_" + corekit.RandomHex(32)
	if _, _, err := f.DB.CreateInvitationDelivered(ctx, "inv_"+corekit.RandomHex(12), "Bia Invited", "team_viewer", []string{team.ID}, nil, invitationDigest(token, true), time.Now().Add(time.Hour), "", 0, storeDelivery("bia@example.com", true), "admin", "issue-bia"); err != nil {
		t.Fatal(err)
	}
	accept := f.Do(t, "POST", "/api/v1/admin/invitations/accept", strings.NewReader(`{"token":"`+token+`"}`))
	var claim *http.Cookie
	for _, ck := range accept.Result().Cookies() {
		if ck.Name == invitationClaimCookie && ck.SameSite == http.SameSiteNoneMode && ck.Secure && ck.HttpOnly {
			claim = ck
		}
	}
	if accept.Code != 202 || claim == nil {
		t.Fatal("SAML SSO-only accept", accept.Code, accept.Body.String())
	}
	before, _ := f.DB.ListConsoleUsers(ctx)
	callback := func(nameID, email string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		flow, relay, requestID := f.Start(t)
		attributes := map[string][]string{}
		if email != "" {
			attributes["email"] = []string{email}
		}
		form := url.Values{"SAMLResponse": {f.WithAttributes(t, requestID, nameID, attributes)}, "RelayState": {relay}}
		return f.Do(t, "POST", "/api/v1/admin/saml/callback", strings.NewReader(form.Encode()), append([]*http.Cookie{flow}, cookies...)...)
	}
	// A mismatched e-mail attribute is refused, keeps the invitation and
	// creates no JIT user.
	if w := callback("bia-saml", "other@example.com", claim); w.Code != 403 || strings.Contains(w.Body.String(), "jit_pending") {
		t.Fatal("mismatched SAML e-mail", w.Code, w.Body.String())
	}
	if mid, _ := f.DB.ListConsoleUsers(ctx); len(mid) != len(before) {
		t.Fatal("a refused claim created a user")
	}
	w := callback("bia-saml", "bia@example.com", claim)
	if w.Code != http.StatusSeeOther {
		t.Fatal("claimed SAML sign-in", w.Code, w.Body.String())
	}
	session := gatewaytest.SAMLSessionCookie(t, w)
	if check := f.Do(t, "GET", "/api/v1/admin/session", nil, session); check.Code != 200 || !strings.Contains(check.Body.String(), `"role":"team_viewer"`) {
		t.Fatal("invited SAML session", check.Code, check.Body.String())
	}
	after, _ := f.DB.ListConsoleUsers(ctx)
	if len(after) != len(before)+1 {
		t.Fatal("exactly one user must be created", len(before), len(after))
	}
	// A returning sign-in resolves through the link, with no claim.
	if w := callback("bia-saml", ""); w.Code != http.StatusSeeOther {
		t.Fatal("returning SAML invitee", w.Code, w.Body.String())
	}
}
