import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

async function setup(
  page,
  { width = 1440, enabled = true, operator = false, malformed = false } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const c = structuredClone(fixtures.config);
  if (operator) {
    c.admin_role = "operator";
    c.can_manage = false;
    c.permissions = ["features:read", "config:read", "session:read"];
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
    key_rotation: {
      provider: {
        enabled,
        current_configured: true,
        previous_configured: true,
        previous_read_enabled: enabled,
        source: "yaml",
        restart_required: true,
      },
      session: {
        enabled,
        current_configured: true,
        previous_configured: true,
        previous_valid_until: "2030-01-01T00:00:00Z",
        previous_verification_active: enabled,
        source: "yaml",
        restart_required: true,
      },
      reencrypt: {
        page_size: 256,
        timeout: "2m0s",
        max_ciphertext_mib: 128,
        source: "default",
        restart_required: false,
        requires_offline: true,
      },
    },
  };
  if (malformed)
    c.infrastructure.key_rotation.session.private_key_ref =
      "PRIVATE_KEY_REFERENCE";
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
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : path === "/keys"
                    ? { data: fixtures.keys }
                    : { data: [], items: [] },
    });
  });
  await page.goto("/ui/#/configuration");
  await page.locator(".app-shell").waitFor();
  return {
    panel: page.getByRole("region", {
      name: "Encryption and session key rotation",
      exact: true,
    }),
    writes,
    errors,
  };
}
for (const width of [1440, 390])
  test(`read-only startup key rotation status stays bounded at ${width}`, async ({
    page,
  }, info) => {
    const { panel, writes, errors } = await setup(page, { width });
    await expect(panel).toContainText("Active at observation");
    await expect(panel).toContainText("Restart required");
    await expect(panel).toContainText("2030-01-01T00:00:00Z");
    await expect(panel).toContainText("no embedded expiry");
    await expect(panel.locator("input,button,form")).toHaveCount(0);
    await panel.evaluate((element) => {
      element.scrollIntoView({ block: "start" });
      let parent = element.parentElement;
      while (parent) {
        if (
          parent.scrollHeight > parent.clientHeight &&
          ["auto", "scroll"].includes(getComputedStyle(parent).overflowY)
        ) {
          parent.scrollTop -= 88;
          return;
        }
        parent = parent.parentElement;
      }
      window.scrollBy(0, -88);
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: info.outputPath(`key-rotation-${width}-viewport.png`),
    });
    expect(writes).toEqual([]);
    expect(errors).toEqual([]);
  });
test("disabled rotation preserves visible staged cutoff without claiming active verification", async ({
  page,
}) => {
  const { panel, writes } = await setup(page, { enabled: false });
  await expect(panel).toContainText("2030-01-01T00:00:00Z");
  await expect(panel).not.toContainText("Active at observation");
  await expect(panel).toContainText("Disabled");
  expect(writes).toEqual([]);
});
test("rotation status rejects private or contradictory projections", async ({
  page,
}) => {
  const { panel } = await setup(page, { malformed: true });
  await expect(panel).toContainText("unavailable");
  await expect(page.locator("body")).not.toContainText("PRIVATE_KEY_REFERENCE");
});
test("operator never receives the unrelated global infrastructure rotation panel", async ({
  page,
}) => {
  const { panel } = await setup(page, { operator: true });
  await expect(panel).toHaveCount(0);
  await expect(
    page.getByRole("region", {
      name: "Infrastructure configuration",
      exact: true,
    }),
  ).toHaveCount(0);
});
