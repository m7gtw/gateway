package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/eehooks"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) organizationRoutes(mux *http.ServeMux) {
	for _, route := range eehooks.OrganizationAdminRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	for _, route := range eehooks.OrganizationRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
}

var organizationRef = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)

func (s *Server) organizationProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "organization_not_found", "Organization or team not found")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Reload and retry with the current version")
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "organization_exists", "An organization with this name already exists")
	case errors.Is(err, store.ErrIdentityDeclared):
		problem(w, 409, "organization_declared", "Declared in YAML; change it there")
	case errors.Is(err, store.ErrOrganizationProtected):
		problem(w, 409, "organization_protected", "The default organization cannot be deleted")
	case errors.Is(err, store.ErrOrganizationInUse):
		problem(w, 409, "organization_in_use", "Move or delete its teams first")
	case errors.Is(err, store.ErrTeamForeignMembers):
		problem(w, 409, "team_has_organization_members", "Members of the team belong to its current organization; remove them from the team first")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Organization storage unavailable", err)
	}
}

func writeOrganizationJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	// gateway:problem-logged callers own failure causes before this JSON serialization primitive
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// recordedScope resolves ?team= and ?organization= of a read of recorded
// usage (Usage and Analytics totals, the daily rollups, cost and budget
// charge reports, the request log and its export) into the store's Team
// filter (store.teamPredicate).
//
// A request belongs to the organization it ran in, so there are two ways
// to reach it. A team role, and a global role that names a team, follow
// the team: its rows of its current organization (scopedTeam). An
// organization administrator reads through the organization on the row:
// what was recorded in its organization, also by a team that has since
// moved to another one. That is the session's own route permission (the
// same analytics, valuation and log routes, under the same custom-role
// ceiling), exercised over the rows stamped with its organization, never a
// membership of the team: for this reader ?team= only narrows its
// organization's rows, so a team that was never there answers with
// nothing, and what a former team records elsewhere is never reached.
// ?organization= (its own only) reads the whole organization, where the
// by-team ranking lists the teams that left. Feature plans narrow it to
// the teams whose plan includes the route (see below).
func recordedScope(w http.ResponseWriter, r *http.Request, c *config.Config, session adminSession) (string, bool) {
	q := r.URL.Query()
	team := q.Get("team")
	own := session.OrganizationID
	if own == "" || !corekit.OrganizationAdminsEnabled(c) {
		return scopedTeam(w, session, team)
	}
	if len(q["team"]) > 1 || team != "" && !corekit.SafeIdentityID.MatchString(team) {
		problem(w, 400, "invalid_filter", "team must be one team ID")
		return "", false
	}
	reads, whole := organizationReader(c, r, session)
	if !reads || !whole {
		// Feature plans (feature_plan_entitlements). A team of now is read
		// under its own plan: the session already holds only the teams
		// whose plan includes this route. What a team recorded here before
		// it left is governed by this organization's plan (reads); without
		// it the path is closed. The organization is read whole only when
		// that plan admits the route and no team of now was left out.
		if len(q["organization"]) > 0 {
			problem(w, 403, "entitlement_forbidden", "The organization's plan, or the plan of one of its teams, does not include this operation")
			return "", false
		}
		if access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights); reads && team != "" && !corekit.ContainsString(session.TeamIDs, team) && (access == nil || !corekit.ContainsString(access.dropped, team)) {
			return store.RecordedTeamFilter(own, team), true
		}
		team, ok := scopedTeam(w, session, team)
		if !ok {
			return "", false
		}
		return store.RecordedTeamFilter(own, team), true
	}
	if named := q["organization"]; len(named) > 0 {
		if len(named) != 1 || named[0] != own {
			problem(w, 403, "organization_forbidden", "This organization is outside the session")
			return "", false
		}
		if team == "" {
			return store.OrganizationTeamFilter(own), true
		}
		return store.RecordedTeamFilter(own, team), true
	}
	if team == "" {
		// No team named: the session's first team, as for a team role.
		if len(session.TeamIDs) == 0 {
			return store.OrganizationTeamFilter(own), true
		}
		team = session.TeamIDs[0]
	}
	return store.RecordedTeamFilter(own, team), true
}

// organizationReader says whether the session reads recorded data through
// the organization on the row for this route (reads), and whether it reads
// that organization whole. It is an organization administrator in
// multi-tenant mode. With feature plans its organization's own plan must
// include what the route needs (rows belong to the organization they were
// recorded in, so that plan governs them), and the organization is read
// whole only when none of its teams of now was left out of the route by
// the team's plan.
func organizationReader(c *config.Config, r *http.Request, session adminSession) (reads, whole bool) {
	if session.OrganizationID == "" || !corekit.OrganizationAdminsEnabled(c) {
		return false, false
	}
	access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights)
	if access == nil {
		return true, true
	}
	return access.organizationReads, access.organizationReads && !access.teamsDropped
}

// readerScope is the session's reader scope over recorded data (captures,
// spans, traces, evaluation results, runs, comments, request log rows,
// receipts): nil for a gateway-wide role, else the session's teams, and for
// an organization administrator also its organization
// (store.OrganizationScope), so it keeps reading what a team recorded there
// after the team moved away. Reads only: a write takes the session's teams.
func readerScope(session adminSession) []string {
	if !corekit.ScopedConsoleRole(session.Role) {
		return nil
	}
	return withOrganizationScope(session, session.TeamIDs)
}

// withOrganizationScope adds the session's organization to a list of its
// teams when it reads that organization whole. When a team of now was left
// out by its plan the organization is not read whole (that team's rows
// carry the same organization): what each team that left recorded there is
// added team by team instead (store.OrganizationTeamScope), so the plan of
// a team that stays never closes the path to one that left.
func withOrganizationScope(session adminSession, teams []string) []string {
	scope := append([]string{}, teams...)
	if session.OrganizationWhole {
		return append(scope, store.OrganizationScope(session.OrganizationID))
	}
	if session.OrganizationReads {
		for _, team := range session.FormerTeams {
			scope = append(scope, store.OrganizationTeamScope(session.OrganizationID, team))
		}
	}
	return scope
}

// readerTeamScope is the reader scope narrowed to one named team: the team
// itself for a team of the session, and for an organization administrator
// naming any other team, that team's rows of its organization
// (store.OrganizationTeamScope): a team that left reads as what it recorded
// there, and a team that was never there reads as nothing. false: the
// session may not name the team.
func readerTeamScope(session adminSession, team string) ([]string, bool) {
	if !corekit.ScopedConsoleRole(session.Role) || corekit.ContainsString(session.TeamIDs, team) {
		return []string{team}, true
	}
	// A team of the organization that its own plan left out of this route
	// stays out: the organization's plan governs what a team recorded
	// before it left, not a team that is still here.
	if session.OrganizationReads && corekit.SafeIdentityID.MatchString(team) && !corekit.ContainsString(session.PlanDroppedTeams, team) {
		return []string{store.OrganizationTeamScope(session.OrganizationID, team)}, true
	}
	return nil, false
}

// namedReaderScope narrows a reader scope to a team the request names: the
// scope itself for a reader of every team (the read narrows by the name),
// the team when the scope holds it, and for an organization administrator
// whose scope reads its organization, a team outside its teams as that
// team's rows of the organization. false: the session may not name it.
func namedReaderScope(session adminSession, scope []string, team string) ([]string, bool) {
	if scope == nil {
		return nil, true
	}
	if !corekit.SafeIdentityID.MatchString(team) {
		return nil, false
	}
	if corekit.ContainsString(scope, team) {
		return []string{team}, true
	}
	if corekit.ContainsString(session.TeamIDs, team) {
		return nil, false
	}
	return readerTeamScope(session, team)
}

// recordScope is the scope under which the records of one team are fetched
// once a list has shown them to the session: the team for one of its
// teams, the team's rows of the session's organization for any other (an
// organization administrator who was shown a row recorded there), and
// nothing otherwise. It never follows a team outside the session to what
// that team records elsewhere.
func recordScope(session adminSession, team string) []string {
	scope, ok := readerTeamScope(session, team)
	if !ok {
		return []string{}
	}
	return scope
}

// organizationFilter turns ?organization= into the team filter that selects
// the rows of that organization. It never widens a scoped session: a team
// role already has its team fixed and cannot ask for an organization. A
// team value recordedScope already resolved against the organization (so
// no longer the request's own ?team=) is kept as it is.
func organizationFilter(w http.ResponseWriter, q url.Values, c *config.Config, team string) (string, bool) {
	org := q.Get("organization")
	if len(q["organization"]) == 0 || strings.HasPrefix(team, "org:") && team != q.Get("team") {
		return team, true
	}
	if c == nil || !c.Features["organizations"] {
		problem(w, 400, "invalid_filter", "organization filter requires the organizations flag")
		return "", false
	}
	if len(q["organization"]) != 1 || !organizationRef.MatchString(org) || strings.Contains(org, ":") {
		problem(w, 400, "invalid_filter", "organization must be one organization ID")
		return "", false
	}
	if team != "" {
		problem(w, 400, "invalid_filter", "Use team or organization, not both")
		return "", false
	}
	return store.OrganizationTeamFilter(org), true
}

// restrictKeyToOrganization applies the organization model ceiling after the
// key, its groups and the team policy. Scopes and MCP group grants are not
// models, so they are left as the team policy shaped them.
func restrictKeyToOrganization(k *config.Key, ceiling []string) *config.Key {
	result := *k
	result.AllowedModels = intersectModels(k.AllowedModels, ceiling)
	return &result
}

// recordedOrganization is the organization a row written outside the
// request path (an experiment run, an evaluation result, a judge run's
// span, a replay link) records for its team: the team's organization with
// organizations on, and none with the flag off. That is what the request
// path writes on a request log row and its spans, so every recorded row of
// a team says the same thing: turning the flag on later and moving the
// team treats its earlier runs, results and requests alike (none of them
// names an organization, so all of them stay with the team).
func (s *Server) recordedOrganization(ctx context.Context, team string) (string, error) {
	if s.store == nil || team == "" || !s.config.Load().Features["organizations"] {
		return "", nil
	}
	return s.store.TeamOrganization(ctx, team)
}

// intersectModels lists what both a key's models and a ceiling allow. Either
// side may hold "*" or a "prefix/*" entry, matched as config.AllowsModel
// matches a request, so of each pair the narrower entry is kept: the
// ceiling's entries the key covers ("*" or "groq/*" over "groq/llama"),
// then the key's entries the ceiling covers ("groq/llama", or the narrower
// "groq/eu/*", under "groq/*"). Listing only the ceiling's side would drop a
// key that names one model of a prefix its organization allows. Every kept
// entry is covered by an entry of each side, so the result is never wider
// than the ceiling or the key.
func intersectModels(key, ceiling []string) []string {
	out := []string{}
	covers := func(entries []string, model string) bool {
		return slices.ContainsFunc(entries, func(entry string) bool { return config.AllowsModel(entry, model) })
	}
	for _, model := range ceiling {
		if covers(key, model) {
			out = append(out, model)
		}
	}
	for _, model := range key {
		if !slices.Contains(out, model) && covers(ceiling, model) {
			out = append(out, model)
		}
	}
	return out
}
