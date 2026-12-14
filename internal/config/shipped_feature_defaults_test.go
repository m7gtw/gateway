package config

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

var shippedDisabledFeatureDefaults = []string{
	"prompt_scoped_write", "prompt_scoped_publish", "prompt_delegation_management", "image_token_pricing", "quota_image_tokens",
	"custom_roles", "custom_roles_management",
	"key_policies", "key_metadata_tags", "scheduled_key_rotation", "key_expiry_warnings",
	"conditional_routing", "system_prompt", "provider_network", "provider_passthrough", "provider_passthrough_usage", "calendar_budget_periods", "lifetime_budget_limits", "temporary_budget_increases", "global_budget_limits", "provider_budget_limits",
	"model_rate_limits", "key_model_rate_limits", "long_window_rate_limits",
	"identity_details", "request_log_columns", "ask_ai", "ask_ai_actions", "log_destinations",
	"secret_manager", "guardrail_policies", "request_guardrails", "guardrail_compliance", "playground_media", "playground_decisions", "playground_parameters", "playground_message_cost", "playground_cost_details", "playground_decision_media", "playground_realtime", "playground_save_session", "playground_compare_turns", "playground_request_options", "playground_prompts", "playground_dialects", "playground_stream_content", "playground_tools",
	"cost_adjustments", "cost_optimization", "mcp_catalog", "mcp_tool_search", "mcp_openapi_tools", "mcp_execution_audit", "durable_queues", "analytics_store_usage", "analytics_store_request_logs", "mcp_discovery_history", "mcp_ingress", "mcp_composition", "mcp_submissions", "mcp_session_management", "mcp_credential_reuse", "mcp_token_exchange", "extensions", "extension_guardrails", "extension_submissions", "extension_javascript", "mcp_code_mode", "asset_discovery", "skill_registry",
	"skill_management", "skill_entitlements", "request_parameter_policy", "model_aliases", "model_follows", "codex_model_catalog", "request_journey", "client_source_metadata",
	"skill_management", "skill_entitlements", "native_skills", "request_parameter_policy", "model_aliases", "model_follows", "codex_model_catalog",
	"skill_management", "skill_entitlements", "native_skills", "skill_signing", "request_parameter_policy", "model_aliases", "model_follows", "codex_model_catalog",
	"skill_management", "skill_entitlements", "native_skills", "skill_signing", "skill_marketplace", "request_parameter_policy", "model_aliases", "model_follows", "codex_model_catalog",
	"skill_management", "skill_entitlements", "native_skills", "skill_signing", "skill_marketplace", "skill_submissions", "request_parameter_policy", "model_aliases", "model_follows", "codex_model_catalog",
	"distributed_semantic_cache", "content_capture", "prompt_json_schema", "alert_digests", "managed_key_cache", "provider_key_rotation", "session_key_rotation", "source_ip_controls", "client_ip_logging", "provider_credential_pools", "provider_credential_cooldowns", "audit_retention", "legal_holds", "end_user_deletion",
	"skill_management", "skill_entitlements", "request_parameter_policy", "model_aliases", "model_follows", "codex_model_catalog", "request_journey", "agent_sessions", "client_source_metadata",
	"distributed_semantic_cache", "content_capture", "prompt_json_schema", "alert_digests", "managed_key_cache", "provider_key_rotation", "session_key_rotation", "source_ip_controls", "client_ip_logging", "provider_credential_pools", "provider_credential_cooldowns",
	"distributed_semantic_cache", "content_capture", "prompt_json_schema", "alert_digests", "managed_key_cache", "provider_key_rotation", "session_key_rotation", "source_ip_controls", "client_ip_logging", "provider_credential_pools", "provider_credential_cooldowns", "audit_retention", "legal_holds", "end_user_deletion", "analytics_saved_views", "audit_tamper_evidence", "content_key_rotation",
	"distributed_semantic_cache", "content_capture", "prompt_json_schema", "alert_digests", "managed_key_cache", "provider_key_rotation", "session_key_rotation", "source_ip_controls", "client_ip_logging", "provider_credential_pools", "provider_credential_cooldowns", "audit_retention", "legal_holds", "end_user_deletion", "analytics_saved_views", "audit_tamper_evidence", "guardrail_streaming",
	"mcp_progress_relay",
	"mcp_client_credentials",
	"mcp_aws_sigv4",
	"responses_cache_options",
	"budget_fallbacks",
	"mcp_apps",
	"management_mcp",
	"artifacts",
	"mcp_request_replay",
}

// The shipped configuration starts with one shared console token: the
// read-only viewer session is opt-in, so no second hash is needed.
func TestShippedConfigurationStartsWithoutAViewerToken(t *testing.T) {
	shippedEnvironment(t)
	t.Setenv("GATEWAY_UI_VIEWER_SHA256", "")
	c, err := loadShipped(t)
	if err != nil {
		t.Fatalf("the shipped configuration needs a viewer token hash: %v", err)
	}
	if c.Features["admin_viewer"] {
		t.Fatal("admin_viewer is on in the shipped configuration")
	}
	// Turning it on still requires the second hash.
	c.Features["admin_viewer"] = true
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "admin_viewer requires a distinct SHA-256 viewer token") {
		t.Fatalf("admin_viewer on without its hash: %v", err)
	}
}

func TestShippedDisabledFeatureDefaults(t *testing.T) {
	base, err := os.ReadFile("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	mirror, err := os.ReadFile("../../deploy/helm/gateway/files/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(base, mirror) {
		t.Fatal("base and Helm behavior YAML differ")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(base, &doc); err != nil {
		t.Fatal(err)
	}
	root := doc.Content[0]
	var features *yaml.Node
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "features" {
			features = root.Content[i+1]
		}
	}
	if features == nil {
		t.Fatal("missing features mapping")
	}
	for _, id := range shippedDisabledFeatureDefaults {
		t.Run(id, func(t *testing.T) {
			if !KnownFeature(id) {
				t.Fatal("not in feature catalog")
			}
			if got, want := RuntimeMutableFeature(id), id != "secret_manager" && id != "provider_key_rotation" && id != "session_key_rotation" && id != "content_key_rotation" && id != "source_ip_controls"; got != want {
				t.Fatalf("runtime mutability = %v, want %v", got, want)
			}
			for i := 0; i < len(features.Content); i += 2 {
				if features.Content[i].Value == id {
					n := features.Content[i+1]
					if n.Tag != "!!bool" || n.Value != "false" {
						t.Fatal("default must be native YAML false")
					}
					return
				}
			}
			t.Fatal("shipped default must explicitly declare false")
		})
	}
}

func TestShippedDisabledFeatureDefaultsMatchOmission(t *testing.T) {
	c := extensionConfig(t)
	declared := make(map[string]bool, len(c.Features))
	for id, enabled := range c.Features {
		declared[id] = enabled
	}
	for _, id := range shippedDisabledFeatureDefaults {
		delete(c.Features, id)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("omitted profile: %v", err)
	}
	for _, f := range FeatureCatalog {
		if c.Features[f.ID] != declared[f.ID] {
			t.Fatalf("omission changed %s", f.ID)
		}
	}
	for _, id := range shippedDisabledFeatureDefaults {
		c.Features[id] = false
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("explicit-false profile: %v", err)
	}
	if !reflect.DeepEqual(c.Features, declared) {
		t.Fatal("non-target feature defaults changed")
	}
}
