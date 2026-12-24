package config

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

//go:embed edition/defaults.json
var editionBytes []byte

type EditionManifest struct {
	Version  int             `json:"version"`
	Defaults map[string]bool `json:"defaults"`
}

var compiledEdition EditionManifest
var compiledEditionError error

func init() { compiledEdition, compiledEditionError = ParseEditionManifest(editionBytes) }

// ParseEditionManifest accepts sparse BOOLEAN overrides only. Absence preserves
// the existing fallback/profile; it never chooses commercial rights or resources.
func ParseEditionManifest(raw []byte) (EditionManifest, error) {
	invalid := errors.New("invalid edition manifest: require version 1 and unique known boolean defaults")
	if len(raw) > 64<<10 {
		return EditionManifest{}, invalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return EditionManifest{}, invalid
	}
	out := EditionManifest{Defaults: map[string]bool{}}
	seen := map[string]bool{}
	for d.More() {
		t, err := d.Token()
		key, ok := t.(string)
		if err != nil || !ok || seen[key] {
			return EditionManifest{}, invalid
		}
		seen[key] = true
		switch key {
		case "version":
			t, err = d.Token()
			if err != nil || t != json.Number("1") {
				return EditionManifest{}, invalid
			}
			out.Version = 1
		case "defaults":
			t, err = d.Token()
			if err != nil || t != json.Delim('{') {
				return EditionManifest{}, invalid
			}
			for d.More() {
				t, err = d.Token()
				id, ok := t.(string)
				if err == nil && ok {
					if renamed, retired := RetiredFeatureID(id); retired {
						return EditionManifest{}, fmt.Errorf("invalid edition manifest: feature %s was renamed to %s", id, renamed)
					}
				}
				if err != nil || !ok || !KnownFeature(id) {
					return EditionManifest{}, invalid
				}
				if _, exists := out.Defaults[id]; exists {
					return EditionManifest{}, invalid
				}
				t, err = d.Token()
				enabled, ok := t.(bool)
				if err != nil || !ok {
					return EditionManifest{}, invalid
				}
				out.Defaults[id] = enabled
			}
			t, err = d.Token()
			if err != nil || t != json.Delim('}') {
				return EditionManifest{}, invalid
			}
		default:
			return EditionManifest{}, invalid
		}
	}
	token, err = d.Token()
	if err != nil || token != json.Delim('}') || !seen["version"] || !seen["defaults"] {
		return EditionManifest{}, invalid
	}
	if _, err = d.Token(); err != io.EOF {
		return EditionManifest{}, invalid
	}
	flags := maps.Clone(builtInEditionDefaults)
	for id, v := range out.Defaults {
		flags[id] = v
	}
	suppressOmittedFeatureDefaults(flags, out.Defaults)
	if err := ValidateEditionDependencies(flags); err != nil {
		return EditionManifest{}, err
	}
	return out, nil
}

// The validation profile defaults every known flag on in both editions.
var builtInEditionDefaults = func() map[string]bool {
	defaults := make(map[string]bool, len(FeatureCatalog))
	for _, feature := range FeatureCatalog {
		defaults[feature.ID] = true
	}
	return defaults
}()

// An omitted default follows its hard prerequisites. Explicit settings
// still go through dependency validation, including explicit true.
func suppressOmittedFeatureDefaults(flags, declared map[string]bool) {
	for changed := true; changed; {
		changed = false
		for id := range builtInEditionDefaults {
			if _, explicit := declared[id]; explicit || !flags[id] {
				continue
			}
			if missingFlagDependency(flags, id) != "" {
				flags[id] = false
				changed = true
			}
		}
	}
}

// ApplyFeatureOverrides layers a control snapshot over a fresh copy of the
// base configuration. Re-evaluate the affected family of omitted defaults
// against the new overrides without changing explicit YAML or console values.
func (c *Config) ApplyFeatureOverrides(overrides map[string]bool) {
	c.restoreRequestedFeatures()
	for id, enabled := range overrides {
		c.Features[id] = enabled
	}
	if c.DeclaredFeatures == nil {
		return
	}
	explicit := maps.Clone(c.DeclaredFeatures)
	for id := range overrides {
		explicit[id] = true
	}
	for id := range builtInEditionDefaults {
		if !explicit[id] {
			c.Features[id] = editionDefault(id)
		}
	}
	suppressOmittedFeatureDefaults(c.Features, explicit)
}

func editionDefaults() map[string]bool {
	out := maps.Clone(builtInEditionDefaults)
	for id, v := range compiledEdition.Defaults {
		out[id] = v
	}
	return out
}
func editionDefault(id string) bool {
	if v, ok := compiledEdition.Defaults[id]; ok {
		return v
	}
	return builtInEditionDefaults[id]
}
func EditionManifestJSON() ([]byte, error) {
	if compiledEditionError != nil {
		return nil, compiledEditionError
	}
	out, err := json.MarshalIndent(compiledEdition, "", "  ")
	return append(out, '\n'), err
}

// Unconditional flag-only prerequisites from the existing runtime validators.
// Resource/secret/model-dependent validation still belongs to Config.Validate;
// build tooling never invents a database, identity, provider or credential.
var editionDependencies = map[string][]string{
	// Declared from the validators that already refused them, so
	// the catalog and the feature table show every flag dependency.
	"exact_chat_cache":                {"semantic_cache"},
	"cache_only_requests":             {"semantic_cache"},
	"cache_groups":                    {"semantic_cache"},
	"cache_hit_savings":               {"semantic_cache"},
	"chat_cache_cross_tenant":         {"exact_chat_cache"},
	"client_ip_logging":               {"source_ip_controls"},
	"guardrail_stream_responses_mask": {"guardrail_streaming"},
	"system_prompt_leak_check":        {"guardrails"},
	PresidioMaskFlag:                  {"guardrails"},
	ReversibleMaskFlag:                {"guardrails", "guardrail_tool_calls"},
	"judge_guardrail_decision_models": {"judge_guardrails", "systemone_decisions"},
	ConcurrentChecksFlag:              {"guardrails"},
	"generic_secret_detector":         {"guardrails"},
	"image_url_download":              {"image_input_translation"},
	"log_destination_management":      {"log_destinations", "ui"},
	"prompt_scoped_write":             {"prompt_management", "prompt_scoped_read", "console_users", "granular_rbac"},
	"prompt_scoped_publish":           {"prompt_scoped_write"},
	"prompt_delegation_management":    {"prompt_management", "console_users", "granular_rbac"},
	"custom_roles_management":         {"ui", "console_users", "granular_rbac"},
	"custom_roles":                    {"console_users", "granular_rbac"},
	"calendar_budget_periods":         {"budget_limits"},
	"global_budget_limits":            {"budget_limits"},
	"provider_budget_limits":          {"budget_limits"},
	"temporary_budget_increases":      {"budget_limits"},
	"budget_fallbacks":                {"budget_limits"},
	"lifetime_budget_limits":          {"budget_limits"},
	"proxy_pools":                     {"provider_network"},
	"model_rate_limits":               {"rate_limits"},
	"key_model_rate_limits":           {"rate_limits"},
	"long_window_rate_limits":         {"rate_limits"},
	"provider_credential_cooldowns":   {"provider_credential_pools"},
	"enterprise_trial":                {"enterprise_license"},
	"feature_plan_entitlements":       {"plan_entitlements"},
	"organization_plan_entitlements":  {"plan_entitlements", "organizations"},
	"license_management":              {"enterprise_license", "ui"},
	"setup_token":                     {"ui", "console_users"},
	"user_invitations":                {"console_users"}, "invitation_email": {"user_invitations"}, "idp_team_sync": {"console_users", "team_management", "team_scoped_console"}, "organization_admins": {"organizations", "console_users", "granular_rbac", "team_scoped_console", "team_admin_console"}, "user_bulk_management": {"user_invitations"}, "membership_roles": {"team_admin_console"},
	"distributed_exact_cache": {"exact_cache"}, "distributed_semantic_cache": {"semantic_cache"}, "identity_ownership": {"identity_management", "team_management", "console_users"}, "oidc_group_policy": {"oidc_login"},
	"playground_streaming": {"playground", "chat_completions"}, "playground_images": {"playground"}, "playground_media": {"playground"}, "playground_decisions": {"playground"}, "playground_parameters": {"playground"}, "playground_message_cost": {"playground"}, "playground_cost_details": {"playground"}, "playground_decision_media": {"playground", "playground_decisions"}, "playground_realtime": {"playground"}, "playground_save_session": {"playground"}, "playground_agent_builder": {"playground"}, "playground_compare_turns": {"playground"}, "playground_request_options": {"playground"}, "playground_prompts": {"playground"}, "playground_dialects": {"playground"}, "playground_stream_content": {"playground"}, "playground_tools": {"playground"},
	"key_rotation": {"identity_management"}, "tpd_limits": {"tpm_limits"}, "end_user_budgets": {"end_user_tracking"}, "ai_tool_budgets": {"agent_recognition"}, "end_user_rate_limits": {"rate_limits", "end_user_tracking"},
	"mcp_team_credentials": {"mcp_execution"}, "guardrail_compliance": {"guardrails", "playground"}, "request_guardrails": {"guardrails"}, "team_policy_enforcement": {"team_management", "identity_management"}, "team_policy_management": {"team_policy_enforcement"},
	"quota_video": {"quota_media", "durable_usage", "video_generation"}, "quota_image_tokens": {"quota_media"}, "jwt_inference": {"identity_management"},
	"usage_tag_management": {"usage_tags", "ui"}, "attribution_groups": {"usage_analytics"}, "customer_portal": {"budget_limits", "usage_analytics"}, "customer_portal_credentials": {"customer_portal"}, "customer_self_service": {"customer_portal"}, "customer_budget_windows": {"customer_portal"}, "billing_connectors": {"quota_finance"}, "optimization_insights": {"usage_analytics"}, "external_usage_connectors": {"usage_analytics"}, "usage_tags": {"usage_analytics"}, "usage_tag_defaults": {"usage_tags"}, "usage_tag_scoped_defaults": {"usage_tag_defaults"}, "usage_tag_provenance": {"usage_tags"}, "video_job_owner": {"identity_ownership", "quota_video"}, "mcp_composition_snapshot": {"mcp_composition", "mcp_connect"}, "mcp_protocol_2026_07_28": {"mcp_execution"}, "mcp_scheduled_health": {"mcp_health_checks"}, "mcp_boot_discovery_history": {"mcp_health_checks"}, "mcp_execution_chain": {"mcp_execution_audit", "audit_tamper_evidence"}, "mcp_user_static_credentials": {"mcp_user_oauth"}, "gemini_retries": {"inference_retries"},
	"skill_registry": {"ui"}, "skill_entitlements": {"skill_registry", "plan_entitlements"}, "skill_management": {"skill_registry"}, "native_skills": {"anthropic_messages"}, "skill_signing": {"skill_registry"}, "skill_marketplace": {"skill_registry"}, "skill_submissions": {"skill_registry", "skill_management"},
	"scheduled_key_rotation":     {"key_rotation"},
	"health_based_routing":       {"active_health_checks"},
	"shared_circuit_breaker":     {"circuit_breaker"},
	"provider_passthrough_usage": {"provider_passthrough"},
	"prompt_json_schema":         {"prompt_registry"}, "system_prompt": {"prompt_registry"}, "prompt_registry": {"ui"}, "prompt_api": {"prompt_registry"}, "prompt_api_render": {"prompt_api"}, "prompt_tracking": {"prompt_registry"}, "prompt_events": {"prompt_registry"}, "playground_prompt_variants": {"playground_prompts"}, "prompt_improve": {"prompt_registry", "prompt_management"}, "prompt_labels": {"prompt_registry", "prompt_management"}, "prompt_management": {"prompt_registry"}, "prompt_render": {"prompt_registry"}, "prompt_scoped_read": {"prompt_registry", "team_scoped_console", "console_users"}, "prompt_entitlements": {"plan_entitlements", "prompt_scoped_read"},
	"realtime_client_secrets": {"realtime"}, "responses_lifecycle": {"openai_responses"}, "conversations": {"openai_responses"}, "containers": {"openai_responses"}, "durable_usage": {"usage_analytics"},
	"boot_settings_management": {"ui"}, "logging_management": {"ui"}, "realtime_management": {"realtime", "ui"},
	"stream_timeout_management": {"stream_timeouts", "ui"}, "resilience_management": {"circuit_breaker", "ui"}, "cache_backend_management": {"ui", "exact_cache"},
	"evals_public_api": {"evals"}, "review_multi_annotator": {"evals"}, "review_automations": {"evals", "trace_query", "span_store"}, "evaluation_results": {"evals"}, "agent_insights": {"trace_explorer"}, "evaluation_tracing": {"evaluation_results"}, "evaluation_metrics": {"evaluation_results"}, "evaluation_monitors": {"evaluation_results"}, "evaluators": {"evaluation_tracing", "trace_query", "span_store", "eval_capture"}, "code_evaluators": {"evaluators"}, "pricing_coverage": {"usage_valuation"}, "tool_call_analytics": {"trace_explorer"}, "session_explorer": {"trace_explorer", "session_tracking"}, "end_user_pages": {"trace_explorer", "end_user_tracking"}, "quality_kpi_cards": {"evaluation_metrics", "usage_analytics"}, "query_tool_fields": {"trace_query", "span_store"}, "query_review_queue": {"trace_query", "evals"}, "alias_evaluator_usage": {"evaluators"}, "experiment_traces": {"evaluation_tracing"}, "regression_suites": {"experiment_traces"}, "remote_experiments": {"experiment_traces"}, "experiment_summaries": {"experiment_traces"}, "agent_evaluations": {"experiment_traces", "evals_public_api"}, "agent_simulation": {"experiment_traces", "session_tracking"}, "route_experiments": {"canary_routing", "evaluators", "span_store"}, "judge_guardrails": {"guardrails", "evaluators"}, "failure_insights": {"usage_valuation", "span_store"}, "trace_latency_monitors": {"evaluation_monitors", "span_store"}, "cost_request_insights": {"usage_valuation"}, "cost_price_source_label": {"usage_valuation"}, "alert_webhook_headers": {"alert_channels"}, "rate_limit_observe_mode": {"rate_limits"}, "eval_capture": {"evals"}, "content_capture_evaluation": {"content_capture"}, "content_capture_media": {"content_capture"}, "stored_content_redaction": {"content_capture"}, "content_capture_reasoning": {"content_capture"}, "content_capture": {"console_users"}, "fine_tuning": {"batches"}, "evals": {"ui", "chat_completions"}, "vector_stores": {"embeddings"},
	"usage_valuation": {"usage_analytics"}, "usage_revaluation": {"usage_valuation"}, "attempt_charge_lines": {"usage_valuation"}, "budget_charge_reports": {"usage_valuation", "budget_limits"}, "image_token_pricing": {"price_source_cost_map"}, "analytics_export": {"usage_analytics"}, "playground": {"ui"}, "preserve_chat_body": {"chat_completions"},
	"decision_translation": {"systemone_decisions"}, "boot_settings_view": {"ui"}, "admin_model_editor": {"ui"}, "provider_management": {"ui"}, "mcp_management": {"ui", "mcp_registry"}, "feature_management": {"ui"}, "rate_policy_management": {"ui", "identity_management", "team_management"},
	"end_user_tracking": {"usage_analytics"}, "request_timing": {"usage_analytics"}, "mcp_health_checks": {"mcp_execution", "ui"}, "oidc_rp_logout": {"oidc_login"}, "recycle_bin": {"identity_management", "ui"},
	"analytics_rollup_reads": {"analytics_rollups"}, "custom_dashboards": {"usage_analytics"}, "analytics_store_usage": {"usage_analytics"}, "analytics_store_request_logs": {"request_logs"}, "trace_query": {"request_logs"}, "topics": {"evals", "span_store"}, "topics_findings": {"alert_rules", "span_store"}, "topics_custom_facets": {"topics"}, "analytics_rollups": {"usage_analytics"}, "request_attempts": {"request_logs"}, "journey_attempt_lines": {"request_journey", "attempt_charge_lines"}, "session_tracking": {"request_logs"}, "request_log_live_tail": {"request_logs"}, "request_journey": {"request_logs"}, "agent_sessions": {"session_tracking"}, "agent_recognition": {"agent_sessions", "span_store"}, "agent_transcript_ingest": {"agent_recognition"}, "otlp_ingest": {"span_store"}, "public_trace_api": {"span_store"}, "evaluation_result_retention": {"metadata_retention", "evals"}, "span_store": {"usage_analytics"}, "trace_explorer": {"span_store", "ui"}, "request_replay": {"content_capture", "span_store", "evaluation_tracing"}, "mcp_request_replay": {"request_replay", "mcp_execution"}, "analytics_store_spans": {"span_store"}, "client_source_metadata": {"request_logs", "source_ip_controls"}, "request_log_columns": {"request_logs"}, "request_logs": {"ui", "usage_analytics"}, "analytics_saved_views": {"usage_analytics"},
	"analytics_comparison": {"usage_analytics"}, "analytics_status_breakdown": {"usage_analytics"}, "request_log_export": {"request_logs"}, "request_log_status_code": {"request_logs"}, "audit_explorer": {"ui"}, "audit_export": {"audit_explorer"},
	"model_registry_general_benchmarks": {"model_registry"},
	"model_follows":                     {"model_aliases"},
	"organization_model_aliases":        {"organizations", "model_aliases"},
	"quota_background_responses":        {"responses_lifecycle"},
	"streaming_file_uploads":            {"batches"},
	"provider_batches":                  {"batches"},
	"message_batches":                   {"batches", "anthropic_messages"},
	"stage_denominators":                {"usage_analytics"},
	"model_registry_lifecycle":          {"model_registry"},
	"model_registry_history":            {"model_registry"},
	"model_registry_rss":                {"model_registry_history"},
	"model_registry_coding_benchmarks":  {"model_registry"},
	"model_registry_value_benchmarks":   {"model_registry"},
	"model_registry_cost_comparison":    {"model_registry"},
	"model_registry_compare":            {"model_registry"},
	"model_registry_providers":          {"model_registry"},
	"model_registry_filters":            {"model_registry"},
	"model_registry":                    {"ui"}, "model_registry_management": {"model_registry"},
	"model_rankings": {"external_model_catalog"}, "model_rankings_management": {"model_rankings", "ui"},
	"advisory_cost_calculator": {"external_model_catalog"}, "public_model_hub": {"ui"}, "ask_ai_actions": {"ask_ai"}, "public_hub_mcp_servers": {"public_model_hub", "mcp_registry"}, "public_hub_agents": {"public_model_hub", "a2a_agents"}, "public_hub_skills": {"public_model_hub", "skill_registry"}, "provider_catalog": {"ui"}, "api_access_catalog": {"ui"}, "catalog_onboarding": {"external_model_catalog", "admin_model_editor"}, "price_source_cost_map": {"automatic_price_catalog"}, "price_source_modelsdev": {"automatic_price_catalog"}, "automatic_price_catalog": {"external_model_catalog"}, "catalog_review": {"automatic_price_catalog"}, "reversible_disable": {"identity_management"}, "trash_restore": {"recycle_bin", "reversible_disable"}, "adaptive_routing_native": {"adaptive_routing"}, "admission_fairness": {"destination_limits"}, "canary_shadow": {"canary_routing"}, "canary_auto_rollback": {"canary_routing"}, "routing_versions": {"admin_model_editor"}, "authenticated_provider_catalog": {"external_model_catalog"},
	"identity_management": {"ui", "team_management"}, "team_management": {"ui"}, "endpoint_catalog": {"ui"}, "key_deletion": {"identity_management"}, "team_deletion": {"team_management"}, "admin_viewer": {"ui"},
	"scim_groups": {"scim", "team_management"}, "scim": {"console_users", "granular_rbac"}, "identity_details": {"identity_inventory"}, "identity_inventory": {"ui", "identity_management", "team_management", "console_users"}, "granular_rbac": {"console_users"}, "console_users": {"ui"}, "team_scoped_console": {"console_users", "team_management", "identity_management", "usage_analytics", "request_logs"}, "team_admin_console": {"team_scoped_console"},
	"budget_limits": {"durable_usage"}, "tpm_limits": {"durable_usage"}, "quota_management": {"ui"}, "quota_streaming": {"stream_usage"}, "quota_manual_release": {"quota_finance"}, "stream_settle_on_disconnect": {"stream_usage"}, "stream_settle_overrides": {"stream_usage"}, "speech_buffer": {"audio_speech"}, "speech_voices": {"audio_speech"}, "speech_polly": {"audio_speech"}, "speech_azure": {"audio_speech"}, "speech_gemini": {"audio_speech"}, "gemini_interactions_agents": {"gemini_interactions"}, "google_code_assist": {"subscription_passthrough"}, "quota_finance": {"quota_management", "durable_usage"},
	"tool_aware_routing": {"auto_routing"}, "auto_route_session_hold": {"auto_routing"}, "auto_route_tuning": {"auto_routing", "content_capture"}, "request_attribute_routing": {"conditional_routing"},
	"metrics_auth":        {"metrics_endpoint"},
	"local_inference_gpu": {"local_inference"}, "local_inference_metal": {"local_inference_gpu"}, "local_inference_nvidia": {"local_inference_gpu"}, "local_inference_mig": {"local_inference_nvidia"},
	"console_branding": {"ui"}, "branding_management": {"console_branding"}, "access_group_management": {"access_groups", "ui"}, "organizations": {"team_management"}, "organization_management": {"organizations", "ui"}, "alert_channel_management": {"alert_channels", "ui"}, "operational_alerts": {"alert_channels"}, "alert_digests": {"alert_channels"}, "alert_signing_rotation": {"alert_channels"}, "entitlement_management": {"plan_entitlements", "ui"},
	"mcp_user_oauth": {"mcp_execution", "console_users"}, "mcp_connect": {"mcp_execution", "mcp_registry", "ui"}, "mcp_execution": {"mcp_registry"}, "mcp_tool_search": {"mcp_execution", "mcp_registry"}, "mcp_openapi_tools": {"mcp_connect"}, "mcp_execution_audit": {"mcp_execution"}, "mcp_discovery_history": {"mcp_connect"}, "mcp_ingress": {"mcp_execution", "mcp_registry"}, "mcp_composition": {"mcp_ingress"}, "mcp_submissions": {"mcp_connect"}, "mcp_session_management": {"mcp_ingress"}, "mcp_credential_reuse": {"mcp_user_oauth"}, "mcp_token_exchange": {"mcp_execution"}, "mcp_tool_scan": {"mcp_execution"}, "mcp_argument_conditions": {"mcp_execution"}, "extension_guardrails": {"extensions", "guardrails"}, "extension_submissions": {"extensions"}, "extension_javascript": {"extensions"}, "mcp_code_mode": {"extension_javascript", "mcp_execution", "mcp_registry"}, "oidc_providers": {"oidc_login", "ui", "console_users"}, "oidc_provider_management": {"ui", "console_users"}, "oidc_login": {"ui", "console_users"}, "saml_login": {"ui", "console_users"}, "saml_encrypted_assertions": {"saml_login"}, "saml_single_logout": {"saml_login"}, "federated_jit": {"console_users", "granular_rbac", "team_scoped_console"}, "saml_management": {"ui", "console_users"}, "oidc_backchannel_logout": {"oidc_login", "ui", "console_users"}, "oidc_epoch_guard": {"oidc_login"}, "guardrail_management": {"guardrails", "ui"}, "price_book_management": {"ui", "manual_price_catalog"}, "guardrail_streaming": {"guardrails", "stream_usage"},
	"mcp_progress_relay":     {"mcp_ingress"},
	"mcp_apps":               {"mcp_ingress"},
	"management_mcp":         {"mcp_ingress", "console_users", "identity_ownership"},
	"artifacts":              {"mcp_ingress", "console_users", "identity_ownership"},
	"mcp_client_credentials": {"mcp_execution"},
	"mcp_aws_sigv4":          {"mcp_execution"},
}

// EditionDependencies returns the flags that id requires, in catalog order of
// declaration; the docs' flag reference prints them (cmd/edition -flags).
func EditionDependencies(id string) []string {
	return append([]string(nil), editionDependencies[id]...)
}

func ValidateEditionDependencies(flags map[string]bool) error {
	keys := slices.Sorted(maps.Keys(editionDependencies))
	for _, child := range keys {
		if !flags[child] {
			continue
		}
		for _, parent := range editionDependencies[child] {
			if !flags[parent] {
				return fmt.Errorf("edition flag %s requires %s", child, parent)
			}
		}
	}
	for _, child := range slices.Sorted(maps.Keys(editionAnyDependencies)) {
		if !flags[child] {
			continue
		}
		for _, group := range editionAnyDependencies[child] {
			if !slices.ContainsFunc(group, func(p string) bool { return flags[p] }) {
				return fmt.Errorf("edition flag %s requires %s", child, strings.Join(group, " or "))
			}
		}
	}
	return nil
}

// editionAnyDependencies are the "one of" prerequisites: each group needs at
// least one of its flags on (the validators refuse the same).
var editionAnyDependencies = map[string][][]string{
	"quota_streaming":            {{"budget_limits", "tpm_limits"}},
	"quota_native_protocols":     {{"budget_limits", "tpm_limits"}},
	"quota_embeddings":           {{"budget_limits", "tpm_limits"}},
	"quota_media":                {{"budget_limits", "tpm_limits"}},
	"end_user_budgets":           {{"budget_limits", "tpm_limits"}},
	"hierarchical_quotas":        {{"budget_limits", "tpm_limits"}},
	"single_charge_settlement":   {{"budget_limits", "tpm_limits"}},
	"quota_background_responses": {{"budget_limits", "tpm_limits"}},
	"quota_subject_lists":        {{"budget_limits", "tpm_limits"}},
	"membership_budgets":         {{"budget_limits", "tpm_limits"}},
	"ai_tool_budgets":            {{"budget_limits", "tpm_limits"}},
	"federated_jit":              {{"oidc_login", "saml_login"}},
	"idp_team_sync":              {{"oidc_login", "saml_login", "scim_groups"}},
}

// EditionAnyDependencies returns the flag's "one of" prerequisite groups.
func EditionAnyDependencies(id string) [][]string {
	out := [][]string{}
	for _, g := range editionAnyDependencies[id] {
		out = append(out, append([]string(nil), g...))
	}
	return out
}

// BundledProfileYAML transforms only a publisher's default profile. Never call
// this on an explicit operator file. With no selections it preserves bytes.
func BundledProfileYAML(base []byte) ([]byte, error) {
	if compiledEditionError != nil {
		return nil, compiledEditionError
	}
	return renderEditionProfile(base, compiledEdition)
}
func renderEditionProfile(base []byte, edition EditionManifest) ([]byte, error) {
	c, err := decodeConfig(base, true)
	if err != nil {
		return nil, err
	}
	for id, v := range edition.Defaults {
		if !KnownFeature(id) {
			return nil, errors.New("unknown edition flag")
		}
		c.Features[id] = v
	}
	if err := ValidateEditionDependencies(c.Features); err != nil {
		return nil, err
	}
	if len(edition.Defaults) == 0 {
		return bytes.Clone(base), nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(base, &doc); err != nil {
		return nil, errors.New("invalid default profile")
	}
	root := doc.Content[0]
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, id := range slices.Sorted(maps.Keys(c.Features)) {
		v := "false"
		if c.Features[id] {
			v = "true"
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: id}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: v})
	}
	found := false
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "features" {
			node.Anchor = root.Content[i+1].Anchor
			*root.Content[i+1] = *node
			found = true
			break
		}
	}
	if !found {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "features"}, node)
	}
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(&doc); err != nil {
		return nil, errors.New("cannot render default profile")
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
