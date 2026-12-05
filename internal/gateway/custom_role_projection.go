package gateway

import "github.com/m7gtw/gateway/internal/config"
import (
	"github.com/m7gtw/gateway/internal/corekit"
)

// projectCustomRoleConfig is a positive projection, not a list of fields to
// redact. A restricted global reader must not recover a denied inventory from
// the configuration endpoint. Built-in sessions retain their existing shape.
func projectCustomRoleConfig(view map[string]any, session adminSession, requestedVersion ...int) map[string]any {
	if session.CustomRoleID == "" {
		return view
	}
	version := 1
	if len(requestedVersion) > 0 {
		version = requestedVersion[0]
	}
	grants := map[string]bool{}
	for _, permission := range session.CustomPermissions {
		grants[permission] = true
	}
	out := map[string]any{
		"providers": []any{}, "keys": []any{}, "models": []any{},
		"mcp_servers": []any{}, "rate_policies": []any{}, "price_book": []any{},
		"feature_catalog": []any{}, "configuration_sources": map[string]string{},
		"can_manage": false, "can_manage_keys": false,
		"custom_role_id":     session.CustomRoleID,
		"custom_permissions": append([]string{}, session.CustomPermissions...),
	}
	for _, field := range []string{"version", "admin_role", "admin_user_id", "viewer_team_ids", "admin_team_ids", "features", "feature_access", "docs_site_url", "inference_capability_flags"} {
		if value, exists := view[field]; exists {
			out[field] = value
		}
	}
	permissions := []string{}
	if values, ok := view["permissions"].([]string); ok {
		for _, permission := range values {
			if grants[permission] {
				permissions = append(permissions, permission)
			}
		}
	}
	out["permissions"] = permissions
	copyFields := func(permission string, fields ...string) {
		if !grants[permission] {
			return
		}
		for _, field := range fields {
			if value, exists := view[field]; exists {
				out[field] = value
			}
		}
	}
	copyFields("providers:read", "providers", "provider_credential_access")
	copyFields("models:read", "models")
	copyFields("mcp:read", "mcp_servers")
	copyFields("rates:read", "rate_policies", "rate_policy_access")
	copyFields("prices:read", "price_book")
	copyFields("features:read", "feature_catalog", "configuration_sources")
	copyFields("access_groups:read", "access_groups")
	copyFields("quotas:read", "quota_policy_access")
	copyFields("prompts:write", "prompt_author_teams")
	copyFields("playground:use", "playground_request_options")
	if grants["boot_settings:read"] {
		copyFields("boot_settings:read", "infrastructure")
	}
	// Public compiled metadata is available to restricted scoped sessions too;
	// never synthesize a partial applied-infrastructure observation for it.
	if catalog := publicParameterCatalog(version); catalog != nil {
		out["parameter_catalog"] = catalog
	}

	keyWrite := grants["keys:create"] || grants["keys:rotate"] || grants["keys:revoke"] || grants["keys:delete"]
	if grants["keys:read"] || keyWrite {
		copyFields("keys:read", "keys")
		if value, exists := view["key_policy_view"]; exists {
			out["key_policy_view"] = value
		}
		for _, field := range []string{"key_metadata_access", "scheduled_rotation_access"} {
			if access, ok := view[field].(map[string]bool); ok {
				out[field] = map[string]bool{"write": access["write"] && grants["keys:rotate"]}
			}
		}
	}
	if corekit.ScopedConsoleRole(session.Role) && (grants["keys:read"] || keyWrite || grants["playground:use"]) {
		// This branch's input aliases were already filtered to admitted teams
		// and contain no global provider routing inventory.
		if models, exists := view["models"]; exists {
			out["models"] = models
		}
	}
	if allowed, _ := view["can_manage_keys"].(bool); allowed && keyWrite {
		out["can_manage_keys"] = true
	}
	if actions, ok := view["member_key_actions"].(map[string][]string); ok {
		filtered := map[string][]string{}
		for team, values := range actions {
			for _, action := range values {
				if grants[action] {
					filtered[team] = append(filtered[team], action)
				}
			}
		}
		out["member_key_actions"] = filtered
	}
	return out
}

// Select immutable schema metadata only; this never resolves applied values.
func publicParameterCatalog(version int) any {
	switch version {
	case 1:
		return config.ParameterDefinitions()
	case 2:
		return config.ParameterDefinitionsV2()
	case 3:
		return config.ParameterDefinitionsV3()
	case 4:
		return config.ParameterDefinitionsV4()
	case 5:
		return config.ParameterDefinitionsV5()
	case 6:
		return config.ParameterDefinitionsV6()
	case 7:
		return config.ParameterDefinitionsV7()
	case 8:
		return config.ParameterDefinitionsV8()
	case 9:
		return config.ParameterDefinitionsV9()
	case 10:
		return config.ParameterDefinitionsV10()
	case 11:
		return config.ParameterDefinitionsV11()
	case 12:
		return config.ParameterDefinitionsV12()
	case 13:
		return config.ParameterDefinitionsV13()
	case 14:
		return config.ParameterDefinitionsV14()
	case 15:
		return config.ParameterDefinitionsV15()
	case 16:
		return config.ParameterDefinitionsV16()
	case 17:
		return config.ParameterDefinitionsV17()
	case 18:
		return config.ParameterDefinitionsV18()
	case 19:
		return config.ParameterDefinitionsV19()
	case 20:
		return config.ParameterDefinitionsV20()
	case 21:
		return config.ParameterDefinitionsV21()
	case 22:
		return config.ParameterDefinitionsV22()
	case 23:
		return config.ParameterDefinitionsV23()
	case 24:
		return config.ParameterDefinitionsV24()
	case 25:
		return config.ParameterDefinitionsV25()
	case 26:
		return config.ParameterDefinitionsV26()
	case 27:
		return config.ParameterDefinitionsV27()
	default:
		return nil
	}
}
