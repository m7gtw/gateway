package gateway

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The console Playground's session route (decided on
// 2026-11-24). A Playground request sent with the console session instead
// of a typed key goes to POST /api/admin/playground/<v1|v1beta>/<route>.
// After the usual session checks (cookie, same origin, CSRF, role, custom
// role, plan) the route builds the caller from the session: the console
// user as principal and key owner, the team the session chose in
// X-Gateway-Playground-Team (one it is a member of, or of its
// organization for an organization admin, or any stored team for a global
// administrator), and every route and model that team's policy and
// organization ceiling allow. The request then runs through the ordinary
// inference handler as any client request does: authentication aside,
// nothing is exempt (team policy, plan, attribution, concurrency, rate
// limits, budgets, guardrails, capture, logs, metrics, ledger and cost).
// Its origin is playground, set from the route alone; a client-sent origin
// in any header or body field is never read. A typed key in the
// Playground keeps the bearer routes and stays app.

type playgroundCallerKey struct{}

// playgroundTeamHeader names the team a session Playground request runs as.
const playgroundTeamHeader = "X-Gateway-Playground-Team"

// playgroundSessionRoutes are the inference routes the session route
// serves: one request, one answer. Stateful objects (files, batches,
// stored responses, vector stores, realtime sessions) are bound to a key
// and keep the typed key.
var playgroundSessionRoutes = map[string]bool{
	"v1/chat/completions":     true,
	"v1/responses":            true,
	"v1/messages":             true,
	"v1/embeddings":           true,
	"v1/images/generations":   true,
	"v1/audio/speech":         true,
	"v1/audio/transcriptions": true,
	"v1/decisions":            true,
	"v1beta/decisions":        true,
	"v1/systemone":            true,
	"v1/moderations":          true,
	"v1/rerank":               true,
}

// playgroundSessionCall reports a request the session route made. Only
// that route sets the context value; internalCall clears it, so the
// gateway's own nested calls are never playground through it.
func playgroundSessionCall(r *http.Request) bool {
	k, _ := r.Context().Value(playgroundCallerKey{}).(*config.Key)
	return k != nil && !isInternalCall(r)
}

// playgroundSessionsOn: the Playground and labelled traffic.
func playgroundSessionsOn(c *config.Config) bool {
	return c != nil && c.Features["playground"] && evaltypes.TracingOn(c)
}

func (s *Server) playgroundSession(w http.ResponseWriter, r *http.Request) {
	// The inference request starts from the context before the session
	// checks add the console's audit actor and organization write scope:
	// those belong to administration, not to this request.
	base := r.Context()
	if !s.requireSession(w, r, true) {
		return
	}
	c := s.current(r)
	if !playgroundSessionsOn(c) {
		problem(w, 404, "feature_disabled", "The session Playground needs playground and evaluation_tracing")
		return
	}
	route := r.PathValue("version") + "/" + r.PathValue("route")
	if !playgroundSessionRoutes[route] {
		problem(w, 404, "playground_route_unavailable", "This route needs a typed gateway key")
		return
	}
	session, _ := s.readSession(r)
	caller, ok := s.playgroundCaller(w, r, session, strings.TrimSpace(r.Header.Get(playgroundTeamHeader)))
	if !ok {
		return
	}
	handler, _ := s.self.Load().(http.Handler)
	if handler == nil {
		s.fail(w, r, 503, "playground_unavailable", "Inference handler unavailable", errNoStorage)
		return
	}
	inner := r.Clone(context.WithValue(base, playgroundCallerKey{}, caller))
	inner.URL.Path, inner.URL.RawPath = "/"+route, ""
	// The session's own credentials and the route's header stay here; a
	// client-sent origin header is dropped too, although nothing reads it.
	for _, h := range []string{"Authorization", "Cookie", "X-CSRF-Token", playgroundTeamHeader, "X-Gateway-Origin"} {
		inner.Header.Del(h)
	}
	// The inference request is a child of this route's span.
	if tp := telemetry.FromContext(r.Context()).Traceparent(); tp != "" {
		inner.Header.Set("traceparent", tp)
	}
	handler.ServeHTTP(w, inner)
}

// playgroundCaller builds the session's caller for team, or refuses. A
// read-only role (viewer, team viewer, a scoped customer credential)
// never sends as a team; a team the session may not use, or that is not
// stored, deleted or disabled, is refused the same way.
func (s *Server) playgroundCaller(w http.ResponseWriter, r *http.Request, session adminSession, team string) (*config.Key, bool) {
	if team == "" || len(team) > 128 || strings.ContainsAny(team, "\r\n\x00") {
		problem(w, 400, "invalid_playground_team", playgroundTeamHeader+" names the team to send as (1–128 characters)")
		return nil, false
	}
	// The admin bearer token is an API credential, not a console session.
	if session.Bearer || session.Role == "viewer" || session.Role == "team_viewer" || session.CredentialID != "" || !effectiveConsolePermissions(session)["playground:use"] {
		problem(w, 403, "role_forbidden", "This session cannot send Playground requests")
		return nil, false
	}
	if !s.sessionTeamAllowed(w, r, session, team) {
		return nil, false
	}
	actor := corekit.ConsoleActor(session)
	// The team is part of the key ID: state bound to a key (a key-scoped
	// semantic cache, signed stored responses, key rate and concurrency
	// buckets) never crosses from one team, or organization, to another.
	k := &config.Key{ID: corekit.BoundText("playground:"+team+":"+actor, 128), Principal: actor, Team: team, Kind: "virtual", AllowedModels: []string{"*"}, Scopes: []string{"route:*"}}
	if session.UserID != "" {
		k.Owner = &config.KeyOwner{Kind: "user", ID: session.UserID}
	}
	return k, true
}

// sessionTeamAllowed reports whether a console session may run the
// gateway's calls as team (the session Playground, m7 ai): a member of
// it, an organization admin of its organization (organization_admins on),
// or the global administrator role without a custom role. Viewers and
// operators spend only as their own teams. A team that is not stored,
// deleted or disabled is refused like one the session may not use.
func (s *Server) sessionTeamAllowed(w http.ResponseWriter, r *http.Request, session adminSession, team string) bool {
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Team storage unavailable", errNoStorage)
		return false
	}
	organization, found, err := s.store.PlaygroundTeam(r.Context(), team)
	if err != nil {
		s.fail(w, r, 503, "team_lookup_failed", "Team storage unavailable", err)
		return false
	}
	member := slices.Contains(session.TeamIDs, team)
	orgAdmin := session.OrganizationID != "" && organization == session.OrganizationID && corekit.OrganizationAdminsEnabled(s.current(r))
	global := session.Role == "admin" && session.OrganizationID == "" && session.CustomRoleID == "" && session.CredentialID == ""
	if !found || !(member || orgAdmin || global) {
		problem(w, 403, "team_forbidden", "This session cannot run calls as that team")
		return false
	}
	return true
}
