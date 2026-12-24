import { openManage } from "./row-menu.mjs";
import { formDialog, newKeyDialog, openKeyAccess } from "./form-dialog.mjs";
import { skillFixture } from "./skill-fixture.mjs";
import { test, expect } from "./audited.mjs";
import {
  fixtures,
  openSettingsGroup,
  openFold,
  openModelFold,
  revealHelp,
  editModel,
  modelRow,
  chooseRowAction,
} from "./fixtures.mjs";
import { quotaCatalog, quotaStatus, quotaLedger } from "./quota-fixture.mjs";
import { pageScrollTop, scrollPageEnd } from "./page-scroll.mjs";

const menus = [
  ["Home", "Home"],
  ["Usage", "Usage"],
  ["Playground", "Playground"],
  ["Logs", "Request logs"],
  ["Model catalog", "Model catalog"],
  ["Providers", "Providers"],
  ["API reference", "API reference"],
  ["Virtual keys", "Virtual keys"],
  ["Teams", "Teams"],
  ["Workloads", "Workloads"],
  ["Console users", "Console users"],
  ["Rate policies", "Rate policies"],
  ["Budget & TPM", "Budget & TPM"],
  ["MCP registry", "MCP registry"],
  ["Agents", "Agents"],
  ["Prompt registry", "Prompt registry"],
  ["Skill registry", "Skill registry"],
  ["Usage tags", "Usage tags"],
  ["Settings & sources", "Settings & sources"],
];

async function mockConsole(page, options = {}) {
  const requests = [];
  const config = { ...structuredClone(fixtures.config), ...options.config };
  config.features.boot_settings_management ??= true;
  config.permissions.push("boot_settings:read", "boot_settings:manage");
  config.features.log_destination_management ??= true;
  config.permissions.push("destinations:read", "destinations:manage");
  config.features.realtime_management ??= true;
  config.permissions.push("realtime:read", "realtime:manage");
  config.features.logging_management ??= true;
  if (["admin", "viewer"].includes(config.admin_role))
    config.permissions.push("logging:read");
  if (config.admin_role === "admin") config.permissions.push("logging:manage");
  config.features.budget_limits ??= true;
  config.features.tpm_limits ??= true;
  config.features.quota_management ??= true;
  if (["admin", "viewer", "operator"].includes(config.admin_role))
    config.permissions.push("quotas:read");
  if (config.admin_role === "admin") config.permissions.push("quotas:manage");
  config.features.usage_tags ??= true;
  config.features.usage_tag_management ??= true;
  if (config.admin_role === "admin")
    config.permissions.push("usage_tags:manage");
  config.features.prompt_registry ??= true;
  config.features.prompt_management ??= true;
  config.features.prompt_render ??= true;
  if (config.admin_role === "admin")
    config.permissions.push("prompts:read", "prompts:manage", "prompts:render");
  config.features.exact_cache ??= true;
  config.features.cache_backend_management ??= true;
  config.features.resilience_management ??= true;
  config.features.stream_timeouts ??= true;
  config.features.stream_timeout_management ??= true;
  config.features.jwt_inference ??= true;
  config.features.usage_valuation ??= true;
  config.features.mcp_execution ??= true;
  config.features.boot_settings_view ??= true;
  config.infrastructure ??= {
    source: "Startup YAML / Secret references; infrastructure rollout required",
    database_settings: {
      configured: [
        ["max_connection_lifetime", "30m"],
        ["max_connection_idle_time", "5m"],
        ["health_check_period", "1m"],
        ["connect_timeout", "5s"],
        ["acquire_timeout", "2s"],
        ["startup_timeout", "10s"],
        ["migration_timeout", "1m"],
        ["statement_timeout", "60s"],
        ["idle_in_transaction_timeout", "60s"],
        ["tls.mode", "dsn"],
        ["auto_migrate", "true"],
        ["admission_timeout", "2s"],
      ].map(([key, value]) => ({
        key: `storage.database.${key}`,
        group: "database",
        value,
        default: value,
        source: "default",
        restart_required: true,
      })),
      session_defaults: {
        statement_timeout: { value: "1m", source: "policy" },
        idle_in_transaction_timeout: { value: "1m", source: "policy" },
      },
      restart_required: true,
    },
    network_settings: [
      ["request_timeout", "2m", "45s", "yaml"],
      ["response_header_timeout", "30s", "30s", "default"],
      ["connect_timeout", "10s", "10s", "yaml"],
      ["tls_handshake_timeout", "10s", "20s", "yaml"],
      ["idle_connection_timeout", "1m30s", "90s", "default"],
      ["max_idle_connections", "1024", "1024", "yaml"],
      ["max_idle_connections_per_host", "256", "64", "yaml"],
      ["force_ipv4", "false", "false", "yaml"],
      ["inflight_wait", "2s", "0s", "yaml"],
    ].map(([key, fallback, value, source]) => ({
      key: `network.${key}`,
      group: "network",
      value,
      default: fallback,
      source,
      restart_required: true,
    })),
    pool_settings: [
      {
        key: "network.max_connections_per_host",
        group: "network",
        value: "0",
        default: "0",
        source: "default",
        restart_required: true,
      },
      {
        key: "storage.database.max_connections",
        group: "database",
        value: "10",
        default: "10",
        source: "yaml",
        restart_required: true,
      },
      {
        key: "storage.database.min_connections",
        group: "database",
        value: "0",
        default: "1",
        source: "yaml",
        restart_required: true,
      },
    ],
    runtime_settings: {
      configured: [
        {
          key: "runtime.gc_percent",
          group: "runtime",
          value: "0",
          default: "200",
          source: "yaml",
          restart_required: true,
        },
        {
          key: "runtime.memory_limit_share",
          group: "runtime",
          value: "0.9",
          default: "0.9",
          source: "default",
          restart_required: true,
        },
        {
          key: "runtime.memory_limit_mib",
          group: "runtime",
          value: "0",
          default: "0",
          source: "yaml",
          restart_required: true,
        },
      ],
      applied: {
        gc_percent: 0,
        gc_source: "yaml",
        memory_limit_bytes: "9223372036854775807",
        memory_source: "runtime",
      },
      restart_required: true,
    },
    lifecycle_settings: [
      {
        key: "lifecycle.drain_delay",
        group: "lifecycle",
        value: "2s",
        default: "2s",
        source: "yaml",
        restart_required: true,
      },
      {
        key: "lifecycle.shutdown_timeout",
        group: "lifecycle",
        value: "2m10s",
        default: "2m10s",
        source: "yaml",
        restart_required: true,
      },
    ],
    healthcheck_target: {
      selection: "derived",
      source: "derived",
      restart_required: true,
    },
    settings: [
      {
        key: "server.read_timeout",
        group: "server",
        value: "30s",
        default: "30s",
        source: "yaml",
        restart_required: true,
      },
      {
        key: "server.read_header_timeout",
        group: "server",
        value: "5s",
        default: "5s",
        source: "default",
        restart_required: true,
      },
      {
        key: "server.idle_timeout",
        group: "server",
        value: "1m",
        default: "1m",
        source: "default",
        restart_required: true,
      },
      {
        key: "server.listen_backlog",
        group: "server",
        value: "4096",
        default: "4096",
        source: "yaml",
        restart_required: true,
      },
    ],
    network: {
      request_timeout: "2m0s",
      response_header_timeout: "30s",
      connect_timeout: "10s",
      proxy_configured: false,
      custom_ca_configured: false,
      client_certificate_configured: false,
      force_ipv4: false,
      max_inflight_requests: 512,
      max_buffered_request_mib: 256,
      inflight_wait: "2s",
      stream_timeouts_enabled: true,
      stream_first_byte_timeout: "1m0s",
      stream_idle_timeout: "2m0s",
      stream_max_duration: "30m0s",
      client_write_stall_timeout: "1m0s",
      stream_timeout_sources: {
        stream_first_byte_timeout: "default",
        stream_idle_timeout: "default",
        stream_max_duration: "default",
        client_write_stall_timeout: "default",
      },
      stream_admission_enabled: false,
      max_relay_streams: null,
      max_relay_buffer_mib: null,
      admission_memory_percent: null,
      stream_reservation_kib: null,
      memory_limit_mib: 0,
      over_memory_share: null,
      admission_sources: { max_buffered_request_mib: "default" },
    },
    database: {
      engine: "postgres",
      engine_source: "default",
      configured: true,
      max_connections: 10,
      min_connections: 1,
      connect_timeout: "5s",
      acquire_timeout: "2s",
      admission_timeout: "2s",
      tls_mode: "dsn",
    },
    cache: { source: "yaml", backend: "memory", shared: false, enabled: true },
    logging_settings: [
      {
        key: "logging.level",
        group: "logging",
        value: "info",
        default: "info",
        source: "default",
        restart_required: true,
      },
    ],
    logging: { level: "info", format: "json" },
    telemetry: {
      logs: {
        enabled: false,
        configured: false,
        source: null,
        restart_required: true,
      },
      traces: {
        enabled: false,
        configured: false,
        source: null,
        restart_required: true,
      },
    },
  };
  if (config.admin_role === "viewer")
    config.permissions = config.permissions.filter(
      (x) => !x.endsWith(":manage"),
    );
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      query: Object.fromEntries(url.searchParams),
      method: req.method(),
    });
    if (req.method() !== "GET") {
      await route.fulfill({
        status: 405,
        json: { error: { message: "Browser fixtures are read-only" } },
      });
      return;
    }
    let data;
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics")
      data = options.noTraffic
        ? {
            ...fixtures.report,
            summary: Object.fromEntries(
              Object.keys(fixtures.report.summary).map((key) => [key, 0]),
            ),
            timeline: [],
          }
        : fixtures.report;
    else if (path === "/skills") data = skillFixture().page;
    else if (path === "/skills/review-request") data = skillFixture().detail;
    else if (path === "/skills/review-request/versions")
      data = skillFixture().history;
    else if (path === "/quota-policies") data = quotaCatalog();
    else if (path === "/quota-policies/status") data = quotaStatus();
    else if (path === "/quota-policies/ledger") data = quotaLedger();
    else if (path === "/usage-tags")
      data = {
        version: config.version,
        source: "yaml",
        base_fingerprint: "c".repeat(64),
        effective: {
          allowed_values: { environment: ["production", "staging"] },
        },
      };
    else if (path === "/prompts")
      data = {
        items: options.empty
          ? []
          : [
              {
                id: "synthetic-prompt",
                team: fixtures.teams[0].id,
                name: "Support template",
                description: "Synthetic configured text",
                version: 1,
                current_revision: 1,
                published_revision: null,
                revision_count: 1,
                source: "console",
                declared: false,
                base_changed: false,
                base_fingerprint: "",
                disabled: false,
                deleted: false,
                owner_active: true,
              },
            ],
        has_more: false,
        next_offset: 0,
      };
    else if (path === "/stream-timeouts")
      data = {
        version: config.version,
        override: null,
        ...(config.features.boot_settings_view
          ? {
              defaults: {
                first_byte: "1m",
                idle: "2m",
                max_duration: "30m",
                write_stall: "1m",
              },
            }
          : {}),
        effective: {
          first_byte: "1m0s",
          idle: "2m0s",
          max_duration: "30m0s",
          write_stall: "1m0s",
        },
        sources: {
          first_byte: "default",
          idle: "default",
          max_duration: "default",
          write_stall: "default",
        },
      };
    else if (path === "/resiliency")
      data = {
        version: config.version,
        source: "yaml",
        resiliency: { circuit_breaker: { open_duration: "" } },
        ...(config.features.boot_settings_view
          ? {
              settings: [
                {
                  key: "resiliency.circuit_breaker.failure_threshold",
                  group: "resilience",
                  value: "3",
                  default: "3",
                  source: "default",
                  restart_required: true,
                },
                {
                  key: "resiliency.circuit_breaker.open_duration",
                  group: "resilience",
                  value: "30s",
                  default: "30s",
                  source: "default",
                  restart_required: true,
                },
              ],
            }
          : {}),
        effective: { failure_threshold: 3, open_duration_ms: 30000 },
      };
    else if (path === "/jwt-bindings")
      data = {
        trust_fingerprint: "a".repeat(64),
        issuer: "https://issuer.example",
        audience: "gateway-inference",
        bindings: [],
      };
    else if (path === "/valuation")
      data = {
        currency: "USD",
        unit: "estimated_text_token_cost",
        coverage: {
          events: options.noTraffic ? 0 : 1,
          known: 0,
          partial: 0,
          unknown: options.noTraffic ? 0 : 1,
          unvalued: 0,
        },
        known_amount_usd: options.noTraffic ? "0" : null,
        items:
          options.empty || options.noTraffic
            ? []
            : [
                {
                  ...fixtures.event,
                  event_id: "synthetic_event",
                  state: "unknown",
                  reason: "stream_unvalued",
                  amount_usd: null,
                },
              ],
        has_more: false,
        next_offset: 0,
      };
    else if (path === "/price-book")
      data = {
        version: config.version,
        source: "yaml",
        prices: config.price_book,
      };
    else if (path === "/cache")
      data = {
        scope: "process",
        process_instance_id: "synthetic-cache",
        observed_at: fixtures.event.at,
        entries: 0,
        accounted_bytes: 0,
        max_bytes: 33554432,
        max_entries: 256,
        max_response_bytes: 65536,
        counters: {
          hits: 0,
          misses: 0,
          stores: 0,
          evictions: 0,
          expired: 0,
          purges: 0,
          resets: 0,
        },
        policies: [],
      };
    else if (path === "/routing-status")
      data = {
        scope: "process",
        process_instance_id: "synthetic",
        observed_at: fixtures.event.at,
        weighted_routing: true,
        destination_limits: true,
        aliases: [],
        destinations: [],
        totals: { in_flight: 0, queued: 0 },
      };
    else if (path === "/pricing") data = { items: [] };
    else if (path === "/resilience")
      data = {
        scope: "process",
        process_instance_id: "synthetic-process",
        observed_at: fixtures.event.at,
        failure_threshold: 3,
        open_duration_ms: 30000,
        items: [],
      };
    else if (path === "/keys") data = { data: fixtures.keys };
    else if (path === "/teams")
      data = { data: options.teams || fixtures.teams };
    else if (path === "/users") data = { data: fixtures.users };
    else if (path === "/workloads") data = fixtures.workloads;
    else if (path === "/cache-backend") data = fixtures.cacheBackend;
    else if (path === "/boot-settings")
      data = {
        version: config.version,
        process_instance_id: "a".repeat(32),
        override: null,
        desired: {
          read_timeout: "30s",
          read_header_timeout: "5s",
          idle_timeout: "1m",
          listen_backlog: 4096,
        },
        desired_sources: {
          read_timeout: "yaml",
          read_header_timeout: "yaml",
          idle_timeout: "yaml",
          listen_backlog: "yaml",
        },
        applied: {
          read_timeout: "30s",
          read_header_timeout: "5s",
          idle_timeout: "1m",
          listen_backlog: 4096,
        },
        applied_sources: {
          read_timeout: "yaml",
          read_header_timeout: "yaml",
          idle_timeout: "yaml",
          listen_backlog: "yaml",
        },
        pending_restart: false,
        restart_required: true,
      };
    else if (path === "/log-destination-policy")
      data = {
        version: config.version,
        override: null,
        effective: [],
        templates: [],
        source: "yaml",
        restart_required: false,
        applies_to: "new_completions",
        trust_requires_restart: true,
      };
    else if (path === "/realtime-policy")
      data = { ...fixtures.realtimePolicy, version: config.version };
    else if (path === "/logging")
      data = {
        version: config.version,
        override: "warn",
        effective: { level: "warn", source: "console" },
        applied: { level: "warn", source: "console" },
        restart_required: false,
      };
    else if (path === "/agents") data = { data: [] };
    else if (path === "/panic")
      data = {
        engaged: false,
        reason: "",
        actor: "",
        at: "2026-10-26T10:00:00Z",
      };
    else if (path.startsWith("/workloads/"))
      data = {
        workload: fixtures.workloads.items[0],
        managed_keys: [],
        declared_keys: [],
        keys_note: "Synthetic",
      };
    else if (path === "/logs")
      data = {
        items: options.empty ? [] : [fixtures.event],
        has_more: false,
        next_offset: 0,
      };
    else if (path === "/audit")
      data = options.empty ? { ...fixtures.audit, items: [] } : fixtures.audit;
    else if (path === "/rate-policies/status")
      data = {
        window_start: fixtures.event.at,
        resets_at: "2026-10-23T15:01:00Z",
        items: [{ id: "platform-rpm", rpm: 120, used: 30, remaining: 90 }],
      };
    else if (path === "/catalog/models") {
      if (url.searchParams.get("source") === "connection") {
        const id = url.searchParams.get("provider_id");
        data = {
          source: "connection",
          source_url: `https://${id}.example.test/v1/models`,
          fetched_at: "2026-10-26T10:00:00Z",
          models: [
            {
              id: `${id}-live-model`,
              name: `${id}-live-model`,
              source: "openai",
            },
          ],
        };
        await route.fulfill({ json: data });
        return;
      }
      if (url.searchParams.get("source") === "openai") {
        await route.fulfill({
          status: 503,
          json: { error: { message: "Provider catalog is unavailable" } },
        });
        return;
      }
      const source = url.searchParams.get("source");
      data = {
        ...fixtures.catalog,
        source,
        models: fixtures.catalog.models.map((model) => ({ ...model, source })),
      };
    } else {
      await route.fulfill({
        status: 404,
        json: { error: { message: `Unexpected fixture route: ${path}` } },
      });
      return;
    }
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toHaveAccessibleName(menus[0][1]);
  return requests;
}

async function navigate(page, label) {
  if (
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .isVisible()
  ) {
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  }
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: label, exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    menus.find(([name]) => name === label)[1],
  );
  if (
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .isVisible()
  ) {
    await expect(
      page.getByRole("button", { name: "Open navigation", exact: true }),
    ).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(
        async () =>
          await page
            .locator(".sidebar")
            .evaluate((element) => element.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
  await page.evaluate(
    () =>
      new Promise((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(resolve)),
      ),
  );
}

async function expectSoundLayout(page) {
  const layout = await page.evaluate(() => {
    const root = document.documentElement;
    const scroller = document.querySelector(".page-scroll");
    const cards = [
      ...document.querySelectorAll(
        ".content .panel,.content .metric-card,.content .log-filters",
      ),
    ].filter(
      (el) => el.checkVisibility() && el.getBoundingClientRect().width > 0,
    );
    const structural = [
      ...document.querySelectorAll(
        ".external-catalog,.model-card,.catalog-card,.endpoint-index,.endpoint-detail,.log-filters,.metric-card,.settings-panel,.rate-policy-card,.identity-form",
      ),
    ];
    const squeezed = structural
      .filter(
        (el) => el.checkVisibility() && getComputedStyle(el).display === "flex",
      )
      .map((el) => el.className);
    const overlap = [];
    for (let i = 0; i < cards.length; i++)
      for (let j = i + 1; j < cards.length; j++) {
        const a = cards[i],
          b = cards[j];
        if (a.contains(b) || b.contains(a)) continue;
        const x = a.getBoundingClientRect(),
          y = b.getBoundingClientRect();
        if (
          Math.min(x.right, y.right) - Math.max(x.left, y.left) > 2 &&
          Math.min(x.bottom, y.bottom) - Math.max(x.top, y.top) > 2
        )
          overlap.push([a.className, b.className]);
      }
    const clipped = cards
      .filter(
        (el) =>
          el.scrollWidth > el.clientWidth + 2 &&
          !el.matches(".identity-list,.recent-panel,.endpoint-index"),
      )
      .map((el) => ({
        class: el.className,
        width: el.clientWidth,
        content: el.scrollWidth,
      }));
    return {
      overflow: Math.max(
        root.scrollWidth - root.clientWidth,
        scroller.scrollWidth - scroller.clientWidth,
      ),
      squeezed,
      overlap,
      clipped,
      nativeButtons: [...document.querySelectorAll(".content button")]
        .filter(
          (el) =>
            el.getBoundingClientRect().width > 0 &&
            getComputedStyle(el).borderTopStyle === "outset",
        )
        .map((el) => el.textContent),
    };
  });
  expect(layout, JSON.stringify(layout)).toEqual({
    overflow: 0,
    squeezed: [],
    overlap: [],
    clipped: [],
    nativeButtons: [],
  });
}

for (const viewport of [
  { width: 1440, height: 1000 },
  { width: 1024, height: 768 },
  { width: 390, height: 844 },
]) {
  test(`all menus preserve readable layout at ${viewport.width}px`, async ({
    page,
  }, testInfo) => {
    // Every menu in one test: 20-23 s of the 30 s default on a 2-vCPU
    // runner. Slow triples the bound only.
    test.slow();
    await page.setViewportSize(viewport);
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    const requests = await mockConsole(page);
    for (const [name] of menus) {
      await test.step(name, async () => {
        await navigate(page, name);
        if (name === "API reference")
          await expect(
            page.getByRole("heading", { name: "Endpoint directory" }),
          ).toBeVisible();
        await expectSoundLayout(page);
        expect(await pageScrollTop(page)).toBe(0);
        if (name === "Settings & sources") {
          await openSettingsGroup(page, "Gateway");
          await openSettingsGroup(page, "Observability");
          await expect(
            page.getByRole("region", { name: "Runtime logging", exact: true }),
            page.getByRole("region", { name: "Realtime policy", exact: true }),
            page.getByRole("region", {
              name: "Destination configuration",
              exact: true,
            }),
            page.getByRole("region", {
              name: "Restart-required settings",
              exact: true,
            }),
          ).toContainText("warn · console");
          for (const label of [
            "Max entries (0 uses 256)",
            "Max bytes (0 uses 33554432)",
            "Max response bytes (0 uses 65536)",
          ]) {
            await expect(page.getByLabel(label, { exact: true })).toBeVisible();
          }
          const boot = page.getByRole("region", {
            name: "Boot settings",
            exact: true,
          });
          await expect(boot).toBeVisible();
          await expect(
            page.getByRole("button", {
              name: "Inspect startup settings",
              exact: true,
            }),
          ).toHaveCount(1);
          await expect(
            page.getByRole("dialog", {
              name: "Network startup settings",
              exact: true,
            }),
          ).toHaveCount(0);
          await expect(
            page.getByLabel("Applied logging level", { exact: true }),
          ).toHaveText("info");
          await expect(
            page.getByLabel("Logging level source", { exact: true }),
          ).toHaveText("Default");
          await expect(
            page.getByLabel("Logging level default", { exact: true }),
          ).toHaveText("Default info");
          await expect(
            page.getByRole("button", {
              name: "Inspect database startup settings",
              exact: true,
            }),
          ).toHaveCount(1);
          await expect(
            page.getByRole("dialog", {
              name: "Database startup settings",
              exact: true,
            }),
          ).toHaveCount(0);
          const infra = page.getByRole("region", {
            name: "Infrastructure configuration",
            exact: true,
          });
          await expect(
            infra.getByLabel("HTTP connection ceiling", { exact: true }),
          ).toContainText("No extra connection ceiling");
          await expect(
            infra.getByLabel("Database minimum source", { exact: true }),
          ).toHaveText("YAML");
          await expect(
            infra.getByLabel("Database maximum source", { exact: true }),
          ).toHaveText("YAML");
          await expect(boot.getByRole("rowheader")).toHaveCount(4);
          await expect(boot).toContainText("Changes require a rollout");
          await expect(
            boot.getByRole("region", {
              name: "Startup healthcheck selection",
              exact: true,
            }),
          ).toContainText("Derived from listen");
          const lifecycle = page.getByRole("region", {
            name: "Lifecycle settings",
            exact: true,
          });
          await expect(lifecycle.getByRole("rowheader")).toHaveCount(2);
          await expect(lifecycle).toContainText("Changes require a rollout");
          const runtime = page.getByRole("region", {
            name: "Go runtime settings",
            exact: true,
          });
          await expect(runtime.getByRole("rowheader")).toHaveCount(3);
          await expect(runtime).toContainText("Changes require a rollout");
          await expect(
            runtime.getByRole("region", {
              name: "Applied runtime values",
              exact: true,
            }),
          ).toContainText("9223372036854775807 bytes (no soft cap)");
        }
        if (name === "Providers") {
          await page
            .getByRole("tab", { name: "Resilience", exact: true })
            .click();
          await expect(
            page.getByRole("region", { name: "Stream timeouts", exact: true }),
          ).toContainText("configuration version");
          await expectSoundLayout(page);
        }
        if (
          viewport.width === 1440 &&
          ["Logs", "Model catalog", "Providers", "API reference"].includes(name)
        )
          await page.screenshot({
            path: testInfo.outputPath(`${name.replaceAll(" ", "-")}.png`),
            fullPage: true,
          });
      });
    }
    expect(errors).toEqual([]);
    expect(requests.every((req) => req.method === "GET")).toBe(true);
  });
}

test("catalog filters remain readable between mobile and tablet breakpoints", async ({
  page,
}) => {
  await page.setViewportSize({ width: 632, height: 844 });
  await mockConsole(page);
  await navigate(page, "Model catalog");
  await openFold(page, "Discover available models");
  const filterWidths = () =>
    page
      .locator(".external-catalog .filter-bar select")
      .evaluateAll((items) =>
        items.map((item) => item.getBoundingClientRect().width),
      );
  expect((await filterWidths()).every((width) => width >= 150)).toBe(true);
  await expectSoundLayout(page);
  // Inverse control reproduces the observed compression without changing the bundle.
  await page.evaluate(() => {
    const sheet = document.styleSheets[0];
    sheet.insertRule(
      ".external-catalog .filter-bar{display:flex!important}",
      sheet.cssRules.length,
    );
    sheet.insertRule(
      ".external-catalog .filter-bar select{flex:1 1 0!important;min-width:0!important}",
      sheet.cssRules.length,
    );
  });
  expect((await filterWidths()).some((width) => width < 150)).toBe(true);
});

test("credential filters compose, reset, and identify expired keys", async ({
  page,
}) => {
  await mockConsole(page);
  await navigate(page, "Virtual keys");
  await expect(page.locator(".identity-row")).toHaveCount(3);
  // A row names its team as the team filter does, never by the raw ID.
  const production = page.locator(".identity-row", {
    hasText: "Production assistant",
  });
  await expect(production).toContainText("Platform engineering");
  await expect(production).not.toContainText("team_platform_0123456789abcdef");
  await page.getByLabel("Key status", { exact: true }).selectOption("Expired");
  await expect(page.locator(".identity-row")).toHaveCount(1);
  await expect(page.locator(".identity-row .status-off")).toHaveText("Expired");
  await page
    .getByLabel("Search Virtual keys", { exact: true })
    .fill("  RESEARCH   BOT  ");
  await expect(page.locator(".identity-row")).toHaveCount(1);
  await openFold(page.locator(".key-more-filters"), "Filters");
  await page
    .getByLabel("Key type", { exact: true })
    .selectOption("service_account");
  await expect(
    page.getByText("No virtual keys match these filters", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Clear filters", exact: true })
    .click();
  await expect(page.locator(".identity-row")).toHaveCount(3);
});

test("catalog filters, pagination and upstream failures retain a coherent page", async ({
  page,
}) => {
  await mockConsole(page);
  await navigate(page, "Model catalog");
  await openFold(page, "Discover available models");
  await expect(page.locator(".external-model-row")).toHaveCount(25);
  await page.getByRole("button", { name: "Next", exact: true }).click();
  await expect(page.locator(".external-model-row")).toHaveCount(6);
  await page
    .getByLabel("Search discovered models", { exact: true })
    .fill("no-such-model");
  await expect(
    page.getByText("No published models match these filters."),
  ).toBeVisible();
  await page
    .getByLabel("Catalog source", { exact: true })
    .selectOption("openai");
  await expect(page.getByRole("alert")).toContainText("Catalog unavailable");
  await expectSoundLayout(page);
  await page
    .getByLabel("Search Configured models", { exact: true })
    .fill("BAAI/bge");
  await expect(page.locator(".model-row:not(.model-row-head)")).toHaveCount(1);
  await page
    .getByLabel("Model status", { exact: true })
    .selectOption("disabled");
  await expect(
    page.getByText("No configured models match these filters"),
  ).toBeVisible();
});

test("all public sources merge into one catalog and name each source", async ({
  page,
}) => {
  const requests = await mockConsole(page);
  await navigate(page, "Model catalog");
  await openFold(page, "Discover available models");
  await page.getByLabel("Catalog source", { exact: true }).selectOption("all");
  const total = fixtures.catalog.models.length * 4;
  await expect(page.locator(".catalog-pagination")).toContainText(
    `${total} matches`,
  );
  for (const source of ["openrouter", "deepinfra", "cost_map", "modelsdev"])
    expect(
      requests.some(
        (r) => r.path === "/catalog/models" && r.query.source === source,
      ),
    ).toBe(true);
  await expect(page.locator(".external-catalog")).toContainText("models.dev");
  await expect(page.locator(".external-model-row").first()).toContainText(
    /OpenRouter · |DeepInfra · |Community cost map · /,
  );
});

test("configured connections list their live models and prepare aliases routed to them", async ({
  page,
}) => {
  const requests = await mockConsole(page);
  await navigate(page, "Model catalog");
  await openFold(page, "Discover available models");
  await page
    .getByLabel("Catalog source", { exact: true })
    .selectOption("connection");
  const connection = page.getByLabel("Provider connection", { exact: true });
  await expect(connection.locator("option")).toHaveText([
    "openai",
    "deepinfra",
  ]);
  await expect(page.locator(".external-model-row")).toHaveText(
    /openai-live-model/,
  );
  await connection.selectOption("deepinfra");
  await expect(page.locator(".external-model-row")).toHaveText(
    /deepinfra-live-model/,
  );
  expect(
    requests.some(
      (r) =>
        r.path === "/catalog/models" &&
        r.query.source === "connection" &&
        r.query.provider_id === "deepinfra",
    ),
  ).toBe(true);
  await expect(page.locator(".external-catalog")).toContainText("deepinfra/*");
  await page
    .getByRole("button", { name: "Prepare alias", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Create model" }),
  ).toBeVisible();
  await expect(page.locator("form, .modal, dialog").last()).toContainText(
    "deepinfra",
  );
  await expectSoundLayout(page);
});

test("auto-routed aliases show their routes, edit without targets and test a prompt", async ({
  page,
}) => {
  const auto = {
    id: "auto",
    capabilities: ["chat"],
    source: "console",
    declared: false,
    targets: [],
    auto_route: {
      embedding_model: "research-embedding",
      default: "chat-default",
      routes: [
        {
          name: "code",
          target: "chat-default",
          utterances: ["write a python function"],
        },
      ],
    },
  };
  await mockConsole(page, {
    config: { models: [...structuredClone(fixtures.config.models), auto] },
  });
  let saved = null;
  let tested = null;
  await page.route("**/api/v1/admin/models/auto", async (route) => {
    saved = route.request().postDataJSON();
    await route.fulfill({ json: { version: 2 } });
  });
  await page.route("**/api/v1/admin/auto-routes/test", async (route) => {
    tested = route.request().postDataJSON();
    await route.fulfill({
      json: {
        route: "code",
        target: "chat-default",
        score: 0.91,
        reason: "matched",
        scores: [
          {
            route: "code",
            target: "chat-default",
            score: 0.91,
            threshold: 0.5,
            permitted: true,
          },
        ],
      },
    });
  });
  await navigate(page, "Model catalog");
  const card = modelRow(page, "auto");
  await expect(card).toContainText("Auto routing · default chat-default");
  await chooseRowAction(page, card, "Edit routing");
  const fields = page.getByRole("group", { name: "Auto routing" });
  await expect(fields.getByLabel("Embedding alias")).toHaveValue(
    "research-embedding",
  );
  await expect(
    page.getByRole("button", { name: "+ Add fallback target" }),
  ).toHaveCount(0);
  await fields
    .getByLabel("Test a prompt against the saved routes")
    .fill("sort a list in python");
  await fields.getByRole("button", { name: "Test routing" }).click();
  await expect(fields.getByLabel("Routing decision")).toContainText(
    "code → chat-default",
  );
  expect(tested).toEqual({ model: "auto", text: "sort a list in python" });
  await fields.getByRole("button", { name: "+ Add route" }).click();
  await fields
    .getByLabel("Example prompts (one per line)")
    .last()
    .fill("summarize this\ntl;dr please");
  await expectSoundLayout(page);
  await page.getByRole("button", { name: /Save/ }).first().click();
  await expect.poll(() => saved?.model?.auto_route?.routes?.length).toBe(2);
  expect(saved.model.targets).toEqual([]);
  expect(saved.model.auto_route.routes[1].utterances).toEqual([
    "summarize this",
    "tl;dr please",
  ]);
});

test("complexity auto routing maps tiers without embeddings", async ({
  page,
}) => {
  await mockConsole(page);
  let saved = null;
  await page.route("**/api/v1/admin/models/smart", async (route) => {
    saved = route.request().postDataJSON();
    await route.fulfill({ json: { version: 2 } });
  });
  await navigate(page, "Model catalog");
  await page.getByRole("button", { name: "Add model", exact: true }).click();
  await page.getByPlaceholder("public-model-alias").fill("smart");
  await openModelFold(page, "Auto routing");
  const fields = page.getByRole("group", { name: "Auto routing" });
  await fields
    .getByLabel("Route by prompt meaning instead of fixed targets")
    .check();
  await fields.getByLabel("Strategy").selectOption("complexity");
  await expect(fields.getByLabel("Embedding alias")).toHaveCount(0);
  await fields.getByLabel("Reasoning tier alias").selectOption("chat-default");
  await expectSoundLayout(page);
  await page.getByRole("button", { name: /Save/ }).first().click();
  await expect
    .poll(() => saved?.model?.auto_route?.strategy)
    .toBe("complexity");
  expect(saved.model.auto_route.tiers.reasoning).toBe("chat-default");
  expect(saved.model.auto_route.routes).toBeUndefined();
});

for (const width of [390, 1280]) {
  test(`complexity routing edits the classifier and stall escalation at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const smart = {
      id: "smart",
      capabilities: ["chat"],
      source: "console",
      declared: false,
      targets: [],
      auto_route: {
        strategy: "complexity",
        default: "chat-default",
        tiers: { simple: "chat-default", reasoning: "chat-default" },
        classifier: { mode: "model", model: "chat-default" },
      },
    };
    await mockConsole(page, {
      config: { models: [...structuredClone(fixtures.config.models), smart] },
    });
    let saved = null;
    let tested = null;
    await page.route("**/api/v1/admin/models/smart", async (route) => {
      saved = route.request().postDataJSON();
      await route.fulfill({ json: { version: 2 } });
    });
    await page.route("**/api/v1/admin/auto-routes/test", async (route) => {
      tested = route.request().postDataJSON();
      await route.fulfill({
        json: {
          route: "reasoning",
          target: "chat-default",
          score: 0.3,
          reason: "classifier",
          tier: "reasoning",
          signals: ["code (function)"],
          classifier: { mode: "model", outcome: "decided", tier: "reasoning" },
          scores: [],
        },
      });
    });
    await navigate(page, "Model catalog");
    const card = modelRow(page, "smart");
    await chooseRowAction(page, card, "Edit routing");
    const fields = page.getByRole("group", { name: "Auto routing" });
    await expect(fields.getByLabel("Tier decision")).toHaveValue("model");
    await expect(fields.getByLabel("Classifier alias")).toHaveValue(
      "chat-default",
    );
    await fields
      .getByLabel("Test a prompt against the saved routes")
      .fill("write a function");
    await fields.getByRole("button", { name: "Test routing" }).click();
    await expect(fields.getByLabel("Routing decision")).toContainText(
      "Classifier chose reasoning",
    );
    expect(tested).toEqual({ model: "smart", text: "write a function" });
    // Only the knob of the chosen mode is offered.
    await expect(fields.getByLabel(/Boundary margin/)).toHaveCount(0);
    await fields.getByLabel("Tier decision").selectOption("local_first");
    await fields
      .getByLabel("Highest tier the local score decides")
      .selectOption("medium");
    await fields.getByLabel(/Classifier timeout/).fill("1500");
    await fields
      .getByLabel("When the classifier fails")
      .selectOption("default");
    await fields
      .getByLabel("Move one tier up when an agent repeats the same tool call")
      .check();
    await fields.getByLabel(/Repeats that count as stuck/).fill("4");
    await expectSoundLayout(page);
    await page.getByRole("button", { name: /Save/ }).first().click();
    await expect
      .poll(() => saved?.model?.auto_route?.classifier?.mode)
      .toBe("local_first");
    expect(saved.model.auto_route.classifier).toEqual({
      mode: "local_first",
      model: "chat-default",
      max_local_tier: "medium",
      timeout_ms: 1500,
      fallback: "default",
    });
    expect(saved.model.auto_route.stall_escalation).toEqual({
      repeat_threshold: 4,
    });
    // A successful save closes the editor; it was racing the next step.
    // Reopen it: back to local scoring drops the classifier entirely.
    await expect(fields).toHaveCount(0);
    await chooseRowAction(page, card, "Edit routing");
    await fields.getByLabel("Tier decision").selectOption("");
    await expect(fields.getByLabel("Classifier alias")).toHaveCount(0);
  });
}

for (const width of [390, 1280]) {
  test(`model editor explains translated chat on native providers at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await mockConsole(page, {
      config: {
        providers: [
          ...fixtures.config.providers,
          {
            id: "claude",
            protocol: "anthropic",
            base_url: "https://api.anthropic.com/v1",
            source: "yaml",
            declared: true,
            credential_configured: true,
          },
          {
            id: "vertex",
            protocol: "gemini",
            base_url:
              "https://aiplatform.googleapis.com/v1/projects/p/locations/global/publishers/google",
            auth: { type: "gcp_adc" },
            source: "yaml",
            declared: true,
            credential_configured: false,
          },
        ],
      },
    });
    await navigate(page, "Model catalog");
    await page.getByRole("button", { name: "Add model", exact: true }).click();
    const provider = page.locator(".model-essentials select").first();
    await provider.selectOption("claude");
    await expect(
      await revealHelp(page, "Anthropic serves the native"),
    ).toBeVisible();
    await provider.selectOption("vertex");
    await expect(
      await revealHelp(page, /A Vertex AI connection also\s+serves/),
    ).toBeVisible();
    await expect(
      page.getByText("Anthropic serves the native", { exact: false }),
    ).toHaveCount(0);
    await expectSoundLayout(page);
  });
}

for (const width of [390, 1280]) {
  test(`model editor picks the OpenAI API of a target at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await mockConsole(page, {
      config: {
        providers: [
          ...fixtures.config.providers,
          {
            id: "bedrock-vpce",
            protocol: "bedrock",
            base_url:
              "https://vpce-1.bedrock-runtime.us-east-1.vpce.amazonaws.com",
            source: "yaml",
            declared: true,
            credential_configured: true,
            custom_endpoint: true,
          },
        ],
      },
    });
    let saved = null;
    await page.route("**/api/v1/admin/models/deep", async (route) => {
      saved = route.request().postDataJSON();
      await route.fulfill({ json: { version: 2 } });
    });
    await navigate(page, "Model catalog");
    await page.getByRole("button", { name: "Add model", exact: true }).click();
    await page.getByPlaceholder("public-model-alias").fill("deep");
    const editor = page.locator(".model-essentials");
    // Only openai targets have two wire APIs.
    await editor.locator("select").first().selectOption("bedrock-vpce");
    await expect(editor.getByLabel("OpenAI API")).toHaveCount(0);
    await editor.locator("select").first().selectOption("openai");
    const api = editor.getByLabel("OpenAI API");
    await expect(api).toHaveValue("");
    await api.selectOption("responses");
    await editor.getByLabel("Upstream model").fill("o3-pro");
    await expect(editor.getByLabel("OpenAI API")).toHaveValue("responses");
    // auto picks the API per request and explains when; the hint
    // shows only for auto.
    await expect(
      page.getByText("Auto sends a request to Responses", { exact: false }),
    ).toHaveCount(0);
    await api.selectOption("auto");
    await expect(
      await revealHelp(editor, "Auto sends a request to Responses"),
    ).toBeVisible();
    await expectSoundLayout(page);
    await api.selectOption("responses");
    await expect(
      page.getByText("Auto sends a request to Responses", { exact: false }),
    ).toHaveCount(0);
    await expectSoundLayout(page);
    await page.getByRole("button", { name: /Save/ }).first().click();
    await expect.poll(() => saved?.model?.targets?.[0]?.api).toBe("responses");
    expect(saved.model.targets[0].model).toBe("o3-pro");
  });

  test(`model editor saves api auto at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await mockConsole(page);
    let saved = null;
    await page.route("**/api/v1/admin/models/luna", async (route) => {
      saved = route.request().postDataJSON();
      await route.fulfill({ json: { version: 2 } });
    });
    await navigate(page, "Model catalog");
    await page.getByRole("button", { name: "Add model", exact: true }).click();
    await page.getByPlaceholder("public-model-alias").fill("luna");
    const editor = page.locator(".model-essentials");
    await editor.locator("select").first().selectOption("openai");
    await editor.getByLabel("OpenAI API").selectOption("auto");
    await editor.getByLabel("Upstream model").fill("gpt-6-luna");
    await expect(
      await revealHelp(editor, "Auto sends a request to Responses"),
    ).toBeVisible();
    await expectSoundLayout(page);
    await page.getByRole("button", { name: /Save/ }).first().click();
    await expect.poll(() => saved?.model?.targets?.[0]?.api).toBe("auto");
    expect(saved.model.targets[0].model).toBe("gpt-6-luna");
  });
}

test("provider catalog shows where a custom Bedrock endpoint sends credentials", async ({
  page,
}) => {
  await mockConsole(page, {
    config: {
      providers: [
        ...fixtures.config.providers,
        {
          id: "bedrock-vpce",
          protocol: "bedrock",
          base_url:
            "https://vpce-1.bedrock-runtime.us-east-1.vpce.amazonaws.com",
          source: "yaml",
          declared: true,
          credential_configured: true,
          custom_endpoint: true,
        },
      ],
    },
  });
  await navigate(page, "Providers");
  const card = page
    .locator(".provider-item")
    .filter({ hasText: "bedrock-vpce" })
    .first();
  await expect(card).toContainText(
    "Custom endpoint from the YAML: AWS credentials go to this host",
  );
  await expect(
    page.locator(".provider-item").filter({ hasText: "openai" }).first(),
  ).not.toContainText("Custom endpoint");
});

test("agents page lists A2A agents and reads a card", async ({ page }) => {
  await mockConsole(page);
  await page.route("**/api/v1/admin/agents", (route) =>
    route.fulfill({
      json: {
        data: [
          {
            id: "echo",
            name: "Echo agent",
            description: "Echoes text",
            url: "https://agents.example.test/echo",
            card_url: "https://agents.example.test/.well-known/agent-card.json",
            teams: ["platform"],
            disabled: false,
            credential_configured: true,
          },
        ],
      },
    }),
  );
  let tested = false;
  await page.route("**/api/v1/admin/agents/echo/test", (route) => {
    tested = route.request().method() === "POST";
    return route.fulfill({
      json: {
        ok: true,
        name: "Echo agent",
        version: "1.0.0",
        protocol_version: "1.0",
        skills: [{ id: "echo", name: "Echo" }],
      },
    });
  });
  await navigate(page, "Agents");
  const echo = page.getByRole("group", { name: "Agent echo" });
  await echo.getByRole("button", { name: "Echo agent" }).click();
  await expect(echo).toContainText("Credential configured");
  await echo.getByRole("button", { name: "Manage echo" }).click();
  await page.getByRole("button", { name: "Read agent card" }).click();
  await expect(page.getByLabel("Card of echo")).toContainText("protocol 1.0");
  expect(tested).toBe(true);
  let put = null;
  let killed = null;
  await page.route("**/api/v1/admin/agents/helper", async (route) => {
    put = route.request().postDataJSON();
    await route.fulfill({ json: { version: 2 } });
  });
  await page.route("**/api/v1/admin/agents/echo/kill_switch", async (route) => {
    killed = route.request().postDataJSON();
    await route.fulfill({ json: { version: 3 } });
  });
  await page.getByRole("button", { name: "Manage echo", exact: true }).click();
  await page
    .getByRole("button", { name: "Disable (kill switch)", exact: true })
    .click();
  await expect.poll(() => killed?.disabled).toBe(true);
  await page.getByRole("button", { name: "Add agent" }).click();
  const form = formDialog(page, /^(New|Edit) agent$/);
  await form.getByLabel("ID").fill("helper");
  await form.getByLabel("Name").fill("Helper");
  await form.getByLabel("JSON-RPC URL").fill("https://agents.example.test/rpc");
  await openFold(form, "Card, credentials and team access");
  await form.getByLabel(/Credential environment variable/).fill("HELPER_TOKEN");
  await form.getByLabel(/Teams/).fill("platform, research");
  await form.getByRole("button", { name: "Save agent" }).click();
  await expect.poll(() => put?.agent?.teams).toEqual(["platform", "research"]);
  expect(put.agent.secret_env).toBe("HELPER_TOKEN");
  expect(put.agent.auth_header).toBe("Authorization");
  await expectSoundLayout(page);
});

const consoleAgents = [
  {
    id: "echo",
    name: "Echo agent",
    protocol: "a2a",
    protocol_enabled: true,
    url: "https://agents.example.test/echo",
    teams: ["platform"],
    disabled: false,
    source: "yaml",
    declared: true,
    credential_configured: true,
  },
  {
    id: "assistant",
    name: "Support assistant",
    description: "Streams its work to the support console",
    protocol: "ag_ui",
    protocol_enabled: true,
    url: "https://agents.example.test/agui",
    teams: ["platform"],
    disabled: false,
    source: "console",
    declared: false,
    credential_configured: true,
  },
];

async function mockAgents(page, { a2a = true, agui = true, agents } = {}) {
  await mockConsole(page, {
    config: {
      features: {
        ...fixtures.config.features,
        a2a_agents: a2a,
        ag_ui_agents: agui,
      },
    },
  });
  await page.route("**/api/v1/admin/agents", (route) =>
    route.fulfill({ json: { version: 4, data: agents ?? consoleAgents } }),
  );
}

test("agents page registers an AG-UI agent and tests its connection", async ({
  page,
}) => {
  await mockAgents(page);
  let probed = null;
  await page.route("**/api/v1/admin/agents/assistant/test", (route) => {
    probed = route.request().method();
    return route.fulfill({
      json: { ok: true, protocol: "ag_ui", status: 405 },
    });
  });
  let put = null;
  await page.route("**/api/v1/admin/agents/copilot", async (route) => {
    put = {
      method: route.request().method(),
      csrf: route.request().headers()["x-csrf-token"],
      body: route.request().postDataJSON(),
    };
    await route.fulfill({ json: { version: 5 } });
  });
  await navigate(page, "Agents");
  // One list for both protocols, each agent under its own gateway path.
  const a2aCard = page.getByRole("group", { name: "Agent echo" });
  const card = page.getByRole("group", { name: "Agent assistant" });
  await expect(a2aCard).toContainText("A2A · YAML");
  const echoMenu = await openManage(page, "echo");
  await expect(
    echoMenu.getByRole("button", { name: "Read agent card", exact: true }),
  ).toBeVisible();
  await expect(card).toContainText("AG-UI · Console");
  const origin = new URL(page.url()).origin;
  const assistantMenu = await openManage(page, "assistant");
  await assistantMenu
    .getByRole("button", { name: "Client setup", exact: true })
    .click();
  await expect(card).toContainText(`Clients call: ${origin}/ag-ui/assistant`);
  const setup = card.getByLabel("Client setup for assistant");
  await expect(setup).toContainText('from "@ag-ui/client"');
  await expect(setup).toContainText(`"${origin}/ag-ui/assistant"`);
  await expect(setup).not.toContainText("agents.example.test");
  // An AG-UI agent has no card: the action is a connection test.
  const connectionActions = await openManage(page, "assistant");
  await expect(
    connectionActions.getByRole("button", {
      name: "Read agent card",
      exact: true,
    }),
  ).toHaveCount(0);
  await connectionActions
    .getByRole("button", { name: "Test connection", exact: true })
    .click();
  await expect(page.getByLabel("Connection of assistant")).toHaveText(
    "Endpoint reachable (HTTP 405); no run was started",
  );
  expect(probed).toBe("POST");
  await page.getByRole("button", { name: "Add agent" }).click();
  const form = formDialog(page, /^(New|Edit) agent$/);
  await expect(form.getByLabel("JSON-RPC URL")).toBeVisible();
  // The card URL belongs to A2A; the credential header waits for a variable.
  await openFold(form, "Card, credentials and team access");
  await expect(form.getByLabel(/Agent card URL/)).toBeVisible();
  await form.getByLabel("Protocol").selectOption("ag_ui");
  await expect(form.getByLabel("JSON-RPC URL")).toHaveCount(0);
  await expect(form.getByLabel(/Agent card URL/)).toHaveCount(0);
  await expect(form.getByLabel(/Credential header/)).toBeDisabled();
  await expect(form.getByRole("button", { name: "Save agent" })).toBeDisabled();
  await form.getByLabel("ID", { exact: true }).fill("copilot");
  await form.getByLabel("Name", { exact: true }).fill("Copilot");
  await form
    .getByLabel("AG-UI endpoint URL")
    .fill("https://agents.example.test/copilot");
  await form
    .getByLabel(/Credential environment variable/)
    .fill("AGENT_CREDENTIAL_COPILOT");
  await form.getByLabel(/Credential header/).fill("X-Api-Key");
  await form.getByLabel(/Teams/).fill("platform");
  await form.getByRole("button", { name: "Save agent" }).click();
  await expect.poll(() => put).not.toBeNull();
  expect(put).toEqual({
    method: "PUT",
    csrf: put.csrf,
    body: {
      version: 4,
      agent: {
        id: "copilot",
        name: "Copilot",
        description: "",
        protocol: "ag_ui",
        url: "https://agents.example.test/copilot",
        card_url: "",
        auth_header: "X-Api-Key",
        secret_env: "AGENT_CREDENTIAL_COPILOT",
        teams: ["platform"],
        disabled: false,
      },
    },
  });
  expect(put.csrf).toBeTruthy();
  // Saving an agent drops the test result shown for it: it described the
  // agent as it was. Another agent's result stays, asserted once the save
  // has taken effect (the form closes with it): checked as soon as the
  // request left, it passed before the console had applied the answer.
  await expect(form).toHaveCount(0);
  await expect(page.getByLabel("Connection of assistant")).toHaveText(
    "Endpoint reachable (HTTP 405); no run was started",
  );
  let saved = null;
  await page.route("**/api/v1/admin/agents/assistant", async (route) => {
    saved = route.request().postDataJSON();
    await route.fulfill({ json: { version: 6 } });
  });
  await openManage(page, "assistant");
  await assistantMenu
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  await form.getByRole("button", { name: "Save agent" }).click();
  await expect.poll(() => saved?.agent?.protocol).toBe("ag_ui");
  await expect(page.getByLabel("Connection of assistant")).toHaveCount(0);
  await expectSoundLayout(page);
});

test("a connection test still running keeps its result through another agent's save, not its own", async ({
  page,
}) => {
  await mockAgents(page);
  // Each test of the assistant waits until the spec answers it.
  const tests = [];
  await page.route("**/api/v1/admin/agents/assistant/test", (route) => {
    tests.push(route);
  });
  const answer = (route, status) =>
    route.fulfill({ json: { ok: true, protocol: "ag_ui", status } });
  const saves = [];
  await page.route(/\/api\/v1\/admin\/agents\/(echo|assistant)$/, (route) => {
    saves.push(new URL(route.request().url()).pathname.split("/").pop());
    return route.fulfill({ json: { version: 5 } });
  });
  await navigate(page, "Agents");
  const card = page.getByRole("group", { name: "Agent assistant" });
  const form = formDialog(page, /^(New|Edit) agent$/);
  const result = page.getByLabel("Connection of assistant");
  // The echo agent is saved while the assistant's test runs: the result
  // still describes the assistant as it is, and shows.
  await card
    .getByRole("button", { name: "Manage assistant", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Test connection", exact: true })
    .click();
  await expect.poll(() => tests.length).toBe(1);
  await page.getByRole("button", { name: "Manage echo" }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await form.getByRole("button", { name: "Save agent" }).click();
  // The form closes once the save has taken effect.
  await expect(form).toHaveCount(0);
  expect(saves).toEqual(["echo"]);
  await answer(tests[0], 405);
  await expect(result).toHaveText(
    "Endpoint reachable (HTTP 405); no run was started",
  );
  // The assistant itself is saved while its next test runs: that answer
  // describes the agent as it was and is dropped, though it arrives after.
  // A stale answer shown and replaced at once would leave no trace in the
  // final page, so every text the result takes is recorded.
  await page.evaluate(() => {
    window.agentResults = [];
    new MutationObserver(() => {
      const shown = document.querySelector(
        '[aria-label="Connection of assistant"]',
      );
      if (shown) window.agentResults.push(shown.textContent);
    }).observe(document.body, {
      subtree: true,
      childList: true,
      characterData: true,
    });
  });
  await card
    .getByRole("button", { name: "Manage assistant", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Test connection", exact: true })
    .click();
  await expect.poll(() => tests.length).toBe(2);
  await card
    .getByRole("button", { name: "Manage assistant", exact: true })
    .click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await form.getByRole("button", { name: "Save agent" }).click();
  await expect(form).toHaveCount(0);
  expect(saves).toEqual(["echo", "assistant"]);
  await expect(result).toHaveCount(0);
  const delivered = page.waitForEvent("requestfinished", (r) =>
    r.url().endsWith("/agents/assistant/test"),
  );
  await answer(tests[1], 418);
  await delivered;
  // A fresh test, sent after the stale answer arrived, shows: by then the
  // stale one has been handled.
  await card
    .getByRole("button", { name: "Manage assistant", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Test connection", exact: true })
    .click();
  await expect.poll(() => tests.length).toBe(3);
  await answer(tests[2], 405);
  await expect(result).toHaveText(
    "Endpoint reachable (HTTP 405); no run was started",
  );
  expect(
    await page.evaluate(() =>
      window.agentResults.filter((t) => t.includes("HTTP 418")),
    ),
  ).toEqual([]);
});

test("agents menu is served by AG-UI alone and says what is off", async ({
  page,
}) => {
  await mockAgents(page, {
    a2a: false,
    agents: [
      { ...consoleAgents[0], protocol_enabled: false },
      { ...consoleAgents[1], teams: [] },
    ],
  });
  await page.route("**/api/v1/admin/agents/assistant/test", (route) =>
    route.fulfill({
      json: {
        ok: false,
        protocol: "ag_ui",
        status: 401,
        error: "agent refused the credential",
      },
    }),
  );
  await navigate(page, "Agents");
  await expect(page.locator(".agents-off")).toContainText(
    "A2A agents are off. Turn on a2a_agents in Settings & sources",
  );
  // Each agent that cannot answer says why, with the next step.
  await expect(
    page.getByRole("group", { name: "Agent echo" }).getByText("Unavailable"),
  ).toHaveAttribute(
    "title",
    "A2A is off: turn on a2a_agents in Settings & sources to serve this agent.",
  );
  const card = page.getByRole("group", { name: "Agent assistant" });
  await expect(card.getByText("Unavailable")).toHaveAttribute(
    "title",
    /No team may call this agent yet/,
  );
  await card
    .getByRole("button", { name: "Manage assistant", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Test connection", exact: true })
    .click();
  await expect(
    card.getByRole("alert", { name: "Connection of assistant" }),
  ).toHaveText("agent refused the credential (HTTP 401)");
  // A new agent starts on the protocol that is on.
  await page.getByRole("button", { name: "Add agent" }).click();
  const form = formDialog(page, /^(New|Edit) agent$/);
  await expect(form.getByLabel("Protocol")).toHaveValue("ag_ui");
  await form.getByLabel("Protocol").selectOption("a2a");
  await expect(form).toContainText(
    "A2A is off: the agent will be saved and will not answer until a2a_agents is on.",
  );
  await expectSoundLayout(page);
});

test("editing an agent keeps the hidden part of its URL unless asked", async ({
  page,
}) => {
  await mockAgents(page, {
    agents: [{ ...consoleAgents[0], source: "console", url_redacted: true }],
  });
  const saves = [];
  await page.route("**/api/v1/admin/agents/echo", async (route) => {
    saves.push(route.request().postDataJSON());
    await route.fulfill({ json: { version: 5 } });
  });
  await navigate(page, "Agents");
  const card = page.getByRole("group", { name: "Agent echo" });
  await card.getByRole("button", { name: "Manage echo", exact: true }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const form = formDialog(page, /^(New|Edit) agent$/);
  await expect(form.getByLabel(/Remove hidden URL parameters/)).toBeVisible();
  // Editing another field saves the URL as shown and no replace request.
  await form.getByLabel("Name").fill("Echo agent, renamed");
  await form.getByRole("button", { name: "Save agent" }).click();
  await expect.poll(() => saves.length).toBe(1);
  expect(saves[0].agent.url).toBe("https://agents.example.test/echo");
  expect(saves[0].agent.name).toBe("Echo agent, renamed");
  expect("replace_hidden_url" in saves[0]).toBe(false);
  // Removing the hidden part is a choice the administrator makes.
  await card.getByRole("button", { name: "Manage echo", exact: true }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await form.getByLabel(/Remove hidden URL parameters/).check();
  await form.getByRole("button", { name: "Save agent" }).click();
  await expect.poll(() => saves.length).toBe(2);
  expect(saves[1].replace_hidden_url).toBe(true);
  // The choice does not carry over to the next edit.
  await card.getByRole("button", { name: "Manage echo", exact: true }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await expect(
    form.getByLabel(/Remove hidden URL parameters/),
  ).not.toBeChecked();
  await expectSoundLayout(page);
});

test("agents menu is hidden when no agent protocol is on", async ({ page }) => {
  await mockAgents(page, { a2a: false, agui: false });
  await expect(page.locator(".sidebar nav")).toBeVisible();
  await expect(
    page.locator(".sidebar nav").getByRole("button", { name: "Agents" }),
  ).toHaveCount(0);
});

test("agents page fits at mobile width with the client setup open", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await mockAgents(page);
  await navigate(page, "Agents");
  const card = page.getByRole("group", { name: "Agent assistant" });
  await card.getByRole("button", { name: "Manage assistant" }).click();
  await page.getByRole("button", { name: "Client setup", exact: true }).click();
  await expect(card.getByLabel("Client setup for assistant")).toBeVisible();
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - window.innerWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
});

test("a target can be reserved for usage tags", async ({ page }) => {
  await mockConsole(page);
  let saved = null;
  await page.route("**/api/v1/admin/models/chat-default", async (route) => {
    saved = route.request().postDataJSON();
    await route.fulfill({ json: { version: 2 } });
  });
  await navigate(page, "Model catalog");
  await editModel(page, "chat-default");
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Routing and health",
  );
  const tags = page.getByLabel(/Reserved for tags/).first();
  await tags.fill("tier=enterprise, region = eu");
  await tags.blur();
  await page.getByRole("button", { name: /Save/ }).first().click();
  await expect
    .poll(() => saved?.model?.targets?.[0]?.tags)
    .toEqual({ tier: "enterprise", region: "eu" });
});

test("semantic fallbacks save with the model", async ({ page }) => {
  await mockConsole(page);
  let saved = null;
  await page.route("**/api/v1/admin/models/chat-default", async (route) => {
    saved = route.request().postDataJSON();
    await route.fulfill({ json: { version: 2 } });
  });
  await navigate(page, "Model catalog");
  await editModel(page, "chat-default");
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Routing and health",
  );
  const fallbacks = page.getByRole("group", { name: "Semantic fallbacks" });
  await fallbacks
    .getByLabel("Context window exceeded")
    .selectOption("disabled-chat");
  await page.getByRole("button", { name: /Save/ }).first().click();
  await expect
    .poll(() => saved?.model?.context_window_fallback)
    .toBe("disabled-chat");
});

test("emergency stop engages with a reason and shows a release banner", async ({
  page,
}) => {
  await mockConsole(page);
  let state = {
    engaged: false,
    reason: "",
    actor: "",
    at: "2026-10-26T10:00:00Z",
  };
  const calls = [];
  await page.route("**/api/v1/admin/panic", async (route) => {
    const method = route.request().method();
    calls.push({ method, body: route.request().postDataJSON() });
    if (method === "POST")
      state = {
        engaged: true,
        reason: route.request().postDataJSON().reason,
        actor: "admin",
        at: state.at,
      };
    if (method === "DELETE") state = { ...state, engaged: false };
    await route.fulfill({ json: state });
  });
  await page.reload();
  page.once("dialog", (d) => d.accept("provider leaking data"));
  await page.getByRole("button", { name: "!panic" }).click();
  const banner = page.getByRole("alert").filter({ hasText: "!panic engaged" });
  await expect(banner).toContainText("provider leaking data");
  expect(calls.find((c) => c.method === "POST").body).toEqual({
    reason: "provider leaking data",
  });
  await expectSoundLayout(page);
  page.once("dialog", (d) => d.accept());
  await banner.getByRole("button", { name: "Release" }).click();
  await expect(page.getByRole("button", { name: "!panic" })).toBeVisible();
});

test("routing strategy appears with two targets and saves with the model", async ({
  page,
}) => {
  await mockConsole(page);
  let saved = null;
  await page.route("**/api/v1/admin/models/chat-default", async (route) => {
    saved = route.request().postDataJSON();
    await route.fulfill({ json: { version: 2 } });
  });
  await navigate(page, "Model catalog");
  await editModel(page, "chat-default");
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Routing and health",
  );
  const strategy = page.getByRole("group", { name: "Routing strategy" });
  await expect(strategy).toHaveCount(0);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Fallback targets",
  );
  await page.getByRole("button", { name: "+ Add fallback target" }).click();
  await page.getByLabel("Upstream model").last().fill("cheaper-model");
  await strategy.getByLabel("Strategy").selectOption("cost");
  await expectSoundLayout(page);
  await page.getByRole("button", { name: /Save/ }).first().click();
  await expect.poll(() => saved?.model?.routing_strategy).toBe("cost");
  expect(saved.model.targets).toHaveLength(2);
});

test("conversation endpoints are listed with their flag and example IDs", async ({
  page,
}) => {
  const assetPath = "/ui/endpoint-catalog.json";
  const catalogRequests = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === assetPath)
      catalogRequests.push(request);
  });
  let firstRequest;
  await page.route(
    `**${assetPath}`,
    (route) => {
      firstRequest = route;
    },
    { times: 1 },
  );
  await mockConsole(page);
  expect(catalogRequests).toHaveLength(0);
  await navigate(page, "API reference");
  await expect(page.getByText("Loading endpoints…")).toBeVisible();
  await expect.poll(() => Boolean(firstRequest)).toBe(true);
  await firstRequest.fulfill({ status: 503 });
  await expect(page.getByRole("alert")).toContainText(
    "Could not load the endpoint catalog.",
  );
  const retry = page.waitForResponse(
    (response) => new URL(response.url()).pathname === assetPath,
  );
  await page.getByRole("button", { name: "Retry", exact: true }).click();
  const response = await retry;
  expect(response.ok()).toBe(true);
  expect(response.headers()["content-type"]).toContain("application/json");
  await page
    .getByLabel("Search Endpoints", { exact: true })
    .fill("/v1/conversations");
  await expect(page.locator(".endpoint-index button")).toHaveCount(8);
  await page
    .locator(".endpoint-index button", {
      hasText: "Delete a conversation item",
    })
    .click();
  const detail = page.locator(".endpoint-detail");
  await expect(detail).toContainText("Feature flag: conversations");
  await detail
    .getByRole("button", { name: "Endpoint access requirements" })
    .click();
  await expect(
    detail
      .getByRole("tooltip")
      .filter({ hasText: "Required key scope: route:responses" }),
  ).toBeVisible();
  await expect(detail.locator("pre")).toContainText(
    "/v1/conversations/$CONVERSATION_ID/items/$ITEM_ID",
  );
  await page
    .locator(".endpoint-index button", { hasText: "Create a conversation" })
    .click();
  await expect(detail.locator("pre")).toContainText('"items":[');
});

test("endpoint filters handle an empty selection without crashing the examples", async ({
  page,
}) => {
  await mockConsole(page);
  await navigate(page, "API reference");
  // A search with a single POST-only endpoint; GET then empties the list.
  await page
    .getByLabel("Search Endpoints", { exact: true })
    .fill("Anthropic Messages (native)");
  await expect(page.locator(".endpoint-index button")).toHaveCount(1);
  await expect(page.locator(".endpoint-detail pre")).toContainText(
    "/v1/messages",
  );
  await page.getByLabel("HTTP method", { exact: true }).selectOption("GET");
  await expect(
    page.getByText("No endpoints match these filters."),
  ).toBeVisible();
  await expect(page.locator(".endpoint-detail")).toHaveCount(0);
  await page
    .getByRole("button", { name: "Clear filters", exact: true })
    .click();
  await expect(page.locator(".endpoint-detail")).toBeVisible();
});

test("administrative inventories filter only authorized loaded data", async ({
  page,
}) => {
  await mockConsole(page);
  for (const [menu, label, query, selector] of [
    ["Providers", "Providers", "DEEPINFRA", ".provider-list .provider-item"],
    ["Teams", "Teams", "research", '[aria-label="Team results"] .identity-row'],
    [
      "Console users",
      "Console users",
      "reader",
      '[aria-label="Console user results"] .identity-row',
    ],
    ["MCP registry", "MCP servers", "knowledge", ".mcp-server-row"],
    ["Rate policies", "Rate policies", "platform", ".rate-policy-card"],
  ]) {
    await navigate(page, menu);
    await page.getByLabel(`Search ${label}`, { exact: true }).fill(query);
    if (menu === "Providers")
      await expect(
        page.locator(selector).filter({
          has: page.getByText("deepinfra", { exact: true }),
        }),
      ).toHaveCount(1);
    else await expect(page.locator(selector)).toHaveCount(1);
    await page
      .getByLabel(`Search ${label}`, { exact: true })
      .fill("zzzz-no-match");
    await expect(page.locator(selector)).toHaveCount(0);
    await expectSoundLayout(page);
  }
  await navigate(page, "Settings & sources");
  await page.getByLabel("Search Feature flags", { exact: true }).fill("otlp");
  const featurePanel = page.locator(".settings-panel").filter({
    has: page.getByRole("heading", { name: "Feature flags", exact: true }),
  });
  await expect(
    featurePanel.locator(".setting-row").filter({ hasText: "OTLP" }),
  ).toHaveCount(2);
  await page
    .getByLabel("Feature status", { exact: true })
    .selectOption("false");
  await expect(
    featurePanel.locator(".setting-row .feature-status.enabled"),
  ).toHaveCount(0);
});

test("Home shows zero spend and an undefined unit cost for an empty period", async ({
  page,
}) => {
  await mockConsole(page, { noTraffic: true });
  const spend = page.locator(".home-tile").filter({ hasText: "Spend" });
  await expect(spend.getByText("US$0.00", { exact: true })).toBeVisible();
  await expect(
    spend.getByText("No requests yet", { exact: true }),
  ).toBeVisible();
  const unitCost = page.locator(".home-tile").filter({ hasText: "Unit cost" });
  await expect(unitCost.getByText("—", { exact: true })).toBeVisible();
  await expect(
    unitCost.getByText("No requests yet", { exact: true }),
  ).toBeVisible();
});

test("request and audit filters send exact parameters and empty states stay usable", async ({
  page,
}) => {
  const requests = await mockConsole(page, { empty: true });
  await navigate(page, "Logs");
  await page.getByLabel("HTTP status code", { exact: true }).fill("429");
  await page.getByLabel("Request ID", { exact: true }).fill("request-exact");
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await expect
    .poll(
      () =>
        requests.filter((r) => r.path === "/logs").at(-1)?.query.status_code,
    )
    .toBe("429");
  expect(
    requests.filter((r) => r.path === "/logs").at(-1).query.request_id,
  ).toBe("request-exact");
  await expectSoundLayout(page);
  await scrollPageEnd(page);
  // Audit is a tab of Logs, with its own link.
  await page.getByRole("tab", { name: "Admin audit", exact: true }).click();
  await expect(page).toHaveURL(/#\/audit$/);
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Administrative audit",
  );
  await page.getByLabel("Actor", { exact: true }).fill("operator-exact");
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await expect
    .poll(() => requests.filter((r) => r.path === "/audit").at(-1)?.query.actor)
    .toBe("operator-exact");
  await expectSoundLayout(page);
});

test("viewer filters do not expose management actions", async ({ page }) => {
  const requests = await mockConsole(page, {
    config: { admin_role: "viewer", can_manage: false, can_manage_keys: false },
  });
  await navigate(page, "Providers");
  await expect(
    page.getByRole("button", { name: "Add provider", exact: true }),
  ).toHaveCount(0);
  await page.getByLabel("Search Providers", { exact: true }).fill("openai");
  await expect(
    page.getByRole("button", { name: "Edit", exact: true }),
  ).toHaveCount(0);
  await navigate(page, "Virtual keys");
  await expect(
    page.getByRole("button", { name: "Create key", exact: true }),
  ).toHaveCount(0);
  expect(requests.every((r) => r.method === "GET")).toBe(true);
});

test("creation forms and the model editor fit a narrow viewport without sending writes", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const requests = await mockConsole(page);
  for (const [menu, action] of [
    ["Providers", "Add provider"],
    ["Virtual keys", "Create key"],
    ["MCP registry", "Add server"],
    ["Rate policies", "Add policy"],
  ]) {
    await navigate(page, menu);
    await page.getByRole("button", { name: action, exact: true }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await expectSoundLayout(page);
    await dialog.getByRole("button", { name: "Close", exact: true }).click();
  }
  await navigate(page, "Model catalog");
  await page.getByRole("button", { name: "Add model", exact: true }).click();
  await expect(formDialog(page, /^(Create model|Edit .+)$/)).toBeVisible();
  const box = await formDialog(page, /^(Create model|Edit .+)$/).boundingBox();
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.width).toBeLessThanOrEqual(390);
  expect(requests.every((r) => r.method === "GET")).toBe(true);
});

test("login remains stacked and shows an authentication error on a short viewport", async ({
  page,
}) => {
  await page.setViewportSize({ width: 565, height: 436 });
  await page.route("**/api/v1/admin/**", (route) =>
    route.fulfill({
      status: 401,
      json: { error: { message: "Invalid credentials" } },
    }),
  );
  await page.goto("/ui/");
  await expect(
    page.getByRole("heading", { name: "See the whole journey." }),
  ).toBeVisible();
  await page.getByLabel("Console access token").fill("synthetic-invalid-token");
  await page.getByRole("button", { name: "Open console", exact: true }).click();
  await expect(page.locator(".form-error")).toHaveText("Invalid credentials");
  const card = await page.locator(".login-card").boundingBox();
  const heading = await page.locator(".login-card h1").boundingBox();
  const form = await page.locator(".login-card form").boundingBox();
  expect(form.y).toBeGreaterThan(heading.y + heading.height);
  expect(card.x + card.width).toBeLessThanOrEqual(565);
  await expect(page.locator("body")).not.toContainText(
    "synthetic-invalid-token",
  );
});

test("layout gate rejects the historical horizontal-card regression", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mockConsole(page);
  await navigate(page, "Model catalog");
  await openFold(page, "Discover available models");
  await expect(page.locator(".external-catalog")).toBeVisible();
  const index = await page.evaluate(() => {
    const sheet = document.styleSheets[0];
    return sheet.insertRule(
      ".content .panel.external-catalog{display:flex!important;align-items:center;gap:10px;min-width:40rem}",
      sheet.cssRules.length,
    );
  });
  try {
    await expect(expectSoundLayout(page)).rejects.toThrow();
  } finally {
    await page.evaluate(
      (rule) => document.styleSheets[0].deleteRule(rule),
      index,
    );
  }
});

test("operator uses explicit permissions without fetching identity or usage", async ({
  page,
}) => {
  const permissions =
    `session:read config:read catalog:read models:read models:manage providers:read providers:manage mcp:read mcp:manage rates:read rates:manage endpoints:read`.split(
      " ",
    );
  const requests = await mockConsole(page, {
    config: {
      admin_role: "operator",
      can_manage: false,
      can_manage_keys: false,
      permissions,
    },
  });
  await navigate(page, "Model catalog");
  await expect(
    page.getByRole("button", { name: "Add model", exact: true }),
  ).toBeVisible();
  for (const name of [
    "Usage",
    "Logs",
    "Virtual keys",
    "Teams",
    "Console users",
    "Settings & sources",
  ]) {
    await expect(
      page.locator("nav").getByRole("button", { name, exact: true }),
    ).toHaveCount(0);
  }
  await navigate(page, "Providers");
  await expect(
    page.getByRole("button", { name: "Add provider", exact: true }),
  ).toBeVisible();
  expect(
    requests.some((r) =>
      ["/analytics", "/logs", "/users", "/keys", "/teams", "/audit"].includes(
        r.path,
      ),
    ),
  ).toBe(false);
});

test("user membership role only sees team read menus and never mutation controls", async ({
  page,
}) => {
  const permissions =
    `session:read config:read analytics:read logs:read teams:read keys:read`.split(
      " ",
    );
  await mockConsole(page, {
    config: {
      admin_role: "user",
      viewer_team_ids: [fixtures.teams[0].id],
      can_manage: false,
      can_manage_keys: false,
      permissions,
    },
  });
  for (const name of [
    "Providers",
    "Model catalog",
    "Console users",
    "Settings & sources",
    "MCP registry",
  ])
    await expect(
      page.locator("nav").getByRole("button", { name, exact: true }),
    ).toHaveCount(0);
  await navigate(page, "Virtual keys");
  await expect(page.getByRole("button", { name: /Create.*key/i })).toHaveCount(
    0,
  );
});

test("disabled Chat flag removes its key preset and custom scope", async ({
  page,
}) => {
  await mockConsole(page, {
    config: {
      features: { ...fixtures.config.features, chat_completions: false },
    },
  });
  await navigate(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await openFold(page, "Access");
  const preset = await openKeyAccess(newKeyDialog(page));
  await expect(preset).toHaveValue("discover");
  await expect(preset.locator('option[value="chat"]')).toHaveCount(0);
  await preset.selectOption("custom");
  await expect(
    newKeyDialog(page).getByRole("checkbox", { name: /^Chat completions/ }),
  ).toHaveCount(0);
  await expect(
    newKeyDialog(page).getByRole("checkbox", {
      name: /^List accessible models/,
    }),
  ).toBeVisible();
});

test("key form offers only the models the chosen team policy allows", async ({
  page,
}) => {
  // With team policy enforcement every issuer is bound
  // by the team ceiling; the server refuses the rest.
  const [platform, research] = structuredClone(fixtures.teams);
  delete research.policy;
  await mockConsole(page, { teams: [platform, research] });
  await navigate(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  const team = page.getByRole("combobox", { name: "Team", exact: true });
  const checks = page
    .getByRole("dialog", { name: "New virtual key", exact: true })
    .locator(".key-create-models-head ~ .identity-checks");
  await team.selectOption(platform.id);
  await expect(checks.getByText("chat-default", { exact: true })).toBeVisible();
  await expect(
    checks.getByText("research-embedding", { exact: true }),
  ).toHaveCount(0);
  await expect(page.getByText("This team allows no model yet")).toHaveCount(0);
  await team.selectOption(research.id);
  await expect(page.getByText("This team allows no model yet")).toBeVisible();
  await expect(checks.getByText("chat-default", { exact: true })).toHaveCount(
    0,
  );
});
