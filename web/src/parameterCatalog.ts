import type { Config } from "./api";
import generated from "./parameterCatalog.generated.json" with { type: "json" };

const known = {
  "models[].attempt_timeout": "routing",
  "storage.database.admission_timeout": "database",
  "server.listen_backlog": "server",
  "keys[].expires_at": "security",
  "security.key_policy": "security",
  "security.key_lifecycle": "security",
  "models[].targets[].health_check": "resilience",
  resiliency: "resilience",
  "models[].passthrough": "models",
  "providers[].network": "provider",
  "models[].system_prompt": "models",
  "models[].targets[].when": "routing",
  "quotas.policies[].subject": "quota",
  "quotas.policies[].temporary_budget_increase": "quota",
  "quotas.policies[]": "quota",
  "quotas.policies[].budget_period": "quota",
  "rate_policies[]": "rates",
  "providers[].credentials": "provider",
  "keys[].kind": "identity",
  "keys[].owner.kind": "identity",
  "mcp_servers[].transport": "mcp",
  "prompts[].schema_profile": "prompts",
  "quotas.settings.max_input_tokens": "quota",
  "quotas.settings.max_items": "quota",
  "quotas.settings.max_tools": "quota",
  "quotas.settings.max_content_parts": "quota",
  "quotas.settings.overrun_alert_tolerance_percent": "quota",
  "quotas.settings.overrun_alert_dedupe_seconds": "quota",
  "models[].routing_strategy": "routing",
  "models[].auto_route.strategy": "routing",
  "guardrails[].mode": "guardrails",
  "guardrails[].provider.on_error": "guardrails",
  "storage.database.tls.mode": "database",
  "providers[].protocol": "provider",
  "providers[].auth.type": "provider",
  "providers[].http_version": "provider",
  "server.read_timeout": "server",
  "server.read_header_timeout": "server",
  "server.idle_timeout": "server",
  "lifecycle.drain_delay": "lifecycle",
  "lifecycle.shutdown_timeout": "lifecycle",
  "network.request_timeout": "network",
  "network.response_header_timeout": "network",
  "network.connect_timeout": "network",
  "network.tls_handshake_timeout": "network",
  "network.idle_connection_timeout": "network",
  "network.max_idle_connections": "network",
  "network.max_idle_connections_per_host": "network",
  "network.force_ipv4": "network",
  "network.inflight_wait": "network",
  "network.max_connections_per_host": "network",
  "storage.database.max_connections": "database",
  "storage.database.min_connections": "database",
  "storage.database.max_connection_lifetime": "database",
  "storage.database.max_connection_idle_time": "database",
  "storage.database.health_check_period": "database",
  "storage.database.connect_timeout": "database",
  "storage.database.acquire_timeout": "database",
  "storage.database.startup_timeout": "database",
  "storage.database.migration_timeout": "database",
  "storage.database.statement_timeout": "database",
  "storage.database.idle_in_transaction_timeout": "database",
  "network.max_inflight_requests": "network",
  "network.max_buffered_request_mib": "network",
  "network.max_relay_streams": "network",
  "network.max_relay_buffer_mib": "network",
  "network.admission_memory_percent": "network",
  "network.stream_reservation_kib": "network",
  "runtime.gc_percent": "runtime",
  "runtime.memory_limit_share": "runtime",
  "runtime.memory_limit_mib": "runtime",
  "network.stream_first_byte_timeout": "stream_clocks",
  "network.stream_idle_timeout": "stream_clocks",
  "network.stream_max_duration": "stream_clocks",
  "network.client_write_stall_timeout": "stream_clocks",
  "models[].request_timeout": "routing",
  "models[].stream_timeouts.first_byte": "stream_clocks",
  "models[].stream_timeouts.idle": "stream_clocks",
  "models[].stream_timeouts.max_duration": "stream_clocks",
  "models[].stream_timeouts.write_stall": "stream_clocks",
  "models[].retry.max_attempts": "routing",
  "models[].retry.initial_backoff": "routing",
  "models[].retry.max_backoff": "routing",
  "models[].latency_routing.max_age": "routing",
  "models[].latency_routing.probe_every": "routing",
  "models[].targets[].admission.max_concurrency": "routing",
  "models[].targets[].admission.queue_capacity": "routing",
  "models[].targets[].admission.queue_timeout": "routing",
  "resiliency.circuit_breaker.failure_threshold": "resilience",
  "resiliency.circuit_breaker.open_duration": "resilience",
  "cache_backend.timeout": "cache",
  "cache_backend.max_entries": "cache",
  "cache_backend.max_bytes": "cache",
  "cache_backend.max_response_bytes": "cache",
  "cache_backend.max_concurrency": "cache",
  "cache_backend.backend": "cache",
  "models[].cache.ttl": "cache",
  "models[].semantic_cache.ttl": "cache",
  "models[].semantic_cache.max_input_chars": "cache",
  "models[].semantic_cache.threshold": "cache",
  "models[].semantic_cache.scope": "cache",
  "logging.level": "logging",
  "metadata_retention.retain_days": "metadata_retention",
  "metadata_retention.batch_size": "metadata_retention",
  "metadata_retention.interval": "metadata_retention",
  "realtime.max_session": "realtime",
  "realtime.max_sessions_per_key": "realtime",
  "realtime.default_max_output_tokens": "realtime",
  "realtime.key_session_limits": "realtime",
  "vector_stores.max_stores_per_team": "vector_stores",
  "vector_stores.max_documents": "vector_stores",
  "vector_stores.max_bytes": "vector_stores",
  "vector_stores.max_chunks": "vector_stores",
  "vector_stores.chunk_chars": "vector_stores",
  "vector_stores.chunk_overlap": "vector_stores",
  "secret_manager.refresh_seconds": "secret_manager",
  "log_destinations[].flush_seconds": "log_destinations",
  "log_destinations[].max_batch": "log_destinations",
} as const;
export type ParameterKey = keyof typeof known;
export type DurationParameterKey = Exclude<
  ParameterKey,
  | "server.listen_backlog"
  | "keys[].expires_at"
  | "security.key_policy"
  | "security.key_lifecycle"
  | "keys[].kind"
  | "keys[].owner.kind"
  | "mcp_servers[].transport"
  | "prompts[].schema_profile"
  | "quotas.settings.max_input_tokens"
  | "quotas.settings.max_items"
  | "quotas.settings.max_tools"
  | "quotas.settings.max_content_parts"
  | "quotas.settings.overrun_alert_tolerance_percent"
  | "quotas.settings.overrun_alert_dedupe_seconds"
  | "models[].routing_strategy"
  | "models[].auto_route.strategy"
  | "guardrails[].mode"
  | "guardrails[].provider.on_error"
  | "storage.database.tls.mode"
  | "providers[].protocol"
  | "providers[].auth.type"
  | "providers[].http_version"
  | "logging.level"
  | "metadata_retention.retain_days"
  | "metadata_retention.batch_size"
  | "metadata_retention.interval"
  | "realtime.max_session"
  | "realtime.max_sessions_per_key"
  | "realtime.default_max_output_tokens"
  | "realtime.key_session_limits"
  | "vector_stores.max_stores_per_team"
  | "vector_stores.max_documents"
  | "vector_stores.max_bytes"
  | "vector_stores.max_chunks"
  | "vector_stores.chunk_chars"
  | "vector_stores.chunk_overlap"
  | "secret_manager.refresh_seconds"
  | "log_destinations[].flush_seconds"
  | "log_destinations[].max_batch"
  | "cache_backend.timeout"
  | "cache_backend.max_entries"
  | "cache_backend.max_bytes"
  | "cache_backend.max_response_bytes"
  | "cache_backend.max_concurrency"
  | "cache_backend.backend"
  | "models[].cache.ttl"
  | "models[].semantic_cache.ttl"
  | "models[].semantic_cache.max_input_chars"
  | "models[].semantic_cache.threshold"
  | "models[].semantic_cache.scope"
  | "network.stream_first_byte_timeout"
  | "network.stream_idle_timeout"
  | "network.stream_max_duration"
  | "network.client_write_stall_timeout"
  | "models[].request_timeout"
  | "models[].stream_timeouts.first_byte"
  | "models[].stream_timeouts.idle"
  | "models[].stream_timeouts.max_duration"
  | "models[].stream_timeouts.write_stall"
  | "models[].retry.max_attempts"
  | "models[].retry.initial_backoff"
  | "models[].retry.max_backoff"
  | "models[].latency_routing.max_age"
  | "models[].latency_routing.probe_every"
  | "models[].targets[].admission.max_concurrency"
  | "models[].targets[].admission.queue_capacity"
  | "models[].targets[].admission.queue_timeout"
  | "resiliency.circuit_breaker.failure_threshold"
  | "resiliency.circuit_breaker.open_duration"
  | "network.max_idle_connections"
  | "network.max_idle_connections_per_host"
  | "network.force_ipv4"
  | "network.max_connections_per_host"
  | "storage.database.max_connections"
  | "storage.database.min_connections"
  | "network.max_inflight_requests"
  | "network.max_buffered_request_mib"
  | "network.max_relay_streams"
  | "network.max_relay_buffer_mib"
  | "network.admission_memory_percent"
  | "network.stream_reservation_kib"
  | "runtime.gc_percent"
  | "runtime.memory_limit_share"
  | "runtime.memory_limit_mib"
>;
type CommonDefinition = {
  key: ParameterKey;
  group: "server" | "lifecycle" | "network" | "database" | "runtime";
  sources: readonly ("default" | "yaml" | "environment")[];
  restart_required: true;
};
export type DurationParameterDefinition = CommonDefinition & {
  kind: "duration";
  zero_is_unlimited?: true;
  default: string;
  minimum: string;
  maximum: string;
};
export type IntegerParameterDefinition = CommonDefinition & {
  kind: "integer";
  default: string;
  minimum: string;
  maximum: string;
  zero_is_default: boolean;
};
export type BooleanParameterDefinition = CommonDefinition & {
  kind: "boolean";
  default: boolean;
  minimum: null;
  maximum: null;
};
export type AdmissionParameterDefinition = CommonDefinition & {
  kind: "admission_integer";
  default: string;
  minimum_positive: string;
  maximum: string;
  fallback: string;
  zero_behavior: "default" | "automatic" | "automatic_when_stream_admission";
};
export type RuntimeIntegerParameterDefinition = CommonDefinition & {
  kind: "runtime_integer";
  default: string;
  minimum: string;
  maximum: string;
  sentinels: readonly { value: string; behavior: "off" | "automatic" }[];
};
export type FractionParameterDefinition = CommonDefinition & {
  kind: "fraction";
  default: string;
  minimum: string;
  minimum_exclusive: true;
  maximum: string;
};
type ManagedCommonDefinition = {
  key: ParameterKey;
  group: "stream_clocks" | "routing" | "resilience" | "cache";
  default: string | null;
  minimum: string;
  maximum: string;
  creation_preset: string | null;
  sources: readonly ("default" | "inherited" | "yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
};
export type ManagedDurationParameterDefinition = ManagedCommonDefinition & {
  kind: "managed_duration";
  // "optional" (V27, models[].attempt_timeout): empty means off.
  presence: "default" | "inherit" | "required" | "optional";
  inherit_from: string | null;
  maximum_text_length: number | null;
  minimum_from: string | null;
};
export type ManagedIntegerParameterDefinition = ManagedCommonDefinition & {
  kind: "managed_integer";
  presence: "default" | "required";
};
type CacheCommonDefinition = {
  key: ParameterKey;
  group: "cache";
  sources: readonly ("default" | "yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
};
export type DefaultedIntegerParameterDefinition = CacheCommonDefinition & {
  kind: "defaulted_integer";
  default: string;
  minimum: string;
  maximum: string;
  zero_is_default: true;
};
export type ManagedEnumParameterDefinition = CacheCommonDefinition & {
  kind: "managed_enum";
  default: string;
  values: readonly string[];
};
export type ConditionalFractionParameterDefinition = Omit<
  CacheCommonDefinition,
  "sources"
> & {
  kind: "conditional_fraction";
  default: null;
  minimum: string;
  maximum: string;
  required_when: string;
  inactive_value: string;
  creation_preset: string;
  sources: readonly ("yaml" | "console")[];
};
export type ApplicationGroup =
  | "logging"
  | "metadata_retention"
  | "realtime"
  | "vector_stores"
  | "secret_manager"
  | "log_destinations";
type ApplicationCommon = {
  key: ParameterKey;
  group: ApplicationGroup;
  sources: readonly ("default" | "yaml" | "console")[];
  restart_required: boolean;
  yaml_requires_restart: true;
};
export type ApplicationDurationDefinition = ApplicationCommon & {
  kind: "managed_duration";
  default: string;
  minimum: string;
  maximum: string;
  presence: "default";
  inherit_from: null;
  creation_preset: null;
  maximum_text_length: null;
  minimum_from: null;
};
export type ApplicationIntegerDefinition = ApplicationCommon & {
  kind: "defaulted_integer";
  default: string;
  minimum: string;
  maximum: string;
  zero_is_default: true;
  validation_feature?: "secret_manager";
};
export type PreservingIntegerDefinition = ApplicationCommon & {
  kind: "preserving_integer";
  default: string;
  minimum: string;
  maximum: string;
  zero_is_preserve: true;
};
export type VectorIntegerDefinition = ApplicationCommon & {
  kind: "vector_integer";
  default: string;
  minimum: string;
  maximum: string;
  zero_is_default: true;
  validation_feature: "vector_stores";
  maximum_from: string | null;
  maximum_divisor: number | null;
  maximum_exclusive: true | null;
};
export type BoundedMapDefinition = ApplicationCommon & {
  kind: "bounded_map";
  default: null;
  maximum_entries: number;
  maximum_key_bytes: number;
  minimum_value: string;
  maximum_value: string;
};
export type ApplicationEnumDefinition = ApplicationCommon & {
  kind: "managed_enum";
  default: string;
  values: readonly string[];
};
export type ApplicationDefinition =
  | ApplicationDurationDefinition
  | ApplicationIntegerDefinition
  | PreservingIntegerDefinition
  | VectorIntegerDefinition
  | BoundedMapDefinition
  | ApplicationEnumDefinition;
export type ProviderAuthContext = {
  type: string;
  protocols: readonly string[];
  options: readonly string[];
  credentials: readonly string[];
  scopes: readonly string[];
  default_service: string | null;
  service_overrides: Readonly<Record<string, string>>;
  static_secret: boolean;
};
export type SchemaEnumDefinition = {
  key:
    | "keys[].kind"
    | "keys[].owner.kind"
    | "mcp_servers[].transport"
    | "prompts[].schema_profile"
    | "models[].routing_strategy"
    | "models[].auto_route.strategy"
    | "guardrails[].mode"
    | "guardrails[].provider.on_error"
    | "storage.database.tls.mode"
    | "providers[].protocol"
    | "providers[].auth.type"
    | "providers[].http_version";
  group:
    | "database"
    | "provider"
    | "routing"
    | "guardrails"
    | "identity"
    | "mcp"
    | "prompts";
  kind: "schema_enum";
  default: string | null;
  values: readonly string[];
  presence: "required" | "default";
  sources: readonly ("default" | "yaml" | "console")[];
  restart_required: boolean;
  yaml_requires_restart: true;
};
export type ProviderAuthDefinition = Omit<SchemaEnumDefinition, "kind"> & {
  kind: "provider_auth";
  contexts: readonly ProviderAuthContext[];
};
export type BootstrapDefinition = SchemaEnumDefinition | ProviderAuthDefinition;
function copyAuthContext(c: ProviderAuthContext): ProviderAuthContext {
  return {
    ...c,
    protocols: [...c.protocols],
    options: [...c.options],
    credentials: [...c.credentials],
    scopes: [...c.scopes],
    service_overrides: { ...c.service_overrides },
  };
}
function frozenAuthContext(c: ProviderAuthContext): ProviderAuthContext {
  return Object.freeze({
    ...copyAuthContext(c),
    protocols: Object.freeze([...c.protocols]),
    options: Object.freeze([...c.options]),
    credentials: Object.freeze([...c.credentials]),
    scopes: Object.freeze([...c.scopes]),
    service_overrides: Object.freeze({ ...c.service_overrides }),
  });
}
export type QuotaSettingDefinition = {
  key:
    | "quotas.settings.max_input_tokens"
    | "quotas.settings.max_items"
    | "quotas.settings.max_tools"
    | "quotas.settings.max_content_parts"
    | "quotas.settings.overrun_alert_tolerance_percent"
    | "quotas.settings.overrun_alert_dedupe_seconds";
  group: "quota";
  kind: "defaulted_integer" | "managed_integer";
  default: string;
  minimum: string;
  maximum: string;
  zero_is_default?: true;
  presence?: "default";
  creation_preset?: null;
  sources: readonly ("default" | "yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
};
export type ProviderCredentialPoolDefinition = {
  key: "providers[].credentials";
  group: "provider";
  kind: "provider_credential_pool";
  presence: "optional";
  sources: readonly ("yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
  max_entries: number;
  credential_id_pattern: string;
  primary_required: true;
  static_auth_only: true;
  weight: { default: number; minimum: number; maximum: number };
  cooldown: {
    default: string;
    minimum: string;
    maximum: string;
    precision: "milliseconds";
  };
  secret: { minimum_bytes: number; maximum_bytes: number; write_only: true };
  cooldown_statuses: {
    default: number[];
    minimum: number;
    maximum: number;
    max_items: number;
  };
  selection_max_body_bytes: {
    default: number;
    minimum: number;
    maximum: number;
    zero_selects_default: true;
  };
};
export type RatePolicyDefinition = {
  key: "rate_policies[]";
  group: "rates";
  kind: "rate_policy";
  sources: readonly ("yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
  legacy_subjects: readonly ("key" | "team" | "end_user")[];
  model_subjects: readonly ("model" | "key_model")[];
  rpm: { minimum: number; maximum: number; creation_preset: number };
  max_concurrent: {
    default: number;
    minimum: number;
    maximum: number;
    scope: "process";
    subjects: readonly string[];
  };
  requests_per_window: {
    default: null;
    minimum: number;
    maximum: number;
    creation_preset: number;
  };
  window: { default: "1m"; values: readonly ("1m" | "1h" | "1d")[] };
  model_reference: { canonical_exact: true; wildcards: false };
};
export type CalendarBudgetDefinition = {
  key: "quotas.policies[].budget_period";
  group: "quota";
  kind: "calendar_budget_period";
  values: readonly ("day" | "week" | "month" | "quarter" | "year")[];
  default: null;
  creation_preset: "day";
  timezone: "UTC";
  week_start: "monday";
  quarter_start_months: readonly [1, 4, 7, 10];
  year_start_month: 1;
  sources: readonly ("yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
};
export type LifetimeBudgetDefinition = {
  key: "quotas.policies[]";
  group: "quota";
  kind: "lifetime_budget_policy";
  period: "lifetime";
  reset: "never";
  default: null;
  sources: readonly ("yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
};
export type TemporaryBudgetDefinition = {
  key: "quotas.policies[].temporary_budget_increase";
  group: "quota";
  kind: "temporary_budget_increase";
  default: null;
  sources: readonly ("yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
  amount_fractional_digits: 6;
  maximum_effective_usd: "1000000";
  expiry_format: "RFC3339";
  timezone: "UTC";
};
export type MoneyBudgetSubjectDefinition = {
  key: "quotas.policies[].subject";
  group: "quota";
  kind: "money_budget_subject";
  default: null;
  values: readonly ["global", "provider"];
  global_subject_id: "gateway";
  provider_reference: "configured_provider_id";
  money_only: true;
  sources: readonly ("yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
};
export type TargetWhenDefinition = {
  key: "models[].targets[].when";
  group: "routing";
  kind: "target_when";
  fields: readonly ["key_ids", "team_ids", "tags"];
  id_max_items: 32;
  id_max_bytes: 256;
  tag_max_keys: 8;
  tag_max_values: 32;
  tag_token_max_bytes: 64;
  max_bytes: 16384;
  dimensions_operator: "and";
  values_operator: "or";
  default: null;
  sources: readonly ("yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
};
export type SystemPromptDefinition = {
  key: "models[].system_prompt";
  group: "models";
  kind: "enforced_system_prompt";
  default: null;
  capabilities: readonly ["chat"];
  prompt_source: "registry";
  publication: "current_published_revision";
  owner: "authenticated_team";
  schema_profile: "flat_strings_v1";
  roles: readonly ["system"];
  variables: false;
  prompt_id: { pattern: "^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$" };
  owner_team: { max_bytes: 128 };
  revision: { minimum: 1; maximum: 100 };
  position: { default: "replace"; values: readonly ["replace", "prepend"] };
  auto_route: false;
  sources: readonly ("yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
};
export type ProviderNetworkDefinition = {
  key: "providers[].network";
  group: "provider";
  kind: "provider_network";
  default: null;
  presence: "optional";
  inheritance: "whole_profile";
  fields: readonly [
    "ca_file_env",
    "client_cert_file_env",
    "client_key_file_env",
    "proxy_url_env",
    "no_proxy",
  ];
  reference_pattern: "^[A-Za-z_][A-Za-z0-9_]{0,127}$";
  reference_max_bytes: 128;
  reference_scope: "boot_same_provider_slot_or_global_slot";
  file_max_bytes: 1048576;
  proxy_schemes: readonly ["http", "https"];
  no_proxy: {
    default: readonly [];
    max_items: 64;
    max_bytes: 256;
    dns: "exact_or_subdomains_only";
    ip_literals: true;
    cidrs: true;
    ports: true;
    dns_resolution: false;
    implicit_loopback_bypass: false;
  };
  sources: readonly ("yaml" | "console")[];
  restart_required: false;
  yaml_requires_restart: true;
};
export type PassthroughDefinition = {
  key: "models[].passthrough";
  group: "models";
  kind: "provider_passthrough";
  default: null;
  capabilities: readonly ["passthrough"];
  alias_pattern: "^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$";
  method: {
    default: null;
    values: readonly ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"];
    creation_preset: "POST";
  };
  upstream_path: { minimum_bytes: 1; maximum_bytes: 2048 };
  include_subpath: {
    default: false;
    maximum_bytes: 2048;
    maximum_segments: 32;
  };
  usage_profile: {
    default: "none";
    values: readonly [
      "none",
      "openai_chat",
      "openai_responses",
      "anthropic_messages",
      "gemini_generate_content",
    ];
    json_max_bytes: 65536;
    sse_requires: "stream_usage";
    financial_qualification: false;
  };
  allowed_query_params: {
    default: readonly [];
    maximum_items: 32;
    maximum_name_bytes: 64;
    maximum_wire_bytes: 8192;
    maximum_value_bytes: 1024;
    duplicates: false;
  };
  sources: readonly ["yaml", "console"];
  restart_required: false;
  yaml_requires_restart: true;
};
export type TargetHealthDefinition = {
  key: "models[].targets[].health_check";
  group: "resilience";
  kind: "target_health_check";
  default: null;
  method: { default: "GET"; values: readonly ["GET", "HEAD"] };
  path: { minimum_bytes: 1; maximum_bytes: 2048 };
  success_statuses: {
    default: readonly [200];
    minimum_items: 1;
    maximum_items: 16;
    minimum: 200;
    maximum: 299;
    duplicates: false;
  };
  sources: readonly ["yaml", "console"];
  restart_required: false;
  yaml_requires_restart: true;
};
export type ActiveResilienceDefinition = {
  key: "resiliency";
  group: "resilience";
  kind: "active_resilience";
  fields: readonly {
    key: string;
    kind: "duration" | "integer" | "enum";
    default: string;
    minimum?: string;
    maximum?: string;
    values?: readonly string[];
  }[];
  sources: readonly ["yaml", "console"];
  restart_required: false;
  yaml_requires_restart: true;
};
export type KeyPolicyDefinition = {
  key: "security.key_policy";
  group: "security";
  kind: "managed_key_policy";
  default: {
    max_expiring_lifetime: string;
    require_owner: boolean;
    required_tags: string[];
  };
  expiry: {
    default: null;
    fields: readonly ["expires_at", "expires_in"];
    exclusive: true;
    never_on_omission_or_null: true;
    duration_pattern: string;
    duration_maximum_seconds: number;
  };
  tags: {
    max_items: number;
    max_name_bytes: number;
    max_value_bytes: number;
    propagates_to_usage: false;
  };
  maximum_lifetime_seconds: number;
  sources: readonly ["default", "yaml", "console"];
  restart_required: false;
  yaml_requires_restart: true;
};
export type KeyLifecycleDefinition = {
  key: "security.key_lifecycle";
  group: "security";
  kind: "key_lifecycle";
  interval: { default: string; minimum: string; maximum: string };
  state_timeout: { default: string; minimum: string; maximum: string };
  batch_size: { default: number; minimum: number; maximum: number };
  warning_before: {
    default: string[];
    maximum_items: number;
    maximum_seconds: number;
    zero_means: "expired_notice";
  };
  one_shot: true;
  confirmation_bytes: 32;
  secret_retrieval: false;
  expiry_anchor: "actual_activation";
  sources: readonly ["default", "yaml", "console"];
  restart_required: false;
  yaml_requires_restart: true;
};
export type BootstrapExpiryDefinition = {
  key: "keys[].expires_at";
  group: "security";
  kind: "bootstrap_key_expiry";
  default: null;
  format: "RFC3339";
  relative: false;
  sources: readonly ["yaml"];
  restart_required: true;
  yaml_requires_restart: true;
};
export type ParameterDefinition =
  | KeyPolicyDefinition
  | KeyLifecycleDefinition
  | BootstrapExpiryDefinition
  | DurationParameterDefinition
  | IntegerParameterDefinition
  | BooleanParameterDefinition
  | AdmissionParameterDefinition
  | RuntimeIntegerParameterDefinition
  | FractionParameterDefinition
  | ManagedDurationParameterDefinition
  | ManagedIntegerParameterDefinition
  | DefaultedIntegerParameterDefinition
  | ManagedEnumParameterDefinition
  | ConditionalFractionParameterDefinition
  | ApplicationDefinition
  | BootstrapDefinition
  | QuotaSettingDefinition
  | ProviderCredentialPoolDefinition
  | RatePolicyDefinition
  | CalendarBudgetDefinition
  | LifetimeBudgetDefinition
  | TemporaryBudgetDefinition
  | MoneyBudgetSubjectDefinition
  | TargetWhenDefinition
  | SystemPromptDefinition
  | ProviderNetworkDefinition
  | PassthroughDefinition
  | TargetHealthDefinition
  | ActiveResilienceDefinition;
export type ParameterCatalog = {
  version:
    | 1
    | 2
    | 3
    | 4
    | 5
    | 6
    | 7
    | 8
    | 9
    | 10
    | 11
    | 12
    | 13
    | 14
    | 15
    | 16
    | 17
    | 18
    | 19
    | 20
    | 21
    | 22
    | 23
    | 24
    | 25
    | 26
    | 27;
  parameters: ParameterDefinition[];
};
const definitions = generated.parameters.map(
  (value) =>
    Object.freeze({
      ...value,
      sources: Object.freeze([...value.sources]),
      ...("values" in value && Array.isArray(value.values)
        ? { values: Object.freeze([...value.values]) }
        : {}),
      ...("contexts" in value && Array.isArray(value.contexts)
        ? {
            contexts: Object.freeze(
              (value.contexts as unknown as readonly ProviderAuthContext[]).map(
                (c) => frozenAuthContext(c),
              ),
            ),
          }
        : {}),
      ...("sentinels" in value && Array.isArray(value.sentinels)
        ? {
            sentinels: Object.freeze(
              value.sentinels.map((s) => Object.freeze({ ...s })),
            ),
          }
        : {}),
    }) as ParameterDefinition,
);
const byKey = new Map(definitions.map((value) => [value.key, value]));
function record(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value);
}
function copy(value: ParameterDefinition): ParameterDefinition {
  if (
    value.kind === "provider_credential_pool" ||
    value.kind === "rate_policy" ||
    value.kind === "calendar_budget_period" ||
    value.kind === "lifetime_budget_policy" ||
    value.kind === "temporary_budget_increase" ||
    value.kind === "money_budget_subject" ||
    value.kind === "target_when" ||
    value.kind === "enforced_system_prompt" ||
    value.kind === "provider_network" ||
    value.kind === "provider_passthrough" ||
    value.kind === "target_health_check" ||
    value.kind === "active_resilience" ||
    value.kind === "managed_key_policy" ||
    value.kind === "key_lifecycle" ||
    value.kind === "bootstrap_key_expiry"
  )
    return structuredClone(value);
  return value.kind === "provider_auth"
    ? {
        ...value,
        sources: [...value.sources],
        values: [...value.values],
        contexts: value.contexts.map(copyAuthContext),
      }
    : value.kind === "runtime_integer"
      ? {
          ...value,
          sources: [...value.sources],
          sentinels: value.sentinels.map((s) => ({ ...s })),
        }
      : value.kind === "managed_enum" || value.kind === "schema_enum"
        ? ({
            ...value,
            sources: [...value.sources],
            values: [...value.values],
          } as ParameterDefinition)
        : ({ ...value, sources: [...value.sources] } as ParameterDefinition);
}
export function parameterDefinitions(
  group: "provider",
): (BootstrapDefinition | ProviderCredentialPoolDefinition)[];
export function parameterDefinitions(
  group: "server",
): (DurationParameterDefinition | IntegerParameterDefinition)[];
export function parameterDefinitions(
  group: "lifecycle",
): DurationParameterDefinition[];
export function parameterDefinitions(
  group:
    | "network"
    | "database"
    | "runtime"
    | "stream_clocks"
    | "routing"
    | "resilience"
    | "cache"
    | "logging"
    | "metadata_retention"
    | "realtime"
    | "vector_stores"
    | "secret_manager"
    | "log_destinations"
    | "provider"
    | "rates"
    | "quota"
    | "guardrails"
    | "identity"
    | "mcp"
    | "prompts"
    | "security",
): ParameterDefinition[];
export function parameterDefinitions(
  group:
    | "server"
    | "lifecycle"
    | "network"
    | "database"
    | "runtime"
    | "stream_clocks"
    | "routing"
    | "resilience"
    | "cache"
    | "logging"
    | "metadata_retention"
    | "realtime"
    | "vector_stores"
    | "secret_manager"
    | "log_destinations"
    | "provider"
    | "rates"
    | "quota"
    | "guardrails"
    | "identity"
    | "mcp"
    | "prompts"
    | "security",
): ParameterDefinition[] {
  return definitions.filter((value) => value.group === group).map(copy);
}
const versionCounts = {
  1: 5,
  2: 14,
  3: 17,
  4: 26,
  5: 35,
  6: 54,
  7: 65,
  8: 82,
  9: 86,
  10: 96,
  11: 100,
  12: 100,
  13: 101,
  14: 102,
  15: 103,
  16: 104,
  17: 105,
  18: 106,
  19: 107,
  20: 108,
  21: 109,
  22: 110,
  23: 112,
  24: 115,
  25: 116,
  26: 117,
  27: 118,
} as const;
// V12 changes a released row rather than adding a suffix. Preserve the exact
// V11 descriptor when negotiating with older servers; never widen its enum.
function definitionForVersion(
  value: ParameterDefinition,
  version: ParameterCatalog["version"],
): ParameterDefinition {
  const result = copy(value);
  if (
    version <= 11 &&
    result.key === "prompts[].schema_profile" &&
    result.kind === "schema_enum"
  )
    return { ...result, values: ["flat_strings_v1"] };
  return result;
}
export function trustedParameterCatalog(
  version:
    | 1
    | 2
    | 3
    | 4
    | 5
    | 6
    | 7
    | 8
    | 9
    | 10
    | 11
    | 12
    | 13
    | 14
    | 15
    | 16
    | 17
    | 18
    | 19
    | 20
    | 21
    | 22
    | 23
    | 24
    | 25
    | 26
    | 27 = 12,
): ParameterCatalog {
  return {
    version,
    parameters: definitions
      .slice(0, versionCounts[version])
      .map((value) => definitionForVersion(value, version)),
  };
}
// An explicitV1 response from an older backend and an absent optional catalog
// retain trusted local bounds. Present invalid metadata is never a fallback.
function samePoolMetadata(a: unknown, b: unknown): boolean {
  if (Array.isArray(b))
    return (
      Array.isArray(a) &&
      a.length === b.length &&
      b.every((v, i) => samePoolMetadata(a[i], v))
    );
  if (record(b))
    return (
      record(a) &&
      Object.keys(a).length === Object.keys(b).length &&
      Object.keys(b).every(
        (k) => Object.hasOwn(a, k) && samePoolMetadata(a[k], b[k]),
      )
    );
  return a === b;
}
export function matchingParameterCatalog(value: unknown): boolean {
  if (value === undefined) return true;
  if (
    !record(value) ||
    Object.keys(value).length !== 2 ||
    !Object.hasOwn(value, "version") ||
    !Object.hasOwn(value, "parameters") ||
    (value.version !== 1 &&
      value.version !== 2 &&
      value.version !== 3 &&
      value.version !== 4 &&
      value.version !== 5 &&
      value.version !== 6 &&
      value.version !== 7 &&
      value.version !== 8 &&
      value.version !== 9 &&
      value.version !== 10 &&
      value.version !== 11 &&
      value.version !== 12 &&
      value.version !== 13 &&
      value.version !== 14 &&
      value.version !== 15 &&
      value.version !== 16 &&
      value.version !== 17 &&
      value.version !== 18 &&
      value.version !== 19 &&
      value.version !== 20 &&
      value.version !== 21 &&
      value.version !== 22 &&
      value.version !== 23 &&
      value.version !== 24 &&
      value.version !== 25 &&
      value.version !== 26 &&
      value.version !== 27) ||
    !Array.isArray(value.parameters) ||
    value.parameters.length !==
      versionCounts[
        value.version as
          | 1
          | 2
          | 3
          | 4
          | 5
          | 6
          | 7
          | 8
          | 9
          | 10
          | 11
          | 12
          | 13
          | 14
          | 15
          | 16
          | 17
          | 18
          | 19
          | 20
          | 21
          | 22
          | 23
          | 24
          | 25
          | 26
          | 27
      ]
  )
    return false;
  const seen = new Set<string>();
  for (const raw of value.parameters) {
    if (
      !record(raw) ||
      typeof raw.key !== "string" ||
      !Object.hasOwn(known, raw.key) ||
      seen.has(raw.key)
    )
      return false;
    const current = byKey.get(raw.key as ParameterKey);
    const expected = current
      ? definitionForVersion(
          current,
          value.version as ParameterCatalog["version"],
        )
      : undefined;
    if (
      !expected ||
      !definitions
        .slice(
          0,
          versionCounts[
            value.version as
              | 1
              | 2
              | 3
              | 4
              | 5
              | 6
              | 7
              | 8
              | 9
              | 10
              | 11
              | 12
              | 13
              | 14
              | 15
              | 16
              | 17
              | 18
              | 19
              | 20
              | 21
              | 22
              | 23
              | 24
              | 25
              | 26
              | 27
          ],
        )
        .some((d) => d.key === raw.key)
    )
      return false;
    if (
      expected.kind === "provider_credential_pool" ||
      expected.kind === "rate_policy" ||
      expected.kind === "calendar_budget_period" ||
      expected.kind === "lifetime_budget_policy" ||
      expected.kind === "temporary_budget_increase" ||
      expected.kind === "money_budget_subject" ||
      expected.kind === "target_when" ||
      expected.kind === "enforced_system_prompt" ||
      expected.kind === "provider_network" ||
      expected.kind === "provider_passthrough" ||
      expected.kind === "target_health_check" ||
      expected.kind === "active_resilience" ||
      expected.kind === "managed_key_policy" ||
      expected.kind === "key_lifecycle" ||
      expected.kind === "bootstrap_key_expiry"
    ) {
      if (!samePoolMetadata(raw, expected)) return false;
      seen.add(raw.key);
      continue;
    }
    const expectedRecord = expected as unknown as Record<string, unknown>;
    const expectedFields = Object.keys(expectedRecord);
    if (
      Object.keys(raw).length !== expectedFields.length ||
      !expectedFields.every((k) => Object.hasOwn(raw, k)) ||
      raw.group !== known[expected.key]
    )
      return false;
    for (const field of expectedFields) {
      if (
        field === "sources" ||
        field === "sentinels" ||
        field === "values" ||
        field === "contexts"
      )
        continue;
      if (raw[field] !== expectedRecord[field]) return false;
    }
    if (
      !Array.isArray(raw.sources) ||
      raw.sources.length !== expected.sources.length ||
      new Set(raw.sources).size !== raw.sources.length ||
      !Array.from(raw.sources).every(
        (source) =>
          typeof source === "string" &&
          (expected.sources as readonly string[]).includes(source),
      )
    )
      return false;
    if (
      (expected.kind === "managed_enum" ||
        expected.kind === "schema_enum" ||
        expected.kind === "provider_auth") &&
      (!Array.isArray(raw.values) ||
        raw.values.length !== expected.values.length ||
        !Array.from(raw.values).every((item, i) => item === expected.values[i]))
    )
      return false;
    if (expected.kind === "provider_auth") {
      if (
        !Array.isArray(raw.contexts) ||
        raw.contexts.length !== expected.contexts.length
      )
        return false;
      for (let i = 0; i < expected.contexts.length; i++) {
        const a = raw.contexts[i],
          b = expected.contexts[i];
        if (
          !record(a) ||
          Object.keys(a).length !== 8 ||
          !Object.keys(b).every((k) => Object.hasOwn(a, k))
        )
          return false;
        if (
          a.type !== b.type ||
          a.default_service !== b.default_service ||
          a.static_secret !== b.static_secret
        )
          return false;
        for (const k of [
          "protocols",
          "options",
          "credentials",
          "scopes",
        ] as const) {
          const arr = a[k];
          if (
            !Array.isArray(arr) ||
            arr.length !== b[k].length ||
            !Array.from(arr).every((v, j) => v === b[k][j])
          )
            return false;
        }
        const overrides = a.service_overrides;
        if (
          !record(overrides) ||
          Object.keys(overrides).length !==
            Object.keys(b.service_overrides).length ||
          !Object.keys(b.service_overrides).every(
            (k) =>
              Object.hasOwn(overrides, k) &&
              overrides[k] === b.service_overrides[k],
          )
        )
          return false;
      }
    }
    if (expected.kind === "runtime_integer") {
      if (
        !Array.isArray(raw.sentinels) ||
        raw.sentinels.length !== expected.sentinels.length
      )
        return false;
      for (const [i, sentinel] of expected.sentinels.entries()) {
        const item = raw.sentinels[i];
        if (
          !record(item) ||
          Object.keys(item).length !== 2 ||
          !Object.hasOwn(item, "value") ||
          !Object.hasOwn(item, "behavior") ||
          item.value !== sentinel.value ||
          item.behavior !== sentinel.behavior
        )
          return false;
      }
    }
    seen.add(raw.key);
  }
  return (
    seen.size ===
    versionCounts[
      value.version as
        | 1
        | 2
        | 3
        | 4
        | 5
        | 6
        | 7
        | 8
        | 9
        | 10
        | 11
        | 12
        | 13
        | 14
    ]
  );
}

// Compiled schema may be disclosed without the applied infrastructure snapshot.
// A malformed explicit top-level catalog never falls back to another source.
export function configParameterCatalog(
  config: Config | null | undefined,
): ParameterCatalog | undefined {
  return config && Object.hasOwn(config, "parameter_catalog")
    ? config.parameter_catalog
    : config?.infrastructure?.parameter_catalog;
}
