package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

var invitationToken = lazyregexp.New(`^gw_invite_[a-f0-9]{64}$`)
var invitationID = lazyregexp.New(`^inv_[a-f0-9]{24}$`)

func (s *Server) invitationsEnabled(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	session, ok := s.consoleUsersEnabled(w, r, write)
	if !ok {
		return session, false
	}
	if !s.current(r).Features["user_invitations"] {
		problem(w, 404, "feature_disabled", "User invitations are disabled")
		return session, false
	}
	return session, true
}

type invitationInput struct {
	Name          string             `json:"name"`
	Role          string             `json:"role"`
	TeamIDs       []string           `json:"team_ids"`
	Memberships   []store.Membership `json:"memberships"`
	ExpiresInHour int                `json:"expires_in_hours"`
	// Email sends the invitation over SMTP (invitation_email).
	Email string `json:"email,omitempty"`
	// OrganizationID places the invited user in an organization
	// (organization_admins; a global administrator, single invitations
	// only). An organization admin's invitations always join its own.
	OrganizationID *string `json:"organization_id,omitempty"`
}

// prepareInvitation applies the same role, team and membership rules as direct
// user creation; bulk import calls it per row to report row-level errors.
func (s *Server) prepareInvitation(r *http.Request, in invitationInput) (string, map[string]string, string) {
	rec := &problemRecorder{header: http.Header{}}
	name, valid := s.validateConsoleUser(rec, r, in.Name, in.Role, in.TeamIDs)
	if !valid {
		return "", nil, rec.message()
	}
	roles, valid := s.membershipRoles(rec, r, in.Role, in.TeamIDs, in.Memberships)
	if !valid {
		return "", nil, rec.message()
	}
	if in.ExpiresInHour < 1 || in.ExpiresInHour > 168 {
		return "", nil, "expires_in_hours must be 1–168"
	}
	// An organization admin invites only team-scoped roles into its
	// organization's teams; the store checks the teams again.
	if session, _ := s.readSession(r); session.OrganizationID != "" {
		if !corekit.ScopedConsoleRole(in.Role) {
			return "", nil, "an organization admin invites only team-scoped roles"
		}
		for _, team := range in.TeamIDs {
			if !slices.Contains(session.TeamIDs, team) {
				return "", nil, "team " + team + " is outside your organization"
			}
		}
	}
	if in.Role == "org_admin" {
		// An organization admin is created directly by a global administrator.
		return "", nil, "org_admin is not invitable; create the user directly"
	}
	return name, roles, ""
}

func (s *Server) createInvitation(w http.ResponseWriter, r *http.Request) {
	session, ok := s.invitationsEnabled(w, r, true)
	if !ok {
		return
	}
	var in invitationInput
	if !decodeIdentity(w, r, &in) {
		return
	}
	c := s.current(r)
	email := ""
	if in.Email != "" {
		if !c.Features["invitation_email"] {
			problem(w, 400, "invalid_invitation", "E-mail delivery requires invitation_email")
			return
		}
		var valid bool
		if email, valid = bareAddress(in.Email); !valid {
			problem(w, 400, "invalid_invitation", "email must be one address without a display name")
			return
		}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), invitationEmailTimeout+5*time.Second)
	defer cancel()
	if c.Features["invitation_email"] && (in.ExpiresInHour == 0 || email != "") {
		settings, _, source, _, err := s.invitationDelivery(ctx)
		if err != nil && source != "console" {
			s.fail(w, r, 503, "storage_unavailable", "Invitation e-mail settings unavailable", err)
			return
		}
		if email != "" && (source == "none" || err != nil) {
			problem(w, 409, "invitation_email_not_configured", "Configure invitation e-mail before sending invitations by e-mail")
			return
		}
		if in.ExpiresInHour == 0 {
			in.ExpiresInHour = config.DefaultInvitationExpiryHours
			if source != "none" && err == nil {
				in.ExpiresInHour = settings.ExpiryHours()
			}
		}
	}
	name, roles, reason := s.prepareInvitation(r, in)
	if reason != "" {
		problem(w, 400, "invalid_invitation", reason)
		return
	}
	if in.OrganizationID != nil {
		placed, ok := s.userOrganizationContext(w, r.WithContext(ctx), session, in.Role, in.OrganizationID)
		if !ok {
			return
		}
		ctx = placed
	}
	delivery := store.InvitationDelivery{Email: email, SSOOnly: invitationSSOOnly(c)}
	inv, token, err := s.issueInvitation(ctx, name, in, roles, delivery, corekit.ConsoleActor(session), requestIDOf(r))
	if err != nil {
		s.invitationProblem(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if email == "" {
		corekit.WriteJSON(w, 201, map[string]any{"invitation": inv, "token": token, "accept_path": "/ui/#invite=" + token})
		return
	}
	// The link goes only to the invitee: the administrator never receives
	// the token of an e-mailed invitation.
	class, err := s.emailInvitation(ctx, inv, token, corekit.ConsoleActor(session), requestIDOf(r))
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Invitation delivery could not be recorded", err)
		return
	}
	if class != "" {
		// gateway:problem-policy emailInvitation logged the classified SMTP failure and revoked the invitation
		problem(w, 502, "invitation_email_failed", "The invitation e-mail could not be delivered ("+class+"); the invitation was revoked")
		return
	}
	now := time.Now()
	inv.EmailedAt = &now
	corekit.WriteJSON(w, 201, map[string]any{"invitation": inv, "emailed": true})
}

func (s *Server) issueInvitation(ctx context.Context, name string, in invitationInput, roles map[string]string, delivery store.InvitationDelivery, actor, requestID string) (store.Invitation, string, error) {
	token := "gw_invite_" + corekit.RandomHex(32)
	inv, _, err := s.store.CreateInvitationDelivered(ctx, "inv_"+corekit.RandomHex(12), name, in.Role, in.TeamIDs, roles, invitationDigest(token, delivery.SSOOnly), time.Now().Add(time.Duration(in.ExpiresInHour)*time.Hour), "", 0, delivery, actor, requestID)
	return inv, token, err
}

func (s *Server) invitationProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 400, "invalid_team", "Invitations require active teams")
	case errors.Is(err, store.ErrOrganizationScope):
		problem(w, 403, "organization_forbidden", "An invitation of an organization has a team-scoped role and only that organization's teams")
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "invitation_collision", "Generated invitation collision; retry")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Invitation could not be saved", err)
	}
}

func (s *Server) listInvitations(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.invitationsEnabled(w, r, false); !ok {
		return
	}
	status := r.URL.Query().Get("status")
	if status != "" && status != "pending" && status != "all" {
		problem(w, 400, "invalid_filter", "status must be pending or all")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListInvitations(ctx, status == "all")
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Invitations unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"data": items, "limit": 200})
}

func (s *Server) revokeInvitation(w http.ResponseWriter, r *http.Request) {
	session, ok := s.invitationsEnabled(w, r, true)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !invitationID.MatchString(id) {
		problem(w, 400, "invalid_invitation", "Invalid invitation ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.RevokeInvitation(ctx, id, corekit.ConsoleActor(session), requestIDOf(r)); errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "invitation_not_found", "Pending invitation not found")
		return
	} else if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Invitation could not be revoked", err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) boundedAcceptInvitation(w http.ResponseWriter, r *http.Request) {
	s.boundedPublicBody(w, r, 1024, s.acceptInvitation)
}

// acceptInvitation is the only unauthenticated console write besides login.
// It creates the named user and returns that user's console token once; the
// administrator who issued the invitation never sees it.
func (s *Server) acceptInvitation(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["console_users"] || !c.Features["user_invitations"] {
		problem(w, 404, "feature_disabled", "User invitations are disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Console user storage unavailable", errNoStorage)
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || !invitationToken.MatchString(in.Token) {
		problem(w, 400, "invalid_request", "Invalid invitation token")
		return
	}
	inviteDigest := sha256.Sum256([]byte(in.Token))
	secret := "gw_console_" + corekit.RandomHex(32)
	userDigest := sha256.Sum256([]byte(secret))
	roleEnabled := func(role string) bool {
		return roleAvailable(c, role)
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if corekit.OrganizationAdminsEnabled(s.current(r)) {
		// An organization admin's invitation is accepted only while the mode is on.
		ctx = store.WithOrganizationAdmins(ctx)
	}
	user, err := s.store.AcceptInvitation(ctx, inviteDigest[:], userDigest[:], roleEnabled, requestIDOf(r))
	// An SSO-only invitation is stored under a separate digest: look
	// it up only when the ordinary token matched nothing.
	ssoDigest, ssoPending := invitationDigest(in.Token, true), false
	if errors.Is(err, store.ErrInvitationInvalid) {
		if ok, e := s.store.PendingSSOInvitation(ctx, ssoDigest); e != nil {
			err = e
		} else {
			ssoPending = ok
		}
	}
	switch {
	case errors.Is(err, store.ErrInvitationInvalid) && !ssoPending:
		problem(w, 410, "invitation_invalid", "This invitation is invalid, already used, revoked or expired")
	case errors.Is(err, store.ErrInvitationSSOOnly) || ssoPending:
		// The invitation only pre-provisions an SSO user: bind this
		// browser to it for the next federated sign-in, and issue no token.
		if !c.Features["invitation_email"] {
			problem(w, 409, "invitation_sso_unavailable", "This invitation needs single sign-on, which is not available; ask an administrator for a new invitation")
			return
		}
		claimDigest := ssoDigest
		if !ssoPending {
			claimDigest = inviteDigest[:]
		}
		claim, err := sealInvitationClaim(c, claimDigest, time.Now())
		if err != nil {
			s.fail(w, r, 503, "session_key_unavailable", "Invitation could not be prepared", err)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: invitationClaimCookie, Value: claim, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, MaxAge: int(invitationClaimTTL.Seconds())}) // #nosec G124 -- Secure and HttpOnly; SameSite=None because the IdP returns by a cross-site POST
		w.Header().Set("Cache-Control", "no-store")
		corekit.WriteJSON(w, 202, map[string]any{"sso_required": true, "expires_in_seconds": int(invitationClaimTTL.Seconds())})
	case errors.Is(err, store.ErrInvitationRoleDisabled):
		problem(w, 409, "role_disabled", "The invited role is no longer enabled; ask an administrator for a new invitation")
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 409, "team_unavailable", "An invited team is no longer active; ask an administrator for a new invitation")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Invitation could not be accepted", err)
	default:
		w.Header().Set("Cache-Control", "no-store")
		corekit.WriteJSON(w, 201, map[string]any{"user": map[string]any{"id": user.ID, "name": user.Name, "role": user.Role}, "secret": secret})
	}
}

// roleAvailable mirrors validateConsoleUser's role and scoped-flag checks for
// paths that have no admin session (acceptance) or report per row (bulk).
func roleAvailable(c *config.Config, role string) bool {
	if !consoleRoleEnabled(c, role) {
		return false
	}
	if (role == "team_viewer" || role == "user") && !c.Features["team_scoped_console"] {
		return false
	}
	return role != "team_admin" || c.Features["team_admin_console"]
}

// problemRecorder captures the message a validator would have written so one
// set of rules can serve both single requests and per-row bulk results.
type problemRecorder struct {
	header http.Header
	body   strings.Builder
	status int
}

func (p *problemRecorder) Header() http.Header         { return p.header }
func (p *problemRecorder) Write(b []byte) (int, error) { return p.body.Write(b) }
func (p *problemRecorder) WriteHeader(status int)      { p.status = status }
func (p *problemRecorder) message() string {
	var v struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(p.body.String()), &v) == nil && v.Error.Message != "" {
		return v.Error.Message
	}
	return "invalid row"
}

func sha256Sum(value string) []byte {
	digest := sha256.Sum256([]byte(value))
	return digest[:]
}
