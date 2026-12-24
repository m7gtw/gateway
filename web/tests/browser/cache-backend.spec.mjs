import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { featureRow, fixtures, openSettingsGroup } from "./fixtures.mjs";

const cacheRows = (kind, installed = false, source = "default") =>
  [
    ["timeout", "250ms"],
    ["max_entries", "256"],
    ["max_bytes", "33554432"],
    ["max_response_bytes", "65536"],
    ["max_concurrency", "16"],
  ].map(([key, value], index) => {
    const applicable = kind !== "memory" || (index !== 0 && index !== 4);
    const inactive = installed && !applicable;
    return {
      key: `cache_backend.${key}`,
      group: "cache",
      value: inactive ? null : value,
      default: value,
      source: inactive ? null : source,
      restart_required: source !== "console",
      applicable,
    };
  });
const safeCache = () => ({
  configured: {
    backend: "redis",
    settings: cacheRows("redis", false, "console"),
  },
  process: {
    backend: "memory",
    enabled: true,
    state: "pending_retry",
    settings: cacheRows("memory", true),
  },
});

async function mockSettings(
  page,
  {
    role = "admin",
    putStatus = 200,
    safe = false,
    metadata = safeCache(),
    resultProcess,
  } = {},
) {
  const writes = [];
  const reads = [];
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.features.exact_cache = true;
  config.features.cache_backend_management = true;
  if (safe) {
    config.features.boot_settings_view = true;
    config.infrastructure = {
      source: "Startup configuration",
      network: {
        request_timeout: "2m",
        response_header_timeout: "30s",
        connect_timeout: "10s",
        max_inflight_requests: 512,
        max_buffered_request_mib: 256,
        inflight_wait: "2s",
        stream_admission_enabled: false,
        stream_timeouts_enabled: false,
        memory_limit_mib: 0,
        admission_sources: { max_buffered_request_mib: "default" },
      },
      database: {
        engine: "postgres",
        engine_source: "default",
        configured: false,
        max_connections: 10,
        min_connections: 1,
        connect_timeout: "5s",
        acquire_timeout: "2s",
        tls_mode: "dsn",
      },
      cache: { backend: "redis", shared: true, enabled: false },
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
      cache_settings: metadata,
    };
  }
  if (config.infrastructure)
    config.infrastructure = {
      ...config.infrastructure,
      parameter_catalog: structuredClone(catalog),
    };
  if (role !== "admin") {
    config.permissions = config.permissions.filter(
      (x) => !x.endsWith(":manage"),
    );
    config.can_manage = false;
  }
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      if (path.startsWith("/features/")) {
        config.version++;
        return route.fulfill({ json: { version: config.version } });
      }
      if (putStatus !== 200)
        return route.fulfill({
          status: putStatus,
          json: {
            error: {
              message:
                "The cache service did not pass the connectivity, read, write and CAS check; nothing was saved",
            },
          },
        });
      const next = structuredClone(fixtures.cacheBackend);
      if (resultProcess) next.process = structuredClone(resultProcess);
      if (req.method() === "DELETE") {
        next.source = "yaml";
        next.effective = next.base;
      } else {
        next.source = "console";
        const applied = writes.at(-1).body;
        if (applied.backend === "memcached") {
          next.effective.backend = "memcached";
          next.effective.addresses = applied.addresses;
          next.effective.url_configured = false;
        }
      }
      next.version += writes.filter(
        (write) => write.path === "/cache-backend",
      ).length;
      return route.fulfill({ json: next });
    }
    reads.push(path);
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/cache-backend") data = fixtures.cacheBackend;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/price-book")
      data = {
        version: config.version,
        source: "yaml",
        prices: config.price_book,
      };
    else if (path === "/pricing") data = { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  await openSettingsGroup(page, "Gateway");
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Settings & sources",
  );
  if (await toggle.isVisible()) {
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
  return { writes, reads, config };
}

test("redis edit keeps the stored URL unless retyped and sends exact fields", async ({
  page,
}) => {
  const { writes } = await mockSettings(page);
  const editor = page.getByRole("region", {
    name: "Response cache backend",
    exact: true,
  });
  await expect(editor).toContainText("Console override");
  const url = editor.getByLabel("Connection URL");
  await expect(url).toHaveAttribute("type", "password");
  await expect(url).toHaveValue("");
  await expect(url).toHaveAttribute(
    "placeholder",
    /Keep rediss:\/\/cache\.internal:6380/,
  );
  await editor.getByLabel("Operation timeout").fill("500ms");
  await editor.getByRole("button", { name: "Test and save" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].method).toBe("PUT");
  expect(writes[0].body).toMatchObject({
    version: 7,
    backend: "redis",
    namespace: "gateway_production",
    timeout: "500ms",
    tls_enabled: true,
  });
  expect("url" in writes[0].body).toBe(false);
  await expect(page.locator(".identity-message")).toContainText(
    "Desired policy saved",
  );
});

for (const revert of [false, true]) {
  test(`${revert ? "revert" : "save"} reports desired policy without claiming pending manager is applied`, async ({
    page,
  }) => {
    page.on("dialog", (d) => d.accept());
    const { writes } = await mockSettings(page, {
      resultProcess: {
        state: "pending_retry",
        backend: "memory",
        source: "yaml",
      },
    });
    const editor = page.getByRole("region", {
      name: "Response cache backend",
      exact: true,
    });
    await editor
      .getByRole("button", {
        name: revert ? "Revert to YAML" : "Test and save",
        exact: true,
      })
      .click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].method).toBe(revert ? "DELETE" : "PUT");
    await expect(editor.getByRole("status")).toContainText(
      "This replica: memory · pending_retry",
    );
    const message = editor.locator(".identity-message");
    await expect(message).toContainText(
      revert ? "Desired policy restored from YAML" : "Desired policy saved",
    );
    await expect(message).toContainText("Inspect the installed manager status");
    await expect(message).not.toContainText(/applied|on this replica/i);
  });
}

test("switching to memcached sends addresses only and revert uses DELETE", async ({
  page,
}) => {
  page.on("dialog", (d) => d.accept());
  const { writes } = await mockSettings(page);
  const editor = page.getByRole("region", {
    name: "Response cache backend",
    exact: true,
  });
  await editor
    .getByRole("combobox", { name: "Backend", exact: true })
    .selectOption("memcached");
  await expect(editor.getByLabel("Connection URL")).toHaveCount(0);
  await editor
    .getByRole("textbox", { name: "Addresses (host:port, comma separated)" })
    .fill("cache-1:11211, cache-2:11211");
  await editor.getByRole("button", { name: "Test and save" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.addresses).toEqual(["cache-1:11211", "cache-2:11211"]);
  expect("url" in writes[0].body).toBe(false);
  await expect(
    editor.getByRole("combobox", { name: "Backend", exact: true }),
  ).toHaveValue("memcached");
  await expect(
    editor.getByText(/Desired policy saved: memcached/),
  ).toBeVisible();
  await editor.getByRole("button", { name: "Revert to YAML" }).click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1]).toEqual({
    method: "DELETE",
    path: "/cache-backend",
    body: { version: 8 },
  });
});

test("a failed connectivity check keeps the draft and shows the reason", async ({
  page,
}) => {
  const { writes } = await mockSettings(page, { putStatus: 422 });
  const editor = page.getByRole("region", {
    name: "Response cache backend",
    exact: true,
  });
  await editor.getByLabel("Connection URL").fill("rediss://u:p@down:6380/0");
  await editor.getByRole("button", { name: "Test and save" }).click();
  await expect(page.locator(".identity-message")).toContainText(
    "nothing was saved",
  );
  await expect(editor.getByLabel("Connection URL")).toHaveValue(
    "rediss://u:p@down:6380/0",
  );
  expect(writes[0].body.url).toBe("rediss://u:p@down:6380/0");
});

test("memory sends all three visible capacity edits without remote connection data", async ({
  page,
}) => {
  const { writes } = await mockSettings(page);
  const editor = page.getByRole("region", {
    name: "Response cache backend",
    exact: true,
  });
  await editor
    .getByRole("combobox", { name: "Backend", exact: true })
    .selectOption("memory");
  await editor
    .getByLabel("Max entries (0 uses 256)", { exact: true })
    .fill("7");
  await editor
    .getByLabel("Max bytes (0 uses 33554432)", { exact: true })
    .fill("4096");
  await editor
    .getByLabel("Max response bytes (0 uses 65536)", { exact: true })
    .fill("65536");
  await editor.getByRole("button", { name: "Test and save" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toEqual({
    version: 7,
    backend: "memory",
    max_entries: 7,
    max_bytes: 4096,
    max_response_bytes: 65536,
  });
});

test("authorized conflict keeps draft for correction", async ({ page }) => {
  await mockSettings(page, { putStatus: 409 });
  const editor = page.getByRole("region", {
    name: "Response cache backend",
    exact: true,
  });
  await editor
    .getByLabel("Connection URL")
    .fill("rediss://draft:private-canary@cache.invalid:6380/0");
  await editor.getByRole("button", { name: "Test and save" }).click();
  await expect(editor.getByLabel("Connection URL")).toHaveValue(
    "rediss://draft:private-canary@cache.invalid:6380/0",
  );
});

test("viewer never loads the connection editor", async ({ page }) => {
  const { reads } = await mockSettings(page, { role: "viewer" });
  await expect(
    page.getByRole("region", { name: "Response cache backend", exact: true }),
  ).toHaveCount(0);
  expect(reads).not.toContain("/cache-backend");
});

for (const status of [401, 403]) {
  test(`management denial ${status} clears private cache draft`, async ({
    page,
  }) => {
    await mockSettings(page, { putStatus: status });
    const editor = page.getByRole("region", {
      name: "Response cache backend",
      exact: true,
    });
    await editor
      .getByLabel("Connection URL")
      .fill("rediss://draft:private-canary@cache.invalid:6380/0");
    await editor.getByRole("button", { name: "Test and save" }).click();
    await expect(editor.getByLabel("Connection URL")).toHaveCount(0);
    await expect(editor.locator(".identity-grid")).toHaveCount(0);
    await expect(editor).not.toContainText("cache.internal");
  });
}

test("denied reload invalidates an earlier pending save response", async ({
  page,
}) => {
  await mockSettings(page);
  let started;
  const start = new Promise((resolve) => {
    started = resolve;
  });
  let release;
  const finish = new Promise((resolve) => {
    release = resolve;
  });
  await page.route("**/api/v1/admin/cache-backend", async (route) => {
    if (route.request().method() === "PUT") {
      started();
      await finish;
      return route.fulfill({ json: fixtures.cacheBackend });
    }
    return route.fulfill({
      status: 403,
      json: { error: { message: "Synthetic management denied" } },
    });
  });
  const editor = page.getByRole("region", {
    name: "Response cache backend",
    exact: true,
  });
  await editor.getByRole("button", { name: "Test and save" }).click();
  await start;
  await (
    await featureRow(page, "weighted routing")
  )
    .getByRole("button", { name: "Disable", exact: true })
    .click();
  await expect(editor.getByLabel("Connection URL")).toHaveCount(0);
  const response = page.waitForResponse(
    (r) => r.url().endsWith("/cache-backend") && r.request().method() === "PUT",
  );
  release();
  await response;
  await expect(editor.getByLabel("Connection URL")).toHaveCount(0);
  await expect(
    editor.getByRole("button", { name: "Reload connection access" }),
  ).toBeVisible();
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`safe desired and installed metadata is read-only for viewer at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height });
    const { reads } = await mockSettings(page, { role: "viewer", safe: true });
    const editor = page.getByRole("region", {
      name: "Response cache backend",
      exact: true,
    });
    await expect(editor.getByLabel("Configured cache policy")).toContainText(
      "redis",
    );
    await expect(editor.getByLabel("Installed cache policy")).toContainText(
      "memory",
    );
    await expect(editor).toContainText("Not used for memory");
    await expect(
      editor.getByRole("button", { name: "Test and save" }),
    ).toHaveCount(0);
    expect(reads).not.toContain("/cache-backend");
    const bounds = await editor.evaluate((panel) => {
      const edge = panel.getBoundingClientRect();
      const headings = [
        ...panel.querySelectorAll(
          '[aria-label="Safe response cache policy"] h4',
        ),
      ].map((el) => el.getBoundingClientRect());
      const text = [
        ...panel.querySelectorAll(
          '[aria-label="Safe response cache policy"] li',
        ),
      ].map((el) => ({ width: el.clientWidth, scroll: el.scrollWidth }));
      return {
        inset: Math.min(...headings.map((box) => box.left - edge.left)),
        contained: text.every((box) => box.scroll <= box.width + 1),
      };
    });
    expect(bounds.inset).toBeGreaterThanOrEqual(16);
    expect(bounds.contained).toBe(true);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
    await editor.screenshot({
      path: `test-results/evidence/cache-backend-cache-author/safe-cache-${width}.png`,
    });
  });
}

test("malformed safe metadata never echoes a private canary", async ({
  page,
}) => {
  const invalid = safeCache();
  invalid.configured.endpoint = "redis://private-canary:1";
  await mockSettings(page, { role: "viewer", safe: true, metadata: invalid });
  const editor = page.getByRole("region", {
    name: "Response cache backend",
    exact: true,
  });
  await expect(editor).toContainText("Cache policy metadata unavailable");
  await expect(editor).not.toContainText("private-canary");
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`cache editor fits at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height });
    await mockSettings(page);
    const editor = page.getByRole("region", {
      name: "Response cache backend",
      exact: true,
    });
    await expect(editor).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
    // Form controls are inset from the panel edge like the other settings.
    const inset = await editor.evaluate((panel) => {
      const field = panel
        .querySelector(".identity-grid")
        .getBoundingClientRect();
      return field.left - panel.getBoundingClientRect().left;
    });
    expect(inset).toBeGreaterThanOrEqual(16);
    // Inverse control: the CA textarea uses the themed control styles.
    const bg = await editor
      .locator("textarea")
      .evaluate((el) => getComputedStyle(el).backgroundColor);
    expect(bg).toBe("rgb(12, 24, 35)");
    await editor.screenshot({
      path: `test-results/screenshots/cache-backend-${width}.png`,
    });
  });
}

for (const width of [1440, 390])
  test(`V7 poisoned cache catalog invalidates a private pending reply at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { config } = await mockSettings(page, { safe: true });
    const editor = page.getByRole("region", {
      name: "Response cache backend",
      exact: true,
    });
    let release, arrived;
    const held = new Promise((r) => (release = r));
    const started = new Promise((r) => (arrived = r));
    await page.route("**/api/v1/admin/cache-backend", async (route) => {
      if (route.request().method() !== "PUT") return route.fallback();
      arrived();
      await held;
      return route.fulfill({ json: fixtures.cacheBackend });
    });
    await editor.getByRole("button", { name: "Test and save" }).click();
    await started;
    config.infrastructure.parameter_catalog = { version: 7, parameters: [] };
    await (
      await featureRow(page, "weighted routing")
    )
      .getByRole("button", { name: "Disable", exact: true })
      .click();
    await expect(editor.getByLabel("Connection URL")).toHaveCount(0);
    await expect(editor).toContainText("Cache policy metadata unavailable");
    const completed = page.waitForResponse(
      (r) =>
        r.url().endsWith("/cache-backend") && r.request().method() === "PUT",
    );
    release();
    await completed;
    await expect(editor.getByLabel("Connection URL")).toHaveCount(0);
  });
