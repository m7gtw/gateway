package gateway

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Content visibility. What a person reads of
// captured content follows the permissions of their role, as a ladder: the
// top role holds every content permission and each role below holds fewer.
// The five permissions are ordinary console permissions: built-in roles
// bundle them (consolePermissions), a custom role ceiling keeps or withholds
// each one, and contentAccessFor is the only place that turns them into
// what a session may read of one team. Every surface that shows captured
// content (the reveal, the media read, the evaluation screens, the review
// queue, the session transcript, the dataset import, judge reasoning on a
// result, the structural items of a span) asks it and nothing else.
const (
	// permContentStructure: records' metadata and the structural items of a
	// span (counts and shapes, never text).
	permContentStructure = "content_structure:read"
	// permContentSent: the sent view (the request after the input
	// guardrails) and the answer, as text.
	permContentSent = "content_sent:read"
	// permContentReasoning: the model's reasoning, captured apart.
	permContentReasoning = "content_reasoning:read"
	// permContentMedia: captured images and audio.
	permContentMedia = "content_media:read"
	// permContentReceived: the received view, the request as the client
	// sent it, before any guardrail masked it.
	permContentReceived = "content_received:read"
)

// contentPermissions lists the five, lowest first.
var contentPermissions = []string{permContentStructure, permContentSent, permContentReasoning, permContentMedia, permContentReceived}

// contentAccess is what a session may read of one team's captured content.
type contentAccess = consolesession.ContentAccess

// contentAccessFor is the single rule. It reads the session's effective
// permissions (its role's bundle under its custom ceiling, if any), never a
// role name, and narrows them to one team:
//
//   - a session whose role is scoped to teams reads only its own teams, so
//     an organization admin never leaves its organization and no grant
//     reaches a team outside them;
//   - with membership_roles, a team the session belongs to without
//     administering it gives the member's share only (structure);
//   - a content:read grant, given to a named user by another administrator
//     for some teams, carries all five permissions for those teams. It is the
//     explicit way to read the received view below the top role; a custom
//     ceiling is a restriction and is never raised by it;
//   - the received view is shown to a named person only: a session of a
//     shared token is audited as that token, which names nobody, so it
//     reads what its role gives except the request as the client sent it.
func contentAccessFor(c *config.Config, session adminSession, grant *store.ContentReader, team string) contentAccess {
	if team == "" {
		return contentAccess{}
	}
	global := corekit.ConsoleRoleGlobal(session.Role)
	member := corekit.ContainsString(session.TeamIDs, team)
	// A team outside the session: nothing, except for an organization
	// administrator reading what was recorded in its organization, who
	// holds over it the permissions of its role (under its custom ceiling,
	// like every other read), as over the teams it administers. The team
	// is only ever named here by a record the session's reader scope
	// returned (recordScope), so this never reaches what the team records
	// in another organization.
	if !global && !member && !session.OrganizationReads {
		return contentAccess{}
	}
	perms := effectiveConsolePermissions(session)
	a := contentAccess{Structure: perms[permContentStructure], Sent: perms[permContentSent], Reasoning: perms[permContentReasoning], Media: perms[permContentMedia], Received: perms[permContentReceived]}
	if !global && !member {
		// The organization path ends here: a content:read grant names
		// teams, and a grant for a team outside the session gives
		// nothing (it never did), whatever organization the team is in.
		if session.UserID == "" || session.Bearer || session.CredentialID != "" {
			a.Received = false
		}
		return a
	}
	if !global && member && c.Features["membership_roles"] && !corekit.ContainsString(session.AdminTeamIDs, team) {
		a = contentAccess{Structure: a.Structure}
	}
	named := session.UserID != "" && !session.Bearer && session.CredentialID == ""
	if !named {
		a.Received = false
		return a
	}
	if grant != nil && session.CustomRoleID == "" && grant.UserID == session.UserID && (grant.AllTeams || corekit.ContainsString(grant.Teams, team)) {
		a = contentAccess{Structure: true, Sent: true, Reasoning: true, Media: true, Received: true}
	}
	return a
}

// contentTeams lists the teams of which the session reads what need asks
// for: every team (all) for a gateway-wide role that holds it, else the
// teams of the session and of its grant that pass contentAccessFor.
func contentTeams(c *config.Config, session adminSession, grant *store.ContentReader, need func(contentAccess) bool) (bool, []string) {
	if corekit.ConsoleRoleGlobal(session.Role) {
		// A gateway-wide role reads every team alike; "*" is no team's ID.
		if need(contentAccessFor(c, session, nil, "*")) {
			return true, []string{}
		}
		if grant == nil {
			return false, []string{}
		}
		if grant.AllTeams {
			return need(contentAccessFor(c, session, grant, "*")), []string{}
		}
	}
	seen, out := map[string]bool{}, []string{}
	global := corekit.ConsoleRoleGlobal(session.Role)
	candidates := append([]string{}, session.TeamIDs...)
	if grant != nil {
		candidates = append(candidates, grant.Teams...)
	}
	for _, team := range candidates {
		// For a scoped session only its own teams enter the list as
		// teams: a team outside it (named by a grant) would be read as
		// that team's rows of whatever organization it is in now.
		if !seen[team] && (global || corekit.ContainsString(session.TeamIDs, team)) && need(contentAccessFor(c, session, grant, team)) {
			out = append(out, team)
		}
		seen[team] = true
	}
	sort.Strings(out)
	// What was recorded in an organization administrator's organization,
	// whichever team recorded it: the same permissions, asked of no team
	// in particular (no team's ID holds ":").
	if session.OrganizationWhole && need(contentAccessFor(c, session, nil, store.OrganizationScope(session.OrganizationID))) {
		out = append(out, store.OrganizationScope(session.OrganizationID))
	}
	return false, out
}

// contentGrant reads the session user's content:read grant, nil when it has
// none or cannot use one. A storage failure is an error: the caller refuses
// rather than deciding without it.
func (s *Server) contentGrant(ctx context.Context, session adminSession) (*store.ContentReader, error) {
	if s.store == nil || session.UserID == "" || session.Bearer || session.CredentialID != "" || session.CustomRoleID != "" {
		return nil, nil
	}
	lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	g, err := s.store.ContentReaderGrant(lctx, session.UserID)
	if errors.Is(err, store.ErrContentReaderNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// contentLadder is the built-in bundles, for the API and the console: which
// content permissions each built-in role holds.
func contentLadder() []map[string]any {
	out := []map[string]any{}
	for _, role := range []string{"admin", "org_admin", "team_admin", "operator", "team_viewer", "user", "viewer"} {
		session := adminSession{Role: role}
		if role == "org_admin" {
			// As at login: a team administrator bound to an organization.
			session = adminSession{Role: "team_admin", OrganizationID: "organization"}
		}
		perms := effectiveConsolePermissions(session)
		held := []string{}
		for _, p := range contentPermissions {
			if perms[p] {
				held = append(held, p)
			}
		}
		scope := "own teams"
		switch {
		case role == "org_admin":
			scope = "teams of its organization"
		case corekit.ConsoleRoleGlobal(role):
			scope = "every team"
		}
		out = append(out, map[string]any{"role": role, "scope": scope, "permissions": held})
	}
	return out
}
