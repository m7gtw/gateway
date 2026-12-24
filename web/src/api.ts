import type { ProviderRequestLabelsSettings } from "./providerRequestLabels";
type FeatureMap = Record<string, boolean>;
// What the request itself carries (request_attribute_routing): every
// member that is set must hold.
export type TargetRequestWhen = {
  tools?: boolean;
  images?: boolean;
  stream?: boolean;
  max_tokens_above?: number;
  max_tokens_up_to?: number;
};
export type TargetWhen = {
  key_ids?: string[];
  team_ids?: string[];
  tags?: Record<string, string[]>;
  request?: TargetRequestWhen;
};
export type TargetHealthCheck = {
  method?: string;
  path: string;
  success_statuses?: number[];
};
export type Target = {
  health_check?: TargetHealthCheck;
  when?: TargetWhen;
  provider: string;
  model: string;
  // OpenAI wire API of an openai-protocol target; omitted means the
  // default for the alias (responses on a responses alias). auto picks one
  // per request.
  api?: "chat_completions" | "responses" | "auto";
  tags?: Record<string, string>;
  paths?: Record<string, string>;
  weight?: number;
  admission?: {
    max_concurrency: number;
    queue_capacity: number;
    queue_timeout?: string;
  };
  // Request parameter policy (request_parameter_policy flag).
  request_defaults?: Record<string, RequestParameterValue>;
  request_overrides?: Record<string, RequestParameterValue>;
  max_output_tokens?: number;
  drop_parameters?: string[];
  // Ready-made drop lists; "sampling" is temperature, top_p, top_k.
  drop_presets?: "sampling"[];
  // How reasoning_effort reaches a Claude target: a token budget
  // (default) or adaptive thinking with an effort.
  thinking_mode?: "budget" | "adaptive";
  // Automatic prompt cache points on a Claude target.
  prompt_cache?: PromptCache;
  // Names this target may answer with besides model (a dated snapshot).
  response_models?: string[];
  // Pre-dispatch context window check (context_window_check).
  max_input_tokens?: number;
  max_input_tokens_margin_percent?: number;
};
export type PromptCache = {
  mode?: "off" | "auto";
  ttl?: "5m" | "1h";
  points?: ("tools" | "system" | "history" | "last_message")[];
  min_prefix_tokens?: number;
};
export type RequestParameterValue =
  string | number | boolean | { effort?: string; summary?: string };
export type ComplexityDimension =
  | "tokens"
  | "code"
  | "reasoning"
  | "technical"
  | "simple"
  | "multi_step"
  | "questions";
export type AutoRoute = {
  strategy?: "semantic" | "complexity" | "trajectory";
  // Every field optional, defaults on the server.
  trajectory?: {
    window?: number;
    confidence_threshold?: number;
    overrides?: {
      repeated_failure?: boolean;
      critical_error?: boolean;
      compaction_markers?: string[];
    };
    tool_classes?: {
      observe?: string[];
      mutate?: string[];
      plan?: string[];
      neutral?: string[];
    };
    hold?: {
      escalation_turns?: number;
      min_cheaper_turns?: number;
      header?: string;
      ttl?: string;
      max_entries?: number;
    };
  };
  tiers?: Partial<
    Record<"simple" | "medium" | "complex" | "reasoning", string>
  >;
  keyword_rules?: { keywords: string[]; tier: string }[];
  boundaries?: {
    simple_medium: number;
    medium_complex: number;
    complex_reasoning: number;
  };
  classifier?: {
    mode: "model" | "local_first" | "near_boundary" | "ambiguous";
    model: string;
    timeout_ms?: number;
    max_local_tier?: "simple" | "medium" | "complex";
    boundary_margin?: number;
    fallback?: "local" | "default";
  };
  stall_escalation?: { window?: number; repeat_threshold?: number };
  modality_routing?: boolean;
  // Semantic and complexity; every field optional, defaults on the server.
  session?: {
    mode?: "hold_highest" | "pin_first";
    header?: string;
    ttl?: string;
    max_entries?: number;
  };
  complexity?: {
    weights?: Partial<Record<ComplexityDimension, number>>;
    keywords?: {
      mode?: "extend" | "replace";
      code?: string[];
      reasoning?: string[];
      technical?: string[];
      simple?: string[];
    };
    token_thresholds?: { simple?: number; complex?: number };
  };
  embedding_model?: string;
  default: string;
  max_input_chars?: number;
  routes?: {
    name: string;
    target: string;
    description?: string;
    utterances: string[];
    threshold?: number;
  }[];
};
export type SemanticCachePolicy = {
  enabled: boolean;
  ttl: string;
  embedding_model?: string;
  threshold?: number;
  scope?: "key" | "team";
  max_input_chars?: number;
  // Past the team, only with chat_cache_cross_tenant.
  share?: "organization" | "all";
};
export type StreamTimeouts = {
  first_byte?: string;
  idle?: string;
  max_duration?: string;
  write_stall?: string;
};
export type SystemPromptPolicy = {
  prompt_id: string;
  owner_team: string;
  revision: number;
  position?: "replace" | "prepend";
  playground_mcp_servers?: string[];
};
export type PassthroughPolicy = {
  method: string;
  upstream_path: string;
  include_subpath?: boolean;
  usage_profile?: string;
  allowed_query_params?: string[];
  client_keepalive?: boolean;
};
export type Model = {
  price_required_for?: string[];
  passthrough?: PassthroughPolicy;
  system_prompt?: SystemPromptPolicy;
  hub?: import("./publicModelHub").HubPublication;
  auto_route?: AutoRoute;
  routing_strategy?: "ordered" | "cost" | "least_busy";
  context_window_fallback?: string;
  content_policy_fallback?: string;
  request_timeout?: string;
  /** Per-attempt bound on the wait for a provider's answer to start (attempt_timeouts). */
  attempt_timeout?: string;
  stream_timeouts?: StreamTimeouts | null;
  latency_routing?: { max_age: string; probe_every: number };
  /** Opt-in structural Chat prompt compaction. */
  prompt_compression?: { mode: "structural"; min_chars?: number };
  // Context_overflow.
  context_overflow?: {
    escalate?: boolean;
    truncate?: boolean;
    summarize_model?: string;
    summary_max_tokens?: number;
    target_percent?: number;
  };
  /** Passive provider/key health ordering. */
  adaptive_routing?: {
    history: number;
    failure_threshold: number;
    cooldown: string;
  };
  /** Canary split, shadow copy and automatic rollback. */
  canary?: {
    target: number;
    percent: number;
    sticky?: "key" | "session" | "request";
    header?: string;
    shadow?: { target: number; percent?: number; max_concurrency?: number };
    auto_rollback?: {
      min_requests?: number;
      max_error_rate?: number;
      max_latency?: string;
      window?: string;
      /** Teams whose route experiments may roll the canary back. */
      evaluation_teams?: string[];
    };
  };
  /** Sticky session or key routing. */
  affinity?: {
    mode: "session" | "key";
    header?: string;
    ttl?: string;
    max_entries?: number;
  };
  retry?: {
    max_attempts: number;
    initial_backoff: string;
    max_backoff: string;
  };
  cache?: { enabled: boolean; ttl: string };
  semantic_cache?: SemanticCachePolicy;
  id: string;
  targets: Target[];
  capabilities?: string[];
  input_modalities?: ("text" | "image" | "audio" | "file")[];
  unsupported_parameters?: "refuse" | "drop";
  // Request body limit of this alias in MiB; omitted inherits the
  // deployment limit.
  max_request_body_mib?: number;
  // Codex CLI catalog settings of this alias, YAML/API only.
  codex?: { base_instructions: string };
  // Who asks a Chat Completions stream for its usage; omitted
  // means the client.
  stream_usage?: "client" | "inject";
  // Settle-on-disconnect override of this alias; omitted means
  // inherit the global stream_settle_on_disconnect flag.
  stream_settle_on_disconnect?: "on" | "off";
  // Who runs a batch file of this alias: omitted means the gateway
  // line by line, provider the provider's own batch API.
  batch?: "gateway" | "provider";
  // Speech delivery and declared voices of an audio_speech alias;
  // omitted means streamed clips and the provider's or built-in voices.
  speech?: {
    delivery?: "stream" | "buffer";
    buffer_max_mib?: number;
    voices?: string[];
  };
  // Default slice and media resolution of file parts on Gemini targets,
  // applied while gemini_file_defaults is on; omitted leaves a
  // file part as the request sent it.
  file_defaults?: {
    resolution?: "low" | "medium" | "high";
    start_page?: number;
    end_page?: number;
    document_layers?: ("page_image" | "page_text")[];
    sheet_index?: number;
    visible_cells?: string;
    spreadsheet_layers?: ("data" | "formulas" | "visual")[];
  };
  // Model aliases (model_aliases flag): another client name for this
  // canonical model; such an entry has no targets or policies of its own.
  alias_of?: string;
  // Moving alias (model_follows flag): serves the newest declared
  // version of a model family on one provider; follow_resolution is the
  // server's read-only answer and is never sent back.
  follows?: { family: string; provider: string };
  follow_resolution?: FollowResolution;
  disabled?: boolean;
  source?: "yaml" | "console" | "local_inference";
  declared?: boolean;
};
export type ModelListingWarning = {
  target_index: number;
  provider: string;
  model: string;
  code: "model_not_listed";
  message: string;
};
export type ModelWriteResult = {
  version: number;
  model: Model;
  warnings?: ModelListingWarning[];
};
export type FollowResolution = {
  alias: string;
  family: string;
  provider: string;
  model?: string;
  upstream_model?: string;
  version?: string;
  reason?: string;
  enabled: boolean;
  serving: boolean;
  candidates: {
    model: string;
    upstream_model?: string;
    version?: string;
    skipped?: string;
  }[];
};
export type ProviderNetwork = {
  ca_file_env?: string;
  client_cert_file_env?: string;
  client_key_file_env?: string;
  proxy_url_env?: string;
  no_proxy?: string[];
  /** Required named proxy pool; exclusive with the two above. */
  proxy_pool?: string;
};
export type Config = {
  prompt_author_teams?: string[];
  parameter_catalog?: import("./parameterCatalog").ParameterCatalog;
  custom_role_id?: string;
  key_policy_view?: {
    policy: {
      max_expiring_lifetime: string;
      require_owner: boolean;
      required_tags: string[];
    };
    enabled: boolean;
  };
  key_metadata_access?: { write: boolean };
  scheduled_rotation_access?: { write: boolean };

  resilience_access?: { health_write: boolean; shared_write: boolean };
  target_health_access?: { write: boolean };
  passthrough_access?: { write: boolean; usage_write: boolean };
  provider_network_access?: {
    write: boolean;
    global_references?: Record<string, string[]>;
    proxy_pools?: string[];
  };
  target_condition_access?: { write: boolean };
  system_prompt_access?: { write: boolean };
  quota_policy_access?: {
    calendar_write: boolean;
    lifetime_write?: boolean;
    temporary_write?: boolean;
    global_write?: boolean;
    provider_write?: boolean;
  };
  feature_access?: Record<string, boolean>;
  license?: import("./license").LicenseView;
  rate_policy_access?: {
    model_write: boolean;
    keymodel_write: boolean;
    window_write: boolean;
  };
  provider_credential_access?: { pool_write: boolean; cooldown_write: boolean };
  infrastructure?: InfrastructureSnapshot;
  access_groups?: {
    id: string;
    name: string;
    models: string[];
    disabled?: boolean;
  }[];
  version: number;
  admin_role:
    "admin" | "viewer" | "team_viewer" | "team_admin" | "operator" | "user";
  admin_user_id: string;
  // Set for an organization admin, whose console shows its organization.
  admin_organization_id?: string;
  // Teams that moved out of the organization admin's organization: it still
  // reads what they recorded there.
  former_teams?: { id: string; name: string; left_at: string }[];
  viewer_team_ids: string[];
  admin_team_ids?: string[];
  // Teams that delegate key actions to this member.
  member_key_actions?: Record<string, string[]>;
  permissions: string[];
  inference_capability_flags: Record<string, string>;
  can_manage: boolean;
  can_manage_keys: boolean;
  features: FeatureMap;
  // GitOps: present with gitops_source_of_truth; with mode "file" the
  // declared objects are read-only.
  source_of_truth?: {
    mode: "db" | "file";
    prune: boolean;
    declared: Record<string, string[]>;
  };
  // Root of the documentation site, "" when there is none.
  docs_site_url?: string;
  feature_catalog: {
    id: string;
    group: string;
    description: string;
    edition: "community" | "enterprise";
    enabled: boolean;
    requested?: boolean;
    needs_configuration?: { detail: string; doc: string };
    base_enabled: boolean;
    source: "default" | "yaml" | "console";
    runtime_mutable: boolean;
    // The flag's data-integrity class; at_risk when it is away from
    // its safe value.
    integrity?: { class: string; risk: string; at_risk: boolean };
  }[];
  keys: {
    expires_at?: string;
    allowed_source_cidrs?: string[];
    source_cidr_version?: number;
    // keys[].cache_only of a declared key (cache_only_requests).
    cache_only?: boolean;
    // keys[].cache_group of a declared key (cache_groups).
    cache_group?: string;
    id: string;
    principal: string;
    team: string;
    kind: string;
    allowed_models: string[];
    scopes: string[];
    owner?: KeyOwner | null;
    // The ownership chain, resolved to names for display.
    team_name?: string;
    organization_id?: string;
    organization_name?: string;
    project_id?: string;
    project_name?: string;
    owner_name?: string;
    created_by?: string;
    created_by_name?: string;
  }[];
  // The effective provider_request_labels block.
  provider_request_labels?: ProviderRequestLabelsSettings;
  // Local inference (local_inference): whether the screen shows, the
  // five flags, the number of pools and whether this gateway may start
  // model servers. The pools and their replicas come from
  // GET /local-inference.
  local_inference?: {
    enabled: boolean;
    flags: Record<string, boolean>;
    pools: number;
    supervise: boolean;
  };
  // The effective provider_metrics block (provider_metrics_scrape).
  provider_metrics?: {
    enabled: boolean;
    interval: string;
    timeout: string;
    max_series: number;
    allow: string[];
    max_body_bytes: number;
    max_providers: number;
    source: string;
    restart_required: boolean;
  };
  providers: {
    network_policy?: unknown;
    network?: ProviderNetwork | null;
    network_references?: Record<string, string[]>;
    id: string;
    protocol: string;
    base_url: string;
    api_version?: string;
    source: string;
    declared: boolean;
    credential_configured?: boolean;
    // Whether the live model listing can answer for this connection.
    model_listing?: boolean;
    credentials?: ProviderCredentialView[];
    primary_credential_id?: string;
    credential_pool_source?: "yaml" | "console";
    credential_cooldown_statuses?: number[];
    credential_cooldown_statuses_source?: "default" | "yaml" | "console";
    credential_selection_max_body_bytes?: number;
    credential_selection_max_body_bytes_source?: "default" | "yaml" | "console";
    auth_type?: string;
    preset?: string;
    auth?: ProviderAuth;
    headers?: Record<string, string>;
    // Client headers forwarded to this provider.
    forward_client_headers?: string[];
    http_version?: string;
    effective_http?: string;
    // The model server's own metrics (provider_metrics_scrape): the
    // path scraped on the connection's host, whether its bearer secret is
    // sent, and the state of the answering replica's last scrape.
    metrics_path?: string;
    metrics_credential?: boolean;
    // Static request labels of a Vertex AI connection.
    request_labels?: Record<string, string>;
    // Vertex AI Priority PayGo of the connection.
    priority_paygo?: string;
    // Provider batch storage, Vertex AI and Bedrock.
    batch?: import("./providerBatchStorage").ProviderBatchStorage;
    metrics_scrape?: {
      up: boolean;
      reason?: string;
      series: number;
      dropped_series_total: number;
      scrapes_total: number;
      failed_scrapes_total: number;
      last_scrape_at?: string;
      last_success_at?: string;
    };
    // Read only: a Bedrock endpoint other than AWS, set in the YAML.
    custom_endpoint?: boolean;
    allow_insecure_http?: boolean;
  }[];
  models: Model[];
  mcp_servers: {
    id: string;
    name: string;
    transport: "streamable_http";
    url: string;
    scopes: string[];
    disabled: boolean;
    source: "yaml" | "console";
    declared: boolean;
    execution_trusted?: boolean;
  }[];
  // client_source_metadata: how long stored client addresses are
  // kept and who may read them, effective, read-only.
  client_source_metadata?: {
    retention_days: number;
    read: "global" | "team";
  };
  // security.provider_errors: the name fragments whose string values
  // are redacted in provider error answers, normalized; read-only (boot).
  provider_errors?: {
    credential_field_names: string[];
    source: "default" | "yaml";
  };
  // m7 ai's effective default and allowed models, limited to the
  // models this view lists. Absent from an older gateway: every eligible
  // model is allowed and the first is the default.
  ask_ai?: { model: string; models: string[] };
  // The durable_queues boot settings, defaults applied, keyed by queue name
  // as in the YAML; read-only.
  durable_queues?: {
    poll_interval_ms: number;
    log_delivery: QueueProfileSettings;
    alert_delivery: QueueProfileSettings;
    fx_refresh: QueueProfileSettings;
  };
  // Effective MCP protocol policy (mcp_protocol_2026_07_28), read-only.
  mcp_protocol?: {
    enabled: boolean;
    ingress_versions: string[];
    upstream_default: string;
    upstream_servers: Record<string, string>;
  };
  // The mcp_execution block under its YAML names: effective boot
  // values, read-only. Servers carry no endpoint, OAuth, token exchange,
  // tool grant or credential name: that trust stays in the YAML.
  mcp_execution?: MCPExecutionView;
  rate_policies: RatePolicy[];
  price_book: {
    provider_id: string;
    model_id: string;
    // Text-token rates; absent on a media unit entry.
    input_per_million?: string;
    output_per_million?: string;
    // A media entry prices one unit instead.
    unit?: ManualMediaUnit;
    unit_price?: string;
    effective_from: string;
    source_url: string;
    // Prices of the service tiers an answer may report.
    service_tiers?: Record<string, ManualTierPrice>;
  }[];
  configuration_sources: Record<string, string>;
};
export type MCPExecutionView = {
  protocol_version: string;
  tool_search: {
    mode: "lexical" | "embedding";
    embedding_model: string;
    max_results: number;
    max_query_chars: number;
    max_embedding_inputs: number;
    cache_entries: number;
  };
  openapi: {
    max_spec_bytes: number;
    max_operations: number;
    max_response_bytes: number;
    request_timeout_seconds: number;
  };
  audit: { retention_days: number; require_record: boolean };
  ingress: {
    session_ttl_seconds: number;
    max_sessions_per_key: number;
    session_retention_days: number;
    public_url: string;
    protocol_versions: string[];
  };
  composition: {
    servers: string[];
    discovery_timeout_seconds: number;
    page_size: number;
  };
  apps?: {
    max_resource_bytes: number;
    allowed_domains: string[];
    permissions: string;
    composed_app_only_tools: string;
  };
  scheduled_health: {
    default_enabled: boolean;
    interval_seconds: number;
    jitter_seconds: number;
    timeout_seconds: number;
    max_per_tick: number;
  };
  servers: {
    id: string;
    auth?: string;
    protocol_version?: string;
    allow_user_credential: boolean;
    scheduled_health?: boolean;
  }[];
  // How the gateway names itself to authorization servers (per-user OAuth).
  client_identity: {
    name: string;
    name_source: "yaml" | "branding" | "default";
    uri?: string;
    uri_source: "yaml" | "gateway_origin" | "none";
    logo_uri?: string;
    logo_uri_source: "yaml" | "none";
    metadata_document: boolean;
    metadata_document_url?: string;
  };
};
export type ManualMediaUnit =
  "per_image" | "per_character" | "per_audio_second" | "per_video_second";
export type ManualTierPrice = {
  input_per_million: string;
  output_per_million: string;
  cache_read_per_million?: string;
  cache_write_per_million?: string;
};
export type RatePolicy = {
  id: string;
  subject: "key" | "team" | "end_user" | "model" | "key_model" | "tenant";
  subject_id: string;
  // 0 when the policy only caps concurrency.
  rpm?: number;
  requests_per_window?: number;
  window?: "1m" | "1h" | "1d";
  model_id?: string;
  // In-flight cap per process (concurrency_limits); absent or 0 for none.
  max_concurrent?: number;
  disabled: boolean;
  // observe counts without refusing (rate_limit_observe_mode);
  // absent or enforce refuses past the limit.
  mode?: "enforce" | "observe";
  source: "yaml" | "console";
  declared: boolean;
};
export type RatePolicyStatus = {
  window_start: string;
  resets_at: string;
  items: { id: string; rpm: number; used: number; remaining: number }[];
  // What this replica holds of each max_concurrent cap.
  concurrency?: {
    scope: "process";
    process_instance_id: string;
    items: { id: string; max_concurrent: number; in_flight: number }[];
  };
};
export type RatePolicyStatusV2 = {
  schema_version: 2;
  configuration_version: number;
  observed_at: string | null;
  items: {
    id: string;
    subject: RatePolicy["subject"];
    subject_id: string;
    model_id?: string;
    rpm?: number;
    requests_per_window?: number;
    window: "1m" | "1h" | "1d";
    window_start: string;
    resets_at: string;
    used: number;
    remaining: number;
  }[];
  concurrency?: RatePolicyStatus["concurrency"];
};
export type Team = {
  id: string;
  name: string;
  source: string;
  version: number;
  // Tenant of the team; org_default until moved.
  organization_id?: string;
  // Reversible_disable: set while none of the team's keys authenticate.
  disabled_at?: string;
  policy?: {
    allowed_models: string[];
    scopes: string[];
    source: "default" | "yaml" | "console";
  };
  created_at?: string;
  // Attribution every key of the team must declare: the stored one
  // and, when team_requirements names the team, the YAML one.
  require?: AttributionRequirement;
  yaml_require?: AttributionRequirement;
};
export type AttributionRequirement = { end_user: boolean; tags: string[] };
export type ConsoleUser = {
  custom_role_id?: string;
  id: string;
  name: string;
  role:
    | "admin"
    | "viewer"
    | "team_viewer"
    | "team_admin"
    | "operator"
    | "user"
    | "org_admin";
  team_ids: string[];
  // Organization_admins: the one organization the user belongs to.
  organization_id?: string;
  admin_team_ids?: string[];
  // source: manual, idp:<group> (synced from IdP groups) or
  // scim_group (a bound SCIM group).
  memberships?: {
    team_id: string;
    role: "admin" | "member";
    source?: string;
  }[];
  version: number;
  created_at: string;
  disabled_at?: string;
  // "scim" when the identity provider owns the lifecycle; "jit" when a first
  // federated login created the user.
  provisioning?: "scim" | "jit";
  // The administrator decision on a JIT user.
  approval?: "pending" | "approved" | "rejected";
  // The protocol of a JIT user's federated identity.
  federation?: "oidc" | "saml";
};
export type ManagedKey = {
  organization_id?: string;
  organization_name?: string;
  team_name?: string;
  project_id?: string;
  project_name?: string;
  owner_name?: string;
  created_by?: string;
  created_by_name?: string;
  reason?: string;
  tags?: Record<string, string>;
  tags_version?: number;
  allowed_source_cidrs?: string[];
  source_cidr_version?: number;
  id: string;
  alias: string;
  kind: string;
  principal: string;
  team: string;
  allowed_models: string[];
  scopes: string[];
  source: string;
  created_at?: string;
  updated_at?: string | null;
  expires_at?: string;
  revoked_at?: string;
  // Reversible_disable: set while the key is disabled.
  disabled_at?: string;
  owner?: KeyOwner | null;
  owner_version?: number;
  require?: AttributionRequirement;
  require_version?: number;
};
export type KeyOwner = { kind: "user" | "workload"; id: string };
export type Workload = {
  id: string;
  team: string;
  name: string;
  description: string;
  responsible?: string;
  responsible_state?: "active" | "disabled";
  status: "active" | "disabled";
  disabled: boolean;
  source: "yaml" | "console";
  version: number;
  active_keys: number;
  created_at: string;
  updated_at: string;
  disabled_at?: string;
};
export type RequestIdentity = {
  organization_id?: string;
  organization_name?: string;
  team?: string;
  team_name?: string;
  project_id?: string;
  project_name?: string;
  key_id?: string;
  owner_kind?: "user" | "workload";
  owner_id?: string;
  owner_name?: string;
  created_by?: string;
  created_by_name?: string;
  principal?: string;
};
export type RequestLogValuation = {
  state: string;
  reason?: string;
  amount_usd?: string;
  basis?: string[];
  rate_snapshot_id?: string;
  original_rate_snapshot_id?: string;
  revalued?: boolean;
  price_rule?: string;
};
export type Event = RequestIdentity & {
  valuation?: RequestLogValuation;
  tags?: Record<string, string>;
  at: string;
  request_id: string;
  trace_id: string;
  principal: string;
  key_id: string;
  team: string;
  operation: string;
  model: string;
  provider: string;
  status: number;
  // The gateway problem code the client received, or how an answer that
  // had already started was cut (stream_interrupted, stream_aborted or
  // client_closed_stream; the status is then the one already sent).
  error_code?: string;
  duration_ms: number;
  input_tokens?: number;
  output_tokens?: number;
  end_user?: string;
  ttfb_ms?: number;
  session_id?: string;
  attempts?: number;
  // The model alias the client sent; model is then its canonical model.
  requested_model?: string;
  // The service tier the provider reported serving the answer in.
  service_tier?: string;
  // How the request entered (evaluation_tracing): app,
  // evaluation, experiment, playground, helper, shadow or replay; absent
  // (app) on rows written without the flag.
  origin?: string;
  // A helper call's sub-kind, the client request a helper call or a
  // fallback attempt was made for, and a batch line's batch.
  helper_kind?: string;
  parent_request_id?: string;
  batch_id?: string;
  timeout_kind?:
    | "first_byte"
    | "idle"
    | "max_duration"
    | "client_stall"
    | "request"
    | "attempt";
  // The settle-on-disconnect setting that applied to a stream and where it
  // came from: on:key, off:alias, on:global...
  stream_settle?: string;
};
export type Breakdown = {
  name: string;
  token_reports?: number;
  // Every row, helper calls and fallback attempts included: what
  // token_reports is counted over (requests leaves those rows out).
  calls?: number;
  success?: number;
  average_latency_ms?: number;
  p95_latency_ms?: number;
  // Set when complete days came from rollups: a percentile cannot be merged.
  p95_unavailable?: boolean;
  requests: number;
  errors: number;
  input_tokens: number;
  output_tokens: number;
};
export type Report = {
  tag_dimension?: string;
  by_tag?: Breakdown[];
  from: string;
  to: string;
  summary: {
    requests: number;
    success: number;
    errors: number;
    average_latency_ms: number;
    p95_latency_ms: number;
    p95_unavailable?: boolean;
    input_tokens: number;
    output_tokens: number;
    token_reports: number;
    // Every row, helper calls and fallback attempts included: what
    // token_reports is counted over (requests leaves those rows out).
    // Absent only from a replica of an earlier release during an upgrade:
    // coverage is then not shown, never computed over requests.
    calls?: number;
  };
  previous_summary?: Report["summary"];
  rollup_coverage?: {
    from: string;
    to: string;
    days: number;
    built_at: string;
  };
  // The store that answered when an analytics store purpose is on.
  read_store?: {
    source: "clickhouse" | "postgresql";
    fallback_reason?: string;
    lag_seconds?: number;
  };
  bucket_seconds?: number;
  dimension_limit?: number;
  truncated_dimensions?: string[];
  timeline: {
    time: string;
    requests: number;
    errors: number;
    input_tokens?: number;
    output_tokens?: number;
    token_reports?: number;
    calls?: number;
    success?: number;
    average_latency_ms?: number;
    p95_latency_ms?: number;
    p95_unavailable?: boolean;
  }[];
  by_model: Breakdown[];
  by_provider: Breakdown[];
  by_principal: Breakdown[];
  by_team: Breakdown[];
  by_key: Breakdown[];
  by_operation: Breakdown[];
  by_end_user?: Breakdown[];
  by_status?: Breakdown[];
  // Calls by origin and helper calls by sub-kind (evaluation_tracing):
  // every row of each, so requests here are calls.
  by_origin?: Breakdown[];
  by_helper_kind?: Breakdown[];
  recent: Event[];
};
export type LogPage = {
  items: Event[];
  has_more: boolean;
  next_offset: number;
  // The store that answered when analytics_store_request_logs is on.
  read_store?: {
    source: "clickhouse" | "postgresql";
    fallback_reason?: string;
    lag_seconds?: number;
  };
};
export type AuditEvent = {
  at: string;
  source: "identity" | "control";
  action: string;
  target_id: string;
  actor: string;
  request_id: string;
  version?: number;
};
export type AuditPage = {
  items: AuditEvent[];
  has_more: boolean;
  next_offset: number;
};
export type Page =
  | "ai_hub"
  | "traces"
  | "agent_runs"
  | "agent_usage"
  | "topics"
  | "skills"
  | "quotas"
  | "usage_tags"
  | "attribution_groups"
  | "customer_portal"
  | "prompts"
  | "retention"
  | "queues"
  | "local_inference"
  | "extensions"
  | "data_governance"
  | "content_capture"
  | "durability"
  | "entitlements"
  | "playground"
  | "home"
  | "analytics"
  | "dashboards"
  | "logs"
  | "audit"
  | "models"
  | "providers"
  | "access"
  | "keys"
  | "teams"
  | "workloads"
  | "access_groups"
  | "organizations"
  | "my_organization"
  | "mcp_connections"
  | "mcp_team"
  | "mcp_servers"
  | "artifacts"
  | "vector_stores"
  | "agents"
  | "evals"
  | "batches"
  | "fine_tuning"
  | "containers"
  | "webhooks"
  | "alerts"
  | "alert_inbox"
  | "guardrails"
  | "recycle_bin"
  | "users"
  | "account_security"
  | "mcp"
  | "rate_policies"
  | "configuration";

export async function api<T>(
  path: string,
  init: RequestInit = {},
  csrf = "",
): Promise<T> {
  const res = await fetch("/api/v1/admin" + path, {
    ...init,
    credentials: "same-origin",
    headers: {
      "Content-Type": "application/json",
      ...(csrf ? { "X-CSRF-Token": csrf } : {}),
      ...init.headers,
    },
  });
  if (!res.ok) {
    const data = await res.json().catch(() => null);
    // A health check answers 503 with its report; callers may read it.
    throw Object.assign(
      new Error(data?.error?.message || `Request failed (${res.status})`),
      { status: res.status, body: data },
    );
  }
  return res.status === 204 ? (undefined as T) : res.json();
}
// Explicit metadata negotiation; old or incompatible pool contracts stay read-only.
export const getConfig = (signal?: AbortSignal) =>
  api<Config>("/config?parameter_catalog_version=27", { signal });
export const compact = (value: number) =>
  new Intl.NumberFormat("en", {
    notation: "compact",
    maximumFractionDigits: 1,
  }).format(value);
export const number = (value: number) =>
  new Intl.NumberFormat("en").format(value);
export const time = (value: string) =>
  new Date(value).toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });

// Presentation only: the server independently checks every action.
export function can(
  config: Config | null | undefined,
  permission: string,
): boolean {
  return Boolean(config?.permissions?.includes(permission));
}

// One service tier's prices, with the source that published them.
export type ServiceTierPrice = {
  input_per_million: string;
  output_per_million: string;
  cache_read_per_million?: string;
  cache_write_per_million?: string;
  cache_write_1h_per_million?: string;
  long_context?: {
    threshold_tokens: number;
    input_per_million: string;
    output_per_million: string;
  };
  source: string;
  confidence?: "higher_of_disagreeing";
  source_url?: string;
  fetched_at?: string;
  effective_from?: string;
  manual_fallback?: boolean;
  override?: boolean;
  stale?: boolean;
};
type ResolvedPrice = {
  alias: string;
  provider_id: string;
  model_id: string;
  status: "available" | "unknown";
  source?: string;
  source_url?: string;
  fetched_at?: string;
  stale: boolean;
  confidence?:
    | "provider_published"
    | "corroborated"
    | "higher_of_disagreeing"
    | "single_source"
    | "approved"
    | "manual";
  sources_disagree?: boolean;
  votes?: {
    source: string;
    provider?: string;
    input_per_million: string;
    output_per_million: string;
    direct?: boolean;
  }[];
  input_per_million?: string;
  output_per_million?: string;
  // A media price: USD per image, character or second.
  unit?: string;
  unit_price?: string;
  // GPT Image prices per 1M tokens by category.
  image_tokens?: {
    text_input_per_million: string;
    text_output_per_million?: string;
    image_input_per_million: string;
    image_output_per_million: string;
  };
  context_length?: number;
  parameters?: string[];
  metadata?: Record<string, unknown>;
  published_pricing?: Record<string, unknown>;
  metadata_source?: string;
  metadata_source_url?: string;
  metadata_fetched_at?: string;
  metadata_stale?: boolean;
  reason?: string;
  // The manual price book supplied the price (it wins over the catalogs);
  // override: it replaced an available automatic price.
  manual_fallback: boolean;
  override?: boolean;
  effective_from?: string;
  service_tiers?: Record<string, ServiceTierPrice>;
};
export type PricingSnapshot = {
  generated_at: string;
  currency: "USD";
  unit: "per_million_text_tokens";
  items: ResolvedPrice[];
  // Provider discounts and margins applied to valued usage.
  adjustments?: {
    discounts?: Record<string, number>;
    margins?: Record<string, { percent?: number; fixed_usd?: number }>;
  };
};

type KeyCredential = {
  id: string;
  version: number;
  created_at: string;
  expires_at?: string;
  retire_at?: string;
  revoked_at?: string;
  replaces_id?: string;
  request_id?: string;
  status: "active" | "retiring" | "retired" | "expired" | "key_revoked";
};
export type KeyCredentialHistory = {
  key_id: string;
  version: number;
  items: KeyCredential[];
  has_more: boolean;
  next_before_version?: number;
};
export type KeyRotation = {
  key_id: string;
  version: number;
  credential: KeyCredential;
  previous_credential_id: string;
  previous_retire_at: string;
};

export type AdmissionLimitSource = "default" | "derived" | "yaml";
export type InferenceHttpSnapshot = {
  restart_required: boolean;
  cors?: {
    enabled: boolean;
    allowed_origins: string[];
    allowed_headers: string[];
    max_age: string;
    allow_credentials: boolean;
  };
  response_headers?: {
    provider_rate_limits: boolean;
    attempts: boolean;
    served_target: boolean;
    cost: boolean;
    // The cost also in-band on a stream's final usage event.
    stream_cost?: boolean;
    // The cost also in the JSON body of a buffered answer.
    body_cost?: boolean;
    // X-Gateway-Quota-Remaining-*: the caller's own quota left.
    quota_remaining?: boolean;
  };
  client_keepalive?: {
    interval: string | null;
    source: "default" | "yaml";
    min: string;
    max: string;
  };
  request_body?: {
    chat_mib: number;
    other_mib: number;
    source: "default" | "yaml";
    min_mib: number;
    max_mib: number;
  };
};

export type OTLPBootSignal = {
  enabled: boolean;
  configured: boolean;
  source: "default" | "yaml" | "environment" | null;
  restart_required: true;
};

export type HTTPBootSetting = {
  key:
    | "server.read_timeout"
    | "server.read_header_timeout"
    | "server.idle_timeout"
    | "server.listen_backlog";
  group: "server";
  value: string | null;
  default: string;
  source: "default" | "yaml" | "environment" | null;
  restart_required: true;
};

export type LifecycleBootSetting = {
  key: "lifecycle.drain_delay" | "lifecycle.shutdown_timeout";
  group: "lifecycle";
  value: string | null;
  default: string;
  source: "default" | "yaml" | "environment" | null;
  restart_required: true;
};

export type RuntimePolicySetting = {
  key:
    | "runtime.gc_percent"
    | "runtime.memory_limit_share"
    | "runtime.memory_limit_mib";
  group: "runtime";
  value: string | null;
  default: string;
  source: "default" | "yaml" | null;
  restart_required: true;
};

export type RuntimeBootSettings = {
  configured: RuntimePolicySetting[];
  applied: {
    gc_percent: number | null;
    gc_source: "default" | "yaml" | "environment" | "runtime" | null;
    memory_limit_bytes: string | null;
    memory_source: "yaml" | "derived" | "environment" | "runtime" | null;
  };
  restart_required: true;
};

export type HealthcheckTarget = {
  selection: "configured" | "derived" | null;
  source: "yaml" | "environment" | "derived" | null;
  restart_required: true;
};

export type PoolBootSetting = {
  key:
    | "network.max_connections_per_host"
    | "storage.database.max_connections"
    | "storage.database.min_connections";
  group: "network" | "database";
  value: string | null;
  default: string;
  source: "default" | "yaml" | null;
  restart_required: true;
};

export type NetworkBootSetting = {
  key:
    | "network.request_timeout"
    | "network.response_header_timeout"
    | "network.connect_timeout"
    | "network.tls_handshake_timeout"
    | "network.idle_connection_timeout"
    | "network.max_idle_connections"
    | "network.max_idle_connections_per_host"
    | "network.force_ipv4"
    | "network.inflight_wait";
  group: "network";
  value: string | null;
  default: string;
  source: "default" | "yaml" | null;
  restart_required: true;
};

export type DatabaseBootSetting = {
  key:
    | "storage.database.max_connection_lifetime"
    | "storage.database.max_connection_idle_time"
    | "storage.database.health_check_period"
    | "storage.database.connect_timeout"
    | "storage.database.acquire_timeout"
    | "storage.database.startup_timeout"
    | "storage.database.migration_timeout"
    | "storage.database.statement_timeout"
    | "storage.database.idle_in_transaction_timeout"
    | "storage.database.tls.mode"
    | "storage.database.auto_migrate"
    | "storage.database.admission_timeout";
  group: "database";
  value: string | null;
  default: string;
  // environment only for auto_migrate (GATEWAY_DATABASE_AUTO_MIGRATE) and
  // migration_timeout (GATEWAY_DATABASE_MIGRATION_TIMEOUT).
  source: "default" | "yaml" | "environment" | null;
  restart_required: true;
};
export type DatabaseSessionDefault = {
  value: string | null;
  source: "policy" | "connection" | null;
};
export type DatabaseBootSettings = {
  configured: DatabaseBootSetting[];
  session_defaults: {
    statement_timeout: DatabaseSessionDefault;
    idle_in_transaction_timeout: DatabaseSessionDefault;
  };
  restart_required: true;
};

export type LoggingBootSetting = {
  key: "logging.level";
  group: "logging";
  value: "info" | "warn" | "error" | null;
  default: "info";
  source: "default" | "yaml" | null;
  restart_required: true;
};

export type CachePolicySetting = {
  key: string;
  group: "cache";
  value: string | null;
  default: string;
  source: "default" | "yaml" | "console" | null;
  restart_required: boolean;
  applicable: boolean;
};
export type CacheSettings = {
  configured: {
    backend: "memory" | "redis" | "memcached" | null;
    settings: CachePolicySetting[];
  };
  process: {
    backend: "memory" | "redis" | "memcached" | null;
    enabled: boolean;
    state: "constructed" | "pending_retry" | "invalid" | "unavailable";
    settings: CachePolicySetting[];
  };
};

export type DomainBootSetting = {
  key: string;
  group: string;
  value: string | null;
  default: string;
  source: "default" | "yaml" | null;
  restart_required: true;
};

export type InfrastructureSnapshot = {
  source_ip?: import("./sourceIPStartup").SourceIPStartup;
  key_rotation?: import("./keyRotationState").KeyRotationStatus;
  parameter_catalog?: import("./parameterCatalog").ParameterCatalog;
  realtime_settings?: import("./domainSettings").DomainPolicy;
  vector_settings?: import("./domainSettings").DomainPolicy;
  integration_settings?: import("./domainSettings").IntegrationPolicy;
  cache_settings?: CacheSettings;
  // Read through readControlSync (controlSync.ts).
  control_sync?: unknown;
  source: string;
  settings?: HTTPBootSetting[];
  pool_settings?: PoolBootSetting[];
  network_settings?: NetworkBootSetting[];
  database_settings?: DatabaseBootSettings;
  logging_settings?: LoggingBootSetting[];
  lifecycle_settings?: LifecycleBootSetting[];
  runtime_settings?: RuntimeBootSettings;
  healthcheck_target?: HealthcheckTarget;
  network: {
    request_timeout: string;
    response_header_timeout: string;
    connect_timeout: string;
    proxy_configured: boolean;
    custom_ca_configured: boolean;
    client_certificate_configured: boolean;
    force_ipv4: boolean;
    // network.max_request_body_mib and network.client_keepalive_interval as
    // configured; absent on an older gateway.
    max_request_body_mib?: number;
    client_keepalive_interval?: string;
    max_inflight_requests: number;
    max_buffered_request_mib: number;
    inflight_wait: string;
    stream_timeouts_enabled: boolean;
    stream_first_byte_timeout: string | null;
    stream_idle_timeout: string | null;
    stream_max_duration: string | null;
    client_write_stall_timeout: string | null;
    stream_timeout_sources: Partial<
      Record<
        | "stream_first_byte_timeout"
        | "stream_idle_timeout"
        | "stream_max_duration"
        | "client_write_stall_timeout",
        "default" | "yaml" | "console"
      >
    >;
    stream_admission_enabled: boolean;
    max_relay_streams: number | null;
    max_relay_buffer_mib: number | null;
    admission_memory_percent: number | null;
    stream_reservation_kib: number | null;
    memory_limit_mib: number;
    over_memory_share: boolean | null;
    admission_sources: {
      max_buffered_request_mib: AdmissionLimitSource;
      max_relay_streams?: AdmissionLimitSource;
      max_relay_buffer_mib?: AdmissionLimitSource;
      admission_memory_percent?: AdmissionLimitSource;
      stream_reservation_kib?: AdmissionLimitSource;
    };
  };
  // storage.database: engine names what serves it. Absent from a
  // pre-rename replica (it answered postgres) during a rolling upgrade.
  database?: {
    engine: "postgres";
    engine_source: "default" | "yaml";
    configured: boolean;
    max_connections: number;
    min_connections: number;
    connect_timeout: string;
    acquire_timeout: string;
    // Absent from a replica older than during a rolling upgrade.
    admission_timeout?: string;
    // The other step bounds, the pool's lock_timeout and its shares; absent
    // from an older replica. GET /database-settings gives their sources.
    admin_timeout?: string;
    background_timeout?: string;
    lock_timeout?: string;
    admission_reserved_connections?: number;
    admin_max_connections?: number;
    background_max_connections?: number;
    // A failover URL whose connect_timeout does not fit the request bound.
    failover_warning?: {
      hosts: number;
      connect_timeout: string;
      acquire_timeout: string;
      admission_timeout: string;
      request_bound: string;
    } | null;
    tls_mode: string;
  };
  cache: {
    source?: "yaml" | "console";
    backend: string;
    shared: boolean;
    enabled: boolean;
    // distributed_semantic_cache; absent on older gateways.
    semantic_shared?: boolean;
  };
  logging: {
    level: string;
    format: string;
    // logging.request_events and logging.write_mode under the
    // YAML block's own name; each absent on an older gateway.
    request_events?: {
      destination: "off" | "stdout";
      source: "default" | "yaml";
      default: "off";
      restart_required: boolean;
      active: boolean;
      schema_version: number;
      queue_capacity: number;
    };
    write_mode?: {
      mode: "async" | "sync";
      source: "default" | "yaml";
      default: "async";
      restart_required: boolean;
      active: boolean;
      queue_capacity: number;
    };
  };
  // metrics; absent on older gateways.
  telemetry: {
    logs: OTLPBootSignal;
    traces: OTLPBootSignal;
    metrics?: OTLPBootSignal;
    // The resource identity every exported signal carries;
    // absent on older gateways.
    otlp?: {
      service_name: string;
      service_version: string;
      service_version_source: string;
      deployment_environment: string;
      deployment_environment_source: string;
      // service.instance.id of the replica that answered and its source
      // (environment, pod or process); absent on older gateways.
      service_instance_id?: string;
      service_instance_id_source?: string;
      // telemetry.otlp.console_url; absent on older gateways.
      console_url?: string;
    };
  };
  // The listen address in effect (YAML listen, port from PORT); absent
  // on older gateways.
  listen?: {
    address: string | null;
    source: "yaml" | "environment" | null;
    default: string;
    restart_required: boolean;
  };
  // admin.token_login and admin.token_bearer; absent on older
  // gateways, token_bearer* absent before the review follow-up.
  admin?: {
    token_login: boolean;
    source: "default" | "yaml";
    default: boolean;
    restart_required: boolean;
    methods: string[];
    token_bearer?: boolean;
    token_bearer_source?: "default" | "yaml";
    token_bearer_default?: boolean;
    // admin.allow_insecure_http in effect; absent on older gateways.
    allow_insecure_http?: boolean;
    allow_insecure_http_source?: "yaml" | "environment";
    // admin.login_lockout; absent on older gateways.
    login_lockout?: {
      enabled: boolean;
      max_failures: number;
      window: string;
      lockout: string;
      source: "default" | "yaml";
    };
  };
  // Inference HTTP settings read at startup; absent on an
  // older gateway.
  inference_http?: InferenceHttpSnapshot;
};

// One durable queue's bounds, with the YAML key names.
export type QueueProfileSettings = {
  max_depth: number;
  max_attempts: number;
  max_payload_bytes: number;
  visibility_timeout_seconds: number;
  heartbeat_seconds: number;
  job_timeout_seconds: number;
  backoff_base_seconds: number;
  backoff_max_seconds: number;
  concurrency: number;
  completed_retention_hours: number;
  dead_letter_retention_hours: number;
};

export type ProviderCredentialView = {
  id: string;
  weight: number;
  weight_source: "default" | "yaml" | "console";
  cooldown: string;
  cooldown_source: "default" | "yaml" | "console";
  disabled: boolean;
  credential_configured: boolean;
  credential_source: "yaml" | "console" | "unconfigured";
};
export type ProviderAuth = {
  type: string;
  header?: string;
  credential?: string;
  scope?: string;
  region?: string;
  service?: string;
  profile?: string;
  compartment?: string;
  project?: string;
  token_url?: string;
  client_id?: string;
};

export type ProviderPreset = {
  id: string;
  name: string;
  protocol: string;
  base_url: string;
  api_key_env?: string;
  auth?: ProviderAuth;
  embeddings: boolean;
  models_endpoint: boolean;
  local?: boolean;
  template?: boolean;
};
