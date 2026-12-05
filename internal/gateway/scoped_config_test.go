package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestScopedConfigInferenceFlagsAndPolicyModelsWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, _ := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["metadata_retention"] = true
	c.Features["usage_tag_defaults"] = true
	c.Features["playground_streaming"] = true
	c.Features["prompt_entitlements"] = true
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"private-label": {"private-value"}}, DefaultsByTeam: map[string]map[string]string{"foreign": {"private-label": "private-value"}}}
	c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "private-plan", Name: "Private plan title", Rights: []string{"prompt_scoped_read"}}}}
	c.Features["prompt_registry"] = true
	c.Features["prompt_scoped_read"] = true
	c.Features["prompt_management"] = true
	c.Features["prompt_render"] = true
	c.Prompts = []config.PromptDefinition{{ID: "private-prompt-id", Name: "Private prompt title", Team: "foreign", Messages: []config.PromptMessage{{Role: "system", Content: "must-not-expose-template"}}}}
	for _, flag := range []string{"console_users", "team_scoped_console", "team_admin_console", "team_policy_enforcement"} {
		c.Features[flag] = true
	}
	for capability, flag := range config.InferenceCapabilityFlags {
		c.Features[flag] = capability != "video"
	}
	c.Models = append(c.Models, config.Model{ID: "foreign-private-alias", Targets: []config.Target{{Provider: "p", Model: "must-not-expose-upstream"}}}, config.Model{ID: "disabled-authorized", Disabled: true, Targets: []config.Target{{Provider: "p", Model: "private-disabled-upstream"}}})
	c.TeamPolicies = []config.TeamPolicy{{Team: "platform", AllowedModels: []string{"public", "disabled-authorized"}, Scopes: []string{"route:chat"}}}
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("scoped-flags-test"))
	user, err := db.CreateConsoleUser(context.Background(), "Scoped flags", "team_admin", []string{"platform"}, digest[:], "test", "flags-user")
	if err != nil {
		t.Fatal(err)
	}
	cookie := s.signSession(fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), user.ID, "scoped-flags-csrf"), c)
	response := adminGet(s, "/api/v1/admin/config", adminCookie+"="+cookie)
	var body struct {
		Features map[string]bool `json:"features"`
		Models   []struct {
			ID      string `json:"id"`
			Targets []any  `json:"targets"`
		} `json:"models"`
		Providers []any `json:"providers"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil {
		t.Fatal(response.Code, response.Body.String())
	}
	if !body.Features["metadata_retention"] {
		t.Fatal("scoped analytics must disclose retention can remove historical metadata")
	}
	// scoped authors write team drafts behind prompt_management
	// (with prompt_scoped_write), so its availability is disclosed; rendering
	// and delegation management stay global-administrator features.
	if !body.Features["prompt_registry"] || !body.Features["prompt_scoped_read"] || !body.Features["prompt_management"] || body.Features["prompt_render"] || body.Features["prompt_delegation_management"] {
		t.Fatal("scoped prompt availability or administrative feature boundary incorrect")
	}
	for _, flag := range []string{"usage_tag_defaults", "playground_streaming", "prompt_entitlements"} {
		if !body.Features[flag] {
			t.Fatalf("scoped availability omitted: %s", flag)
		}
	}
	for _, flag := range config.InferenceCapabilityFlags {
		value, exists := body.Features[flag]
		if !exists || value != c.Features[flag] {
			t.Fatalf("scoped capability flag %s omitted or incorrect", flag)
		}
	}
	if len(body.Models) != 1 || body.Models[0].ID != "public" || len(body.Models[0].Targets) != 0 || len(body.Providers) != 0 {
		t.Fatal("scoped catalog not constrained", response.Body.String())
	}
	for _, private := range []string{"foreign-private-alias", "disabled-authorized", "must-not-expose-upstream", "example.org", "api_key_env", "token_sha256", "private-prompt-id", "Private prompt title", "must-not-expose-template", "private-label", "private-value", "Private plan title", "private-plan"} {
		if strings.Contains(response.Body.String(), private) {
			t.Fatalf("private inventory leaked: %s", private)
		}
	}
}
