// Package teamconsole is the Enterprise part of the team console roles
// (team_admin_console, team_scoped_console, membership_roles,
// granular_rbac), under the m7gtw Enterprise License: the rule of
// per-membership roles and the models a team administrator sees. Whether a
// role is on is a flag the gateway checks where it resolves the session.
package teamconsole

import (
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

var errNoStorage = errors.New("no database configured")

func init() {
	eehooks.MembershipRoles = membershipRoles
	eehooks.TeamAdminModels = teamAdminModels
	eehooks.RevalueAccessPolicies = append(eehooks.RevalueAccessPolicies, func(c *config.Config, access *store.RevalueAccess) {
		access.MembershipRoles = c.Features["membership_roles"]
	})
}

// membershipRoles validates explicit per-team roles. They must cover
// memberships listed in team_ids, and "admin" is accepted only for team
// administrators: a membership role narrows authority and never grants key
// administration to another role.
func membershipRoles(role string, teamIDs []string, memberships []store.Membership) (map[string]string, bool) {
	listed := map[string]bool{}
	for _, id := range teamIDs {
		listed[id] = true
	}
	roles := map[string]string{}
	for _, m := range memberships {
		if m.Source != "" || !listed[m.TeamID] || roles[m.TeamID] != "" || (m.Role != "admin" && m.Role != "member") || (m.Role == "admin" && role != "team_admin") {
			return nil, false
		}
		roles[m.TeamID] = m.Role
	}
	return roles, true
}

// teamAdminModels lists the models a team administrator may give its keys:
// every served model, or with team_policy_enforcement those its teams'
// policies allow.
func teamAdminModels(h eehooks.TeamConsoleHost, w http.ResponseWriter, r *http.Request, base *config.Config) ([]map[string]any, bool) {
	models := []map[string]any{}
	teams := h.SessionTeams(r)
	allowedModels := map[string]bool{}
	if base.Features["team_policy_enforcement"] {
		ctx, cancel := h.AdminStoreContext(r.Context(), 2*time.Second)
		defer cancel()
		if h.IdentityRepository() == nil {
			h.Fail(w, r, 503, "storage_unavailable", "Team policies unavailable", errNoStorage)
			return nil, false
		}
		overrides, err := h.IdentityRepository().TeamPolicyOverrides(ctx, teams)
		if err != nil {
			h.Fail(w, r, 503, "storage_unavailable", "Team policies unavailable", err)
			return nil, false
		}
		for _, teamID := range teams {
			policy := h.BaseTeamPolicy(base, teamID)
			if override, ok := overrides[teamID]; ok {
				policy = &override
			}
			if policy != nil {
				for _, id := range policy.AllowedModels {
					allowedModels[id] = true
				}
			}
		}
	}
	for _, declared := range base.Models {
		// A model alias shows its canonical capabilities and is
		// allowed by its own name or by its canonical model's.
		m, ok := base.ServedModel(declared)
		if ok && !m.Disabled && (!base.Features["team_policy_enforcement"] || allowedModels[m.ID] || declared.AliasOf != "" && allowedModels[declared.AliasOf]) {
			models = append(models, map[string]any{"id": m.ID, "targets": []any{}, "capabilities": m.Capabilities, "disabled": false})
		}
	}
	return models, true
}
