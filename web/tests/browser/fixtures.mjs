import { expect } from "@playwright/test";
import { openRowMenu } from "./row-menu.mjs";

export async function navigateRail(page, label) {
  const rail = page.locator(".sidebar nav");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  const drawer = await toggle.isVisible();
  if (drawer && (await toggle.getAttribute("aria-expanded")) === "false")
    await toggle.click();
  await rail.getByRole("button", { name: label, exact: true }).click();
  // The phone drawer hides its entries after navigation. Read the active
  // page after it closes, even if the exit transition has already ended.
  if (drawer) await expect(rail).toBeHidden();
  await expect(
    rail.getByRole("button", { name: label, exact: true, includeHidden: true }),
  ).toHaveAttribute("aria-current", "page");
}

// The control's hit target stays constant as the desktop typography scales.
export function controlHeight(page) {
  return page.evaluate(() => (innerWidth <= 850 ? 44 : 36));
}

export function remInPixels(page, units) {
  return page.evaluate(
    (amount) =>
      Math.floor(
        64 *
          amount *
          parseFloat(getComputedStyle(document.documentElement).fontSize),
      ) / 64,
    units,
  );
}

// Synthetic metadata only. Browser tests never use operator credentials or public provider APIs.
export async function openFold(scope, name) {
  const title = JSON.stringify(name);
  // A summary title can span several text nodes, or carry a separate hint.
  const fullTitle = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const summary = scope
    .locator("summary")
    .filter({ hasText: new RegExp(`^\\s*${fullTitle}\\s*$`) })
    .or(
      scope.locator(
        `summary:text-is(${title}), summary:has(:text-is(${title}))`,
      ),
    );
  await expect(summary).toHaveCount(1);
  await revealFolds(summary);
  return summary.locator("xpath=..");
}

export async function openFilterPanel(page, label) {
  const form = page.getByRole("form", { name: label, exact: true });
  const toggle = form.getByRole("button", { name: /^(Show|Hide) filters$/ });
  if ((await toggle.getAttribute("aria-expanded")) !== "true")
    await toggle.click();
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  return form;
}

async function revealFolds(target) {
  const ancestors = target.locator("xpath=ancestor::details");
  // Playwright returns matches in document order. Open from the outside in.
  for (const fold of await ancestors.all()) {
    if ((await fold.getAttribute("open")) !== null) continue;
    await fold.locator("xpath=./summary[1]").click();
    await expect(fold).toHaveJSProperty("open", true);
  }
}

export async function revealHelp(scope, copy) {
  const tip = scope
    .getByRole("tooltip", { includeHidden: true })
    .filter({ hasText: copy });
  const trigger = tip.locator("xpath=..").getByRole("button");
  if ((await trigger.getAttribute("aria-expanded")) !== "true") {
    await trigger.click();
  }
  return tip;
}

export async function expectSystemTypography(page) {
  const fonts = await page.evaluate(async () => {
    await document.fonts.ready;
    const root = getComputedStyle(document.documentElement);
    return {
      embedded: document.fonts.size,
      body: getComputedStyle(document.body).fontFamily,
      display: getComputedStyle(document.querySelector(".content h1"))
        .fontFamily,
      mono: root.getPropertyValue("--font-mono"),
    };
  });
  expect(fonts.embedded).toBe(0);
  expect(fonts.body).toMatch(/^system-ui\b/);
  expect(fonts.display).toMatch(/^system-ui\b/);
  expect(fonts.mono.trim()).toMatch(/^ui-monospace\b/);
}

export async function selectStripTab(tablist, id) {
  const selector = `[data-tab="${id}"]`;
  const tab = tablist.locator(selector);
  const clipped = await tab.evaluate((node) => {
    const bounds = node.parentElement.getBoundingClientRect();
    const item = node.getBoundingClientRect();
    return item.left < bounds.left - 1 || item.right > bounds.right + 1;
  });
  if (clipped) {
    const strip = tablist.locator("xpath=..");
    const more = strip.getByRole("button", { name: "More", exact: true });
    if ((await more.getAttribute("aria-expanded")) !== "true")
      await more.click();
    await strip.getByRole("menu").locator(selector).click();
  } else {
    await tab.click();
  }
  return tab;
}

export function openSettingsGroup(page, name) {
  return openFold(page.locator("details.settings-group"), name);
}

export function openFlagGroup(page, name) {
  return openFold(page.locator(".settings-panel .feature-group"), name);
}

// Reveal a specific flag in its journey group before invoking its action.
export async function featureRow(page, label) {
  const row = page.locator(".settings-panel .setting-row").filter({
    has: page.getByText(label, { exact: true }),
  });
  await expect(row).toHaveCount(1);
  await revealFolds(row);
  return row;
}

// Help buttons explain captured values and have no write action.
export function editableControls(scope) {
  return scope.locator(
    "button:not(.help-tip-button):visible, input, select, textarea",
  );
}

export function openModelFold(page, name) {
  return openFold(
    page.getByRole("dialog").filter({ has: page.locator(".model-editor") }),
    name,
  );
}

export async function chooseRowAction(page, row, action) {
  const menu = await openRowMenu(
    page,
    row.getByRole("button", { name: /^Manage\b/ }),
  );
  await menu.getByRole("button", { name: action, exact: true }).click();
}

export async function openRequestLogFilters(page) {
  const form = await openFilterPanel(page, "Request log filters");
  const toggle = form.getByRole("button", {
    name: /^(More filters(?: · \d+ active)?|Fewer filters)$/,
  });
  if ((await toggle.getAttribute("aria-expanded")) !== "true")
    await toggle.click();
  await expect(toggle).toHaveAttribute("aria-expanded", "true");
  return form;
}

// Inject a config response already observed by another synthetic console
// session. This keeps the original mounted long enough to test draft and
// in-flight response handling after its configuration changes.
export function publishConsoleConfig(page, next) {
  return page.evaluate((next) => {
    const content = document.querySelector(".content");
    const key = Object.keys(content).find((name) =>
      name.startsWith("__reactFiber$"),
    );
    for (let fiber = content[key]; fiber; fiber = fiber.return) {
      for (
        let hook = fiber.memoizedState;
        hook && typeof hook === "object";
        hook = hook.next
      ) {
        const current = hook.memoizedState;
        if (current?.features && current?.permissions && hook.queue?.dispatch) {
          hook.queue.dispatch(next);
          return;
        }
      }
    }
    throw new Error("Could not find the mounted console configuration");
  }, next);
}

export async function removeProviderInOtherTab(page, id) {
  const other = await page.context().newPage();
  try {
    await other.goto("/ui/#/providers");
    other.once("dialog", (confirmation) => confirmation.accept());
    const deleted = other.waitForResponse(
      (response) =>
        response.request().method() === "DELETE" &&
        new URL(response.url()).pathname.endsWith(
          "/providers/" + encodeURIComponent(id),
        ),
    );
    await chooseRowAction(other, providerRow(other, id), "Remove");
    await deleted;
  } finally {
    await other.close();
  }
  await page
    .getByRole("dialog", { name: /^Edit .+$/ })
    .getByRole("button", {
      name: "Refresh provider configuration",
      exact: true,
    })
    .click();
}

export function providerRow(page, id) {
  return page.locator(".provider-item").filter({
    has: page.locator(".provider-item-title").getByText(id, { exact: true }),
  });
}

export function modelRow(page, alias) {
  return page.locator(".model-row").filter({
    has: page.locator(".model-row-name").getByText(alias, { exact: true }),
  });
}

export function editModel(page, alias = "chat-default") {
  return chooseRowAction(page, modelRow(page, alias), "Edit routing");
}
const now = "2026-10-23T15:00:00Z";
const flags =
  `identity_ownership skill_registry skill_management identity_details request_log_columns playground analytics_export key_rotation stream_usage weighted_routing destination_limits price_book_management automatic_price_catalog circuit_breaker chat_completions embeddings image_generation audio_speech audio_transcriptions video_generation rerank openai_decisions moderations feature_management admin_viewer console_users team_scoped_console team_admin_console team_policy_enforcement team_policy_management rate_limits rate_policy_management mcp_registry mcp_management otlp_logs otlp_traces ui usage_analytics analytics_comparison analytics_status_breakdown request_logs request_log_status_code request_log_export audit_explorer audit_export admin_model_editor anthropic_messages gemini_generate_content openai_responses systemone_decisions provider_management provider_catalog external_model_catalog manual_price_catalog authenticated_provider_catalog provider_model_discovery auto_routing routing_strategies a2a_agents tag_routing semantic_fallbacks semantic_cache responses_lifecycle conversations realtime_client_secrets catalog_onboarding api_access_catalog identity_management key_deletion team_management team_deletion endpoint_catalog metrics_endpoint fine_tuning containers evals_public_api`.split(
    " ",
  );
const teams = [
  {
    id: "team_platform_0123456789abcdef",
    name: "Platform engineering",
    source: "console",
    version: 2,
    policy: {
      source: "console",
      allowed_models: ["chat-default"],
      scopes: ["route:chat", "route:models"],
    },
  },
  {
    id: "team_research_0123456789abcdef",
    name: "Research & experimentation",
    source: "yaml",
    version: 1,
    policy: {
      source: "yaml",
      allowed_models: ["chat-default"],
      scopes: ["route:chat"],
    },
  },
];
const keys = [
  {
    id: "key_production_0123456789abcdef",
    alias: "Production assistant",
    principal: "checkout-service",
    kind: "service_account",
    team: teams[0].id,
    scopes: ["route:models", "route:chat"],
    allowed_models: ["chat-default"],
    source: "console",
    created_at: now,
  },
  {
    id: "key_expired_0123456789abcdef",
    alias: "Expired research credential",
    principal: "research-bot",
    kind: "virtual",
    team: teams[1].id,
    scopes: ["route:chat"],
    allowed_models: ["chat-default"],
    source: "console",
    created_at: now,
    expires_at: "2020-01-01T00:00:00Z",
  },
  {
    id: "key_revoked_0123456789abcdef",
    alias: "Revoked credential",
    principal: "legacy-import",
    kind: "virtual",
    team: teams[0].id,
    scopes: ["route:chat"],
    allowed_models: ["chat-default"],
    source: "console",
    created_at: now,
    revoked_at: now,
  },
];
const config = {
  inference_capability_flags: {
    passthrough: "provider_passthrough",
    chat: "chat_completions",
    embeddings: "embeddings",
    images: "image_generation",
    image_edits: "image_generation",
    audio_speech: "audio_speech",
    audio_transcriptions: "audio_transcriptions",
    video: "video_generation",
    rerank: "rerank",
    decisions: "openai_decisions",
    moderations: "moderations",
    messages: "anthropic_messages",
    responses: "openai_responses",
    generate_content: "gemini_generate_content",
    systemone: "systemone_decisions",
    gemini_decisions: "gemini_decisions",
    interactions: "gemini_interactions",
    realtime: "realtime",
    ocr: "ocr",
    fine_tuning: "fine_tuning",
    code_assist: "google_code_assist",
  },
  version: 4,
  admin_role: "admin",
  admin_user_id: "user_synthetic_admin",
  viewer_team_ids: [],
  permissions:
    `infrastructure:manage workloads:read ownership:manage skills:read skills:manage prices:read prices:manage jwt:manage resilience:read resilience:manage playground:use session:read config:read users:manage features:read features:manage rates:read rates:manage catalog:read analytics:read logs:read audit:read models:read models:manage providers:read providers:manage mcp:read mcp:manage teams:read teams:manage keys:read keys:manage endpoints:read`.split(
      " ",
    ),
  can_manage: true,
  can_manage_keys: true,
  features: Object.fromEntries(
    flags.map((id) => [id, !["otlp_logs", "otlp_traces"].includes(id)]),
  ),
  feature_catalog: flags.map((id, i) => ({
    id,
    group: i % 2 ? "Governance" : "Observability",
    description:
      "Operational capability with an explicit authorization boundary and a versioned configuration source.",
    enabled: !["otlp_logs", "otlp_traces"].includes(id),
    base_enabled: true,
    source: i % 4 === 0 ? "console" : "yaml",
    runtime_mutable: i % 5 !== 0,
  })),
  keys,
  models: [
    {
      id: "chat-default",
      capabilities: ["chat", "responses"],
      source: "console",
      declared: true,
      targets: [
        {
          provider: "openai",
          model:
            "gpt-model-with-a-very-long-versioned-upstream-identifier-0123456789",
        },
      ],
    },
    {
      id: "research-embedding",
      capabilities: ["embeddings"],
      source: "yaml",
      targets: [{ provider: "deepinfra", model: "BAAI/bge-large-en-v1.5" }],
    },
    {
      id: "disabled-chat",
      capabilities: ["chat"],
      disabled: true,
      source: "yaml",
      targets: [{ provider: "openai", model: "archived-model" }],
    },
  ],
  providers: [
    {
      id: "openai",
      protocol: "openai",
      base_url: "https://api.openai.com/v1",
      source: "yaml",
      declared: true,
      credential_configured: true,
    },
    {
      id: "deepinfra",
      protocol: "openai",
      base_url: "https://api.deepinfra.com/v1/openai",
      source: "console",
      declared: false,
      credential_configured: false,
    },
  ],
  mcp_servers: [
    {
      id: "knowledge",
      name: "Knowledge base",
      transport: "streamable_http",
      url: "https://mcp.example.test/long/knowledge-base/endpoint",
      scopes: [`team:${teams[0].id}`],
      disabled: false,
      source: "yaml",
      declared: true,
    },
    {
      id: "archive",
      name: "Archived documents",
      transport: "streamable_http",
      url: "https://mcp.example.test/archive",
      scopes: [],
      disabled: true,
      source: "console",
      declared: false,
    },
  ],
  rate_policies: [
    {
      id: "platform-rpm",
      subject: "team",
      subject_id: teams[0].id,
      rpm: 120,
      disabled: false,
      source: "yaml",
      declared: true,
    },
    {
      id: "research-rpm",
      subject: "key",
      subject_id: keys[1].id,
      rpm: 20,
      disabled: true,
      source: "console",
      declared: false,
    },
  ],
  price_book: [
    {
      provider_id: "deepinfra",
      model_id: "BAAI/bge-large-en-v1.5",
      input_per_million: "0.01",
      output_per_million: "0",
      effective_from: "2026-10-01",
      source_url: "https://example.test/pricing",
    },
  ],
  configuration_sources: {
    base: "YAML",
    model_overrides: "PostgreSQL",
    provider_overrides: "PostgreSQL",
    mcp_overrides: "PostgreSQL",
    feature_overrides: "PostgreSQL",
    rate_policy_overrides: "PostgreSQL",
  },
};
const event = {
  at: now,
  request_id: "request_0123456789abcdef0123456789abcdef",
  trace_id: "0123456789abcdef0123456789abcdef",
  principal: keys[0].principal,
  key_id: keys[0].id,
  team: teams[0].id,
  operation: "chat",
  model: "chat-default",
  provider: "openai",
  status: 200,
  duration_ms: 185,
  input_tokens: 120,
  output_tokens: 40,
};
const summary = {
  requests: 40,
  success: 38,
  errors: 2,
  average_latency_ms: 185,
  p95_latency_ms: 320,
  input_tokens: 4800,
  output_tokens: 1600,
  token_reports: 40,
  calls: 40,
};
const breakdown = (name) => ({
  name,
  requests: 40,
  errors: 2,
  input_tokens: 4800,
  output_tokens: 1600,
});
const report = {
  from: "2026-10-22T15:00:00Z",
  to: now,
  summary,
  previous_summary: { ...summary, requests: 0, success: 0 },
  timeline: [{ time: now, requests: 40, errors: 2 }],
  by_model: [breakdown("chat-default")],
  by_provider: [breakdown("openai")],
  by_principal: [breakdown(keys[0].principal)],
  by_team: [breakdown(teams[0].id)],
  by_key: [breakdown(keys[0].id)],
  by_operation: [breakdown("chat")],
  by_status: [breakdown("200")],
  recent: [event],
};
const catalog = {
  source: "openrouter",
  source_url: "https://example.test/catalog",
  fetched_at: now,
  models: Array.from({ length: 31 }, (_, i) => ({
    id: `example/model-${i}`,
    name: i === 0 ? "Atlas large reasoning model" : `Published model ${i}`,
    source: "openrouter",
    provider: "example",
    mode: i % 2 ? "embeddings" : "chat",
    context_length: 131072,
    input_modalities: i % 2 ? ["text"] : ["text", "image"],
    output_modalities: ["text"],
    parameters: ["temperature", "max_tokens"],
    pricing: { prompt: "0.000001", completion: "0.000002" },
  })),
};
const users = [
  {
    id: "usr_admin_0123456789abcdef",
    name: "Platform administrator",
    role: "admin",
    team_ids: [],
    version: 2,
    created_at: now,
  },
  {
    id: "usr_reader_0123456789abcdef",
    name: "Research reader",
    role: "team_viewer",
    team_ids: [teams[1].id],
    version: 1,
    created_at: now,
  },
  {
    id: "usr_disabled_0123456789abcdef",
    name: "Disabled operator",
    role: "viewer",
    team_ids: [],
    version: 1,
    created_at: now,
    disabled_at: now,
  },
];
const audit = {
  items: [
    {
      at: now,
      source: "control",
      action: "model.update",
      target_id: "chat-default",
      actor: users[0].id,
      request_id: event.request_id,
      version: 4,
    },
  ],
  has_more: false,
  next_offset: 0,
};
const workloads = {
  items: [
    {
      id: "wl_0123456789abcdef01234567",
      team: teams[0].id,
      name: "Invoice agent",
      description: "Nightly reconciliation",
      responsible: users[0].id,
      responsible_state: "active",
      status: "active",
      disabled: false,
      source: "console",
      version: 3,
      active_keys: 1,
      created_at: now,
      updated_at: now,
    },
    {
      id: "billing-batch",
      team: teams[0].id,
      name: "Billing batch",
      description: "",
      status: "disabled",
      disabled: true,
      source: "yaml",
      version: 0,
      active_keys: 0,
      created_at: now,
      updated_at: now,
      disabled_at: now,
    },
  ],
  total: 2,
  limit: 50,
  offset: 0,
};
const cacheBackend = {
  version: 7,
  source: "console",
  effective: {
    backend: "redis",
    namespace: "gateway_production",
    timeout: "250ms",
    max_entries: 256,
    max_bytes: 33554432,
    max_response_bytes: 65536,
    max_concurrency: 16,
    allow_insecure: false,
    tls_enabled: true,
    tls_server_name: "cache.internal",
    tls_ca_configured: false,
    client_certificate_configured: false,
    endpoint: "rediss://cache.internal:6380",
    url_configured: true,
  },
  base: {
    backend: "memory",
    timeout: "250ms",
    max_entries: 256,
    max_bytes: 33554432,
    max_response_bytes: 65536,
    max_concurrency: 16,
    allow_insecure: false,
    tls_enabled: false,
    tls_ca_configured: false,
    client_certificate_configured: false,
    url_configured: false,
  },
  process: {
    state: "applied",
    backend: "redis",
    source: "console",
    fingerprint: "0123456789abcdef",
  },
  note: "Connection checks run on the replica that receives the change.",
};
const realtimePolicy = {
  version: config.version,
  override: null,
  effective: {
    max_session: "30m0s",
    max_sessions_per_key: 100,
    key_session_limits: {},
    default_max_output_tokens: 4096,
  },
  sources: {
    max_session: "yaml",
    max_sessions_per_key: "default",
    key_session_limits: "default",
    default_max_output_tokens: "default",
  },
  restart_required: false,
  applies_to: "new_sessions",
};
// The mcp_execution block of GET /config as the gateway serves it:
// effective defaults, no trust. A spec overrides the blocks it exercises.
const mcpExecution = {
  protocol_version: "2025-11-25",
  tool_search: {
    mode: "lexical",
    embedding_model: "",
    max_results: 10,
    max_query_chars: 512,
    max_embedding_inputs: 128,
    cache_entries: 4096,
  },
  openapi: {
    max_spec_bytes: 1048576,
    max_operations: 200,
    max_response_bytes: 262144,
    request_timeout_seconds: 15,
  },
  audit: { retention_days: 30, require_record: true },
  ingress: {
    session_ttl_seconds: 3600,
    max_sessions_per_key: 16,
    session_retention_days: 7,
    public_url: "",
    protocol_versions: ["2025-11-25", "2026-07-28"],
  },
  composition: { servers: [], discovery_timeout_seconds: 10, page_size: 100 },
  scheduled_health: {
    default_enabled: false,
    interval_seconds: 300,
    jitter_seconds: 30,
    timeout_seconds: 10,
    max_per_tick: 8,
  },
  servers: [],
  client_identity: {
    name: "m7gtw",
    name_source: "default",
    uri: "https://gateway.example.test",
    uri_source: "gateway_origin",
    logo_uri_source: "none",
    metadata_document: true,
    metadata_document_url:
      "https://gateway.example.test/mcp/oauth/client-metadata.json",
  },
};
export const fixtures = {
  mcpExecution,
  cacheBackend,
  realtimePolicy,
  workloads,
  config,
  keys,
  teams,
  users,
  report,
  catalog,
  event,
  audit,
};
