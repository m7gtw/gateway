package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Request ceilings in the console and the admin API. Each level is
// edited where its subject is: the organization, the team, the key, and an
// end user of a team. The route permission is the subject's own (reading or
// managing organizations, teams or keys); the handler then keeps a scoped
// session to its own teams (an organization admin to its organization), so
// a subject outside the session answers 404 like one that does not exist.

var requestCeilingRoutePermissions = map[string]string{
	"GET /api/admin/organizations/{id}/request-ceiling":             "organizations:read",
	"PUT /api/admin/organizations/{id}/request-ceiling":             "organizations:manage",
	"DELETE /api/admin/organizations/{id}/request-ceiling":          "organizations:manage",
	"GET /api/admin/teams/{id}/request-ceiling":                     "teams:read",
	"PUT /api/admin/teams/{id}/request-ceiling":                     "teams:manage",
	"DELETE /api/admin/teams/{id}/request-ceiling":                  "teams:manage",
	"GET /api/admin/keys/{id}/request-ceiling":                      "keys:read",
	"PUT /api/admin/keys/{id}/request-ceiling":                      "keys:manage",
	"DELETE /api/admin/keys/{id}/request-ceiling":                   "keys:manage",
	"GET /api/admin/teams/{id}/end-users/{user}/request-ceiling":    "keys:read",
	"PUT /api/admin/teams/{id}/end-users/{user}/request-ceiling":    "keys:manage",
	"DELETE /api/admin/teams/{id}/end-users/{user}/request-ceiling": "keys:manage",
}

func init() {
	for route, permission := range requestCeilingRoutePermissions {
		controlRoutePermissions[route] = permission
	}
	// An organization admin reads its organization's ceiling and sets those
	// of its teams; the organization's own ceiling stays the global admin's.
	organizationAdminRoutes["GET /api/admin/organizations/{id}/request-ceiling"] = "teams:manage"
	organizationAdminRoutes["PUT /api/admin/teams/{id}/request-ceiling"] = "teams:manage"
	organizationAdminRoutes["DELETE /api/admin/teams/{id}/request-ceiling"] = "teams:manage"
}

func (s *Server) requestCeilingRoutes(mux *http.ServeMux) {
	for route := range requestCeilingRoutePermissions {
		mux.HandleFunc(route, s.serveRequestCeiling)
	}
}

// ceilingSubject is the subject a request names, and the team that scopes
// it (empty for an organization).
type ceilingSubject struct {
	scope, id, team, storedTeam, organization string
}

// resolveCeilingSubject reads the subject from the route and checks it is
// inside the session's scope. write asks for administration rights.
func (s *Server) resolveCeilingSubject(w http.ResponseWriter, r *http.Request, session adminSession, write bool) (ceilingSubject, bool) {
	c := s.current(r)
	var sub ceilingSubject
	id := r.PathValue("id")
	switch {
	case r.PathValue("user") != "":
		sub = ceilingSubject{scope: config.CeilingEndUser, id: r.PathValue("user"), team: id, storedTeam: id}
	case len(r.Pattern) > 0 && containsSegment(r.Pattern, "/organizations/"):
		sub = ceilingSubject{scope: config.CeilingOrganization, id: id, organization: id}
	case containsSegment(r.Pattern, "/teams/"):
		sub = ceilingSubject{scope: config.CeilingTeam, id: id, team: id, storedTeam: id}
	default:
		sub = ceilingSubject{scope: config.CeilingKey, id: id}
	}
	if !config.ValidRequestCeilingSubject(sub.scope, sub.id) || sub.team != "" && !config.ValidRequestCeilingSubject(config.CeilingTeam, sub.team) {
		problem(w, 400, "invalid_subject", "Invalid "+sub.scope+" ID")
		return sub, false
	}
	notFound := func() (ceilingSubject, bool) {
		problem(w, 404, "not_found", "Not found")
		return sub, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	global := corekit.ConsoleRoleGlobal(session.Role) && session.OrganizationID == ""
	if sub.scope == config.CeilingKey {
		found := false
		for _, k := range c.Keys {
			if k.ID == sub.id {
				sub.team, found = k.Team, true
				break
			}
		}
		if !found {
			if s.store == nil {
				return notFound()
			}
			k, err := s.store.ManagedKeySourceCIDRs(ctx, sub.id, nil)
			if errors.Is(err, store.ErrIdentityNotFound) {
				return notFound()
			}
			if err != nil {
				s.fail(w, r, 503, "storage_unavailable", "Key lookup unavailable", err)
				return sub, false
			}
			sub.team = k.Team
		}
	}
	if sub.scope == config.CeilingOrganization {
		if !global && session.OrganizationID != sub.id {
			return notFound()
		}
		if write && !global {
			problem(w, 403, "forbidden", "An organization's ceiling is set by a global administrator")
			return sub, false
		}
		return sub, true
	}
	if !global {
		teams := session.TeamIDs
		if write {
			teams = corekit.KeyAdminTeams(c, session)
			if session.OrganizationID != "" {
				teams = session.TeamIDs
			}
		}
		if sub.team == "" || !slices.Contains(teams, sub.team) {
			if slices.Contains(session.TeamIDs, sub.team) && sub.team != "" {
				problem(w, 403, "forbidden", "Changing this ceiling requires administering the team")
				return sub, false
			}
			return notFound()
		}
	}
	if s.store != nil && sub.team != "" {
		org, err := s.store.TeamOrganization(ctx, sub.team)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Team lookup unavailable", err)
			return sub, false
		}
		sub.organization = org
	}
	return sub, true
}

func containsSegment(pattern, segment string) bool {
	for i := 0; i+len(segment) <= len(pattern); i++ {
		if pattern[i:i+len(segment)] == segment {
			return true
		}
	}
	return false
}

// ceilingViewOf is the subject's own ceiling with its source, and the
// effective ceiling a request of that subject gets, every level included.
func (s *Server) ceilingViewOf(ctx context.Context, c *config.Config, sub ceilingSubject) (ceilingView, error) {
	view := ceilingView{Scope: sub.scope, ID: sub.id, Team: sub.team, Source: "none", Enabled: c.Features[config.RequestCeilingsFlag]}
	switch sub.scope {
	case config.CeilingOrganization:
		view.Organization = sub.id
	case config.CeilingKey:
		view.Key = sub.id
	case config.CeilingEndUser:
		view.EndUser = sub.id
	}
	if s.store != nil {
		row, err := s.store.RequestCeiling(ctx, sub.scope, sub.id, sub.storedTeam)
		switch {
		case err == nil:
			view.MaxOutputTokens, view.ReasoningEffort, view.DefaultModel, view.Source, view.Version = row.Ceiling.MaxOutputTokens, row.Ceiling.ReasoningEffort, row.Ceiling.DefaultModel, "stored", row.Version
		case !errors.Is(err, store.ErrIdentityNotFound):
			return view, err
		}
	}
	if view.Source == "none" {
		if entry, ok := yamlCeiling(c, sub.scope, sub.id, sub.storedTeam); ok {
			view.MaxOutputTokens, view.ReasoningEffort, view.DefaultModel, view.Source = entry.MaxOutputTokens, entry.ReasoningEffort, entry.DefaultModel, "yaml"
		}
	}
	stored, err := s.storedCeilings(ctx)
	if err != nil {
		return view, err
	}
	// The chain of a request made under this subject: its organization,
	// team, key and end user as far as the subject reaches.
	levels := [][3]string{{config.CeilingOrganization, sub.organization, ""}}
	switch sub.scope {
	case config.CeilingOrganization:
		levels = [][3]string{{config.CeilingOrganization, sub.id, ""}}
	case config.CeilingTeam:
		levels = append(levels, [3]string{config.CeilingTeam, sub.id, sub.id})
	case config.CeilingKey:
		levels = append(levels, [3]string{config.CeilingTeam, sub.team, sub.team}, [3]string{config.CeilingKey, sub.id, ""})
	case config.CeilingEndUser:
		levels = append(levels, [3]string{config.CeilingTeam, sub.team, sub.team}, [3]string{config.CeilingEndUser, sub.id, sub.team})
	}
	var entries []config.RequestCeiling
	var sources []string
	for _, level := range levels {
		if entry, source, ok := ceilingOf(c, stored, level[0], level[1], level[2]); ok {
			entries = append(entries, entry)
			sources = append(sources, level[0]+":"+source)
		}
	}
	if eff := combineCeilings(entries, sources); eff != nil {
		view.Effective = &effView{MaxOutputTokens: eff.maxOutput, ReasoningEffort: eff.effort, DefaultModel: eff.defaultModel, Levels: eff.sources}
	} else {
		view.Effective = &effView{Levels: []string{}}
	}
	return view, nil
}

func (s *Server) serveRequestCeiling(w http.ResponseWriter, r *http.Request) {
	write := r.Method != http.MethodGet
	if !s.requireSession(w, r, write) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	c := s.current(r)
	if !c.Features[config.RequestCeilingsFlag] {
		problem(w, 404, "feature_disabled", "Request ceilings are disabled")
		return
	}
	if write && s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Request ceilings need PostgreSQL to be changed outside the YAML", errNoStorage)
		return
	}
	session, _ := s.readSession(r)
	sub, ok := s.resolveCeilingSubject(w, r, session, write)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	switch r.Method {
	case http.MethodPut:
		raw, ok := readAdminJSONObject(w, r, 4<<10)
		if !ok {
			return
		}
		var input struct {
			Version         *int64 `json:"version"`
			MaxOutputTokens int    `json:"max_output_tokens"`
			ReasoningEffort string `json:"reasoning_effort"`
			DefaultModel    string `json:"default_model"`
		}
		if fields, err := strictManagedCacheFields(raw); err != nil || fields["version"] == nil || len(fields) > 4 {
			problem(w, 400, "invalid_request_ceiling", "Send version and any of max_output_tokens, reasoning_effort and default_model")
			return
		}
		if !decodeAdminJSONBytes(w, raw, &input) {
			return
		}
		ceiling := config.RequestCeiling{MaxOutputTokens: input.MaxOutputTokens, ReasoningEffort: input.ReasoningEffort, DefaultModel: input.DefaultModel}
		if err := ceiling.ValidateSettings(func(alias string) bool { m, _ := c.ResolveModel(alias); return m != nil }); err != nil || input.Version == nil || *input.Version < 0 {
			message := "version is required"
			if err != nil {
				message = err.Error()
			}
			problem(w, 400, "invalid_request_ceiling", message)
			return
		}
		session, _ := s.readSession(r)
		_, err := s.store.SetRequestCeiling(ctx, sub.scope, sub.id, sub.storedTeam, sub.organization, ceiling, *input.Version, session.UserID, requestIDOf(r))
		switch {
		case errors.Is(err, store.ErrConflict):
			problem(w, 409, "version_conflict", "The ceiling changed; reload it and try again")
			return
		case errors.Is(err, store.ErrRequestCeilingLimit):
			problem(w, 409, "request_ceiling_limit", "The gateway holds its bound of stored request ceilings")
			return
		case err != nil:
			s.fail(w, r, 503, "storage_unavailable", "Request ceiling could not be saved", err)
			return
		}
	case http.MethodDelete:
		version, err := ceilingVersionParam(r)
		if err != nil {
			problem(w, 400, "invalid_request_ceiling", "Send the stored version as ?version=")
			return
		}
		switch err := s.store.DeleteRequestCeiling(ctx, sub.scope, sub.id, sub.storedTeam, version, session.UserID, requestIDOf(r)); {
		case errors.Is(err, store.ErrIdentityNotFound):
			problem(w, 404, "request_ceiling_not_found", "No stored ceiling for this subject")
			return
		case errors.Is(err, store.ErrConflict):
			problem(w, 409, "version_conflict", "The ceiling changed; reload it and try again")
			return
		case err != nil:
			s.fail(w, r, 503, "storage_unavailable", "Request ceiling could not be removed", err)
			return
		}
	}
	if write {
		s.ceilings.invalidate()
	}
	view, err := s.ceilingViewOf(ctx, c, sub)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Request ceiling unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, view)
}

func ceilingVersionParam(r *http.Request) (int64, error) {
	var v int64
	raw := r.URL.Query().Get("version")
	if raw == "" {
		return 0, errors.New("version required")
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil || v < 1 {
		return 0, errors.New("invalid version")
	}
	return v, nil
}
