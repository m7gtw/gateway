package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"sort"
)

// This exact map is the complete custom write profile. Coarse keys:manage is
// never promoted into a custom grant; the builtin route gate still runs first.
var customKeyRouteActions = map[string]string{
	"POST /api/admin/keys":                                         "keys:create",
	"POST /api/admin/keys/{id}/rotate":                             "keys:rotate",
	"POST /api/admin/keys/{id}/credentials/{credential_id}/retire": "keys:rotate",
	"PUT /api/admin/keys/{id}/tags":                                "keys:rotate",
	"POST /api/admin/keys/{id}/rotation-schedule":                  "keys:rotate",
	"POST /api/admin/keys/{id}/rotation-schedule/confirm":          "keys:rotate",
	"DELETE /api/admin/keys/{id}/rotation-schedule":                "keys:rotate",
	"POST /api/admin/keys/{id}/revoke":                             "keys:revoke",
	"DELETE /api/admin/keys/{id}":                                  "keys:delete",
}

var customPromptRouteActions = map[string]string{
	"PUT /api/admin/prompts/{id}":          "prompts:write",
	"POST /api/admin/prompts/{id}/publish": "prompts:publish",
	"DELETE /api/admin/prompts/{id}":       "prompts:delete",
	// Improve is authoring; a team's Improve alias is chosen by
	// whoever authors its prompts there (the handler also requires an
	// administrator of the team for the choice).
	"POST /api/admin/prompts/{id}/versions/{revision}/improve": "prompts:write",
	"PUT /api/admin/prompt-improve/{team}":                     "prompts:write",
	"DELETE /api/admin/prompt-improve/{team}":                  "prompts:write",
	// Moving a prompt label is a publication.
	"PUT /api/admin/prompts/{id}/labels/{label}":    "prompts:publish",
	"DELETE /api/admin/prompts/{id}/labels/{label}": "prompts:publish",
}

func memberPromptRoute(role string, r *http.Request) bool {
	return (role == "user" || role == "team_admin") && customPromptRouteActions[r.Pattern] != ""
}

func (s *Server) customRoleContext(ctx context.Context) context.Context {
	base := s.base
	if base == nil {
		base = s.config.Load()
	}
	return store.WithCustomRoleContext(ctx, base.CustomRoles, base.FeatureOn("custom_roles"))
}
func customPermission(session adminSession, p string) bool {
	if session.CustomRoleID == "" {
		return true
	}
	for _, allowed := range session.CustomPermissions {
		if p == allowed {
			return true
		}
	}
	return false
}
func effectiveConsolePermissions(session adminSession) map[string]bool {
	base := consolePermissions(session.Role)
	if session.CustomRoleID == "" {
		if session.OrganizationID != "" {
			for _, p := range organizationAdminPermissions() {
				base[p] = true
			}
		}
		return base
	}
	out := map[string]bool{}
	for _, p := range session.CustomPermissions {
		if base[p] {
			out[p] = true
		} else {
			for _, a := range append([]string{"keys:create", "keys:rotate", "keys:revoke", "keys:delete"}, config.PromptDelegationActions()...) {
				if p == a && config.CustomRolePermissionAllowed(session.Role, p) {
					out[p] = true
				}
			}
		}
	}
	return out
}
func effectivePermissionNames(session adminSession) []string {
	p := effectiveConsolePermissions(session)
	out := []string{}
	for k, v := range p {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
func customRouteAllowed(session adminSession, r *http.Request) bool {
	if session.CustomRoleID == "" {
		return true
	}
	permission, ok := controlRoutePermissions[r.Pattern]
	if !ok {
		return false
	}
	if action := customKeyRouteActions[r.Pattern]; action != "" {
		permission = action
	}
	if action := customPromptRouteActions[r.Pattern]; action != "" {
		permission = action
	}
	return customPermission(session, permission)
}
