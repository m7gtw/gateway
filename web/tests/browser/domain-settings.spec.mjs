import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

const specs = {
  realtime: [
    ["max_session", "30m"],
    ["max_sessions_per_key", "100"],
    ["key_session_limits", "0"],
    ["default_max_output_tokens", "4096"],
  ],
  vector_stores: [
    ["max_stores_per_team", "20"],
    ["max_documents", "1000"],
    ["max_bytes", "52428800"],
    ["max_chunks", "5000"],
    ["chunk_chars", "1000"],
    ["chunk_overlap", "150"],
  ],
  secret_manager: [["refresh_seconds", "300"]],
  log_destinations: [
    ["flush_seconds", "10"],
    ["max_batch", "500"],
  ],
};
const rows = (group) =>
  specs[group].map(([key, value]) => ({
    key: `${group}.${key}`,
    group,
    value,
    default: value,
    source: "yaml",
    restart_required: true,
  }));
async function setup(
  page,
  { flag = true, viewer = false, malformed = false } = {},
) {
  const c = structuredClone(fixtures.config);
  c.features.boot_settings_view = flag;
  if (viewer) {
    c.admin_role = "viewer";
    c.can_manage = false;
    c.permissions = c.permissions.filter((x) => !x.endsWith(":manage"));
  }
  c.infrastructure = {
    source: "Startup policy",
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
    realtime_settings: { enabled: false, settings: rows("realtime") },
    vector_settings: { enabled: false, settings: rows("vector_stores") },
    integration_settings: {
      secret_manager: {
        enabled: false,
        configured: true,
        kind: "hashicorp_vault",
        settings: rows("secret_manager"),
      },
      log_destinations: {
        enabled: false,
        configured_count: 1,
        entries: [{ type: "http", settings: rows("log_destinations") }],
      },
    },
  };
  if (malformed) {
    c.infrastructure.realtime_settings.settings[2].value = "private-key-canary";
    c.infrastructure.vector_settings.settings.push({
      ...c.infrastructure.vector_settings.settings[0],
    });
    c.infrastructure.integration_settings.log_destinations.entries[0].endpoint =
      "https://private-target-canary";
  }
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    requests.push(path);
    if (request.method() !== "GET")
      return route.fulfill({
        status: 403,
        json: { error: { message: "Read-only fixture" } },
      });
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = c;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/cache-backend") data = fixtures.cacheBackend;
    else if (path === "/price-book")
      data = { version: c.version, source: "yaml", prices: c.price_book };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  await openSettingsGroup(page, "Gateway");
  if (page.viewportSize().width < 768)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  return requests;
}
for (const width of [1440, 390]) {
  test(`safe startup policy inspector shows decoded sources without activating domains at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const requests = await setup(page, { viewer: true });
    const panel = page.getByLabel("Session, vector and integration policies", {
      exact: true,
    });
    await expect(panel).not.toHaveAttribute("open", "");
    await panel.locator("summary").click();
    await expect(
      panel.getByRole("heading", { name: "Realtime · Disabled", exact: true }),
    ).toBeVisible();
    await expect(
      panel.getByRole("heading", {
        name: "Vector stores · Disabled",
        exact: true,
      }),
    ).toBeVisible();
    await expect(panel).toContainText("Per-key overrides (count only)");
    await expect(panel).toContainText("Default 4096 · YAML · Rollout required");
    await expect(panel).toContainText("Destination 1 · http");
    await expect(panel).toContainText("not live sessions");
    expect(requests).not.toContain("/secret-manager");
    expect(requests).not.toContain("/log-destinations");
    const overflow = await panel.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return {
        document: document.documentElement.scrollWidth > innerWidth,
        children: [...el.querySelectorAll(".setting-row, h3, h4")].some(
          (child) => {
            const b = child.getBoundingClientRect();
            return b.left < r.left + 20 || b.right > r.right - 20 + 1;
          },
        ),
      };
    });
    expect(overflow).toEqual({ document: false, children: false });
    await panel.screenshot({
      path: `test-results/evidence/domain-metadata-author/policies-${width}.png`,
    });
  });
  test(`malformed safe policy metadata fails closed without private echo at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await setup(page, { malformed: true });
    const panel = page.getByLabel("Session, vector and integration policies", {
      exact: true,
    });
    await panel.locator("summary").click();
    await expect(panel).toContainText("Realtime · Unavailable");
    await expect(panel).toContainText("Vector stores · Unavailable");
    await expect(panel).toContainText("Log destination policies unavailable");
    await expect(panel).not.toContainText(/private-key|private-target|https:/);
  });
}
test("disabled metadata visibility omits the inspector", async ({ page }) => {
  await setup(page, { flag: false });
  await expect(
    page.getByLabel("Session, vector and integration policies", {
      exact: true,
    }),
  ).toHaveCount(0);
});
