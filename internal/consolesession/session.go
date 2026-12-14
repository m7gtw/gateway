// Package consolesession holds the console session as the gateway resolved
// it for a request: who signed in, with which role and teams, and what the
// request's own checks decided about its organization reads. It is data
// only. The gateway builds and verifies a session; the modules that are
// handed one read it.
package consolesession

// Session is one console session.
type Session struct {
	CustomRoleID      string
	CustomPermissions []string
	CSRF              string
	Role              string
	// Bearer marks an admin API call authenticated by the shared token in
	// the Authorization header instead of a console cookie.
	Bearer  bool
	UserID  string
	TeamIDs []string
	// AdminTeamIDs narrows team key administration under membership_roles.
	AdminTeamIDs []string
	// OrganizationID is set for an organization admin: the session
	// is then a team administrator over every team of that organization.
	OrganizationID string
	// CredentialID and CredentialAccess identify a scoped customer
	// credential; its audit actor is the credential ID.
	CredentialID     string
	CredentialAccess string
	// KeyID is set when the session is a console user's identity taken
	// from a key bound to them (the gateway's own MCP tools), not a
	// sign-in: it carries no CSRF token, so it runs no write route.
	KeyID string
	// MFAMethod is the native factor that completed this session.
	MFAMethod string
	// The original first-factor marker, expiry and native epoch let an MFA
	// change reissue this same session without inventing a new identity.
	NativeInner   string
	SessionExpiry int64
	NativeEpoch   int64
	// OrganizationReads and OrganizationWhole are decided once per request
	// (requireSession, organizationReader): the session reads recorded
	// data through the organization on the row, and reads that
	// organization whole.
	OrganizationReads bool
	OrganizationWhole bool
	// PlanDroppedTeams are the organization's teams of now that their own
	// plan left out of this route: never read through the organization.
	PlanDroppedTeams []string
	// FormerTeams are the teams that left the session's organization,
	// loaded only when it reads the organization but not whole (a team of
	// now was left out by its plan): the lists then reach what each of
	// them recorded there, team by team.
	FormerTeams []string
}
