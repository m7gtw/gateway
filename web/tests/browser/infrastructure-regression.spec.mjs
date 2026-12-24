import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import {
  editableControls,
  featureRow,
  fixtures,
  openSettingsGroup,
  editModel,
  openFold,
  revealHelp,
} from "./fixtures.mjs";
import fs from "node:fs";

// The parameter catalog version the console asks /config for (getConfig in
// web/src/api.ts). Registry metadata is negotiated explicitly with it.
const consoleCatalogVersion = /parameter_catalog_version=(\d+)/.exec(
  fs.readFileSync(new URL("../../src/api.ts", import.meta.url), "utf8"),
)[1];
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { scrollBelow } from "./page-scroll.mjs";

// The Infrastructure panel stays within 800 px. At 390 px only, the
// database row's engine source (value and source) can wrap its detail
// line once more when every pool value reads Unavailable, so the phone
// width gets 820 px; wider screens keep 800.
const panelHeightBudget = (page) =>
  page.viewportSize().width <= 390 ? 820 : 800;

const poolRows = () => [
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
];

const networkRows = () =>
  [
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
  }));

const databaseSettings = () => ({
  configured: [
    ["max_connection_lifetime", "30m", "45m", "yaml"],
    ["max_connection_idle_time", "5m", "5m", "default"],
    ["health_check_period", "1m", "1m", "yaml"],
    ["connect_timeout", "5s", "5s", "default"],
    ["acquire_timeout", "2s", "3s", "yaml"],
    ["startup_timeout", "10s", "10s", "default"],
    // GATEWAY_DATABASE_MIGRATION_TIMEOUT set it.
    ["migration_timeout", "1m", "3m", "environment"],
    ["statement_timeout", "60s", "1.5ms", "yaml"],
    ["idle_in_transaction_timeout", "60s", "0s", "yaml"],
    ["tls.mode", "dsn", "verify_full", "yaml"],
    ["auto_migrate", "true", "false", "environment"],
    ["admission_timeout", "2s", "5s", "yaml"],
  ].map(([key, fallback, value, source]) => ({
    key: `storage.database.${key}`,
    group: "database",
    value,
    default: fallback,
    source,
    restart_required: true,
  })),
  session_defaults: {
    statement_timeout: { value: "1ms", source: "policy" },
    idle_in_transaction_timeout: { value: "1m", source: "connection" },
  },
  restart_required: true,
});

const loggingRows = (value = "warn", source = "yaml") => [
  {
    key: "logging.level",
    group: "logging",
    value,
    default: "info",
    source,
    restart_required: true,
  },
];

const infrastructure = {
  source: "Startup YAML / Secret references; infrastructure rollout required",
  network: {
    request_timeout: "2m0s",
    response_header_timeout: "30s",
    connect_timeout: "10s",
    proxy_configured: true,
    custom_ca_configured: true,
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
      stream_idle_timeout: "console",
      stream_max_duration: "yaml",
      client_write_stall_timeout: "default",
    },
    stream_admission_enabled: true,
    max_relay_streams: 2048,
    max_relay_buffer_mib: 256,
    admission_memory_percent: 50,
    stream_reservation_kib: 80,
    memory_limit_mib: 1024,
    over_memory_share: false,
    admission_sources: {
      max_buffered_request_mib: "yaml",
      max_relay_streams: "derived",
      max_relay_buffer_mib: "derived",
      admission_memory_percent: "default",
      stream_reservation_kib: "default",
    },
  },
  database: {
    engine: "postgres",
    engine_source: "default",
    configured: true,
    max_connections: 20,
    min_connections: 0,
    connect_timeout: "5s",
    acquire_timeout: "2s",
    admission_timeout: "5s",
    tls_mode: "verify_full",
  },
  cache: { backend: "redis", shared: true, enabled: false },
  logging: { level: "warn", format: "json" },
  telemetry: {
    logs: {
      enabled: true,
      configured: true,
      source: "default",
      restart_required: true,
    },
    traces: {
      enabled: true,
      configured: true,
      source: "environment",
      restart_required: true,
    },
  },
};
const sharedCache = {
  scope: "shared",
  backend: "redis",
  usage_known: false,
  available: false,
  process_instance_id: "synthetic-replica-1",
  observed_at: "2026-10-24T15:00:00Z",
  entries: -1,
  accounted_bytes: -1,
  max_bytes: 33554432,
  max_entries: 256,
  max_response_bytes: 65536,
  counters: {
    hits: 7,
    misses: 3,
    stores: 2,
    evictions: 0,
    expired: 0,
    purges: 0,
    resets: 1,
  },
  policies: [{ alias: "research-embedding", enabled: true, ttl_ms: 30000 }],
};

async function navigate(page, name) {
  const open = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await open.isVisible()) await open.click();
  await page.getByRole("button", { name, exact: true }).click();
  if (name === "Settings & sources") await openSettingsGroup(page, "Gateway");
  if (page.viewportSize().width < 768)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((element) => element.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
}

async function fixture(
  page,
  {
    cacheEnabled = true,
    networkOverrides = {},
    viewer = false,
    telemetry = infrastructure.telemetry,
    poolSettings = undefined,
    networkSettings = undefined,
    catalog = undefined,
    databaseSnapshot = undefined,
    loggingSettings = undefined,
    cacheSettings = undefined,
    bootView = false,
    consoleLogin = undefined,
    listen = undefined,
    requestEvents = undefined,
    logWrites = undefined,
    inferenceHttp = undefined,
    olderReplica = false,
    failoverWarning = null,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = structuredClone(infrastructure);
  config.infrastructure.database.failover_warning = failoverWarning;
  if (olderReplica) {
    // A pre-rename replica answered postgres, not database.
    config.infrastructure.postgres = config.infrastructure.database;
    delete config.infrastructure.database;
  }
  config.infrastructure.telemetry = telemetry;
  config.infrastructure.pool_settings = poolSettings;
  config.infrastructure.network_settings = networkSettings;
  if (catalog !== undefined) config.infrastructure.parameter_catalog = catalog;
  config.infrastructure.database_settings = databaseSnapshot;
  config.infrastructure.logging_settings = loggingSettings;
  config.infrastructure.cache_settings = cacheSettings;
  if (consoleLogin !== undefined) config.infrastructure.admin = consoleLogin;
  if (listen !== undefined) config.infrastructure.listen = listen;
  if (requestEvents !== undefined)
    config.infrastructure.logging.request_events = requestEvents;
  if (logWrites !== undefined)
    config.infrastructure.logging.write_mode = logWrites;
  if (inferenceHttp !== undefined)
    config.infrastructure.inference_http = inferenceHttp;
  config.features.boot_settings_view = bootView;
  for (const signal of ["logs", "traces"]) {
    if (typeof telemetry?.[signal]?.enabled === "boolean")
      config.features[`otlp_${signal}`] = telemetry[signal].enabled;
  }
  Object.assign(config.infrastructure.network, networkOverrides);
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.can_manage_keys = false;
    config.permissions = config.permissions.filter((p) => p.endsWith(":read"));
  }
  config.features.stream_admission =
    config.infrastructure.network.stream_admission_enabled === true;
  config.feature_catalog.push({
    id: "stream_admission",
    group: "Performance",
    description: "Bounded detached relay admission",
    enabled: config.features.stream_admission,
    base_enabled: config.features.stream_admission,
    source: "yaml",
    runtime_mutable: false,
  });
  config.features.stream_timeouts =
    config.infrastructure.network.stream_timeouts_enabled === true;
  config.models[0].stream_timeouts = {
    first_byte: "5s",
    idle: "0s",
    max_duration: "1h",
    write_stall: "2s",
  };
  config.models[0].request_timeout = "45s";
  config.features.exact_cache = cacheEnabled;
  config.features.distributed_exact_cache = false;
  config.feature_catalog.push({
    id: "distributed_exact_cache",
    group: "Performance",
    description: "Shared response cache",
    enabled: false,
    base_enabled: false,
    source: "yaml",
    runtime_mutable: false,
  });
  const requests = [];
  let denyRefresh = false;
  let configStatus = 200;
  let afterMutation;
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      catalogVersions: new URL(request.url()).searchParams.getAll(
        "parameter_catalog_version",
      ),
      method: request.method(),
      csrf: request.headers()["x-csrf-token"],
      body: request.postDataJSON(),
    });
    if (
      afterMutation &&
      path === "/features/skill_registry" &&
      request.method() === "PUT"
    ) {
      config.features.skill_registry = request.postDataJSON().enabled;
      config.version++;
      Object.assign(
        config.feature_catalog.find((f) => f.id === "skill_registry"),
        { enabled: config.features.skill_registry, source: "console" },
      );
      afterMutation();
      return route.fulfill({ status: 204 });
    }
    if (request.method() !== "GET")
      return route.fulfill({
        status: 403,
        json: { error: { message: "Synthetic permission withdrawn" } },
      });
    if (path === "/config" && configStatus !== 200)
      return route.fulfill({
        status: configStatus,
        json: { error: { message: "Synthetic configuration access denied" } },
      });
    if (path === "/resilience")
      return route.fulfill({
        json: {
          scope: "process",
          process_instance_id: "synthetic-resilience",
          observed_at: sharedCache.observed_at,
          failure_threshold: 3,
          open_duration_ms: 30000,
          items: [],
        },
      });
    if (path === "/price-book")
      return route.fulfill({
        json: {
          version: config.version,
          source: "yaml",
          prices: config.price_book,
        },
      });
    if (path === "/cache")
      return route.fulfill(
        denyRefresh
          ? {
              status: 403,
              json: { error: { message: "Synthetic permission withdrawn" } },
            }
          : { json: sharedCache },
      );
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/teams"
                ? { data: fixtures.teams }
                : path === "/routing-status"
                  ? {
                      scope: "process",
                      process_instance_id: "synthetic-routing",
                      observed_at: sharedCache.observed_at,
                      aliases: [],
                      destinations: [],
                      totals: {
                        in_flight: 0,
                        queued: 0,
                        overflow: 0,
                        timeouts: 0,
                        canceled: 0,
                      },
                    }
                  : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return {
    config,
    requests,
    denyRefresh: () => (denyRefresh = true),
    denyConfig: (status) => (configStatus = status),
    permitMutation: (callback) => (afterMutation = callback),
  };
}

for (const width of [1440, 390]) {
  test(`startup infrastructure and shared cache unknown occupancy at ${width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    await fixture(page);
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(infra).toContainText("Database · postgres · Configured");
    await expect(infra).toContainText("Engine default · Pool 0–20");
    await expect(
      infra.getByLabel("Database engine source", { exact: true }),
    ).toHaveText("default");
    await expect(
      infra.getByLabel("Database engine", { exact: true }),
    ).toHaveText("postgres");
    await expect(infra).toContainText("Pool 0–20");
    await expect(infra).toContainText("TLS verify_full");
    await expect(infra).toContainText("Response cache · redis · Disabled");
    await expect(infra).toContainText("Shared backend");
    await expect(infra).toContainText("Proxy Configured");
    await expect(infra).toContainText("mTLS Disabled");
    await expect(infra).toContainText(
      "Admission 512 concurrent · 256 MiB buffered · wait 2s",
    );
    await expect(infra).toContainText(
      "Request buffer source: YAML · Memory limit 1024 MiB",
    );
    await expect(infra).toContainText("Detached relay admission · Enabled");
    await expect(infra).toContainText(
      "Relay room 2048 · Derived · buffer 256 MiB · Derived",
    );
    await expect(infra).toContainText(
      "Memory share 50% · Default · reservation 80 KiB/relay · Default",
    );
    await expect(infra).toContainText("restart to change");
    await expect(infra).not.toContainText("Warning:");
    const flag = page.locator(".setting-row").filter({
      has: page.getByText("stream admission", { exact: true }),
    });
    await expect(flag).toContainText("Rollout");
    await expect(editableControls(flag)).toHaveCount(0);
    await expect(infra).toContainText("Independent stream clocks · Enabled");
    await expect(infra).toContainText(
      "First byte 1m0s (Default) · idle 2m0s (Console) · maximum 30m0s (YAML) · client stall 1m0s (Default)",
    );
    await expect(infra).toContainText("Level warn");
    await expect(infra).toContainText(
      "OTLP logs · Enabled · Configured · Default",
    );
    await expect(infra).toContainText(
      "traces · Enabled · Configured · Environment",
    );
    await expect(infra).toContainText("Restart required; not a health check.");
    await expect(editableControls(infra)).toHaveCount(0);
    expect(
      await infra.evaluate((element) => element.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    if (width === 1440) {
      // The flag list takes the page's width, the other panels follow it.
      const placement = await page
        .locator(".settings-grid")
        .evaluate((grid) => {
          const box = grid.getBoundingClientRect();
          const flags = grid
            .querySelector(":scope > .panel.settings-panel")
            .getBoundingClientRect();
          const side = grid.parentElement
            .querySelector(":scope > .settings-group")
            .getBoundingClientRect();
          return {
            widthDifference: Math.abs(flags.width - box.width),
            sideAfterFlags: side.top >= flags.bottom,
          };
        });
      expect(placement.widthDifference).toBeLessThan(2);
      expect(placement.sideAfterFlags).toBe(true);
    }
    expect(await infra.innerText()).not.toMatch(
      /postgres:\/\/|redis:\/\/|\.rds\.amazonaws|DATABASE_URL|CA_FILE|\/run\/secrets/,
    );
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: testInfo.outputPath(`infrastructure-${width}.png`),
      fullPage: false,
    });
    await navigate(page, "Providers");
    // Cache and resilience are tabs of Providers.
    if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
      await page.getByRole("tab", { name: "Cache", exact: true }).click();
    const panel = page.getByRole("region", { name: "Exact response cache" });
    await expect(panel).toContainText("Shared occupancy unknown");
    await expect(panel).toContainText("256 bounded slots");
    await expect(panel).toContainText("Unavailable; requests bypass cache");
    await expect(panel).not.toContainText(/-1(?:\/| bytes| entries)/);
    await panel
      .getByRole("button", { name: "Purge cache", exact: true })
      .click();
    await expect(panel).toContainText(
      "the shared backend generation across replicas",
    );
    await panel.screenshot({
      path: testInfo.outputPath(`shared-cache-${width}.png`),
    });
  });

  test(`disabled relay admission shows only applied legacy limits for a viewer at ${width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await fixture(page, {
      viewer: true,
      networkOverrides: {
        stream_admission_enabled: false,
        max_relay_streams: null,
        max_relay_buffer_mib: null,
        admission_memory_percent: null,
        // Even an invalid inactive value must not be advertised as applied.
        stream_reservation_kib: 999999,
        over_memory_share: null,
        admission_sources: { max_buffered_request_mib: "default" },
        memory_limit_mib: 0,
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(infra).toContainText("Detached relay admission · Disabled");
    await expect(infra).toContainText(
      "Admission 512 concurrent · 256 MiB buffered · wait 2s",
    );
    await expect(infra).toContainText(
      "Request buffer source: Default · No cgroup limit detected",
    );
    await expect(infra).not.toContainText(
      /Relay room|Memory share|reservation|999999|2048|Warning:/,
    );
    await expect(editableControls(infra)).toHaveCount(0);
    const flag = page.locator(".setting-row").filter({
      has: page.getByText("stream admission", { exact: true }),
    });
    await expect(flag).toContainText("Disabled");
    await expect(flag).toContainText("Rollout");
    await expect(editableControls(flag)).toHaveCount(0);
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
    expect(
      await infra.evaluate((element) => element.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await infra.screenshot({
      path: testInfo.outputPath(`relay-disabled-viewer-${width}.png`),
    });
  });

  test(`zero detached relay room retains generation slots and shows a memory warning at ${width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    await fixture(page, {
      networkOverrides: {
        max_relay_streams: 0,
        max_relay_buffer_mib: 16,
        memory_limit_mib: 128,
        over_memory_share: true,
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(infra).toContainText("Detached relay admission · Enabled");
    await expect(infra).toContainText(
      "Relay room 0 · Derived · buffer 16 MiB · Derived",
    );
    await expect(infra).toContainText(
      "No detached relay capacity; streams retain generation slots.",
    );
    await expect(infra.getByRole("status")).toHaveText(
      "Warning: admission budgets exceed the memory share.",
    );
    await expect(infra).not.toContainText(/0 open streams|all open streams/);
    expect(
      await infra.evaluate((element) => element.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await infra.screenshot({
      path: testInfo.outputPath(`relay-zero-room-${width}.png`),
    });
  });

  test(`missing active admission values and unknown sources stay unavailable at ${width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    await fixture(page, {
      networkOverrides: {
        max_relay_streams: null,
        max_relay_buffer_mib: 1e100,
        admission_memory_percent: null,
        stream_reservation_kib: "PRIVATE_VALUE_CANARY",
        memory_limit_mib: undefined,
        over_memory_share: null,
        admission_sources: {
          max_buffered_request_mib: "PRIVATE_SOURCE_CANARY",
          max_relay_streams: "future_source",
        },
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(infra).toContainText("Detached relay admission · Enabled");
    await expect(infra).toContainText(
      "Request buffer source: Unavailable · Memory limit unavailable",
    );
    await expect(infra).toContainText(
      "Relay room Unavailable · Unavailable · buffer Unavailable · Unavailable",
    );
    await expect(infra).toContainText(
      "Memory share Unavailable · Unavailable · reservation Unavailable · Unavailable",
    );
    await expect(infra).toContainText("Memory-share check unavailable.");
    await expect(infra).not.toContainText(
      /PRIVATE_|future_source|No cgroup limit detected|Warning:/,
    );
    expect(
      await infra.evaluate((element) => element.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await infra.screenshot({
      path: testInfo.outputPath(`relay-unavailable-${width}.png`),
    });
  });

  test(`alias timeout is preserved and removed in mutation payload at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await fixture(page);
    await navigate(page, "Model catalog");
    await editModel(page);
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Timeouts and retries",
    );
    const timeout = page.getByLabel("Upstream request timeout", {
      exact: true,
    });
    await expect(timeout).toHaveValue("45s");
    await timeout.fill("90s");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    // The console names the denial in its own words; the server's error
    // text is never rendered.
    await expect(page.getByText(/Model editing was denied/)).toBeVisible();
    await expect(
      page.getByText("Synthetic permission withdrawn", { exact: true }),
    ).toHaveCount(0);
    const first = requests.filter((r) => r.method === "PUT").at(-1);
    expect(first.body.model.request_timeout).toBe("90s");
    expect(first.body.model.stream_timeouts).toEqual({
      first_byte: "5s",
      idle: "0s",
      max_duration: "1h",
      write_stall: "2s",
    });
    expect(first.body.version).toBe(fixtures.config.version);
    expect(first.csrf).toBe("synthetic-csrf");
    // A denied save closes the editor and discards the draft; the
    // removal is checked from a reloaded console.
    await expect(timeout).toHaveCount(0);
    await page.reload();
    await page.locator(".app-shell").waitFor();
    await navigate(page, "Model catalog");
    await editModel(page);
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Timeouts and retries",
    );
    await page
      .getByLabel("Stream first byte timeout", { exact: true })
      .fill("");
    await page.getByLabel("Stream idle timeout", { exact: true }).fill("3m");
    await page.getByLabel("Upstream request timeout", { exact: true }).fill("");
    const puts = requests.filter((r) => r.method === "PUT").length;
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect
      .poll(() => requests.filter((r) => r.method === "PUT").length)
      .toBe(puts + 1);
    expect(
      requests.filter((r) => r.method === "PUT").at(-1).body.model,
    ).not.toHaveProperty("request_timeout");
    expect(
      requests.filter((r) => r.method === "PUT").at(-1).body.model
        .stream_timeouts,
    ).toEqual({ idle: "3m", max_duration: "1h", write_stall: "2s" });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
}

// Rolling upgrade: a console in front of a pre-rename replica gets no
// database object; the row says Unavailable and the page keeps working.
test("an infrastructure answer without database renders Unavailable", async ({
  page,
}) => {
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await fixture(page, { olderReplica: true });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra).toContainText("Database · Unavailable · Unavailable");
  await expect(infra).toContainText(
    "Pool unavailable · settings unavailable from this replica",
  );
  await expect(infra).toContainText("Response cache · redis");
  expect(errors).toEqual([]);
});

test("a failover URL whose connect_timeout misses the request bound is flagged", async ({
  page,
}) => {
  await fixture(page, {
    failoverWarning: {
      hosts: 2,
      connect_timeout: "5s",
      acquire_timeout: "2s",
      admission_timeout: "5s",
      request_bound: "2s",
    },
  });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByRole("note")).toContainText(
    "Failover risk: the database URL lists 2 hosts and connect 5s is not below the request bound 2s (acquire 2s, admission 5s).",
  );
});

test("cache refresh 403 removes prior counters and occupancy", async ({
  page,
}) => {
  const controls = await fixture(page);
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
    await page.getByRole("tab", { name: "Cache", exact: true }).click();
  const panel = page.getByRole("region", { name: "Exact response cache" });
  await expect(panel).toContainText("7 hits");
  controls.denyRefresh();
  await panel.getByRole("button", { name: "Refresh cache status" }).click();
  await expect(panel.getByRole("alert")).toContainText("permission withdrawn");
  await expect(panel).not.toContainText("7 hits");
  await expect(panel).not.toContainText("Shared occupancy unknown");
});

test("cache purge 403 removes stale observations after permission loss", async ({
  page,
}) => {
  const { requests } = await fixture(page);
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
    await page.getByRole("tab", { name: "Cache", exact: true }).click();
  const panel = page.getByRole("region", { name: "Exact response cache" });
  await expect(panel).toContainText("7 hits");
  await panel.getByRole("button", { name: "Purge cache", exact: true }).click();
  await panel
    .getByRole("button", { name: "Confirm cache purge", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText("permission withdrawn");
  await expect(panel).not.toContainText("7 hits");
  await expect(panel).not.toContainText("Shared occupancy unknown");
  expect(requests.find((r) => r.method === "DELETE").csrf).toBe(
    "synthetic-csrf",
  );
});

test("disabled response cache never fetches operational shared status", async ({
  page,
}) => {
  const { requests } = await fixture(page, { cacheEnabled: false });
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
    await page.getByRole("tab", { name: "Cache", exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Exact response cache" }),
  ).toHaveCount(0);
  expect(requests.some((r) => r.path === "/cache")).toBe(false);
});

for (const width of [1440, 390])
  test(`disabled clocks retain model overrides and hide inactive infrastructure at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await fixture(page, {
      networkOverrides: {
        stream_timeouts_enabled: false,
        stream_first_byte_timeout: null,
        stream_idle_timeout: null,
        stream_max_duration: null,
        client_write_stall_timeout: null,
        stream_timeout_sources: {},
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(infra).toContainText(
      "Independent stream clocks · Disabled; streams use the request deadline",
    );
    await expect(infra).not.toContainText("First byte");
    await navigate(page, "Model catalog");
    await editModel(page);
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Timeouts and retries",
    );
    for (const [label, value] of [
      ["Stream first byte timeout", "5s"],
      ["Stream idle timeout", "0s"],
      ["Stream maximum duration", "1h"],
      ["Client write stall timeout", "2s"],
    ]) {
      await expect(page.getByLabel(label, { exact: true })).toBeDisabled();
      await expect(page.getByLabel(label, { exact: true })).toHaveValue(value);
    }
    await page
      .getByLabel("Upstream request timeout", { exact: true })
      .fill("10s");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect
      .poll(() => requests.some((r) => r.method === "PUT"))
      .toBe(true);
    expect(
      requests.filter((r) => r.method === "PUT").at(-1).body.model
        .stream_timeouts,
    ).toEqual({
      first_byte: "5s",
      idle: "0s",
      max_duration: "1h",
      write_stall: "2s",
    });
  });

for (const width of [1440, 390])
  test(`OTLP boot metadata remains read-only and redacted at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await fixture(page, {
      viewer: true,
      telemetry: {
        logs: {
          enabled: true,
          configured: true,
          source: "yaml",
          restart_required: true,
        },
        traces: {
          enabled: false,
          configured: false,
          source: null,
          restart_required: true,
        },
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(infra).toContainText(
      "OTLP logs · Enabled · Configured · YAML",
    );
    await expect(infra).toContainText("traces · Disabled");
    await expect(editableControls(infra)).toHaveCount(0);
    expect(requests.every((r) => r.method === "GET")).toBe(true);
    expect(
      await infra.evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await infra.screenshot({
      path: testInfo.outputPath(`otlp-metadata-${width}.png`),
    });
  });

test("missing, unrecorded and malformed OTLP boot snapshots stay unavailable without leaking destinations", async ({
  page,
}) => {
  const active = {
    enabled: true,
    configured: true,
    source: "default",
    restart_required: true,
  };
  for (const telemetry of [
    null,
    {},
    {
      logs: { ...active, configured: false, source: null },
      traces: { ...active, enabled: false, configured: false, source: null },
    },
    {
      logs: { ...active, source: "PRIVATE_DESTINATION" },
      traces: { ...active, configured: false },
    },
    {
      logs: { ...active, endpoint: "https://PRIVATE_DESTINATION.invalid" },
      traces: { ...active, restart_required: false },
    },
  ]) {
    await page.unrouteAll();
    await fixture(page, { telemetry });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(infra).toContainText(
      "OTLP logs · " +
        (telemetry?.logs?.enabled === true &&
        telemetry?.logs?.configured === false &&
        telemetry?.logs?.source === null
          ? "Enabled · Unavailable"
          : "Unavailable"),
    );
    await expect(infra).not.toContainText("PRIVATE_DESTINATION");
    await expect(infra).not.toContainText("traces · Enabled · Configured");
  }
});

for (const width of [1440, 390]) {
  test(`captured pool limits, sources and defaults stay in Infrastructure at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const { config, requests } = await fixture(page, {
      viewer: true,
      poolSettings: poolRows(),
      bootView: true,
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
      exact: true,
    });
    await expect(
      infra.getByLabel("HTTP connection ceiling", { exact: true }),
    ).toContainText("No extra connection ceiling");
    await expect(
      infra.getByLabel("HTTP ceiling source", { exact: true }),
    ).toHaveText("Default");
    await expect(
      infra.getByLabel("Database minimum source", { exact: true }),
    ).toHaveText("YAML");
    await expect(
      infra.getByLabel("Database maximum source", { exact: true }),
    ).toHaveText("YAML");
    await expect(infra).toContainText("Pool limits 0–10");
    await expect(infra).toContainText("defaults 1–10");
    await expect(infra).toContainText("default 0 (no extra ceiling)");
    await expect(infra.locator("input,select,textarea")).toHaveCount(0);
    await expect(
      infra.getByRole("button", {
        name: "Inspect startup settings",
        exact: true,
      }),
    ).toHaveCount(1);
    expect(
      await infra.evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await infra.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`pool-zero-${width}.png`),
    });
    config.infrastructure.pool_settings = poolRows();
    Object.assign(config.infrastructure.pool_settings[0], {
      value: "512",
      source: "yaml",
    });
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      infra.getByLabel("HTTP connection ceiling", { exact: true }),
    ).toContainText("512");
    await expect(
      infra.getByLabel("HTTP ceiling source", { exact: true }),
    ).toHaveText("YAML");
    await expect(
      infra.getByLabel("HTTP connection ceiling", { exact: true }),
    ).not.toContainText("No extra connection ceiling");
    config.features.boot_settings_view = false;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      infra.getByLabel("HTTP connection ceiling", { exact: true }),
    ).toHaveCount(0);
    await expect(
      infra.getByLabel("Database maximum source", { exact: true }),
    ).toHaveCount(0);
    await expect(infra).toContainText("Pool 0–20");
    config.features.boot_settings_view = true;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      infra.getByLabel("HTTP ceiling source", { exact: true }),
    ).toHaveText("YAML");
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
  });
  test(`malformed and unopened pool captures never use compatibility policy at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const { config } = await fixture(page, {
      poolSettings: poolRows(),
      bootView: true,
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
      exact: true,
    });
    for (const value of [
      undefined,
      [],
      poolRows().map((row) => ({ ...row, value: null, source: null })),
      [{ ...poolRows()[0], url: "PRIVATE_URL" }, ...poolRows().slice(1)],
      [{ ...poolRows()[0], value: "PRIVATE_VALUE" }, ...poolRows().slice(1)],
      [{ ...poolRows()[0], source: "environment" }, ...poolRows().slice(1)],
    ]) {
      config.infrastructure.pool_settings = value;
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await expect(
        infra.getByLabel("HTTP connection ceiling", { exact: true }),
      ).toContainText("Unavailable");
      await expect(
        infra.getByLabel("HTTP ceiling source", { exact: true }),
      ).toHaveText("Unavailable");
      await expect(
        infra.getByLabel("Database maximum source", { exact: true }),
      ).toHaveText("Unavailable");
      await expect(infra).toContainText("Pool limits Unavailable–Unavailable");
      await expect(infra).not.toContainText(/PRIVATE_|Pool limits 1–10/);
      expect(
        await infra.evaluate((el) => el.getBoundingClientRect().height),
      ).toBeLessThan(panelHeightBudget(page));
    }
    await infra.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`pool-unavailable-${width}.png`),
    });
    config.infrastructure.pool_settings = poolRows();
    config.infrastructure.pool_settings[1].value = null;
    config.infrastructure.pool_settings[1].source = null;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(infra).toContainText("Pool limits 0–Unavailable");
    await expect(
      infra.getByLabel("Database minimum source", { exact: true }),
    ).toHaveText("YAML");
    await expect(
      infra.getByLabel("Database maximum source", { exact: true }),
    ).toHaveText("Unavailable");
  });
}

for (const width of [1440, 390])
  for (const status of [401, 403])
    test(`pool metadata clears on configuration denial ${status} at ${width}`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 1000 });
      const { config, denyConfig } = await fixture(page, {
        poolSettings: poolRows(),
        bootView: true,
      });
      await navigate(page, "Settings & sources");
      const infra = page.getByRole("region", {
        name: "Infrastructure configuration",
        exact: true,
      });
      await expect(
        infra.getByLabel("HTTP ceiling source", { exact: true }),
      ).toHaveText("Default");
      denyConfig(status);
      await (
        await featureRow(page, "skill registry")
      )
        .getByRole("button", { name: "Disable", exact: true })
        .click();
      await expect(infra).toHaveCount(0);
      await expect(
        page.getByLabel("HTTP ceiling source", { exact: true }),
      ).toHaveCount(0);
      await page
        .getByRole("button", { name: "Refresh configuration", exact: true })
        .click();
      await expect(infra).toHaveCount(0);
      denyConfig(200);
      await page
        .getByRole("button", { name: "Refresh configuration", exact: true })
        .click();
      await openSettingsGroup(page, "Gateway");
      await expect(
        infra.getByLabel("HTTP ceiling source", { exact: true }),
      ).toHaveText("Default");
      config.admin_role = "team_viewer";
      config.permissions = ["config:read", "session:read"];
      await page.reload();
      await expect(infra).toHaveCount(0);
      await expect(
        page.getByLabel("Database maximum source", { exact: true }),
      ).toHaveCount(0);
    });

for (const width of [1440, 390]) {
  test(`network startup dialog separates policy and transport with native keyboard behavior at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await page.addInitScript(() => {
      window.networkCSP = [];
      document.addEventListener("securitypolicyviolation", (e) =>
        window.networkCSP.push(e.violatedDirective),
      );
    });
    const { config, requests } = await fixture(page, {
      viewer: true,
      bootView: true,
      poolSettings: poolRows(),
      networkSettings: networkRows(),
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
        name: "Infrastructure configuration",
        exact: true,
      }),
      trigger = infra.getByRole("button", {
        name: "Inspect startup settings",
        exact: true,
      }),
      dialog = page.getByRole("dialog", {
        name: "Network startup settings",
        exact: true,
      });
    expect(
      await infra.evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    await expect(dialog).toHaveCount(0);
    await infra.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`network-collapsed-${width}.png`),
    });
    await trigger.click();
    await expect(dialog).toBeVisible();
    await expect(
      dialog.getByRole("button", { name: "Close", exact: true }),
    ).toBeFocused();
    const close = dialog.getByRole("button", { name: "Close", exact: true });
    const themed = () =>
      close.evaluate((el) => {
        const style = getComputedStyle(el),
          surface = getComputedStyle(el.closest("dialog"));
        return (
          style.color === surface.color &&
          style.borderRadius !== "0px" &&
          style.backgroundColor !== "rgba(0, 0, 0, 0)"
        );
      });
    expect(await themed()).toBe(true);
    await close.evaluate((el) => el.classList.remove("secondary"));
    expect(await themed()).toBe(false);
    await close.evaluate((el) => el.classList.add("secondary"));
    expect(await themed()).toBe(true);
    await expect(dialog.getByRole("rowheader")).toHaveCount(9);
    await expect(
      dialog
        .getByRole("region", { name: "Global network policy", exact: true })
        .getByRole("rowheader"),
    ).toHaveCount(2);
    await expect(
      dialog
        .getByRole("region", { name: "Transport startup options", exact: true })
        .getByRole("rowheader"),
    ).toHaveCount(7);
    for (const [label, value, fallback, source] of [
      ["Default operation timeout", "45s", "2m", "YAML"],
      ["Response header timeout", "30s", "30s", "Default"],
      ["TCP connect timeout", "10s", "10s", "YAML"],
      ["TLS handshake timeout", "20s", "10s", "YAML"],
      ["Idle connection timeout", "90s", "1m30s", "Default"],
      ["Total idle connections", "1024", "1024", "YAML"],
      ["Idle connections per host", "64", "256", "YAML"],
      ["IPv4 TCP first hop", "false", "false", "YAML"],
      ["Admission wait", "0s", "2s", "YAML"],
    ]) {
      const row = dialog.getByRole("row", { name: new RegExp(label) });
      await expect(row.getByRole("cell").nth(0)).toHaveText(
        new RegExp(`^(?:Startup value\\s*)?${value}$`),
      );
      await expect(row.getByRole("cell").nth(1)).toHaveText(
        new RegExp(`^(?:Default\\s*)?${fallback}$`),
      );
      await expect(row.getByRole("cell").nth(2)).toHaveText(
        new RegExp(`^(?:Source\\s*)?${source}$`),
      );
    }
    await expect(
      await revealHelp(dialog, "Model deadlines and stream clocks can differ"),
    ).toBeVisible();
    await expect(dialog).toContainText(
      "does not describe the proxy’s downstream connection",
    );
    await expect(dialog.locator("input,select,textarea")).toHaveCount(0);
    const helpButton = dialog.getByRole("button", { name: "More information" });
    await helpButton.click();
    await expect(dialog.getByRole("tooltip")).toHaveCount(0);
    await page.keyboard.press("Tab");
    await expect(close).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(
      dialog.getByLabel("Network settings rows", { exact: true }),
    ).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(helpButton).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(
      dialog.getByLabel("Network settings rows", { exact: true }),
    ).toBeFocused();
    const ignored = await dialog
      .getByLabel("Network settings rows", { exact: true })
      .evaluate((el) =>
        [
          { key: "Tab", ctrlKey: true },
          { key: "Tab", altKey: true },
          { key: "Tab", metaKey: true },
          { key: "ArrowDown" },
        ].map((options) =>
          el.dispatchEvent(
            new KeyboardEvent("keydown", {
              ...options,
              bubbles: true,
              cancelable: true,
            }),
          ),
        ),
      );
    expect(ignored).toEqual([true, true, true, true]);
    const box = await dialog.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.y).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    expect(box.y + box.height).toBeLessThanOrEqual(1000);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await dialog
      .getByRole("row", { name: /Default operation timeout/ })
      .scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`network-dialog-top-${width}.png`),
    });
    await dialog
      .getByRole("row", { name: /IPv4 TCP first hop/ })
      .scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`network-dialog-bottom-${width}.png`),
    });
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(trigger).toBeFocused();
    await trigger.click();
    await dialog.getByRole("button", { name: "Close", exact: true }).click();
    await expect(trigger).toBeFocused();
    config.features.boot_settings_view = false;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(trigger).toHaveCount(0);
    config.features.boot_settings_view = true;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(trigger).toBeVisible();
    await expect(dialog).toHaveCount(0);
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => window.networkCSP)).toEqual([]);
  });

  test(`network unavailable snapshots stay private and independent at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const { config } = await fixture(page, {
      bootView: true,
      poolSettings: poolRows(),
      networkSettings: networkRows(),
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
        name: "Infrastructure configuration",
        exact: true,
      }),
      trigger = infra.getByRole("button", {
        name: "Inspect startup settings",
        exact: true,
      }),
      dialog = page.getByRole("dialog", {
        name: "Network startup settings",
        exact: true,
      });
    const values = [
      undefined,
      [],
      networkRows().map((row) => ({ ...row, value: null, source: null })),
    ];
    for (const change of [
      { env: "PRIVATE_ENV", value: "PRIVATE_VALUE" },
      { key: "network.max_connections_per_host" },
      { source: "environment" },
      { default: "1m" },
      { source: null },
    ]) {
      const v = networkRows();
      Object.assign(v[0], change);
      values.push(v);
    }
    for (const value of values) {
      config.infrastructure.network_settings = value;
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await trigger.click();
      await expect(
        dialog.getByRole("cell", {
          name: /^(?:Startup value |Source )?Unavailable$/,
          exact: true,
        }),
      ).toHaveCount(18);
      await expect(dialog).not.toContainText(/PRIVATE_|45s|Environment/);
      await expect(
        dialog
          .getByRole("cell")
          .filter({ hasText: /PRIVATE_|45s|Environment|YAML/ }),
      ).toHaveCount(0);
      await expect(
        infra.getByLabel("HTTP ceiling source", { exact: true }),
      ).toHaveText("Default");
      expect(
        await infra.evaluate((el) => el.getBoundingClientRect().height),
      ).toBeLessThan(panelHeightBudget(page));
      await page.keyboard.press("Escape");
    }
    await trigger.click();
    await dialog
      .getByRole("button", { name: "Close", exact: true })
      .evaluate((el) => {
        el.disabled = true;
      });
    await dialog.getByLabel("Network settings rows", { exact: true }).focus();
    await page.keyboard.press("Tab");
    await expect(
      dialog.getByRole("button", { name: "More information" }),
    ).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(
      dialog.getByLabel("Network settings rows", { exact: true }),
    ).toBeFocused();
    await dialog
      .getByRole("button", { name: "Close", exact: true })
      .evaluate((el) => {
        el.disabled = false;
      });
    await page.screenshot({
      path: testInfo.outputPath(`network-dialog-unavailable-${width}.png`),
    });
    await page.keyboard.press("Escape");
    config.infrastructure.network_settings = networkRows();
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await trigger.click();
    await expect(
      dialog.getByRole("row", { name: /Default operation timeout/ }),
    ).toContainText("45s");
  });

  test(`observed flag loss closes the network dialog without automatic reopening at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { config, permitMutation } = await fixture(page, {
      bootView: true,
      networkSettings: networkRows(),
    });
    await navigate(page, "Settings & sources");
    const trigger = page.getByRole("button", {
        name: "Inspect startup settings",
        exact: true,
      }),
      dialog = page.getByRole("dialog", {
        name: "Network startup settings",
        exact: true,
      });
    await trigger.click();
    // Native modal makes background controls inert. Close it before initiating
    // the real UI refresh; delay that GET to reopen while the response is pending.
    await page.keyboard.press("Escape");
    let release;
    const gate = new Promise((resolve) => (release = resolve));
    let entered;
    const observed = new Promise((resolve) => (entered = resolve));
    let block = true;
    await page.route("**/api/v1/admin/config{,?*}", async (route) => {
      if (block) {
        entered();
        await gate;
      }
      await route.fallback();
    });
    permitMutation(() => {
      config.features.boot_settings_view = false;
    });
    const action = (await featureRow(page, "skill registry")).getByRole(
      "button",
      { name: "Disable", exact: true },
    );
    await action.click();
    await observed;
    await trigger.click();
    await expect(dialog).toBeVisible();
    block = false;
    release();
    await expect(dialog).toHaveCount(0);
    await expect(trigger).toHaveCount(0);
    permitMutation(() => {
      config.features.boot_settings_view = true;
    });
    await (
      await featureRow(page, "skill registry")
    )
      .getByRole("button", { name: "Enable", exact: true })
      .click();
    await expect(trigger).toBeVisible();
    await expect(dialog).toHaveCount(0);
    await trigger.click();
    await expect(dialog).toBeVisible();
  });
}

for (const width of [1440, 390])
  for (const status of [401, 403])
    test(`observed configuration denial ${status} clears network dialog at ${width}`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 1000 });
      const { denyConfig } = await fixture(page, {
        bootView: true,
        networkSettings: networkRows(),
      });
      await navigate(page, "Settings & sources");
      const trigger = page.getByRole("button", {
          name: "Inspect startup settings",
          exact: true,
        }),
        dialog = page.getByRole("dialog", {
          name: "Network startup settings",
          exact: true,
        });
      let release;
      const gate = new Promise((resolve) => (release = resolve));
      let entered;
      const observed = new Promise((resolve) => (entered = resolve));
      let block = true;
      await page.route(
        "**/api/v1/admin/features/skill_registry",
        async (route) => {
          if (block) {
            entered();
            await gate;
          }
          await route.fallback();
        },
      );
      const action = (await featureRow(page, "skill registry")).getByRole(
        "button",
        { name: "Disable", exact: true },
      );
      await action.click();
      await observed;
      await trigger.click();
      await expect(dialog).toBeVisible();
      denyConfig(status);
      block = false;
      release();
      await expect(dialog).toHaveCount(0);
      await expect(trigger).toHaveCount(0);
      await expect(
        page.getByText("Configuration access unavailable.", { exact: false }),
      ).toBeVisible();
      denyConfig(200);
      await page
        .getByRole("button", { name: "Refresh configuration", exact: true })
        .click();
      await openSettingsGroup(page, "Gateway");
      await expect(trigger).toBeVisible();
      await expect(dialog).toHaveCount(0);
      await trigger.click();
      await expect(dialog).toBeVisible();
    });

for (const width of [1440, 390]) {
  test(`PostgreSQL policy and selected startup parameters stay distinct at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.addInitScript(() => {
      window.postgresCSP = [];
      document.addEventListener("securitypolicyviolation", (e) =>
        window.postgresCSP.push(e.violatedDirective),
      );
    });
    const { config, requests } = await fixture(page, {
      bootView: true,
      viewer: true,
      poolSettings: poolRows(),
      networkSettings: networkRows(),
      databaseSnapshot: databaseSettings(),
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
      exact: true,
    });
    const trigger = page.getByRole("button", {
      name: "Inspect database startup settings",
      exact: true,
    });
    const dialog = page.getByRole("dialog", {
      name: "Database startup settings",
      exact: true,
    });
    expect(
      await infra.evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    await expect(dialog).toHaveCount(0);
    await infra.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`postgres-collapsed-${width}.png`),
    });
    await trigger.click();
    await expect(dialog).toBeVisible();
    const close = dialog.getByRole("button", { name: "Close", exact: true }),
      content = dialog.getByLabel("Database settings rows", { exact: true });
    await expect(close).toBeFocused();
    const closeLines = () =>
      close.evaluate((el) => {
        const range = document.createRange();
        range.selectNodeContents(el);
        return range.getClientRects().length;
      });
    expect(await closeLines()).toBe(1);
    if (width === 390) {
      // "Database startup settings" fits beside the button at 390 px, so the
      // control enlarges the title until it fills the row, as the longer
      // PostgreSQL title did, and proves the button, not the title's length,
      // keeps one line.
      const title = dialog.getByRole("heading", { level: 2 });
      await title.evaluate((el) => (el.style.fontSize = "30px"));
      expect(await closeLines()).toBe(1);
      await close.evaluate((el) => (el.style.flexShrink = "1"));
      expect(await closeLines()).toBeGreaterThan(1);
      await close.evaluate((el) => el.style.removeProperty("flex-shrink"));
      await title.evaluate((el) => el.style.removeProperty("font-size"));
      expect(await closeLines()).toBe(1);
    }
    const themed = () =>
      close.evaluate((el) => {
        const s = getComputedStyle(el),
          d = getComputedStyle(el.closest("dialog"));
        return (
          s.color === d.color &&
          s.borderRadius !== "0px" &&
          s.backgroundColor !== "rgba(0, 0, 0, 0)"
        );
      });
    expect(await themed()).toBe(true);
    await close.evaluate((el) => el.classList.remove("secondary"));
    expect(await themed()).toBe(false);
    await close.evaluate((el) => el.classList.add("secondary"));
    expect(await themed()).toBe(true);
    const policy = dialog.getByRole("region", {
        name: "Configured database policy",
        exact: true,
      }),
      selected = dialog.getByRole("region", {
        name: "Selected client startup parameters",
        exact: true,
      });
    await expect(policy.getByRole("rowheader")).toHaveCount(12);
    await expect(selected.getByRole("rowheader")).toHaveCount(2);
    for (const [label, value, fallback, source] of [
      ["Maximum connection lifetime", "45m", "30m", "YAML"],
      ["Maximum idle time", "5m", "5m", "Default"],
      ["Pool maintenance interval", "1m", "1m", "YAML"],
      ["Connection timeout", "5s", "5s", "Default"],
      ["Acquire timeout", "3s", "2s", "YAML"],
      ["Startup timeout", "10s", "10s", "Default"],
      ["Migration timeout", "3m", "1m", "Environment"],
      ["Statement timeout fallback", "1.5ms", "60s", "YAML"],
      ["Idle transaction timeout fallback", "0s", "60s", "YAML"],
      ["TLS policy", "verify_full", "dsn", "YAML"],
      ["Apply migrations at startup", "false", "true", "Environment"],
      ["Request admission timeout", "5s", "2s", "YAML"],
    ]) {
      const cells = policy
        .getByRole("row", { name: new RegExp(`^${label}`) })
        .getByRole("cell");
      expect(
        (await cells.nth(0).textContent()).replace("Policy value", "").trim(),
      ).toBe(value);
      expect(
        (await cells.nth(1).textContent()).replace("Default", "").trim(),
      ).toBe(fallback);
      expect(
        (await cells.nth(2).textContent()).replace("Source", "").trim(),
      ).toBe(source);
    }
    for (const [label, value, source] of [
      ["Statement timeout", "1ms", "Typed policy"],
      ["Idle transaction timeout", "1m", "Connection setting"],
    ]) {
      const cells = selected
        .getByRole("row", { name: new RegExp(`^${label}`) })
        .getByRole("cell");
      expect(
        (await cells.nth(0).textContent()).replace("Selected value", "").trim(),
      ).toBe(value);
      expect(
        (await cells.nth(1).textContent()).replace("Source", "").trim(),
      ).toBe(source);
    }
    await expect(dialog).toContainText("not current session values");
    await expect(dialog).toContainText("not negotiated TLS");
    await expect(dialog.locator("input,select,textarea")).toHaveCount(0);
    await page.keyboard.press("Tab");
    await expect(content).toBeFocused();
    const helpButton = dialog.getByRole("button", { name: "More information" });
    await page.keyboard.press("Tab");
    await expect(helpButton).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(content).toBeFocused();
    expect(
      await content.evaluate((el) =>
        [
          { key: "Tab", ctrlKey: true },
          { key: "Tab", altKey: true },
          { key: "Tab", metaKey: true },
          { key: "ArrowDown" },
        ].map((o) =>
          el.dispatchEvent(
            new KeyboardEvent("keydown", {
              ...o,
              bubbles: true,
              cancelable: true,
            }),
          ),
        ),
      ),
    ).toEqual([true, true, true, true]);
    const box = await dialog.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.y).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    expect(box.y + box.height).toBeLessThanOrEqual(1000);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await policy.getByRole("rowheader").first().scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`postgres-policy-${width}.png`),
    });
    await selected.scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`postgres-selected-${width}.png`),
    });
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(trigger).toBeFocused();
    await trigger.click();
    await close.click();
    await expect(trigger).toBeFocused();
    // The existing network inspector retains its own data and dialog lifetime.
    await page
      .getByRole("button", { name: "Inspect startup settings", exact: true })
      .click();
    await expect(
      page
        .getByRole("dialog", { name: "Network startup settings", exact: true })
        .getByRole("rowheader"),
    ).toHaveCount(9);
    await expect(dialog).toHaveCount(0);
    await page.keyboard.press("Escape");
    config.features.boot_settings_view = false;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(trigger).toHaveCount(0);
    await expect(infra).toContainText("Pool 0–20");
    config.features.boot_settings_view = true;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(trigger).toBeVisible();
    await expect(dialog).toHaveCount(0);
    config.admin_role = "operator";
    await page.reload();
    await expect(trigger).toHaveCount(0);
    config.admin_role = "viewer";
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(trigger).toBeVisible();
    await expect(dialog).toHaveCount(0);
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => window.postgresCSP)).toEqual([]);
  });

  test(`PostgreSQL malformed and unopened snapshots never infer live state at ${width}`, async ({
    page,
  }, testInfo) => {
    // About 14 page loads in one test: 24-25 s of the 30 s default on a
    // 2-vCPU runner, and over it once. Slow triples the bound only.
    test.slow();
    await page.setViewportSize({ width, height: 1000 });
    const { config } = await fixture(page, {
      bootView: true,
      poolSettings: poolRows(),
      networkSettings: networkRows(),
      databaseSnapshot: databaseSettings(),
    });
    await navigate(page, "Settings & sources");
    const trigger = page.getByRole("button", {
        name: "Inspect database startup settings",
        exact: true,
      }),
      dialog = page.getByRole("dialog", {
        name: "Database startup settings",
        exact: true,
      });
    const unavailable = databaseSettings();
    unavailable.configured.forEach((r) => {
      r.value = null;
      r.source = null;
    });
    for (const r of Object.values(unavailable.session_defaults)) {
      r.value = null;
      r.source = null;
    }
    const variants = [undefined, {}, unavailable];
    for (const mutate of [
      (x) => (x.url = "PRIVATE_URL"),
      (x) => (x.configured[0].value = "PRIVATE_VALUE"),
      (x) => (x.configured[0].source = "environment"),
      (x) => (x.configured[0].default = "1m"),
      (x) => (x.configured[9].value = "PRIVATE_TLS"),
      (x) => (x.configured[7].value = "500us"),
      (x) => (x.session_defaults.statement_timeout.value = "1ns"),
      (x) => (x.session_defaults.statement_timeout.source = "PRIVATE_SOURCE"),
      (x) => (x.session_defaults.host = "PRIVATE_HOST"),
    ]) {
      const x = databaseSettings();
      mutate(x);
      variants.push(x);
    }
    for (const variant of variants) {
      config.infrastructure.database_settings = variant;
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await trigger.click();
      await expect(dialog).toBeVisible();
      await expect(
        dialog.getByRole("cell").filter({
          hasText:
            /^(?:(?:Policy value|Selected value|Source)\s*)?Unavailable$/,
        }),
      ).toHaveCount(28);
      await expect(dialog).not.toContainText(/PRIVATE_|https:\/\//);
      await expect(dialog.getByRole("rowheader")).toHaveCount(14);
      await page.keyboard.press("Escape");
    }
    await trigger.click();
    const close = dialog.getByRole("button", { name: "Close", exact: true }),
      content = dialog.getByLabel("Database settings rows", { exact: true });
    await close.evaluate((el) => (el.disabled = true));
    const helpButton = dialog.getByRole("button", { name: "More information" });
    await content.focus();
    await page.keyboard.press("Tab");
    await expect(helpButton).toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(content).toBeFocused();
    await close.evaluate((el) => (el.disabled = false));
    await page.screenshot({
      path: testInfo.outputPath(`postgres-unavailable-${width}.png`),
    });
    await page.keyboard.press("Escape");
    const partial = databaseSettings();
    partial.session_defaults.statement_timeout = { value: null, source: null };
    config.infrastructure.database_settings = partial;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await trigger.click();
    const selected = dialog.getByRole("region", {
      name: "Selected client startup parameters",
      exact: true,
    });
    const opaque = selected.getByRole("row", { name: /^Statement timeout/ });
    expect(
      (await opaque.getByRole("cell").nth(0).textContent())
        .replace("Selected value", "")
        .trim(),
    ).toBe("Unavailable");
    expect(
      (
        await selected
          .getByRole("row", { name: /^Idle transaction timeout/ })
          .getByRole("cell")
          .nth(1)
          .textContent()
      )
        .replace("Source", "")
        .trim(),
    ).toBe("Connection setting");
    await expect(
      dialog.getByRole("region", {
        name: "Configured database policy",
        exact: true,
      }),
    ).toContainText("1.5ms");
    await page.keyboard.press("Escape");
    config.infrastructure.database_settings = databaseSettings();
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await trigger.click();
    await expect(dialog).toContainText("Typed policy");
  });
}

for (const width of [1440, 390]) {
  test(`observed flag loss closes the PostgreSQL dialog without automatic reopening at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { config, permitMutation } = await fixture(page, {
      bootView: true,
      networkSettings: networkRows(),
      databaseSnapshot: databaseSettings(),
    });
    await navigate(page, "Settings & sources");
    const trigger = page.getByRole("button", {
        name: "Inspect database startup settings",
        exact: true,
      }),
      dialog = page.getByRole("dialog", {
        name: "Database startup settings",
        exact: true,
      });
    await trigger.click();
    // Native modal makes background controls inert. Close it before initiating
    // the real UI refresh; delay that GET to reopen while the response is pending.
    await page.keyboard.press("Escape");
    let release;
    const gate = new Promise((resolve) => (release = resolve));
    let entered;
    const observed = new Promise((resolve) => (entered = resolve));
    let block = true;
    await page.route("**/api/v1/admin/config{,?*}", async (route) => {
      if (block) {
        entered();
        await gate;
      }
      await route.fallback();
    });
    permitMutation(() => {
      config.features.boot_settings_view = false;
    });
    const action = (await featureRow(page, "skill registry")).getByRole(
      "button",
      { name: "Disable", exact: true },
    );
    await action.click();
    await observed;
    await trigger.click();
    await expect(dialog).toBeVisible();
    block = false;
    release();
    await expect(dialog).toHaveCount(0);
    await expect(trigger).toHaveCount(0);
    permitMutation(() => {
      config.features.boot_settings_view = true;
    });
    await (
      await featureRow(page, "skill registry")
    )
      .getByRole("button", { name: "Enable", exact: true })
      .click();
    await expect(trigger).toBeVisible();
    await expect(dialog).toHaveCount(0);
    await trigger.click();
    await expect(dialog).toBeVisible();
  });
}

for (const width of [1440, 390])
  for (const status of [401, 403])
    test(`observed configuration denial ${status} clears PostgreSQL dialog at ${width}`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 1000 });
      const { denyConfig } = await fixture(page, {
        bootView: true,
        networkSettings: networkRows(),
        databaseSnapshot: databaseSettings(),
      });
      await navigate(page, "Settings & sources");
      const trigger = page.getByRole("button", {
          name: "Inspect database startup settings",
          exact: true,
        }),
        dialog = page.getByRole("dialog", {
          name: "Database startup settings",
          exact: true,
        });
      let release;
      const gate = new Promise((resolve) => (release = resolve));
      let entered;
      const observed = new Promise((resolve) => (entered = resolve));
      let block = true;
      await page.route(
        "**/api/v1/admin/features/skill_registry",
        async (route) => {
          if (block) {
            entered();
            await gate;
          }
          await route.fallback();
        },
      );
      const action = (await featureRow(page, "skill registry")).getByRole(
        "button",
        { name: "Disable", exact: true },
      );
      await action.click();
      await observed;
      await trigger.click();
      await expect(dialog).toBeVisible();
      denyConfig(status);
      block = false;
      release();
      await expect(dialog).toHaveCount(0);
      await expect(trigger).toHaveCount(0);
      await expect(
        page.getByText("Configuration access unavailable.", { exact: false }),
      ).toBeVisible();
      denyConfig(200);
      await page
        .getByRole("button", { name: "Refresh configuration", exact: true })
        .click();
      await openSettingsGroup(page, "Gateway");
      await expect(trigger).toBeVisible();
      await expect(dialog).toHaveCount(0);
      await trigger.click();
      await expect(dialog).toBeVisible();
    });

for (const width of [1440, 390]) {
  test(`logging startup level stays inline with default and exact source at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await page.addInitScript(() => {
      window.loggingCSP = [];
      document.addEventListener("securitypolicyviolation", (e) =>
        window.loggingCSP.push(e.violatedDirective),
      );
    });
    const { config, requests } = await fixture(page, {
      viewer: true,
      bootView: true,
      poolSettings: poolRows(),
      networkSettings: networkRows(),
      databaseSnapshot: databaseSettings(),
      loggingSettings: loggingRows(),
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
      exact: true,
    });
    const row = infra
      .locator(".setting-row")
      .filter({ has: page.getByText("Structured logs", { exact: false }) });
    for (const [value, source, label] of [
      ["info", "default", "Default"],
      ["info", "yaml", "YAML"],
      ["error", "yaml", "YAML"],
      ["warn", "yaml", "YAML"],
    ]) {
      config.infrastructure.logging_settings = loggingRows(value, source);
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await expect(
        row.getByLabel("Applied logging level", { exact: true }),
      ).toHaveText(value);
      await expect(
        row.getByLabel("Logging level source", { exact: true }),
      ).toHaveText(label);
      await expect(
        row.getByLabel("Logging level default", { exact: true }),
      ).toHaveText("Default info");
      await expect(row).toContainText(
        "restart required; no payloads or credentials",
      );
      await expect(row).toContainText(
        "OTLP logs · Enabled · Configured · Default; traces · Enabled · Configured · Environment",
      );
      expect(
        await infra.evaluate((el) => el.getBoundingClientRect().height),
      ).toBeLessThan(panelHeightBudget(page));
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
    }
    await expect(editableControls(row)).toHaveCount(0);
    await expect(
      infra.getByRole("button", {
        name: "Inspect startup settings",
        exact: true,
      }),
    ).toHaveCount(1);
    await expect(
      infra.getByRole("button", {
        name: "Inspect database startup settings",
        exact: true,
      }),
    ).toHaveCount(1);
    await infra.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`logging-inline-${width}.png`),
    });
    config.features.boot_settings_view = false;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      row.getByLabel("Applied logging level", { exact: true }),
    ).toHaveCount(0);
    await expect(
      row.getByLabel("Logging level default", { exact: true }),
    ).toHaveCount(0);
    await expect(row).toContainText(
      "Level warn · request payloads and credentials are excluded.",
    );
    await expect(row).toContainText(
      "OTLP logs · Enabled · Configured · Default",
    );
    config.features.boot_settings_view = true;
    config.admin_role = "operator";
    await page.reload();
    await expect(
      page.getByLabel("Applied logging level", { exact: true }),
    ).toHaveCount(0);
    config.admin_role = "viewer";
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      row.getByLabel("Applied logging level", { exact: true }),
    ).toHaveText("warn");
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => window.loggingCSP)).toEqual([]);
  });

  test(`logging malformed and uncaptured metadata never falls back to legacy policy at ${width}`, async ({
    page,
  }, testInfo) => {
    // About 14 page loads in one test: 24-25 s of the 30 s default on a
    // 2-vCPU runner, and over it once. Slow triples the bound only.
    test.slow();
    await page.setViewportSize({ width, height: 1000 });
    const { config } = await fixture(page, {
      bootView: true,
      loggingSettings: loggingRows(),
    });
    config.infrastructure.logging.level = "error";
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
        name: "Infrastructure configuration",
        exact: true,
      }),
      row = infra
        .locator(".setting-row")
        .filter({ has: page.getByText("Structured logs", { exact: false }) });
    const variants = [
      undefined,
      [],
      loggingRows(null, null),
      [...loggingRows(), ...loggingRows()],
    ];
    for (const change of [
      { key: "logging.format" },
      { value: "PRIVATE_LEVEL" },
      { source: "environment" },
      { source: "PRIVATE_SOURCE" },
      { value: "warn", source: "default" },
      { value: "info", source: null },
      { default: "warn" },
      { restart_required: false },
      { env: "PRIVATE_ENV" },
      { url: "https://PRIVATE_URL" },
    ]) {
      const x = loggingRows();
      Object.assign(x[0], change);
      variants.push(x);
    }
    for (const value of variants) {
      config.infrastructure.logging_settings = value;
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await expect(
        row.getByLabel("Logging level and source", { exact: true }),
      ).toHaveText("Unavailable");
      await expect(
        row.getByLabel("Applied logging level", { exact: true }),
      ).toHaveCount(0);
      await expect(
        row.getByLabel("Logging level default", { exact: true }),
      ).toHaveText("Default info");
      await expect(row).not.toContainText(/PRIVATE_|error|https:\/\//);
      await expect(row).toContainText(
        "OTLP logs · Enabled · Configured · Default",
      );
      expect(
        await infra.evaluate((el) => el.getBoundingClientRect().height),
      ).toBeLessThan(panelHeightBudget(page));
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
    }
    await infra.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`logging-unavailable-${width}.png`),
    });
    config.infrastructure.logging_settings = loggingRows("info", "yaml");
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      row.getByLabel("Applied logging level", { exact: true }),
    ).toHaveText("info");
    await expect(
      row.getByLabel("Logging level source", { exact: true }),
    ).toHaveText("YAML");
  });
}

for (const width of [1440, 390]) {
  test(`observed flag loss hides logging metadata and keeps legacy display at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { config, permitMutation } = await fixture(page, {
      bootView: true,
      networkSettings: networkRows(),
      databaseSnapshot: databaseSettings(),
      loggingSettings: loggingRows(),
    });
    await navigate(page, "Settings & sources");
    const value = page.getByLabel("Applied logging level", { exact: true });
    await expect(value).toHaveText("warn");
    let release;
    const gate = new Promise((resolve) => (release = resolve));
    let entered;
    const observed = new Promise((resolve) => (entered = resolve));
    let block = true;
    await page.route("**/api/v1/admin/config{,?*}", async (route) => {
      if (block) {
        entered();
        await gate;
      }
      await route.fallback();
    });
    permitMutation(() => {
      config.features.boot_settings_view = false;
    });
    const action = (await featureRow(page, "skill registry")).getByRole(
      "button",
      { name: "Disable", exact: true },
    );
    await action.click();
    await observed;
    await expect(value).toHaveText("warn");
    block = false;
    release();
    await expect(value).toHaveCount(0);
    await expect(
      page.getByLabel("Logging level default", { exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByText(
        "Level warn · request payloads and credentials are excluded.",
        { exact: true },
      ),
    ).toBeVisible();
    permitMutation(() => {
      config.features.boot_settings_view = true;
    });
    await (
      await featureRow(page, "skill registry")
    )
      .getByRole("button", { name: "Enable", exact: true })
      .click();
    await expect(value).toHaveText("warn");
  });
}

for (const width of [1440, 390])
  for (const status of [401, 403])
    test(`observed configuration denial ${status} clears logging metadata at ${width}`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 1000 });
      const { denyConfig } = await fixture(page, {
        bootView: true,
        networkSettings: networkRows(),
        loggingSettings: loggingRows(),
      });
      await navigate(page, "Settings & sources");
      const value = page.getByLabel("Applied logging level", { exact: true });
      await expect(value).toHaveText("warn");
      let release;
      const gate = new Promise((resolve) => (release = resolve));
      let entered;
      const observed = new Promise((resolve) => (entered = resolve));
      let block = true;
      await page.route(
        "**/api/v1/admin/features/skill_registry",
        async (route) => {
          if (block) {
            entered();
            await gate;
          }
          await route.fallback();
        },
      );
      const action = (await featureRow(page, "skill registry")).getByRole(
        "button",
        { name: "Disable", exact: true },
      );
      await action.click();
      await observed;
      await expect(value).toHaveText("warn");
      denyConfig(status);
      block = false;
      release();
      await expect(value).toHaveCount(0);
      await expect(
        page.getByText("Configuration access unavailable.", { exact: false }),
      ).toBeVisible();
      denyConfig(200);
      await page
        .getByRole("button", { name: "Refresh configuration", exact: true })
        .click();
      await openSettingsGroup(page, "Gateway");
      await expect(value).toHaveText("warn");
    });

for (const width of [1440, 390]) {
  test(`cache safe reader stays outside the unchanged infrastructure panel at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const rows = (installed) =>
      [
        ["timeout", "250ms"],
        ["max_entries", "256"],
        ["max_bytes", "33554432"],
        ["max_response_bytes", "65536"],
        ["max_concurrency", "16"],
      ].map(([key, value], index) => ({
        key: `cache_backend.${key}`,
        group: "cache",
        value: installed && (index === 0 || index === 4) ? null : value,
        default: value,
        source: installed && (index === 0 || index === 4) ? null : "default",
        restart_required: true,
        applicable: index !== 0 && index !== 4,
      }));
    const { requests } = await fixture(page, {
      viewer: true,
      cacheEnabled: false,
      bootView: true,
      cacheSettings: {
        configured: { backend: "memory", settings: rows(false) },
        process: {
          backend: "memory",
          enabled: false,
          state: "constructed",
          settings: rows(true),
        },
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    expect(
      await infra.evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    const safe = page.getByLabel("Safe response cache policy");
    await expect(safe).toContainText("Configured policy");
    await expect(safe).toContainText("Disabled by flags");
    expect(
      await safe.evaluate((el) => el.closest(".infrastructure-panel") === null),
    ).toBe(true);
    await expect(
      page.getByRole("button", { name: "Test and save", exact: true }),
    ).toHaveCount(0);
    expect(
      requests.filter(
        (request) =>
          request.path === "/cache-backend" || request.path === "/cache",
      ),
    ).toHaveLength(0);
  });
}

for (const width of [1440, 390]) {
  test(`typed network registry V2 uses explicit metadata negotiation at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await fixture(page, {
      viewer: true,
      bootView: true,
      networkSettings: networkRows(),
      catalog: structuredClone(parameterCatalog),
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
      exact: true,
    });
    await infra
      .locator(".network-settings-heading")
      .getByRole("button", { name: "Inspect startup settings", exact: true })
      .click();
    const dialog = page.getByRole("dialog", {
      name: "Network startup settings",
      exact: true,
    });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole("rowheader")).toHaveCount(9);
    await expect(dialog).toContainText("Applied range: 100ms–30m");
    await expect(dialog).toContainText("YAML 0 uses the default");
    await expect(dialog).toContainText("Boolean: false or true");
    await expect(
      dialog.getByRole("row", { name: /Total idle connections/ }),
    ).toContainText("1024");
    await expect(
      dialog.getByRole("row", { name: /Admission wait/ }),
    ).toContainText("0s");
    expect(
      await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth),
    ).toBe(true);
    const reads = requests.filter((r) => r.path === "/config");
    expect(reads.length).toBeGreaterThan(0);
    expect(
      reads.every(
        (r) =>
          r.method === "GET" &&
          JSON.stringify(r.catalogVersions) ===
            JSON.stringify([consoleCatalogVersion]),
      ),
    ).toBe(true);
    await page.screenshot({
      path: testInfo.outputPath(`network-registry-v2-${width}.png`),
    });
    const last = dialog.getByRole("row", { name: /IPv4 TCP first hop/ });
    await last.scrollIntoViewIfNeeded();
    await expect(last).toBeVisible();
    await expect(last).toContainText("false");
    await expect(
      dialog.getByRole("row", { name: /Total idle connections/ }),
    ).toContainText("YAML 0 uses the default");
    await page.screenshot({
      path: testInfo.outputPath(`network-registry-v2-bottom-${width}.png`),
    });
    await dialog.getByRole("button", { name: "Close", exact: true }).click();
    await expect(dialog).not.toBeVisible();
  });
  test(`V1 compatibility and malformed V2 cannot replace network bounds at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const legacy = {
      version: 1,
      parameters: structuredClone(parameterCatalog.parameters.slice(0, 5)),
    };
    const { config, permitMutation, requests } = await fixture(page, {
      bootView: true,
      networkSettings: networkRows(),
      catalog: legacy,
    });
    await navigate(page, "Settings & sources");
    const trigger = page
      .locator(".network-settings-heading")
      .getByRole("button", { name: "Inspect startup settings", exact: true });
    await trigger.click();
    let dialog = page.getByRole("dialog", {
      name: "Network startup settings",
      exact: true,
    });
    await expect(
      dialog.getByRole("row", { name: /Default operation timeout/ }),
    ).toContainText("45s");
    await dialog.getByRole("button", { name: "Close", exact: true }).click();
    const bad = structuredClone(parameterCatalog);
    bad.parameters[5].maximum = "24h";
    bad.parameters[5].private = "PRIVATE_REGISTRY_CANARY";
    permitMutation(() => {
      config.infrastructure.parameter_catalog = bad;
    });
    await (
      await featureRow(page, "skill registry")
    )
      .getByRole("button", { name: "Disable", exact: true })
      .click();
    await expect(
      (await featureRow(page, "skill registry")).getByRole("button", {
        name: "Enable",
        exact: true,
      }),
    ).toBeVisible();
    expect(
      requests
        .filter((r) => r.path === "/config")
        .every(
          (r) =>
            JSON.stringify(r.catalogVersions) ===
            JSON.stringify([consoleCatalogVersion]),
        ),
    ).toBe(true);
    await trigger.click();
    dialog = page.getByRole("dialog", {
      name: "Network startup settings",
      exact: true,
    });
    await expect(dialog).toContainText("Unavailable");
    await expect(dialog).not.toContainText("45s");
    await expect(dialog).not.toContainText("24h");
    await expect(page.locator("body")).not.toContainText(
      "PRIVATE_REGISTRY_CANARY",
    );
  });
}

for (const width of [1440, 390]) {
  test(`pool registry keeps V2 fetch compatibility and rejects poisoned V3 at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const legacy = {
      version: 2,
      parameters: structuredClone(parameterCatalog.parameters.slice(0, 14)),
    };
    const { config, requests } = await fixture(page, {
      viewer: true,
      poolSettings: poolRows(),
      catalog: legacy,
      bootView: true,
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
      exact: true,
    });
    await expect(infra).toContainText("Pool limits 0–10");
    await expect(infra).toContainText("defaults 1–10");
    expect(requests.filter((r) => r.path === "/config")).toHaveLength(1);
    expect(requests.find((r) => r.path === "/config").catalogVersions).toEqual([
      consoleCatalogVersion,
    ]);
    config.infrastructure.parameter_catalog = structuredClone(parameterCatalog);
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(infra).toContainText("Pool limits 0–10");
    await expect(
      infra.getByLabel("HTTP connection ceiling", { exact: true }),
    ).toContainText("No extra connection ceiling");
    expect(
      await infra.evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await infra.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`pool-registry-V3-${width}.png`),
    });
    config.infrastructure.parameter_catalog.parameters[14].zero_is_default = true;
    config.infrastructure.parameter_catalog.parameters[15].maximum =
      "PRIVATE_CANARY";
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(infra).toContainText("Pool limits Unavailable–Unavailable");
    await expect(
      infra.getByLabel("HTTP connection ceiling", { exact: true }),
    ).toContainText("Unavailable");
    await expect(page.locator("body")).not.toContainText("PRIVATE_CANARY");
    config.infrastructure.parameter_catalog = legacy;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(infra).toContainText("Pool limits 0–10");
    expect(
      requests
        .filter((r) => r.path === "/config")
        .every(
          (r) =>
            JSON.stringify(r.catalogVersions) ===
            JSON.stringify([consoleCatalogVersion]),
        ),
    ).toBe(true);
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
  });
}

for (const width of [1440, 390]) {
  test(`PostgreSQL registry V4 keeps V2 fetch and refuses poisoned zero metadata at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const legacy = {
      version: 2,
      parameters: structuredClone(parameterCatalog.parameters.slice(0, 14)),
    };
    const pg = databaseSettings();
    Object.assign(pg.configured[7], { value: "1.5ms", source: "yaml" });
    Object.assign(pg.configured[8], { value: "0s", source: "yaml" });
    pg.session_defaults.statement_timeout = { value: "1ms", source: "policy" };
    pg.session_defaults.idle_in_transaction_timeout = {
      value: "0s",
      source: "policy",
    };
    const { config, requests } = await fixture(page, {
      viewer: true,
      bootView: true,
      databaseSnapshot: pg,
      catalog: legacy,
    });
    await navigate(page, "Settings & sources");
    const trigger = page.getByRole("button", {
      name: "Inspect database startup settings",
      exact: true,
    });
    await trigger.click();
    const dialog = page.getByRole("dialog", {
      name: "Database startup settings",
      exact: true,
    });
    await expect(dialog).toBeVisible();
    await expect(
      dialog.getByRole("row", { name: /Statement timeout fallback/ }),
    ).toContainText("1.5ms");
    await expect(
      dialog.getByRole("row", { name: /Statement timeout fallback/ }),
    ).toContainText("60s");
    await expect(
      dialog.getByRole("row", { name: /Idle transaction timeout fallback/ }),
    ).toContainText("0s");
    expect(requests.filter((r) => r.path === "/config")).toHaveLength(1);
    expect(requests.find((r) => r.path === "/config").catalogVersions).toEqual([
      consoleCatalogVersion,
    ]);
    await dialog.getByRole("button", { name: "Close", exact: true }).click();
    config.infrastructure.parameter_catalog = structuredClone(parameterCatalog);
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await trigger.click();
    await expect(
      dialog.getByRole("row", { name: /Statement timeout fallback/ }),
    ).toContainText("1.5ms");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await dialog
      .getByRole("row", { name: /Statement timeout fallback/ })
      .scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`postgres-registry-V4-${width}.png`),
    });
    await dialog.getByRole("button", { name: "Close", exact: true }).click();
    config.infrastructure.parameter_catalog.parameters[24].zero_is_unlimited = false;
    config.infrastructure.parameter_catalog.parameters[24].default =
      "PRIVATE_CANARY";
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await trigger.click();
    await expect(
      dialog.getByRole("row", { name: /Statement timeout fallback/ }),
    ).toContainText("Unavailable");
    await expect(page.locator("body")).not.toContainText("PRIVATE_CANARY");
    await dialog.getByRole("button", { name: "Close", exact: true }).click();
    config.infrastructure.parameter_catalog = legacy;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await trigger.click();
    await expect(
      dialog.getByRole("row", { name: /Statement timeout fallback/ }),
    ).toContainText("1.5ms");
    expect(
      requests
        .filter((r) => r.path === "/config")
        .every(
          (r) =>
            JSON.stringify(r.catalogVersions) ===
            JSON.stringify([consoleCatalogVersion]),
        ),
    ).toBe(true);
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
  });
}

for (const width of [1440, 390]) {
  test(`V5 admission constraints preserve legacy summary and derived zero at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const { config, requests } = await fixture(page, {
      viewer: true,
      bootView: false,
      networkOverrides: { max_relay_streams: 0 },
    });
    config.infrastructure.network.admission_sources.max_relay_streams =
      "derived";
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
      exact: true,
    });
    await expect(infra).toContainText("Admission 512 concurrent");
    await expect(infra).toContainText("Relay room 0");
    await expect(infra).toContainText("No detached relay capacity");
    config.features.boot_settings_view = true;
    config.infrastructure.pool_settings = poolRows();
    Object.assign(config.infrastructure.pool_settings[0], {
      value: "512",
      source: "yaml",
    });
    config.infrastructure.parameter_catalog = structuredClone(parameterCatalog);
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(infra).toContainText("Relay room 0");
    expect(
      await infra.evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(panelHeightBudget(page));
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await infra.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`admission-registry-V5-${width}.png`),
    });
    config.infrastructure.parameter_catalog.parameters[26].fallback =
      "PRIVATE_CANARY";
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(infra).toContainText("Admission Unavailable concurrent");
    await expect(infra).toContainText("Relay room Unavailable");
    await expect(infra).not.toContainText("No detached relay capacity");
    await expect(infra).toContainText("Operation 2m0s");
    await expect(page.locator("body")).not.toContainText("PRIVATE_CANARY");
    config.infrastructure.parameter_catalog = {
      version: 2,
      parameters: structuredClone(parameterCatalog.parameters.slice(0, 14)),
    };
    config.infrastructure.network.admission_sources.max_relay_streams = "yaml";
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(infra).toContainText("Relay room Unavailable");
    await expect(infra).not.toContainText("No detached relay capacity");
    config.infrastructure.network.admission_sources.max_relay_streams =
      "derived";
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(infra).toContainText("Relay room 0");
    expect(
      requests
        .filter((r) => r.path === "/config")
        .every(
          (r) =>
            JSON.stringify(r.catalogVersions) ===
            JSON.stringify([consoleCatalogVersion]),
        ),
    ).toBe(true);
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
  });
}

test("V8 poisoned logging enum cannot replace trusted capture constraints", async ({
  page,
}) => {
  const { config, requests } = await fixture(page, {
    bootView: true,
    loggingSettings: loggingRows(),
    catalog: structuredClone(parameterCatalog),
  });
  await navigate(page, "Settings & sources");
  const value = page.getByLabel("Applied logging level", { exact: true });
  await expect(value).toHaveText("warn");
  config.infrastructure.parameter_catalog.parameters[65].values.push(
    "PRIVATE_ENUM",
  );
  await page.reload();
  await navigate(page, "Settings & sources");
  await expect(
    page.getByLabel("Logging level and source", { exact: true }),
  ).toHaveText("Unavailable");
  await expect(value).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("PRIVATE_ENUM");
  expect(
    requests
      .filter((r) => r.path === "/config")
      .every(
        (r) =>
          JSON.stringify(r.catalogVersions) ===
          JSON.stringify([consoleCatalogVersion]),
      ),
  ).toBe(true);
});

test("V9 TLS schema poisoning clears configured TLS without changing the twelve-row inspector", async ({
  page,
}) => {
  const { config } = await fixture(page, {
    bootView: true,
    poolSettings: poolRows(),
    networkSettings: networkRows(),
    databaseSnapshot: databaseSettings(),
    catalog: structuredClone(parameterCatalog),
  });
  await navigate(page, "Settings & sources");
  const trigger = page.getByRole("button", {
    name: "Inspect database startup settings",
    exact: true,
  });
  const dialog = page.getByRole("dialog", {
    name: "Database startup settings",
    exact: true,
  });
  await trigger.click();
  await expect(dialog.getByRole("row", { name: /TLS policy/ })).toContainText(
    "verify_full",
  );
  await expect(
    dialog
      .getByRole("region", {
        name: "Configured database policy",
        exact: true,
      })
      .getByRole("row"),
  ).toHaveCount(13);
  await dialog.getByRole("button", { name: "Close", exact: true }).click();
  config.infrastructure.parameter_catalog.parameters[82].values.push(
    "PRIVATE_TLS_CANARY",
  );
  await page.reload();
  await navigate(page, "Settings & sources");
  await trigger.click();
  await expect(dialog.getByRole("row", { name: /TLS policy/ })).toContainText(
    "Unavailable",
  );
  await expect(page.locator("body")).not.toContainText("PRIVATE_TLS_CANARY");
});

for (const width of [1440, 390])
  test(`console sign-in row shows admin.token_login and known methods at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await fixture(page, {
      viewer: true,
      consoleLogin: {
        token_login: false,
        source: "yaml",
        default: true,
        restart_required: true,
        methods: ["personal_token", "oidc", "toString", "<b>x</b>"],
        token_bearer: true,
        token_bearer_source: "yaml",
        token_bearer_default: false,
        login_lockout: {
          enabled: true,
          max_failures: 5,
          window: "10m0s",
          lockout: "1h0m0s",
          source: "yaml",
        },
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(
      infra.getByLabel("Shared token login", { exact: true }),
    ).toHaveText("Disabled");
    await expect(infra.getByLabel("Shared token login source")).toHaveText(
      "YAML",
    );
    await expect(infra.getByLabel("Console sign-in methods")).toHaveText(
      "Methods: personal tokens, OIDC",
    );
    await expect(infra.getByLabel("Shared token Bearer API")).toHaveText(
      "Admin API Bearer with the shared token: Enabled (YAML)",
    );
    await expect(infra.getByLabel("Console sign-in lockout")).toHaveText(
      "Lockout after failed token sign-ins: 5 failures in 10m0s lock the address for 1h0m0s (YAML)",
    );
    await expect(infra).toContainText("restart required");
    await expect(infra).not.toContainText("toString");
    await expect(editableControls(infra)).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });

test("older gateway without the admin object shows no sign-in row", async ({
  page,
}) => {
  await fixture(page);
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra).toContainText("Structured logs");
  await expect(infra).not.toContainText("Console sign-in");
});

test("console sign-in row before token_bearer shows it as unavailable", async ({
  page,
}) => {
  await fixture(page, {
    consoleLogin: {
      token_login: true,
      source: "default",
      default: true,
      restart_required: true,
      methods: ["token"],
    },
  });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByLabel("Shared token Bearer API")).toHaveText(
    "Admin API Bearer with the shared token: Unavailable (Unavailable)",
  );
  await expect(
    infra.getByLabel("Shared token login", { exact: true }),
  ).toHaveText("Enabled");
  // A gateway before admin.login_lockout shows no lockout line.
  await expect(infra.getByLabel("Console sign-in lockout")).toHaveCount(0);
});

const sharedTokenLogin = {
  token_login: true,
  source: "default",
  default: true,
  restart_required: true,
  methods: ["token"],
  token_bearer: false,
  token_bearer_source: "default",
  token_bearer_default: false,
};

for (const [name, listen, address, source] of [
  [
    "from the platform's PORT",
    { address: ":10000", source: "environment" },
    ":10000",
    "Environment",
  ],
  ["from the YAML", { address: ":8080", source: "yaml" }, ":8080", "YAML"],
  [
    "before a listener was captured",
    { address: null, source: null },
    "Unavailable",
    "Unavailable",
  ],
  [
    "with a source this console does not know",
    { address: ":8080", source: "console" },
    ":8080",
    "Unavailable",
  ],
])
  test(`listen address row ${name}`, async ({ page }) => {
    await fixture(page, {
      listen: { ...listen, default: ":8080", restart_required: true },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(
      infra.getByLabel("Listen address", { exact: true }),
    ).toHaveText(address);
    await expect(infra.getByLabel("Listen address source")).toHaveText(source);
    await expect(infra).toContainText(
      "the PORT environment variable replaces its port",
    );
  });

test("older gateway without the listen object shows no listen row", async ({
  page,
}) => {
  await fixture(page);
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra).toContainText("Structured logs");
  await expect(infra.getByLabel("Listen address", { exact: true })).toHaveCount(
    0,
  );
});

for (const [name, admin, text] of [
  [
    "required by the environment",
    { allow_insecure_http: false, allow_insecure_http_source: "environment" },
    "Console cookies: Always Secure (HTTPS required) (Environment)",
  ],
  [
    "left to the YAML default",
    { allow_insecure_http: true, allow_insecure_http_source: "yaml" },
    "Console cookies: Secure only for requests that arrived over HTTPS (plain HTTP allowed) (YAML)",
  ],
])
  test(`console cookie line ${name}`, async ({ page }) => {
    await fixture(page, { consoleLogin: { ...sharedTokenLogin, ...admin } });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(
      infra.getByLabel("Console cookies over plain HTTP"),
    ).toHaveText(text);
  });

test("a gateway before the cookie setting shows no cookie line", async ({
  page,
}) => {
  await fixture(page, { consoleLogin: sharedTokenLogin });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByLabel("Shared token Bearer API")).toBeVisible();
  await expect(infra.getByLabel("Console cookies over plain HTTP")).toHaveCount(
    0,
  );
});

test("console sign-in lockout turned off reads Disabled", async ({ page }) => {
  await fixture(page, {
    consoleLogin: {
      token_login: true,
      source: "default",
      default: true,
      restart_required: true,
      methods: ["token"],
      token_bearer: false,
      token_bearer_source: "default",
      token_bearer_default: false,
      login_lockout: {
        enabled: false,
        max_failures: 0,
        window: "10m0s",
        lockout: "15m0s",
        source: "yaml",
      },
    },
  });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByLabel("Console sign-in lockout")).toHaveText(
    "Lockout after failed token sign-ins: Disabled (YAML)",
  );
});

for (const width of [1440, 390])
  test(`request audit events row shows logging.request_events at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await fixture(page, {
      viewer: true,
      requestEvents: {
        destination: "stdout",
        source: "yaml",
        default: "off",
        restart_required: true,
        active: true,
        schema_version: 1,
        queue_capacity: 4096,
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(infra.getByLabel("Request events destination")).toHaveText(
      "stdout",
    );
    await expect(infra.getByLabel("Request events source")).toHaveText("YAML");
    await expect(infra.getByLabel("Request events writer")).toHaveText(
      "Writer active in this process · gateway.request schema v1",
    );
    await expect(infra).toContainText("logging.request_events · default off");
    await expect(editableControls(infra)).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });

test("request audit events off shows the default and no writer", async ({
  page,
}) => {
  await fixture(page, {
    requestEvents: {
      destination: "off",
      source: "default",
      default: "off",
      restart_required: true,
      active: false,
      schema_version: 1,
      queue_capacity: 4096,
    },
  });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByLabel("Request events destination")).toHaveText(
    "Off",
  );
  await expect(infra.getByLabel("Request events source")).toHaveText("Default");
  await expect(infra.getByLabel("Request events writer")).toHaveText(
    "No writer in this process · gateway.request schema v1",
  );
});

test("request audit events row never echoes malformed values", async ({
  page,
}) => {
  await fixture(page, {
    requestEvents: {
      destination: "<b>file</b>",
      source: "toString",
      active: "yes",
      schema_version: "1",
    },
  });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByLabel("Request events destination")).toHaveText(
    "Unavailable",
  );
  await expect(infra.getByLabel("Request events source")).toHaveText(
    "Unavailable",
  );
  await expect(infra.getByLabel("Request events writer")).toHaveText(
    "No writer in this process",
  );
  await expect(infra).not.toContainText("<b>");
});

for (const width of [1440, 390])
  test(`log writes row shows logging.write_mode at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await fixture(page, {
      viewer: true,
      logWrites: {
        mode: "async",
        source: "default",
        default: "async",
        restart_required: true,
        active: true,
        queue_capacity: 1024,
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(
      infra.getByLabel("Log write mode", { exact: true }),
    ).toHaveText("Asynchronous");
    await expect(infra.getByLabel("Log write mode source")).toHaveText(
      "Default",
    );
    await expect(infra.getByLabel("Log write queue")).toHaveText(
      "Queue active in this process · 1024 records",
    );
    await expect(infra).toContainText("logging.write_mode · default async");
    await expect(editableControls(infra)).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });

test("log writes sync from YAML shows no queue", async ({ page }) => {
  await fixture(page, {
    logWrites: {
      mode: "sync",
      source: "yaml",
      default: "async",
      restart_required: true,
      active: false,
      queue_capacity: 1024,
    },
  });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByLabel("Log write mode", { exact: true })).toHaveText(
    "Synchronous",
  );
  await expect(infra.getByLabel("Log write mode source")).toHaveText("YAML");
  await expect(infra.getByLabel("Log write queue")).toHaveText(
    "Written on the logging goroutine in this process",
  );
});

test("log writes row never echoes malformed values", async ({ page }) => {
  await fixture(page, {
    logWrites: {
      mode: "<b>buffered</b>",
      source: "toString",
      active: "yes",
      queue_capacity: "1024",
    },
  });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByLabel("Log write mode", { exact: true })).toHaveText(
    "Unavailable",
  );
  await expect(infra.getByLabel("Log write mode source")).toHaveText(
    "Unavailable",
  );
  await expect(infra.getByLabel("Log write queue")).toHaveText(
    "Written on the logging goroutine in this process",
  );
  await expect(infra).not.toContainText("<b>");
});

test("response headers are edited at run time, with their sources", async ({
  page,
}) => {
  const parts = {
    provider_rate_limits: false,
    attempts: false,
    served_target: false,
    cost: false,
    stream_cost: false,
    body_cost: false,
    quota_remaining: false,
  };
  const sourced = (source) =>
    Object.fromEntries(Object.keys(parts).map((k) => [k, source]));
  let view = {
    version: 7,
    response_headers: parts,
    override: null,
    yaml: parts,
    sources: sourced("default"),
    restart_required: false,
    applies_to: "next_request",
  };
  const sent = [];
  await fixture(page);
  await page.route(
    "**/api/v1/admin/response-headers/settings",
    async (route) => {
      const request = route.request();
      if (request.method() === "GET") return route.fulfill({ json: view });
      const body = request.postDataJSON();
      sent.push({
        method: request.method(),
        csrf: request.headers()["x-csrf-token"],
        body,
      });
      view =
        request.method() === "PUT"
          ? {
              ...view,
              version: 8,
              response_headers: body.response_headers,
              override: body.response_headers,
              sources: sourced("console"),
            }
          : {
              ...view,
              version: 9,
              response_headers: parts,
              override: null,
              sources: sourced("default"),
            };
      return route.fulfill({ status: 204 });
    },
  );
  await navigate(page, "Settings & sources");
  const form = page.getByRole("form", { name: "Response header settings" });
  await expect(form).toContainText("YAML server.response_headers block");
  await expect(
    form.getByRole("button", { name: "Revert to YAML" }),
  ).toHaveCount(0);
  await form
    .getByLabel("Quota remaining (X-Gateway-Quota-Remaining-*)")
    .check();
  await form.getByRole("button", { name: "Save" }).click();
  await expect(form.getByRole("status")).toHaveText(
    "Saved; applies from the next request.",
  );
  expect(sent[0]).toEqual({
    method: "PUT",
    csrf: "synthetic-csrf",
    body: { version: 7, response_headers: { ...parts, quota_remaining: true } },
  });
  await expect(form).toContainText("console override");
  await expect(
    form.getByLabel("Quota remaining (X-Gateway-Quota-Remaining-*)"),
  ).toBeChecked();
  await form.getByRole("button", { name: "Revert to YAML" }).click();
  await expect(form.getByRole("status")).toHaveText("Reverted to YAML.");
  expect(sent[1]).toEqual({
    method: "DELETE",
    csrf: "synthetic-csrf",
    body: { version: 8 },
  });
  await expect(form).toContainText("YAML server.response_headers block");
});

test("older gateway without log_writes shows no log writes row", async ({
  page,
}) => {
  await fixture(page);
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByLabel("Log write mode", { exact: true })).toHaveCount(
    0,
  );
});

for (const width of [1440, 390])
  test(`inference HTTP row shows the request body limits at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await fixture(page, {
      inferenceHttp: {
        restart_required: true,
        request_body: {
          chat_mib: 4,
          other_mib: 4,
          source: "yaml",
          min_mib: 1,
          max_mib: 64,
        },
        response_headers: {
          provider_rate_limits: true,
          attempts: false,
          served_target: true,
          cost: true,
          quota_remaining: true,
        },
        cors: {
          enabled: true,
          allowed_origins: [
            "https://app.example.com",
            "https://admin.example.com",
            "http://localhost:5173",
            "https://four.example.com",
          ],
          allowed_headers: ["Authorization"],
          max_age: "10m0s",
          allow_credentials: true,
        },
        client_keepalive: {
          interval: "15s",
          source: "yaml",
          min: "1s",
          max: "5m0s",
        },
      },
    });
    await navigate(page, "Settings & sources");
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    await expect(infra.getByLabel("Request body limits")).toHaveText(
      "Request body 4 MiB chat · 4 MiB other routes · YAML. network.max_request_body_mib; aliases can set their own 1 MiB–64 MiB.",
    );
    await expect(infra.getByLabel("Stream keepalive")).toHaveText(
      "Stream keepalive every 15s of silence · YAML. network.client_keepalive_interval, 1s–5m0s.",
    );
    await expect(infra.getByLabel("Response headers")).toHaveText(
      "Response headers: provider rate limits, served model, cost, quota remaining. server.response_headers; each part is off by default and edited below.",
    );
    await expect(infra.getByLabel("CORS", { exact: true })).toHaveText(
      "CORS for https://app.example.com, https://admin.example.com, http://localhost:5173 +1 more · headers Authorization · preflight cache 10m0s · credentials. server.cors; inference API only, never the console.",
    );
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });

test("inference HTTP row never echoes malformed values", async ({ page }) => {
  await fixture(page, {
    inferenceHttp: {
      restart_required: true,
      request_body: {
        chat_mib: "<b>4</b>",
        other_mib: null,
        source: "toString",
        min_mib: 1,
        max_mib: 64,
      },
      cors: {
        enabled: true,
        allowed_origins: ["<b>x</b>", 7],
        allowed_headers: [],
        max_age: "<i>",
        allow_credentials: "yes",
      },
      response_headers: {
        provider_rate_limits: "yes",
        attempts: null,
        served_target: false,
        cost: 1,
      },
      client_keepalive: {
        interval: "<i>1s</i>",
        source: "yaml",
        min: "1s",
        max: "5m0s",
      },
    },
  });
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra.getByLabel("Request body limits")).toContainText(
    "Request body Unavailable chat · Unavailable other routes · Unavailable.",
  );
  await expect(infra.getByLabel("Stream keepalive")).toContainText(
    "Stream keepalive every Unavailable of silence",
  );
  await expect(infra.getByLabel("Response headers")).toContainText(
    "Response headers: none.",
  );
  await expect(infra.getByLabel("CORS", { exact: true })).toContainText(
    "CORS for Unavailable · headers none · preflight cache Unavailable.",
  );
  await expect(infra).not.toContainText("<b>");
  await expect(infra).not.toContainText("<i>");
});

test("older gateway without request_events shows no audit events row", async ({
  page,
}) => {
  await fixture(page);
  await navigate(page, "Settings & sources");
  const infra = page.getByRole("region", {
    name: "Infrastructure configuration",
  });
  await expect(infra).toContainText("Structured logs");
  await expect(infra).not.toContainText("Request audit events");
  await expect(infra).not.toContainText("Inference HTTP");
});
