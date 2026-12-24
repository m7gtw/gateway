package gateway

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

type scopedFeatureKey struct{}
type scopedFeatureRights struct {
	teams map[string]map[string]bool
	// organization holds the rights of the plan of an organization
	// administrator's own organization (nil for any other session), and
	// organizationReads says that plan includes everything this route
	// needs: the reads made through the organization on the row are
	// governed by it. teamsDropped: a team of the session was left out of
	// this route by its own plan, so the organization is not read whole.
	organization      map[string]bool
	organizationReads bool
	teamsDropped      bool
	// dropped are those teams: a team of now is read under its own plan,
	// so the organization's plan never opens it.
	dropped []string
}

// organizationFeatureReader reads an organization's own plan.
type organizationFeatureReader interface {
	OrganizationFeatureRights(context.Context, config.PlanEntitlementsConfig, string) (map[string]bool, error)
}

type scopedPlanReader interface {
	ScopedPlanRights(context.Context, config.PlanEntitlementsConfig, []string, string) (map[string][]string, map[string]bool, error)
}

func scopedReadFeatures(r *http.Request) []string {
	permission := controlRoutePermissions[r.Pattern]
	rights := []string{}
	if strings.HasPrefix(r.Pattern, "GET ") {
		switch permission {
		case "analytics:read":
			rights = append(rights, "usage_analytics")
		case "logs:read":
			rights = append(rights, "usage_analytics", "request_logs")
		}
	}
	// Review is part of the evals product of a team plan.
	if strings.HasPrefix(permission, "reviews:") || strings.HasPrefix(permission, "review_queues:") {
		rights = append(rights, "evals")
	}
	for _, resource := range []string{"evals", "vector_stores", "batches", "fine_tuning", "containers"} {
		if strings.HasPrefix(permission, resource+":") {
			rights = append(rights, resource)
		}
	}
	// Every Topics route, read or write, is part of the team's
	// plan.
	if strings.HasPrefix(r.Pattern, "GET /api/admin/topics") || strings.Contains(r.Pattern, " /api/admin/topics/") {
		rights = append(rights, topicsFlag)
	}
	// Route experiments and the insights are rights of their own.
	if strings.Contains(r.Pattern, " /api/admin/route-experiments") {
		rights = append(rights, routeExperimentsFlag)
	}
	if strings.Contains(r.Pattern, " /api/admin/insights/") {
		rights = append(rights, failureInsightsFlag)
	}
	// Custom dashboards are a plan right of their own; a widget's
	// data is read through its source's route, whose rights apply too.
	if strings.HasSuffix(r.Pattern, " /api/admin/dashboards") || strings.Contains(r.Pattern, " /api/admin/dashboards/") || strings.Contains(r.Pattern, " /api/admin/dashboard-widgets") {
		rights = append(rights, "usage_analytics", config.CustomDashboardsFlag)
	}
	switch r.Pattern {
	case "POST /api/admin/valuation/revalue/preview", "POST /api/admin/valuation/revalue":
		rights = append(rights, "usage_analytics", "usage_revaluation")
	case "POST /api/admin/analytics/views", "PUT /api/admin/analytics/views/{id}", "DELETE /api/admin/analytics/views/{id}":
		// Saving or sharing a view is part of the analytics
		// product for a team plan, like reading it.
		rights = append(rights, "usage_analytics")
	case "GET /api/admin/query/fields", "GET /api/admin/query/settings", "POST /api/admin/query/validate", "GET /api/admin/logs/facets",
		"GET /api/admin/views", "GET /api/admin/views/{id}", "POST /api/admin/views", "PUT /api/admin/views/default", "PUT /api/admin/views/{id}", "DELETE /api/admin/views/{id}":
		// The query language and saved views are one plan right.
		rights = append(rights, "usage_analytics", "request_logs", corekit.TraceQueryFlag)
	case "GET /api/admin/analytics/export":
		rights = append(rights, "analytics_export")
	case "GET /api/admin/logs/export":
		rights = append(rights, "request_log_export")
	case "GET /api/admin/requests/{id}/journey":
		rights = append(rights, "request_journey")
	case "GET /api/admin/sessions/{id}/graph":
		rights = append(rights, "agent_sessions")
	case "GET /api/admin/sessions", "GET /api/admin/sessions/{id}/overview", "GET /api/admin/sessions/{id}/transcript":
		// The session pages are a plan right of their own.
		rights = append(rights, sessionExplorerFlag)
	case "GET /api/admin/end-users", "GET /api/admin/end-users/{end_user}":
		rights = append(rights, corekit.EndUserPagesFlag)
	case "GET /api/admin/agent-usage", "GET /api/admin/agent-usage/{agent}", "GET /api/admin/agent-usage/{agent}/compare":
		rights = append(rights, agentInsightsFlag)
	case "GET /api/admin/traces/tools":
		// The tool calls view is a plan right of its own.
		rights = append(rights, toolCallAnalyticsFlag)
	case "GET /api/admin/agent-runs", "GET /api/admin/agent-runs/{id}":
		// Reading recognized runs is part of the team's plan,
		// like the session graph it builds on.
		rights = append(rights, "agent_sessions", agentRecognitionFlag)
	}
	// An end user's results are part of the end user pages.
	if r.Pattern == "GET /api/admin/evaluations" && r.URL.Query().Get("end_user") != "" {
		rights = append(rights, corekit.EndUserPagesFlag)
	}
	// The request log's q is the query language.
	if (r.Pattern == "GET /api/admin/logs" || r.Pattern == "GET /api/admin/logs/export") && strings.TrimSpace(r.URL.Query().Get("q")) != "" {
		rights = append(rights, corekit.TraceQueryFlag)
	}
	if len(rights) > 0 && r.URL.Query().Get("status_code") != "" {
		rights = append(rights, "request_log_status_code")
	}
	// The structured usage query's order is its own parameter, not the
	// request log's column sorting.
	if len(rights) > 0 && r.Pattern != "GET /api/admin/analytics/query" && (r.URL.Query().Get("sort") != "" || r.URL.Query().Get("order") != "") {
		rights = append(rights, "request_log_columns")
	}
	return rights
}
func (s *Server) admitScopedFeaturePlan(w http.ResponseWriter, r *http.Request, session adminSession) (adminSession, bool) {
	if !scopedPlanApplies(s.current(r), session) {
		return session, true
	}
	access, err := s.scopedFeatureAccess(r.Context(), r, session)
	if err != nil {
		s.fail(w, r, 503, "entitlement_unavailable", "Scoped feature plans unavailable", err)
		return session, false
	}
	required := scopedReadFeatures(r)
	access.organizationReads = organizationReads(access, session, required)
	*r = *r.WithContext(context.WithValue(r.Context(), scopedFeatureKey{}, access))
	if len(required) == 0 {
		return session, true
	}
	filtered := planTeams(access, session, required)
	access.teamsDropped = len(filtered) < len(session.TeamIDs)
	for _, team := range session.TeamIDs {
		if !corekit.ContainsString(filtered, team) {
			access.dropped = append(access.dropped, team)
		}
	}
	// An organization administrator whose organization's plan includes
	// the route still reads what was recorded in the organization (by a
	// team that has since left) when no team of now is admitted.
	if len(filtered) == 0 && !access.organizationReads {
		problem(w, 403, "entitlement_forbidden", "No authorized team plan includes this operation")
		return session, false
	}
	session.TeamIDs = filtered
	admins := []string{}
	for _, team := range session.AdminTeamIDs {
		for _, allowed := range filtered {
			if team == allowed {
				admins = append(admins, team)
			}
		}
	}
	session.AdminTeamIDs = admins
	return session, true
}

// scopedPlanApplies reports whether team and organization plans bound what
// the session reads: feature_plan_entitlements is on and the role is
// scoped to teams.
func scopedPlanApplies(c *config.Config, session adminSession) bool {
	return c.Features["feature_plan_entitlements"] && corekit.ScopedConsoleRole(session.Role)
}

// scopedFeatureAccess reads the plan rights of the session's teams and, for
// an organization administrator, of its organization.
func (s *Server) scopedFeatureAccess(ctx context.Context, r *http.Request, session adminSession) (*scopedFeatureRights, error) {
	reader, ok := s.identityRepository().(corekit.ScopedFeatureReader)
	if !ok {
		return nil, errNoStorage
	}
	ctx, cancel := s.adminStoreContext(ctx, 2*time.Second)
	defer cancel()
	policy := s.current(r).EntitlementPolicy()
	var rows map[string][]string
	var orgRights map[string]bool
	var err error
	if combined, ok := reader.(scopedPlanReader); ok && session.OrganizationID != "" {
		rows, orgRights, err = combined.ScopedPlanRights(ctx, policy, session.TeamIDs, session.OrganizationID)
	} else {
		rows, err = reader.TeamFeatureAccess(ctx, policy, session.TeamIDs)
		if orgs, ok := reader.(organizationFeatureReader); ok && err == nil && session.OrganizationID != "" {
			orgRights, err = orgs.OrganizationFeatureRights(ctx, policy, session.OrganizationID)
		}
	}
	if err != nil {
		return nil, err
	}
	access := &scopedFeatureRights{teams: map[string]map[string]bool{}, organization: orgRights}
	for team, rights := range rows {
		access.teams[team] = map[string]bool{}
		for _, right := range rights {
			access.teams[team][right] = true
		}
	}
	return access, nil
}

// organizationReads reports whether the plan of an organization
// administrator's organization includes every right required.
func organizationReads(access *scopedFeatureRights, session adminSession, required []string) bool {
	if session.OrganizationID == "" {
		return false
	}
	for _, right := range required {
		if !access.organization[right] {
			return false
		}
	}
	return true
}

// planTeams are the session's teams whose plan includes every right
// required.
func planTeams(access *scopedFeatureRights, session adminSession, required []string) []string {
	filtered := []string{}
	for _, team := range session.TeamIDs {
		allow := true
		for _, right := range required {
			allow = allow && access.teams[team][right]
		}
		if allow {
			filtered = append(filtered, team)
		}
	}
	return filtered
}

// planAdmitsRoute reports whether the plans in access admit the session to
// the route pattern, as admitScopedFeaturePlan would for a request to it:
// a team of the session, or an organization administrator's organization,
// whose plan includes the route's rights. A nil access (plans do not
// apply) admits every route.
func planAdmitsRoute(access *scopedFeatureRights, session adminSession, pattern string) bool {
	if access == nil {
		return true
	}
	method, path, _ := strings.Cut(pattern, " ")
	required := scopedReadFeatures(&http.Request{Method: method, URL: &url.URL{Path: path}, Pattern: pattern})
	return len(required) == 0 || len(planTeams(access, session, required)) > 0 || organizationReads(access, session, required)
}
func scopedFeatureProjection(r *http.Request) map[string]bool {
	access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights)
	if access == nil {
		return nil
	}
	out := map[string]bool{}
	for _, f := range config.FeaturePlanCatalog() {
		out[f.ID] = f.Scope == "operator"
		if f.Scope == "tenant" {
			for _, rights := range access.teams {
				out[f.ID] = out[f.ID] || rights[f.ID]
			}
		}
	}
	return out
}
func featureOutputAllowed(r *http.Request, right string) bool {
	access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights)
	if access == nil {
		return true
	}
	session, ok := r.Context().Value(adminSessionContextKey{}).(adminSession)
	if !ok {
		return false
	}
	team := r.URL.Query().Get("team")
	if team == "" {
		if len(session.TeamIDs) == 0 {
			// An organization administrator with no admitted team reads
			// its organization: the organization's plan decides.
			return access.organizationFeature(session, "", right)
		}
		team = session.TeamIDs[0]
	}
	if rights, member := access.teams[team]; member {
		return rights[right]
	}
	return access.organizationFeature(session, team, right)
}

// organizationFeature says whether the organization's own plan includes a
// feature for what a team outside the session recorded in it (or, with no
// team, for the organization's rows): the plan that governs rows read
// through the organization. A team of the organization that its own plan
// left out of this route is never covered by it.
func (a *scopedFeatureRights) organizationFeature(session adminSession, team, feature string) bool {
	// Only a team ID names a team: a scope entry (org:X, org:X/T) passed
	// here by mistake is never covered.
	return session.OrganizationReads && a.organization[feature] && (team == "" || corekit.SafeIdentityID.MatchString(team) && !corekit.ContainsString(a.dropped, team) && !corekit.ContainsString(session.TeamIDs, team))
}

// scopeWithFeature keeps of a reader scope what a feature's plans admit:
// each team under its own plan, and the entries read through the
// organization under the organization's plan. One team's rows of the
// organization (org:X/T) stay only for a team outside the session that no
// plan left out: a team of now is read under its own plan, never through
// the organization. The organization read whole goes when any team of the
// scope is left out, or that team's rows would come back through it; the
// teams that left it then stay reachable one by one, so the plan of a
// team that stays never closes the path to one that left.
func (s *Server) scopeWithFeature(r *http.Request, scope []string, feature string) []string {
	access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights)
	session, _ := r.Context().Value(adminSessionContextKey{}).(adminSession)
	c := s.current(r)
	kept, entries, dropped := []string{}, []string{}, []string{}
	for _, entry := range scope {
		switch {
		case strings.HasPrefix(entry, "org:"):
			entries = append(entries, entry)
		case s.keyTeamFeature(r, entry, feature):
			kept = append(kept, entry)
		default:
			dropped = append(dropped, entry)
		}
	}
	for _, entry := range entries {
		organization, team := store.SplitTeamFilter(entry)
		if access == nil {
			// A gateway-wide role is not narrowed by a session's plans: it
			// reads an organization's recorded rows with the feature on.
			if c.Features[feature] && keyPolicyLicenseAvailable(c, feature) {
				kept = append(kept, entry)
			}
			continue
		}
		switch {
		case team != "":
			if !corekit.ContainsString(dropped, team) && access.organizationFeature(session, team, feature) {
				kept = append(kept, entry)
			}
		case !access.organizationFeature(session, "", feature):
		case len(dropped) == 0:
			kept = append(kept, entry)
		case organization == session.OrganizationID && s.store != nil:
			// A failed read leaves the teams that left out of the list;
			// each is still read by its name.
			ctx, cancel := s.adminStoreContext(r.Context(), 2*time.Second)
			former, err := s.store.FormerTeams(ctx, organization)
			cancel()
			if err != nil {
				continue
			}
			for _, f := range former {
				if pair := store.OrganizationTeamScope(organization, f.ID); !corekit.ContainsString(dropped, f.ID) && !corekit.ContainsString(kept, pair) && access.organizationFeature(session, f.ID, feature) {
					kept = append(kept, pair)
				}
			}
		}
	}
	return kept
}
