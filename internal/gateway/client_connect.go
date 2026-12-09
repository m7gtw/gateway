package gateway

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// The console's "Connect a coding client" dialog asks this read before it
// shows a member the setup of an official coding client signed in to the
// member's own plan (subscription passthrough). It answers what is missing
// (the flag, the client's route, a plan connection with an alias), which
// plan aliases a team or a key may call, and whether the gateway has seen a
// request of that key through the plan yet. It reads configuration and
// what the key's detail already reads; it decides nothing and writes
// nothing.

// clientConnectWindow is how far back the key's requests are looked at.
const clientConnectWindow = 7 * 24 * time.Hour

type clientConnectView struct {
	SubscriptionPassthrough bool `json:"subscription_passthrough"`
	// GatewayVersion is this gateway's own release (the binary's, never an
	// exported service.version override): the Antigravity setup
	// installs the executable of the same release, whose antigravity
	// command runs the local forwarder. Absent when the build has none.
	GatewayVersion string                         `json:"gateway_version,omitempty"`
	Clients        map[string]clientConnectClient `json:"clients"`
	Team           *clientConnectTeam             `json:"team,omitempty"`
	Key            *clientConnectKey              `json:"key,omitempty"`
}

// clientConnectClient says whether the gateway can serve a client at all:
// its route's flag and at least one alias on a plan connection for it.
type clientConnectClient struct {
	RouteEnabled bool `json:"route_enabled"`
	Connection   bool `json:"connection"`
}

// clientConnectTeam lists, per client, the plan aliases a key of the team
// may be given: the plan aliases its team ceiling allows.
type clientConnectTeam struct {
	ID      string              `json:"id"`
	Aliases map[string][]string `json:"aliases"`
}

type clientConnectKey struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	// Requests is "available" when the request log was read, otherwise
	// "unavailable" (request_logs off or no logs:read): missing requests
	// then prove nothing.
	Requests string                            `json:"requests"`
	Clients  map[string]clientConnectKeyClient `json:"clients"`
	Since    time.Time                         `json:"since"`
	// Latest is the key's latest request of any kind in the window.
	Latest *clientConnectLastRequest `json:"latest,omitempty"`
}

type clientConnectKeyClient struct {
	// Aliases are the plan aliases this key may call for the client.
	Aliases []string `json:"aliases"`
	// Route is whether the key's scopes allow the client's route.
	Route bool `json:"route"`
	// Last is the key's latest request through a plan connection of the
	// client, when the request log has one in the window.
	Last *clientConnectLastRequest `json:"last,omitempty"`
}

type clientConnectLastRequest struct {
	At     time.Time `json:"at"`
	Model  string    `json:"model"`
	Status int       `json:"status"`
}

// planAliases lists, per client profile, the enabled aliases served by a
// client_subscription connection of that profile's protocol.
func planAliases(c *config.Config) map[string][]string {
	out := map[string][]string{}
	for _, p := range config.SubscriptionProfiles() {
		out[p.ID] = []string{}
	}
	for i := range c.Models {
		m := &c.Models[i]
		if m.Disabled || len(m.Targets) == 0 {
			continue
		}
		for j := range c.Providers {
			if c.Providers[j].ID != m.Targets[0].Provider {
				continue
			}
			if profile, ok := c.Providers[j].SubscriptionProfile(); ok && slices.ContainsFunc(profile.Capabilities, m.Supports) {
				out[profile.ID] = append(out[profile.ID], m.ID)
			}
		}
	}
	return out
}

// planClient names the profile of the connection a request was served by,
// "" when it is not a plan connection.
func planClient(c *config.Config, providerID string) string {
	for i := range c.Providers {
		if c.Providers[i].ID == providerID {
			if profile, ok := c.Providers[i].SubscriptionProfile(); ok {
				return profile.ID
			}
		}
	}
	return ""
}

// allowedAliases keeps the aliases that entries (a key's or a team's
// allowed models, "*" and "prefix/*" included) cover.
func allowedAliases(aliases, entries []string) []string {
	out := []string{}
	for _, alias := range aliases {
		if slices.ContainsFunc(entries, func(entry string) bool { return config.AllowsModel(entry, alias) }) {
			out = append(out, alias)
		}
	}
	return out
}

func (s *Server) clientConnect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.identityEnabled(w, r, "identity_management", false) {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, 400, "invalid_request", "Invalid query")
		return
	}
	for name, values := range q {
		if (name != "key_id" && name != "team_id") || len(values) != 1 || !corekit.SafeIdentityID.MatchString(values[0]) {
			problem(w, 400, "invalid_request", "Use key_id or team_id once, with an identity ID")
			return
		}
	}
	c := s.current(r)
	session, _ := s.readSession(r)
	plans := planAliases(c)
	out := clientConnectView{SubscriptionPassthrough: c.Features[config.SubscriptionPassthroughFlag], GatewayVersion: c.Telemetry.BuildVersion(), Clients: map[string]clientConnectClient{}}
	for _, p := range config.SubscriptionProfiles() {
		route := len(p.Capabilities) > 0
		for _, capability := range p.Capabilities {
			route = route && config.InferenceEnabled(c.Features, capability)
		}
		out.Clients[p.ID] = clientConnectClient{RouteEnabled: route, Connection: len(plans[p.ID]) > 0}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	scope := readerScope(session)
	// teamPolicy is the team's ceiling (the console override, else the YAML
	// policy, groups expanded); nil when it has none.
	teamPolicy := func(team string) (*config.TeamPolicy, error) {
		if s.identityRepository() == nil {
			return nil, errNoStorage
		}
		policy, _, err := s.teamCeiling(ctx, c, team)
		return policy, err
	}
	if team := q.Get("team_id"); team != "" {
		if scope != nil && !slices.Contains(session.TeamIDs, team) {
			problem(w, 404, "identity_not_found", "Team not found")
			return
		}
		// What a key of the team may be given: everything for a global
		// session without enforcement, otherwise the team ceiling (a
		// team-scoped issuer is offered the policy's models only); then
		// the organization's ceiling and grants, as for a key of the team.
		k := &config.Key{Team: team, AllowedModels: []string{"*"}}
		org, ok := s.readKeyOrganization(w, r, k)
		if !ok {
			return
		}
		c = s.current(r)
		if c.Features["team_policy_enforcement"] || scope != nil {
			policy, err := teamPolicy(team)
			if err != nil {
				s.fail(w, r, 503, "storage_unavailable", "Team policy unavailable", err)
				return
			}
			k.AllowedModels = []string{}
			if policy != nil {
				k.AllowedModels = policy.AllowedModels
			}
		}
		if org.read && org.restricted {
			k = restrictKeyToOrganization(k, c.ExpandModels(org.models))
		}
		if eehooks.WithoutUngrantedOrganizationAliases != nil {
			k = eehooks.WithoutUngrantedOrganizationAliases(c, k)
		}
		entries := k.AllowedModels
		plans = planAliases(c)
		out.Team = &clientConnectTeam{ID: team, Aliases: map[string][]string{}}
		for client, aliases := range plans {
			out.Team.Aliases[client] = allowedAliases(aliases, entries)
		}
	}
	if id := q.Get("key_id"); id != "" {
		permissions := effectiveConsolePermissions(session)
		recent := c.Features["request_logs"] && permissions["logs:read"]
		to := time.Now().UTC()
		from := to.Add(-clientConnectWindow)
		// The key's detail read: a key outside the reader's teams reads as
		// missing, and its recent requests are the reader's own view of
		// them, at most 50, newest first.
		snap, err := s.store.IdentityDetail(ctx, store.IdentityDetailRead{Kind: "keys", ID: id, TeamIDs: scope, From: from, To: to, Recent: recent})
		if errors.Is(err, store.ErrIdentityNotFound) || err == nil && snap.Key == nil {
			problem(w, 404, "identity_not_found", "Key not found")
			return
		}
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Key unavailable", err)
			return
		}
		key := snap.Key
		// The key as the request path narrows it: its organization's ceiling
		// and aliases, groups expanded, its team ceiling under enforcement
		// (models and route scopes), then the organization's grants.
		k := &config.Key{ID: key.ID, Team: key.Team, AllowedModels: key.AllowedModels, Scopes: key.Scopes}
		org, ok := s.readKeyOrganization(w, r, k)
		if !ok {
			return
		}
		c = s.current(r)
		if c.ExpandsModels(k.AllowedModels) {
			k.AllowedModels = c.ExpandModels(k.AllowedModels)
		}
		if c.Features["team_policy_enforcement"] {
			policy, err := teamPolicy(key.Team)
			if err != nil {
				s.fail(w, r, 503, "storage_unavailable", "Team policy unavailable", err)
				return
			}
			k = restrictKeyToTeamPolicy(k, policy)
		}
		if org.read && org.restricted {
			k = restrictKeyToOrganization(k, c.ExpandModels(org.models))
		}
		if eehooks.WithoutUngrantedOrganizationAliases != nil {
			k = eehooks.WithoutUngrantedOrganizationAliases(c, k)
		}
		plans = planAliases(c)
		view := &clientConnectKey{ID: key.ID, Status: key.Status, Requests: "unavailable", Clients: map[string]clientConnectKeyClient{}, Since: from}
		if recent {
			view.Requests = "available"
		}
		for _, p := range config.SubscriptionProfiles() {
			route := hasScope(k, "route:*")
			for _, capability := range p.Capabilities {
				route = route || hasScope(k, "route:"+capability)
			}
			view.Clients[p.ID] = clientConnectKeyClient{Aliases: allowedAliases(plans[p.ID], k.AllowedModels), Route: route}
		}
		// The key's latest request of any kind, so a refusal that never
		// reached a provider is shown instead of an endless wait.
		if len(snap.Recent) > 0 {
			event := snap.Recent[0]
			view.Latest = &clientConnectLastRequest{At: event.At, Model: event.Model, Status: event.Status}
		}
		for _, event := range snap.Recent {
			client := planClient(c, event.Provider)
			entry, ok := view.Clients[client]
			if client == "" || !ok || entry.Last != nil {
				continue
			}
			entry.Last = &clientConnectLastRequest{At: event.At, Model: event.Model, Status: event.Status}
			view.Clients[client] = entry
		}
		out.Key = view
	}
	corekit.WriteJSON(w, 200, out)
}
