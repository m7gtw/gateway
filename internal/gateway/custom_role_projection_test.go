package gateway

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestCustomRoleConfigProjectionDoesNotInheritGlobalInventories(t *testing.T) {
	view := map[string]any{
		"version": int64(7), "admin_role": "viewer", "features": map[string]bool{"ui": true},
		"permissions": []string{"session:read", "config:read", "analytics:read", "providers:read"},
		"providers":   []string{"denied-provider"}, "models": []string{"denied-model"},
		"keys": []string{"denied-bootstrap-key"}, "mcp_servers": []string{"denied-mcp"},
		"rate_policies": []string{"denied-rate-policy"}, "price_book": []string{"denied-price"},
		"license":                  map[string]string{"subject": "denied-license-subject"},
		"future_private_inventory": "denied-future-resource",
		"infrastructure":           map[string]any{"parameter_catalog": "public-schema", "settings": "denied-applied-settings"},
	}
	session := adminSession{Role: "viewer", CustomRoleID: "finance", CustomPermissions: []string{"session:read", "config:read", "analytics:read"}}
	out := projectCustomRoleConfig(view, session, 25)
	raw, err := json.Marshal(out)
	if err != nil || strings.Contains(string(raw), "denied-") {
		t.Fatal("restricted config disclosed an inventory without its permission")
	}
	if !reflect.DeepEqual(out["permissions"], session.CustomPermissions) || out["custom_role_id"] != "finance" {
		t.Fatal("effective identity or permissions lost")
	}
	if _, present := out["infrastructure"]; present || !reflect.DeepEqual(out["parameter_catalog"], config.ParameterDefinitionsV25()) || view["providers"] == nil {
		t.Fatal("public schema removed or original response mutated")
	}
}

func TestCustomRoleConfigProjectionKeepsOnlyQualifiedScopedKeyCapabilities(t *testing.T) {
	view := map[string]any{
		"models": []string{"already-team-filtered"}, "keys": []string{"team-key"},
		"providers": []string{"denied-provider"}, "can_manage_keys": true,
		"permissions":               []string{"keys:read", "keys:rotate", "keys:manage"},
		"member_key_actions":        map[string][]string{"team-a": {"keys:create", "keys:rotate"}},
		"key_metadata_access":       map[string]bool{"write": true},
		"scheduled_rotation_access": map[string]bool{"write": true},
	}
	session := adminSession{Role: "team_admin", CustomRoleID: "rotator", CustomPermissions: []string{"keys:read", "keys:rotate"}}
	out := projectCustomRoleConfig(view, session)
	if out["can_manage_keys"] != true || !reflect.DeepEqual(out["member_key_actions"], map[string][]string{"team-a": {"keys:rotate"}}) {
		t.Fatal("key capability escaped or lost its explicit fine-action ceiling")
	}
	if !reflect.DeepEqual(out["models"], view["models"]) || !reflect.DeepEqual(out["providers"], []any{}) {
		t.Fatal("scoped alias projection confused with global provider inventory")
	}
	session.CustomPermissions = []string{"keys:read"}
	out = projectCustomRoleConfig(view, session)
	if out["can_manage_keys"] != false || out["key_metadata_access"].(map[string]bool)["write"] || out["scheduled_rotation_access"].(map[string]bool)["write"] {
		t.Fatal("read-only custom role inherited key write capability")
	}
}

func TestCustomRoleConfigProjectionPreservesExistingBuiltinResponses(t *testing.T) {
	view := map[string]any{"providers": []string{"builtin-visible"}, "can_manage": true}
	out := projectCustomRoleConfig(view, adminSession{Role: "admin"})
	if !reflect.DeepEqual(out, view) {
		t.Fatal("unassigned builtin response changed")
	}
}

func TestCustomRoleScopedConfigReceivesRequestedPublicMetadataWithoutInfrastructure(t *testing.T) {
	view := map[string]any{"models": []any{}, "permissions": []string{"config:read"}}
	session := adminSession{Role: "team_viewer", CustomRoleID: "reader", CustomPermissions: []string{"config:read"}}
	for _, version := range []int{1, 12, 24} {
		out := projectCustomRoleConfig(view, session, version)
		if _, exists := out["infrastructure"]; exists || out["parameter_catalog"] == nil {
			t.Fatal("scoped public metadata fabricated or depended on applied infrastructure")
		}
		raw, _ := json.Marshal(out["parameter_catalog"])
		var shape struct {
			Version int `json:"version"`
		}
		if json.Unmarshal(raw, &shape) != nil || shape.Version != version {
			t.Fatal("scoped response ignored its explicitly requested metadata version")
		}
	}
}

func TestCustomRolePromptAuthorTeamProjectionRequiresItsOwnAction(t *testing.T) {
	view := map[string]any{
		"prompt_author_teams":     []string{"team_admitted"},
		"permissions":             []string{"config:read", "prompts:read", "prompts:write"},
		"providers":               []string{"denied-provider"},
		"future_prompt_inventory": "denied-unreviewed-field",
	}
	for _, permission := range []string{"prompts:write", "prompts:read", "prompts:publish"} {
		t.Run(permission, func(t *testing.T) {
			session := adminSession{Role: "user", CustomRoleID: "prompt-profile", CustomPermissions: []string{"config:read", permission}}
			out := projectCustomRoleConfig(view, session, 25)
			teams, exists := out["prompt_author_teams"]
			if exists != (permission == "prompts:write") || (exists && !reflect.DeepEqual(teams, view["prompt_author_teams"])) {
				t.Fatal("author team IDs inherited from a different prompt permission")
			}
			raw, err := json.Marshal(out)
			if err != nil || strings.Contains(string(raw), "denied-") {
				t.Fatal("prompt action leaked unrelated inventory")
			}
		})
	}
}
