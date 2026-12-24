import { test, expect, endsOnPlantedDefect } from "./audited.mjs";
import { fixtures, openSettingsGroup, openFlagGroup } from "./fixtures.mjs";
import fs from "node:fs";

// The parameter catalog version the console asks /config for (getConfig in
// web/src/api.ts). Registry metadata is negotiated explicitly with it.
const consoleCatalogVersion = /parameter_catalog_version=(\d+)/.exec(
  fs.readFileSync(new URL("../../src/api.ts", import.meta.url), "utf8"),
)[1];
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { scrollBelow } from "./page-scroll.mjs";

const rows = () => [
  {
    key: "server.read_timeout",
    group: "server",
    value: "45s",
    default: "30s",
    source: "environment",
    restart_required: true,
  },
  {
    key: "server.read_header_timeout",
    group: "server",
    value: "5s",
    default: "5s",
    source: "yaml",
    restart_required: true,
  },
  {
    key: "server.idle_timeout",
    group: "server",
    value: "1m0s",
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
];

const lifecycleRows = () => [
  {
    key: "lifecycle.drain_delay",
    group: "lifecycle",
    value: "0s",
    default: "2s",
    source: "yaml",
    restart_required: true,
  },
  {
    key: "lifecycle.shutdown_timeout",
    group: "lifecycle",
    value: "2m10s",
    default: "2m10s",
    source: "environment",
    restart_required: true,
  },
];

const runtimeSnapshot = () => ({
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
});

async function open(
  page,
  {
    width = 1440,
    settings = rows(),
    catalog,
    lifecycleSettings = lifecycleRows(),
    runtimeSettings = runtimeSnapshot(),
    healthcheckTarget = {
      selection: "derived",
      source: "derived",
      restart_required: true,
    },
    enabled = true,
    role = "admin",
    initialDenied,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.boot_settings_view = enabled;
  config.features.request_timing = true;
  config.admin_role = role;
  if (role === "viewer") {
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  } else if (role !== "admin") {
    config.can_manage = false;
    config.permissions = ["config:read", "session:read", "models:read"];
  }
  config.feature_catalog = [
    {
      id: "boot_settings_view",
      group: "Console",
      description: "Read-only captured startup settings",
      enabled,
      base_enabled: enabled,
      source: "yaml",
      runtime_mutable: true,
    },
    {
      id: "request_timing",
      group: "Observability",
      description: "Record time to first response byte",
      enabled: true,
      base_enabled: true,
      source: "yaml",
      runtime_mutable: true,
    },
  ];
  config.infrastructure = {
    source: "Startup YAML / Secret references; infrastructure rollout required",
    ...(catalog === undefined ? {} : { parameter_catalog: catalog }),
    settings,
    lifecycle_settings: lifecycleSettings,
    runtime_settings: runtimeSettings,
    healthcheck_target: healthcheckTarget,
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
      stream_admission_enabled: false,
      max_relay_streams: null,
      max_relay_buffer_mib: null,
      admission_memory_percent: null,
      stream_reservation_kib: null,
      memory_limit_mib: 0,
      over_memory_share: null,
      admission_sources: { max_buffered_request_mib: "default" },
      stream_timeouts_enabled: false,
      stream_first_byte_timeout: null,
      stream_idle_timeout: null,
      stream_max_duration: null,
      client_write_stall_timeout: null,
      stream_timeout_sources: {},
    },
    database: {
      engine: "postgres",
      engine_source: "default",
      configured: true,
      max_connections: 10,
      min_connections: 0,
      connect_timeout: "5s",
      acquire_timeout: "2s",
      tls_mode: "dsn",
    },
    cache: { backend: "memory", shared: false, enabled: false },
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
  const requests = [];
  const errors = [];
  const csp = [];
  let configStatus = initialDenied || 200,
    mutationStatus = 204,
    afterMutation;
  page.on("pageerror", (error) => errors.push(error.message));
  await page.addInitScript(() => {
    window.bootCSP = [];
    document.addEventListener("securitypolicyviolation", (event) =>
      window.bootCSP.push(event.violatedDirective),
    );
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      catalogVersions: new URL(request.url()).searchParams.getAll(
        "parameter_catalog_version",
      ),
      method: request.method(),
      body: request.postDataJSON(),
      csrf: request.headers()["x-csrf-token"],
    });
    if (path === "/features/request_timing" && request.method() === "PUT") {
      if (mutationStatus === 204) {
        config.features.request_timing = request.postDataJSON().enabled;
        config.version++;
        config.feature_catalog.find(
          (feature) => feature.id === "request_timing",
        ).source = "console";
        if (afterMutation) afterMutation();
      }
      return route.fulfill({
        status: mutationStatus,
        ...(mutationStatus === 204
          ? {}
          : { json: { error: { message: "Synthetic access denied" } } }),
      });
    }
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Unexpected synthetic write" } },
      });
    if (path === "/config" && configStatus !== 200)
      return route.fulfill({
        status: configStatus,
        json: { error: { message: "Synthetic access denied" } },
      });
    if (path === "/config")
      for (const feature of config.feature_catalog) {
        feature.enabled = config.features[feature.id] === true;
        if (feature.source === "yaml") feature.base_enabled = feature.enabled;
      }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/price-book"
            ? {
                version: config.version,
                source: "yaml",
                prices: config.price_book,
              }
            : path === "/analytics"
              ? fixtures.report
              : path === "/teams"
                ? { data: fixtures.teams }
                : path === "/catalog/models"
                  ? fixtures.catalog
                  : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/configuration");
  await page.locator(".app-shell").waitFor();
  if (["admin", "viewer"].includes(role))
    await openSettingsGroup(page, "Gateway");
  return {
    config,
    requests,
    errors,
    csp,
    denyConfig: (status) => (configStatus = status),
    denyMutation: (status) => (mutationStatus = status),
    onMutation: (callback) => (afterMutation = callback),
  };
}

for (const width of [1440, 390]) {
  test(`captured HTTP values and explicit YAML default remain readable at ${width}`, async ({
    page,
  }, testInfo) => {
    const { requests, errors } = await open(page, { width, role: "viewer" });
    const card = page.getByRole("region", {
      name: "Boot settings",
      exact: true,
    });
    await expect(card).toBeVisible();
    await expect(card.getByRole("rowheader")).toHaveCount(4);
    const read = card.getByRole("row", { name: /Request read timeout/ });
    await expect(read).toContainText("45s");
    await expect(read).toContainText("Environment");
    await expect(
      card.getByRole("row", { name: /Header read timeout/ }),
    ).toContainText("YAML");
    await expect(
      card.getByRole("row", { name: /Connection idle timeout/ }),
    ).toContainText("Default");
    await expect(card).toContainText("Changes require a rollout");
    await expect(
      card
        .getByRole("button")
        .and(page.locator("button:not(.help-tip-button)")),
    ).toHaveCount(0);
    await expect(card.locator("input,select,textarea")).toHaveCount(0);
    const infra = page.getByRole("region", {
      name: "Infrastructure configuration",
    });
    expect(
      await infra.evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(800);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await card.evaluate(scrollBelow, 110);
    const boxes = await card.locator("tbody tr").evaluateAll((elements) =>
      elements.map((el) => {
        const box = el.getBoundingClientRect();
        return {
          top: box.top,
          bottom: box.bottom,
          left: box.left,
          right: box.right,
        };
      }),
    );
    // Four rows since server.listen_backlog.
    expect(boxes).toHaveLength(4);
    expect(
      boxes.every(
        (box) =>
          box.top >= 110 &&
          box.bottom <= 1000 &&
          box.left >= 0 &&
          box.right <= width,
      ),
    ).toBe(true);
    await testInfo.attach("boot-settings-layout", {
      body: JSON.stringify({ width, rows: boxes }),
      contentType: "application/json",
    });
    await page.screenshot({
      path: testInfo.outputPath(`boot-settings-${width}.png`),
    });
    const style = await card
      .locator("tbody th")
      .first()
      .evaluate((el) => ({
        display: getComputedStyle(el).display,
        color: getComputedStyle(el).color,
        background: getComputedStyle(el.closest("section")).backgroundColor,
      }));
    expect(style.display).toBe(width === 390 ? "block" : "table-cell");
    expect(style.color).not.toBe(style.background);
    const sourceStyle = await card
      .locator("tbody td")
      .last()
      .evaluate((el) => getComputedStyle(el).textAlign);
    expect(sourceStyle).toBe("left");
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => window.bootCSP)).toEqual([]);
    if (width === 390) {
      await endsOnPlantedDefect(page);
      await page.evaluate(() => {
        for (const sheet of document.styleSheets)
          for (let i = sheet.cssRules.length - 1; i >= 0; i--)
            if (sheet.cssRules[i].cssText.includes("boot-settings"))
              sheet.deleteRule(i);
      });
      expect(
        await card
          .locator("tbody th")
          .first()
          .evaluate((el) => getComputedStyle(el).display),
      ).toBe("table-cell");
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth),
      ).toBeGreaterThan(width);
    }
  });

  test(`visibility flag and malformed snapshots do not expose raw values at ${width}`, async ({
    page,
  }, testInfo) => {
    const { config } = await open(page, { width, enabled: false });
    const card = page.getByRole("region", {
      name: "Boot settings",
      exact: true,
    });
    await expect(
      page.getByRole("heading", { name: "Settings & sources", exact: true }),
    ).toBeVisible();
    await expect(card).toHaveCount(0);
    await expect(
      page.getByRole("region", { name: "Lifecycle settings", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("region", { name: "Go runtime settings", exact: true }),
    ).toHaveCount(0);
    delete config.features.boot_settings_view;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(card).toHaveCount(0);
    config.features.boot_settings_view = true;
    config.infrastructure.settings = [
      { ...rows()[0], value: "PRIVATE_HOST", env: "PRIVATE_VARIABLE" },
      ...rows().slice(1),
    ];
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(card).toBeVisible();
    await openFlagGroup(page, "Settings");
    await expect(
      page
        .locator(".setting-row")
        .filter({ has: page.getByText("boot settings view", { exact: true }) })
        .locator(".feature-status"),
    ).toHaveText("Enabled");
    await expect(
      card.getByRole("cell", {
        name: /^(?:Applied value |Source )?Unavailable$/,
        exact: true,
      }),
    ).toHaveCount(8);
    await expect(card).not.toContainText(/PRIVATE_|45s|Environment|YAML/);
    await card.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`boot-settings-unavailable-${width}.png`),
    });
    config.infrastructure.settings = rows();
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(card).toContainText("45s");
  });

  test(`missing and uncaptured snapshots never infer applied HTTP defaults at ${width}`, async ({
    page,
  }) => {
    const { config } = await open(page, { width, settings: [] });
    const card = page.getByRole("region", {
      name: "Boot settings",
      exact: true,
    });
    await expect(
      card.getByRole("cell", {
        name: /^(?:Applied value |Source )?Unavailable$/,
        exact: true,
      }),
    ).toHaveCount(8);
    config.infrastructure.settings = rows().map((row) => ({
      ...row,
      value: null,
      source: null,
    }));
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      card.getByRole("cell", {
        name: /^(?:Applied value |Source )?Unavailable$/,
        exact: true,
      }),
    ).toHaveCount(8);
    delete config.infrastructure.settings;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      card.getByRole("cell", {
        name: /^(?:Applied value |Source )?Unavailable$/,
        exact: true,
      }),
    ).toHaveCount(8);
  });
}

for (const width of [1440, 390])
  for (const status of [401, 403])
    for (const phase of ["mutation", "refresh"]) {
      test(`${phase} ${status} removes configuration snapshots until successful reauthorization at ${width}`, async ({
        page,
      }, testInfo) => {
        const { requests, denyConfig, denyMutation } = await open(page, {
          width,
        });
        const infra = page.getByRole("region", {
          name: "Infrastructure configuration",
        });
        await expect(infra).toBeVisible();
        await openFlagGroup(page, "Observability");
        const feature = page.locator(".setting-row").filter({
          has: page.getByText("request timing", { exact: true }),
        });
        denyConfig(status);
        if (phase === "mutation") denyMutation(status);
        await feature
          .getByRole("button", { name: "Disable", exact: true })
          .click();
        await expect(infra).toHaveCount(0);
        await expect(
          page.getByRole("region", { name: "Boot settings", exact: true }),
        ).toHaveCount(0);
        await expect(
          page.getByRole("region", { name: "Lifecycle settings", exact: true }),
        ).toHaveCount(0);
        await expect(
          page.getByRole("region", {
            name: "Go runtime settings",
            exact: true,
          }),
        ).toHaveCount(0);
        await expect(
          page.getByRole("heading", { name: "Feature flags", exact: true }),
        ).toHaveCount(0);
        expect(
          await page.evaluate(
            () => document.documentElement.scrollWidth <= innerWidth,
          ),
        ).toBe(true);
        if (status === 401 && phase === "refresh")
          await page.screenshot({
            path: testInfo.outputPath(`configuration-denied-${width}.png`),
          });
        await page
          .getByRole("button", { name: "Refresh configuration", exact: true })
          .click();
        await expect(infra).toHaveCount(0);
        denyConfig(200);
        await page
          .getByRole("button", { name: "Refresh configuration", exact: true })
          .click();
        await openSettingsGroup(page, "Gateway");
        await expect(infra).toBeVisible();
        await expect(
          page.getByRole("region", { name: "Boot settings", exact: true }),
        ).toContainText("45s");
        await expect(
          page.getByRole("region", { name: "Lifecycle settings", exact: true }),
        ).toContainText("0s");
        await expect(
          page.getByRole("region", {
            name: "Go runtime settings",
            exact: true,
          }),
        ).toContainText("9223372036854775807 bytes");
        const write = requests.find((r) => r.method === "PUT");
        expect(write.path).toBe("/features/request_timing");
        expect(write.body).toEqual({
          version: fixtures.config.version,
          enabled: false,
        });
        expect(write.csrf).toBe("synthetic-csrf");
        expect(requests.filter((r) => r.method !== "GET")).toHaveLength(1);
      });
    }

for (const access of ["flag", "permission", "scoped role"])
  test(`refreshed ${access} revocation cannot retain the boot table`, async ({
    page,
  }) => {
    const { config, onMutation } = await open(page);
    const card = page.getByRole("region", {
      name: "Boot settings",
      exact: true,
    });
    await expect(card).toBeVisible();
    onMutation(() => {
      if (access === "flag") config.features.boot_settings_view = false;
      else if (access === "permission")
        config.permissions = config.permissions.filter(
          (p) => p !== "features:read",
        );
      else {
        config.admin_role = "team_viewer";
        config.permissions = ["config:read", "session:read"];
        delete config.infrastructure;
      }
    });
    await openFlagGroup(page, "Observability");
    await page
      .locator(".setting-row")
      .filter({ has: page.getByText("request timing", { exact: true }) })
      .getByRole("button", { name: "Disable", exact: true })
      .click();
    await expect(card).toHaveCount(0);
    await expect(
      page.getByRole("region", { name: "Lifecycle settings", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("region", { name: "Go runtime settings", exact: true }),
    ).toHaveCount(0);
  });

for (const role of ["operator", "team_viewer"])
  test(`${role} retains existing page restrictions`, async ({ page }) => {
    await open(page, { role });
    await expect(
      page.getByRole("region", { name: "Boot settings", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("region", { name: "Lifecycle settings", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("region", { name: "Go runtime settings", exact: true }),
    ).toHaveCount(0);
    await expect(
      page
        .locator("nav")
        .getByRole("button", { name: "Settings & sources", exact: true }),
    ).toHaveCount(0);
  });

for (const width of [1440, 390]) {
  test(`lifecycle zero and captured sources remain separate from HTTP and probe metadata at ${width}`, async ({
    page,
  }, testInfo) => {
    const { config, requests, errors } = await open(page, {
      width,
      role: "viewer",
    });
    const card = page.getByRole("region", {
      name: "Lifecycle settings",
      exact: true,
    });
    const http = page.getByRole("region", {
      name: "Boot settings",
      exact: true,
    });
    await expect(card.getByRole("rowheader")).toHaveCount(2);
    await expect(card.getByRole("row", { name: /Drain delay/ })).toContainText(
      "YAML",
    );
    await expect(
      card.getByRole("row", { name: /Shutdown timeout/ }),
    ).toContainText("Environment");
    await expect(
      card.getByRole("cell", { name: /^(?:Applied value )?0s$/, exact: true }),
    ).toHaveCount(1);
    await expect(card).toContainText("Changes require a rollout");
    await expect(
      card.locator("input, select, textarea, button:not(.help-tip-button)"),
    ).toHaveCount(0);
    await expect(http.getByRole("rowheader")).toHaveCount(4);
    await expect(
      http.getByRole("row", { name: /Request read timeout/ }),
    ).toContainText("45s");
    await expect(
      http.getByRole("region", {
        name: "Startup healthcheck selection",
        exact: true,
      }),
    ).toContainText("Derived from listen");
    await card.evaluate(scrollBelow, 110);
    const box = await card.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return { top: r.top, bottom: r.bottom, left: r.left, right: r.right };
    });
    expect(box.top).toBeGreaterThanOrEqual(110);
    expect(box.bottom).toBeLessThanOrEqual(1000);
    expect(box.left).toBeGreaterThanOrEqual(0);
    expect(box.right).toBeLessThanOrEqual(width);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(
      await page
        .getByRole("region", { name: "Infrastructure configuration" })
        .evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(800);
    await page.screenshot({
      path: testInfo.outputPath(`lifecycle-zero-${width}.png`),
    });
    for (const source of ["default", "yaml"]) {
      config.infrastructure.lifecycle_settings = lifecycleRows().map(
        (row, index) => ({
          ...row,
          value: index === 0 ? "2s" : "130s",
          source,
        }),
      );
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      const sourceName =
        source === "yaml" ? /^(?:Source )?YAML$/ : /^(?:Source )?Default$/;
      await expect(
        card
          .getByRole("row", { name: /Drain delay/ })
          .getByRole("cell", { name: sourceName, exact: true }),
      ).toHaveCount(1);
      await expect(
        card
          .getByRole("row", { name: /Shutdown timeout/ })
          .getByRole("cell", { name: sourceName, exact: true }),
      ).toHaveCount(1);
      await card.evaluate(scrollBelow, 110);
      await page.screenshot({
        path: testInfo.outputPath(`lifecycle-${source}-${width}.png`),
      });
    }
    expect(requests.filter((request) => request.method !== "GET")).toHaveLength(
      0,
    );
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => window.bootCSP)).toEqual([]);
    if (width === 390) {
      expect(
        await card
          .locator("tbody th")
          .first()
          .evaluate((el) => getComputedStyle(el).display),
      ).toBe("block");
      await endsOnPlantedDefect(page);
      await page.evaluate(() => {
        for (const sheet of document.styleSheets)
          for (let i = sheet.cssRules.length - 1; i >= 0; i--)
            if (sheet.cssRules[i].cssText.includes("boot-settings"))
              sheet.deleteRule(i);
      });
      expect(
        await card
          .locator("tbody th")
          .first()
          .evaluate((el) => getComputedStyle(el).display),
      ).toBe("table-cell");
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth),
      ).toBeGreaterThan(width);
    }
  });

  test(`unavailable lifecycle snapshots preserve HTTP and health metadata at ${width}`, async ({
    page,
  }, testInfo) => {
    const { config } = await open(page, { width });
    const card = page.getByRole("region", {
      name: "Lifecycle settings",
      exact: true,
    });
    const http = page.getByRole("region", {
      name: "Boot settings",
      exact: true,
    });
    for (const value of [
      undefined,
      lifecycleRows().map((row) => ({ ...row, value: null, source: null })),
      [
        {
          ...lifecycleRows()[0],
          value: "PRIVATE_VALUE",
          env: "PRIVATE_OVERRIDE",
        },
        lifecycleRows()[1],
      ],
      [{ ...lifecycleRows()[0], source: null }, lifecycleRows()[1]],
      [
        { ...lifecycleRows()[0], key: "server.read_timeout" },
        lifecycleRows()[1],
      ],
      [lifecycleRows()[0], { ...lifecycleRows()[1], value: "0s" }],
    ]) {
      if (value === undefined) delete config.infrastructure.lifecycle_settings;
      else config.infrastructure.lifecycle_settings = value;
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await expect(
        card.getByRole("cell", {
          name: /^(?:Applied value |Source )?Unavailable$/,
          exact: true,
        }),
      ).toHaveCount(4);
      await expect(card).not.toContainText(/PRIVATE_|45s|Environment|YAML/);
      await expect(http.getByRole("rowheader")).toHaveCount(4);
      await expect(
        http.getByRole("row", { name: /Request read timeout/ }),
      ).toContainText("45s");
      await expect(
        http.getByRole("region", {
          name: "Startup healthcheck selection",
          exact: true,
        }),
      ).toContainText("Derived from listen");
    }
    await card.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`lifecycle-unavailable-${width}.png`),
    });
    config.infrastructure.lifecycle_settings = lifecycleRows();
    config.infrastructure.settings = [];
    config.infrastructure.healthcheck_target = {
      selection: "derived",
      source: "derived",
      restart_required: true,
      url: "PRIVATE_HEALTH",
    };
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      card.getByRole("cell", { name: /^(?:Applied value )?0s$/, exact: true }),
    ).toHaveCount(1);
    await expect(
      http.getByRole("cell", {
        name: /^(?:Applied value |Source )?Unavailable$/,
        exact: true,
      }),
    ).toHaveCount(8);
    await expect(
      http
        .getByRole("region", {
          name: "Startup healthcheck selection",
          exact: true,
        })
        .getByText("Unavailable", { exact: true }),
    ).toBeVisible();
  });
}

for (const width of [1440, 390]) {
  test(`startup healthcheck sources are private read-only metadata at ${width}`, async ({
    page,
  }, testInfo) => {
    const { config, requests, errors } = await open(page, {
      width,
      role: "viewer",
    });
    const card = page.getByRole("region", {
      name: "Boot settings",
      exact: true,
    });
    const summary = page.getByRole("region", {
      name: "Startup healthcheck selection",
      exact: true,
    });
    for (const [selection, source, label] of [
      ["derived", "derived", "Derived from listen"],
      ["configured", "yaml", "Configured · YAML"],
      ["configured", "environment", "Configured · Environment"],
    ]) {
      config.infrastructure.healthcheck_target = {
        selection,
        source,
        restart_required: true,
      };
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await expect(summary.getByText(label, { exact: true })).toBeVisible();
      await expect(summary).toContainText(
        "Destination private; not a health result",
      );
      await expect(summary).toContainText(
        "Roll out changes to update this startup summary",
      );
      await expect(summary).toContainText(
        "own environment and configuration file when invoked",
      );
      await expect(
        summary
          .getByRole("button")
          .and(page.locator("button:not(.help-tip-button)")),
      ).toHaveCount(0);
      await expect(card.getByRole("rowheader")).toHaveCount(4);
      await expect(
        card.getByRole("row", { name: /Request read timeout/ }),
      ).toContainText("45s");
      // The summary itself is brought to the top: on a phone the four
      // stacked listener rows leave it below the first screen.
      await summary.evaluate(scrollBelow, 120);
      const box = await summary.evaluate((el) => {
        const r = el.getBoundingClientRect();
        return { top: r.top, bottom: r.bottom, left: r.left, right: r.right };
      });
      expect(box.top).toBeGreaterThan(110);
      expect(box.bottom).toBeLessThanOrEqual(1000);
      expect(box.left).toBeGreaterThanOrEqual(0);
      expect(box.right).toBeLessThanOrEqual(width);
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
      expect(
        await page
          .getByRole("region", { name: "Infrastructure configuration" })
          .evaluate((el) => el.getBoundingClientRect().height),
      ).toBeLessThan(800);
      await page.screenshot({
        path: testInfo.outputPath(`healthcheck-${source}-${width}.png`),
      });
    }
    expect(requests.filter((request) => request.method !== "GET")).toHaveLength(
      0,
    );
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => window.bootCSP)).toEqual([]);
  });

  test(`unavailable healthcheck metadata cannot erase HTTP budgets or reveal targets at ${width}`, async ({
    page,
  }, testInfo) => {
    const { config } = await open(page, { width });
    const summary = page.getByRole("region", {
      name: "Startup healthcheck selection",
      exact: true,
    });
    const card = page.getByRole("region", {
      name: "Boot settings",
      exact: true,
    });
    for (const value of [
      undefined,
      { selection: null, source: null, restart_required: true },
      { selection: "derived", source: "yaml", restart_required: true },
      { selection: "configured", source: "derived", restart_required: true },
      {
        selection: "configured",
        source: "yaml",
        restart_required: true,
        url: "https://PRIVATE_TARGET.invalid/health",
      },
      {
        selection: "configured",
        source: "PRIVATE_OVERRIDE",
        restart_required: true,
      },
      {
        selection: "configured",
        source: "environment",
        restart_required: false,
      },
    ]) {
      if (value === undefined) delete config.infrastructure.healthcheck_target;
      else config.infrastructure.healthcheck_target = value;
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await expect(
        summary.getByText("Unavailable", { exact: true }),
      ).toBeVisible();
      await expect(summary).not.toContainText(
        /PRIVATE_|https?:|Healthy|Reachable/,
      );
      await expect(card.getByRole("rowheader")).toHaveCount(4);
      await expect(
        card.getByRole("row", { name: /Request read timeout/ }),
      ).toContainText("45s");
    }
    await card.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`healthcheck-unavailable-${width}.png`),
    });
    config.infrastructure.healthcheck_target = {
      selection: "configured",
      source: "yaml",
      restart_required: true,
    };
    config.infrastructure.settings = [];
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      summary.getByText("Configured · YAML", { exact: true }),
    ).toBeVisible();
    await expect(
      card.getByRole("cell", {
        name: /^(?:Applied value |Source )?Unavailable$/,
        exact: true,
      }),
    ).toHaveCount(8);
  });
}

for (const width of [1440, 390]) {
  test(`runtime policy and observed exact bytes remain distinct at ${width}`, async ({
    page,
  }, testInfo) => {
    const { config, requests, errors } = await open(page, {
      width,
      role: "viewer",
    });
    const card = page.getByRole("region", {
      name: "Go runtime settings",
      exact: true,
    });
    const applied = card.getByRole("region", {
      name: "Applied runtime values",
      exact: true,
    });
    await expect(card.getByRole("rowheader")).toHaveCount(3);
    for (const [label, source] of [
      ["GC percent", "YAML"],
      ["Memory share", "Default"],
      ["Memory limit (MiB)", "YAML"],
    ])
      await expect(
        card
          .getByRole("row", {
            name: new RegExp(label.replace(/[()]/g, "\\$&")),
          })
          .getByRole("cell", {
            name: new RegExp(`^(?:Source )?${source}$`),
            exact: true,
          }),
      ).toHaveCount(1);
    await expect(
      applied.getByLabel("Applied GC percent", { exact: true }),
    ).toContainText("GC percent: 0 · YAML");
    await expect(
      applied.getByLabel("Applied memory limit", { exact: true }),
    ).toContainText("9223372036854775807 bytes (no soft cap) · Runtime");
    await expect(applied).toContainText(
      "Memory share is retained and inactive",
    );
    await expect(card).toContainText("not an RSS cap");
    await expect(
      card.locator("input, select, textarea, button:not(.help-tip-button)"),
    ).toHaveCount(0);
    await expect(
      page
        .getByRole("region", { name: "Boot settings", exact: true })
        .getByRole("rowheader"),
    ).toHaveCount(4);
    await expect(
      page
        .getByRole("region", { name: "Lifecycle settings", exact: true })
        .getByRole("rowheader"),
    ).toHaveCount(2);
    await card.evaluate(scrollBelow, 110);
    const box = await card.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return { top: r.top, bottom: r.bottom, left: r.left, right: r.right };
    });
    expect(box.top).toBeGreaterThanOrEqual(110);
    expect(box.bottom).toBeLessThanOrEqual(1000);
    expect(box.left).toBeGreaterThanOrEqual(0);
    expect(box.right).toBeLessThanOrEqual(width);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(
      await page
        .getByRole("region", { name: "Infrastructure configuration" })
        .evaluate((el) => el.getBoundingClientRect().height),
    ).toBeLessThan(800);
    await page.screenshot({
      path: testInfo.outputPath(`runtime-unbounded-${width}.png`),
    });
    for (const [name, source, label, bytes] of [
      ["environment", "environment", "Environment", "0"],
      ["derived", "derived", "Derived", "362387865"],
      ["yaml", "yaml", "YAML", "1048576"],
      ["environment-large", "environment", "Environment", "9007199254740993"],
    ]) {
      const current = runtimeSnapshot();
      if (source === "derived") {
        Object.assign(current.configured[0], {
          value: "200",
          source: "default",
        });
      } else if (source === "yaml") {
        current.configured[0].value = "-1";
        current.configured[2].value = "1";
      }
      current.applied = {
        gc_percent: source === "derived" ? 200 : -1,
        gc_source: source === "derived" ? "default" : source,
        memory_limit_bytes: bytes,
        memory_source: source,
      };
      config.infrastructure.runtime_settings = current;
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await expect(
        applied.getByLabel("Applied GC percent", { exact: true }),
      ).toContainText(source === "derived" ? "200" : "-1 (off)");
      await expect(
        applied.getByLabel("Applied memory limit", { exact: true }),
      ).toContainText(`${bytes} bytes · ${label}`);
      await expect(
        applied
          .getByLabel("Applied memory limit", { exact: true })
          .getByText(label, { exact: true }),
      ).toHaveCount(1);
      await expect(applied).toContainText(
        source === "derived"
          ? "Memory share is active"
          : "Memory share is retained and inactive",
      );
      await card.evaluate(scrollBelow, 110);
      await page.screenshot({
        path: testInfo.outputPath(`runtime-${name}-${width}.png`),
      });
    }
    expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => window.bootCSP)).toEqual([]);
  });

  test(`runtime malformed and absent capture stays private and independent at ${width}`, async ({
    page,
  }, testInfo) => {
    const { config } = await open(page, { width });
    const card = page.getByRole("region", {
      name: "Go runtime settings",
      exact: true,
    });
    const values = [
      undefined,
      null,
      {},
      { ...runtimeSnapshot(), url: "PRIVATE_URL" },
    ];
    for (const mutate of [
      (v) => {
        v.configured[0].source = "environment";
      },
      (v) => {
        v.configured[1].value = "PRIVATE_VALUE";
      },
      (v) => {
        v.configured[0].source = null;
      },
      (v) => {
        v.configured[2].default = "1";
      },
      (v) => {
        v.applied.memory_limit_bytes = 9223372036854775807;
      },
      (v) => {
        v.applied.memory_limit_bytes = "9223372036854775808";
      },
      (v) => {
        v.applied.gc_percent = null;
      },
      (v) => {
        v.applied.env = "PRIVATE_ENV";
      },
    ]) {
      const v = runtimeSnapshot();
      mutate(v);
      values.push(v);
    }
    const unavailable = runtimeSnapshot();
    unavailable.configured.forEach((row) => {
      row.value = null;
      row.source = null;
    });
    unavailable.applied = {
      gc_percent: null,
      gc_source: null,
      memory_limit_bytes: null,
      memory_source: null,
    };
    values.push(unavailable);
    for (const value of values) {
      if (value === undefined) delete config.infrastructure.runtime_settings;
      else config.infrastructure.runtime_settings = value;
      await page.reload();
      await openSettingsGroup(page, "Gateway");
      await expect(
        card.getByRole("cell", {
          name: /^(?:Configured value |Source )?Unavailable$/,
          exact: true,
        }),
      ).toHaveCount(6);
      await expect(
        card.getByRole("region", {
          name: "Applied runtime values",
          exact: true,
        }),
      ).toContainText("Memory-share activity unavailable");
      await expect(card).not.toContainText(
        /PRIVATE_|922337|Environment|Derived|YAML/,
      );
      await expect(
        page
          .getByRole("region", { name: "Boot settings", exact: true })
          .getByRole("rowheader"),
      ).toHaveCount(4);
      await expect(
        page.getByRole("region", { name: "Lifecycle settings", exact: true }),
      ).toContainText("0s");
    }
    await card.evaluate(scrollBelow, 110);
    await page.screenshot({
      path: testInfo.outputPath(`runtime-unavailable-${width}.png`),
    });
    config.infrastructure.runtime_settings = runtimeSnapshot();
    config.infrastructure.settings = [];
    config.infrastructure.lifecycle_settings = [];
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      card.getByRole("region", { name: "Applied runtime values", exact: true }),
    ).toContainText("9223372036854775807 bytes");
    await expect(
      page
        .getByRole("region", { name: "Boot settings", exact: true })
        .getByRole("cell", {
          name: /^(?:Applied value |Source )?Unavailable$/,
          exact: true,
        }),
    ).toHaveCount(8);
    await expect(
      page
        .getByRole("region", { name: "Lifecycle settings", exact: true })
        .getByRole("cell", {
          name: /^(?:Applied value |Source )?Unavailable$/,
          exact: true,
        }),
    ).toHaveCount(4);
  });
}

for (const width of [1440, 390]) {
  test(`shared parameter catalog is read-only and bounded at ${width}`, async ({
    page,
  }, testInfo) => {
    const { requests, errors } = await open(page, {
      width,
      catalog: structuredClone(parameterCatalog),
    });
    const http = page.getByRole("region", {
      name: "Boot settings",
      exact: true,
    });
    const lifecycle = page.getByRole("region", {
      name: "Lifecycle settings",
      exact: true,
    });
    await expect(http).toContainText("Allowed: 5s–5m");
    await expect(http).toContainText("45s");
    await expect(lifecycle).toContainText("Allowed: 0s–30s");
    await expect(lifecycle).toContainText("0s");
    await expect(http.locator("input,select,textarea")).toHaveCount(0);
    await expect(lifecycle.locator("input,select,textarea")).toHaveCount(0);
    expect(requests.every((r) => r.method === "GET")).toBe(true);
    expect(errors).toEqual([]);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await http.scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`parameter-catalog-${width}.png`),
      fullPage: true,
    });
  });
  test(`invalid registry never widens applied settings or echoes private metadata at ${width}`, async ({
    page,
  }) => {
    const catalog = structuredClone(parameterCatalog);
    catalog.parameters[0].maximum = "24h";
    catalog.parameters[0].environment = "PRIVATE_REGISTRY_CANARY";
    await open(page, { width, catalog });
    for (const label of ["Boot settings", "Lifecycle settings"]) {
      const card = page.getByRole("region", { name: label, exact: true });
      await expect(card).toContainText("Unavailable");
      await expect(card).not.toContainText("Environment");
      await expect(card).not.toContainText("45s");
      await expect(card).not.toContainText("24h");
    }
    await expect(page.locator("body")).not.toContainText(
      "PRIVATE_REGISTRY_CANARY",
    );
  });
}

for (const width of [1440, 390]) {
  test(`V5 runtime registry keeps policy and ENV observations separate at ${width}`, async ({
    page,
  }, testInfo) => {
    const legacy = {
      version: 2,
      parameters: structuredClone(parameterCatalog.parameters.slice(0, 14)),
    };
    const runtime = runtimeSnapshot();
    runtime.configured[1].value = "5e-324";
    runtime.configured[1].source = "yaml";
    runtime.configured[2].value = "-1";
    runtime.applied = {
      gc_percent: -1,
      gc_source: "environment",
      memory_limit_bytes: "33554433",
      memory_source: "environment",
    };
    const { config, requests } = await open(page, {
      width,
      role: "viewer",
      runtimeSettings: runtime,
      catalog: legacy,
    });
    const card = page.getByRole("region", {
      name: "Go runtime settings",
      exact: true,
    });
    await expect(card).toContainText("5e-324");
    await expect(
      card.getByLabel("Applied memory limit", { exact: true }),
    ).toContainText("33554433 bytes");
    await expect(
      card.getByLabel("Applied GC percent", { exact: true }),
    ).toContainText("-1 (off)");
    expect(requests.filter((r) => r.path === "/config")).toHaveLength(1);
    expect(requests.find((r) => r.path === "/config").catalogVersions).toEqual([
      consoleCatalogVersion,
    ]);
    config.infrastructure.parameter_catalog = structuredClone(parameterCatalog);
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(card).toContainText("33554433 bytes");
    await card.scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`runtime-registry-V5-${width}.png`),
    });
    config.infrastructure.parameter_catalog.parameters[34].sentinels[0].value =
      "PRIVATE_CANARY";
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(
      card.getByLabel("Applied memory limit", { exact: true }),
    ).toContainText("Unavailable");
    await expect(card).not.toContainText("33554433 bytes");
    await expect(page.locator("body")).not.toContainText("PRIVATE_CANARY");
    config.infrastructure.parameter_catalog = legacy;
    await page.reload();
    await openSettingsGroup(page, "Gateway");
    await expect(card).toContainText("33554433 bytes");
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
