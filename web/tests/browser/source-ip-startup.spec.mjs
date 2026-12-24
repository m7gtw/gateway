import { test, expect } from "./audited.mjs";
import { editableControls, openSettingsGroup, fixtures } from "./fixtures.mjs";
import { scrollBelow } from "./page-scroll.mjs";
async function setup(
  page,
  { width = 1440, role = "admin", malformed = false, enabled = true } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const c = structuredClone(fixtures.config);
  c.admin_role = role;
  if (role !== "admin") {
    c.can_manage = false;
    c.can_manage_keys = false;
    c.permissions = c.permissions.filter((p) => !p.endsWith(":manage"));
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
      configured: true,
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
    source_ip: {
      enabled,
      client_ip_logging_enabled: false,
      trusted_proxies: enabled ? ["192.0.2.0/24", "2001:db8::/64"] : [],
      admin: { allowed_source_cidrs: [] },
      forwarded_for_max_hops: 32,
      forwarded_for_max_bytes: 4096,
      source: enabled ? "yaml" : "default",
      restart_required: true,
      client_ip_logging_restart_required: false,
      recording_scope: "stdout_and_otlp_only",
    },
  };
  if (malformed)
    c.infrastructure.source_ip.private_network_secret = "PRIVATE_CONFIGURATION";
  const writes = [],
    errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push(path);
      return route.fulfill({ status: 403, json: {} });
    }
    return route.fulfill({
      json:
        path === "/config"
          ? c
          : path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/analytics"
              ? fixtures.report
              : path === "/price-book"
                ? { version: c.version, source: "yaml", prices: [] }
                : { data: [], items: [] },
    });
  });
  await page.goto("/ui/#/configuration");
  if (role !== "operator") await openSettingsGroup(page, "Gateway");
  await page.locator(".app-shell").waitFor();
  return {
    panel: page.getByRole("region", {
      name: "Source IP startup policy",
      exact: true,
    }),
    writes,
    errors,
  };
}
for (const width of [1440, 390])
  test(`source startup inspector is privileged and bounded at ${width}`, async ({
    page,
  }, info) => {
    const { panel, writes, errors } = await setup(page, {
      width,
      role: "viewer",
    });
    await expect(panel).toContainText("192.0.2.0/24");
    await expect(panel).toContainText("No administrative source restriction");
    await expect(panel).toContainText("Structured stdout and OTLP only");
    await expect(panel).toContainText("does not persist client IPs in SQL");
    await expect(editableControls(panel)).toHaveCount(0);
    await panel.evaluate(scrollBelow, 88);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: info.outputPath(`source-startup-${width}-viewport.png`),
    });
    expect(writes).toEqual([]);
    expect(errors).toEqual([]);
  });
test("default source inspector states no trust and no IP persistence", async ({
  page,
}) => {
  const { panel } = await setup(page, { enabled: false });
  await expect(panel).toContainText("No trusted proxies");
  await expect(panel).toContainText("No administrative source restriction");
  await expect(panel).toContainText("Disabled");
});
test("source inspector rejects private malformed metadata", async ({
  page,
}) => {
  const { panel } = await setup(page, { malformed: true });
  await expect(panel).toContainText("unavailable");
  await expect(page.locator("body")).not.toContainText("PRIVATE_CONFIGURATION");
});
test("operator sees no global source trust inspector", async ({ page }) => {
  const { panel } = await setup(page, { role: "operator" });
  await expect(panel).toHaveCount(0);
});
