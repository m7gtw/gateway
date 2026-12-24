package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The console Playground's session route (decided on
// 2026-11-24). A Playground request sent with the console session instead
// of a typed key goes through /api/admin/playground and the public route.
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
// With evaluation tracing, its origin is playground, set from the route; a client-sent origin
// in any header or body field is never read. A typed key in the
// Playground keeps the bearer routes and stays app.

type playgroundCallerKey struct{}
type playgroundSelectionKey struct{}
type playgroundSelection struct {
	team  string
	teams []store.PlaygroundTeamOption
}

func (selection playgroundSelection) policyRequired(w http.ResponseWriter) {
	const code = "team_policy_required"
	const message = "Configure an access policy for this team before running Playground requests"
	if selection.teams == nil {
		problem(w, http.StatusForbidden, code, message)
		return
	}
	noteProblemCode(w, code)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"code": code, "message": message},
		"team":  selection.team,
		"teams": selection.teams,
	})
}

type playgroundOriginKey struct{}
type playgroundOrganizationKey struct{}
type playgroundOrganizationScope struct {
	team, organization string
}

// playgroundTeamHeader names the team a session Playground request runs as.
const playgroundTeamHeader = "X-Gateway-Playground-Team"

// These public POSTs need no dynamic path matching. Other public routes
// are matched by method and segment in playgroundSessionRoute.
var playgroundSessionRoutes = map[string]bool{
	"v1/chat/completions":     true,
	"v1/responses":            true,
	"v1/messages":             true,
	"v1/embeddings":           true,
	"v1/images/generations":   true,
	"v1/images/edits":         true,
	"v1beta/interactions":     true,
	"v1/audio/speech":         true,
	"v1/audio/transcriptions": true,
	"v1/decisions":            true,
	"v1beta/decisions":        true,
	"v1/systemone":            true,
	"v1/moderations":          true,
	"v1/rerank":               true,
	"v1/videos/generations":   true,
}

// playgroundSessionCall reports a session Playground request marked for
// evaluation tracing. Nested internal calls classify their own origin.
func playgroundSessionCall(r *http.Request) bool {
	labelled, _ := r.Context().Value(playgroundOriginKey{}).(bool)
	return labelled && !isInternalCall(r)
}

func (s *Server) requirePlaygroundSession(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	if !s.current(r).FeatureOn("playground") {
		problem(w, 404, "feature_disabled", "The Playground is disabled")
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	if session.Bearer || session.Role == "viewer" || session.Role == "team_viewer" || session.CredentialID != "" || !effectiveConsolePermissions(session)["playground:use"] {
		problem(w, 403, "role_forbidden", "This session cannot send Playground requests")
		return adminSession{}, false
	}
	return session, true
}

func (s *Server) playgroundSession(w http.ResponseWriter, r *http.Request) {
	// The inference request starts from the context before the session
	// checks add the console's audit actor and organization write scope:
	// those belong to administration, not to this request.
	base := r.Context()
	// Require CSRF even for discovery and lifecycle reads that can reach an upstream.
	session, ok := s.requirePlaygroundSession(w, r, true)
	if !ok {
		return
	}
	route := r.PathValue("version") + "/" + r.PathValue("route")
	if !playgroundSessionRoute(r.Method, route) {
		problem(w, 404, "playground_route_unavailable", "This route needs a typed gateway key")
		return
	}
	caller, ok := s.playgroundCaller(w, r, session, strings.TrimSpace(r.Header.Get(playgroundTeamHeader)))
	if !ok {
		return
	}
	switch {
	case strings.HasPrefix(route, "a2a/"):
		caller.Scopes = []string{"agents:invoke"}
	case strings.HasPrefix(route, "v1/mcp/"):
		caller.Scopes = []string{"mcp:read", "mcp:execute"}
	default:
		caller.Scopes = []string{"route:*"}
	}
	handler, _ := s.self.Load().(http.Handler)
	if handler == nil {
		s.fail(w, r, 503, "playground_unavailable", "Inference handler unavailable", errNoStorage)
		return
	}
	ctx := playgroundCallerContext(base, session, caller)
	ctx = context.WithValue(ctx, playgroundSelectionKey{}, playgroundSelection{})
	if evaltypes.TracingOn(s.current(r)) {
		ctx = context.WithValue(ctx, playgroundOriginKey{}, true)
	}
	inner := r.Clone(ctx)
	inner.URL.Path, inner.URL.RawPath = "/"+route, ""
	// The session's own credentials and the route's header stay here; a
	// client-sent origin header is dropped too, although nothing reads it.
	for _, h := range []string{"Authorization", "Cookie", "X-CSRF-Token", playgroundTeamHeader, "X-Gateway-Origin"} {
		inner.Header.Del(h)
	}
	// The inference request is a child of this route's span.
	inner.Header.Set("X-Request-Id", requestIDOf(r))
	if tp := telemetry.FromContext(r.Context()).Traceparent(); tp != "" {
		inner.Header.Set("traceparent", tp)
	}
	handler.ServeHTTP(w, inner)
}

// Match the method as well as each path segment before handing off to the
// public mux. In particular, an MCP or agent ID cannot introduce a route.
func playgroundSessionRoute(method, route string) bool {
	if method == http.MethodPost && (playgroundSessionRoutes[route] || playgroundVideoRefresh(route)) {
		return true
	}
	parts := strings.Split(route, "/")
	validID := func(id string) bool {
		return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "%?#\\\r\n\x00")
	}
	switch {
	case parts[0] == "a2a" && len(parts) >= 2 && validID(parts[1]):
		return method == http.MethodPost && len(parts) == 2 ||
			method == http.MethodGet && len(parts) == 4 && parts[2] == ".well-known" && parts[3] == "agent-card.json"
	case len(parts) >= 3 && parts[0] == "v1beta" && parts[1] == "interactions" && validID(parts[2]):
		return method == http.MethodGet && len(parts) == 3 ||
			method == http.MethodPost && len(parts) == 4 && parts[3] == "cancel"
	case len(parts) >= 5 && parts[0] == "v1" && parts[1] == "mcp" &&
		parts[2] == "servers" && validID(parts[3]) && parts[4] == "tools":
		return method == http.MethodGet && len(parts) == 5 ||
			method == http.MethodPost && len(parts) == 6 && parts[5] == "call"
	}
	return false
}

// A video job can only be refreshed through its existing key/team ownership check.
func playgroundVideoRefresh(route string) bool {
	id, ok := strings.CutPrefix(route, "v1/video-jobs/")
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, "/refresh")
	return ok && durableEventID.MatchString(id)
}

// playgroundCaller builds the authorized session caller for an active team.
func (s *Server) playgroundCaller(w http.ResponseWriter, r *http.Request, session adminSession, team string) (*config.Key, bool) {
	if team == "" || len(team) > 128 || strings.ContainsAny(team, "\r\n\x00") {
		problem(w, 400, "invalid_playground_team", playgroundTeamHeader+" names the team to send as (1–128 characters)")
		return nil, false
	}
	if !s.sessionTeamAllowed(w, r, session, team) {
		return nil, false
	}
	actor := corekit.ConsoleActor(session)
	// The team is part of the key ID: state bound to a key (a key-scoped
	// semantic cache, signed stored responses, key rate and concurrency
	// buckets) never crosses from one team, or organization, to another.
	k := &config.Key{ID: playgroundKeyID(team, actor), Principal: actor, Team: team, Kind: "virtual", AllowedModels: []string{"*"}, Scopes: []string{"route:*", "agents:invoke", "mcp:read", "mcp:execute"}}
	if session.UserID != "" {
		k.Owner = &config.KeyOwner{Kind: "user", ID: session.UserID}
	}
	return k, true
}

func playgroundKeyID(team, actor string) string {
	id := "playground:" + team + ":" + actor
	if len(id) <= 128 {
		return id
	}
	// Keep the complete principal in the binding even when the team ID
	// fills most of the storage field (for example, for video job ownership).
	sum := sha256.Sum256([]byte(team + "\x00" + actor))
	return "playground:sha256:" + hex.EncodeToString(sum[:])
}

func playgroundCallerContext(ctx context.Context, session adminSession, caller *config.Key) context.Context {
	ctx = context.WithValue(ctx, playgroundCallerKey{}, caller)
	if session.OrganizationID != "" {
		// An organization administrator acts through its organization grant. Bind
		// it to the same organization the inference admission reads.
		ctx = context.WithValue(ctx, playgroundOrganizationKey{}, playgroundOrganizationScope{team: caller.Team, organization: session.OrganizationID})
	}
	return ctx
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
	ctx, cancel := s.admissionContext(r.Context())
	defer cancel()
	organization, found, err := s.store.PlaygroundTeam(ctx, team)
	if err != nil {
		s.fail(w, r, 503, "team_lookup_failed", "Team storage unavailable", err)
		return false
	}
	member := session.OrganizationID == "" && slices.Contains(session.TeamIDs, team)
	orgAdmin := session.OrganizationID != "" && organization == session.OrganizationID && corekit.OrganizationAdminsEnabled(s.current(r))
	global := session.Role == "admin" && session.OrganizationID == "" && session.CustomRoleID == "" && session.CredentialID == ""
	if !found || !(member || orgAdmin || global) {
		problem(w, 403, "team_forbidden", "This session cannot run calls as that team")
		return false
	}
	return true
}

type playgroundModelOption struct {
	Alias                 string   `json:"alias"`
	Provider              string   `json:"provider"`
	Model                 string   `json:"model"`
	Protocol              string   `json:"protocol"`
	Capabilities          []string `json:"capabilities"`
	Modalities            []string `json:"modalities,omitempty"`
	Drop                  []string `json:"drop,omitempty"`
	Parameters            []string `json:"parameters,omitempty"`
	Voices                []string `json:"voices,omitempty"`
	ImageEditBytes        int64    `json:"image_edit_bytes,omitempty"`
	ImageEditMask         bool     `json:"image_edit_mask,omitempty"`
	InteractionBackground bool     `json:"interaction_background,omitempty"`
}

func (s *Server) playgroundCatalog(w http.ResponseWriter, r *http.Request) {
	base := r.Context()
	query := r.URL.Query()
	session, ok := s.requirePlaygroundSession(w, r, query.Has("discover_provider"))
	if !ok {
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Team storage unavailable", errNoStorage)
		return
	}
	organization := ""
	if corekit.OrganizationAdminsEnabled(s.current(r)) {
		organization = session.OrganizationID
	}
	global := session.Role == "admin" && session.OrganizationID == "" && session.CustomRoleID == ""
	ctx, cancel := s.admissionContext(r.Context())
	members := session.TeamIDs
	if session.OrganizationID != "" {
		// The session's organization teams were derived at login. The
		// catalog reads current organization membership in its own query.
		members = nil
	}
	teams, err := s.store.PlaygroundTeams(ctx, global, organization, members)
	cancel()
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Teams unavailable", err)
		return
	}
	team := query.Get("team")
	if team == "" && len(teams) > 0 {
		team = teams[0].ID
	}
	models := []playgroundModelOption{}
	agents, servers := []playgroundTarget{}, []playgroundTarget{}
	if team != "" {
		caller, ok := s.playgroundCaller(w, r, session, team)
		if !ok {
			return
		}
		ctx := playgroundCallerContext(base, session, caller)
		r = r.WithContext(context.WithValue(ctx, playgroundSelectionKey{}, playgroundSelection{team: team, teams: teams}))
		// Admitted like GET /v1/models: the scope tables, counters and plan.
		key := s.callerFor(w, r, "route:models")
		if key == nil {
			return
		}
		discover := query.Get("discover_provider")
		models = s.playgroundModelOptions(r, key, discover)
		if discover == "" {
			var listed bool
			agents, servers, listed = s.playgroundTargets(w, r, key)
			if !listed {
				return
			}
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"team": team, "teams": teams, "models": models, "agents": agents, "mcp_servers": servers})
}

type playgroundTarget struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

func (s *Server) playgroundTargets(w http.ResponseWriter, r *http.Request, key *config.Key) (agents, servers []playgroundTarget, ok bool) {
	c := s.current(r)
	agents, servers = []playgroundTarget{}, []playgroundTarget{}
	if c.Features["a2a_agents"] && hasScope(key, "agents:invoke") && s.hasFeatureRight(r, key, "a2a_agents") {
		for _, agent := range c.Agents {
			if agent.EffectiveProtocol() == config.AgentProtocolA2A && agentAllowed(key, &agent) {
				agents = append(agents, playgroundTarget{ID: agent.ID, Name: agent.Name, Description: agent.Description})
			}
		}
	}
	if !c.Features["mcp_registry"] || !c.Features["mcp_execution"] ||
		!hasScope(key, "mcp:read") || !hasScope(key, "mcp:execute") ||
		!s.hasFeatureRight(r, key, "mcp_registry") || !s.hasFeatureRight(r, key, "mcp_execution") {
		return agents, servers, true
	}
	visible, err := s.visibleMCPServers(r, key)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP registry storage unavailable", err)
		return nil, nil, false
	}
	listed := map[string]bool{}
	for _, server := range visible {
		// The reserved gateway service needs separately granted key scopes.
		if !config.ValidMCPToolName(server.ID) || server.ID == "." || server.ID == ".." ||
			listed[server.ID] || (server.ID == config.GatewayMCPServerID && gatewayToolsOn(c)) {
			continue
		}
		trust, permitted := s.mcpBootExecutionTrust(r, key, server.ID)
		// visibleMCPServers already checked active managed grants in its
		// single list query. Do not look up every managed record again.
		if permitted && (trust != nil || (server.managed && !s.mcpBootOwnsServer(server.ID))) {
			listed[server.ID] = true
			servers = append(servers, playgroundTarget{ID: server.ID, Name: server.Name})
		}
	}
	return agents, servers, true
}

func (s *Server) playgroundModelOptions(r *http.Request, key *config.Key, discoverProvider string) []playgroundModelOption {
	c := s.current(r)
	providers := make(map[string]config.Provider, len(c.Providers))
	for _, provider := range c.Providers {
		providers[provider.ID] = provider
	}
	entries := declaredModels(r, c, key)
	parameters := map[string][]string{}
	if c.FeatureOn("wildcard_aliases") && c.FeatureOn("provider_model_discovery") {
		// The initial read never contacts a provider. List eligible wildcard
		// prefixes so the console can load just the selected connection.
		for _, model := range c.Models {
			if model.Disabled || !config.IsWildcardAlias(model.ID) || len(model.Targets) == 0 ||
				!keyMayUsePrefix(key, strings.TrimSuffix(model.ID, "*")) ||
				!modelHasActiveCapability(c, model) || !modelPlanVisible(r, c, &model) {
				continue
			}
			if !allowed(key, model.ID) {
				entries = append(entries, listedModel{id: model.ID, model: model})
			}
			if model.Targets[0].Provider == discoverProvider {
				for _, discovered := range s.wildcardListing(r.Context(), c, key, model) {
					if concrete, ok := c.ResolveModel(discovered.ID); ok {
						entries = append(entries, listedModel{id: discovered.ID, model: *concrete})
						parameters[discovered.ID] = discovered.Parameters
					}
				}
			}
		}
	}
	out := []playgroundModelOption{}
	for _, entry := range entries {
		model := &entry.model
		if model.SystemPrompt != nil && model.SystemPrompt.OwnerTeam != key.Team {
			continue
		}
		capabilities := []string{}
		for capability := range config.InferenceCapabilityFlags {
			if model.Supports(capability) && config.InferenceEnabled(c.Features, capability) &&
				(hasScope(key, "route:*") || hasScope(key, "route:"+capability)) && modelPlanAllows(r, c, model, capability) {
				if capability == "video" && !c.FeatureOn("quota_video") &&
					slices.ContainsFunc(model.Targets, func(target config.Target) bool {
						return providers[target.Provider].Protocol == "runway"
					}) {
					continue
				}
				capabilities = append(capabilities, capability)
			}
		}
		if len(capabilities) == 0 {
			continue
		}
		slices.Sort(capabilities)
		// An alias may route across multiple targets. List its primary target
		// and send the alias so routing and fallback policy stay in force.
		if len(model.Targets) == 0 {
			continue
		}
		target := model.Targets[0]
		provider, exists := providers[target.Provider]
		if !exists || provider.AuthType() == config.AuthClientSubscription ||
			(config.IsWildcardAlias(entry.id) &&
				(!c.FeatureOn("provider_model_discovery") || !providerListsModels(&provider))) {
			continue
		}
		option := playgroundModelOption{Alias: entry.id, Provider: target.Provider, Model: target.Model,
			Protocol: provider.Protocol, Capabilities: capabilities, Parameters: parameters[entry.id], Modalities: model.InputModalities}
		if c.FeatureOn("request_parameter_policy") {
			option.Drop = slices.Clone(target.EffectiveDropParameters())
			for field := range target.RequestOverrides {
				option.Drop = append(option.Drop, field)
			}
			slices.Sort(option.Drop)
			option.Drop = slices.Compact(option.Drop)
		}
		if slices.Contains(capabilities, "image_edits") {
			option.ImageEditBytes = c.RequestBodyLimit(model, false)
			option.ImageEditMask = !slices.ContainsFunc(model.Targets, func(target config.Target) bool {
				provider := providers[target.Provider]
				return arkConnection(&provider)
			})
		}
		if slices.Contains(capabilities, "interactions") && len(model.Targets) == 1 {
			option.InteractionBackground = !c.FeatureOn("request_parameter_policy") ||
				(target.RequestOverrides["store"] != false && target.RequestDefaults["store"] != false)
		}
		if model.Speech != nil {
			option.Voices = model.Speech.Voices
		}
		out = append(out, option)
	}
	return out
}
