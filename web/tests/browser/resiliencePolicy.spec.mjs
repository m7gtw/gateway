import current from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";

// This panel is the circuit-only editor a console shows for catalogs without
// active resilience metadata (version 22 and older, as an older replica serves
// during a rollout). From version 23 the active resilience editor replaces it;
// active-resilience.spec covers that editor.
const catalog = trustedParameterCatalog(22);

async function openPolicy(
  page,
  {
    viewer = false,
    disabled = false,
    conflict = false,
    writeStatus = 0,
    responseOverride = {},
    streamRefresh = false,
    initialVersion = 7,
    bootView = true,
    metadata = catalog,
    poisonOnStreamSave = false,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(metadata),
  };
  config.features.resilience_management = !disabled;
  config.features.boot_settings_view = bootView;
  if (streamRefresh) {
    config.features.stream_timeouts = true;
    config.features.stream_timeout_management = true;
  }
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (x) => !x.endsWith(":manage"),
    );
  }
  config.permissions.push("resilience:read");
  if (!viewer) config.permissions.push("resilience:manage");
  config.features.weighted_routing = false;
  config.features.destination_limits = false;
  const writes = [];
  let source = "yaml",
    version = initialVersion,
    threshold = 3,
    ms = 30000;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/resiliency") {
      if (req.method() !== "GET") {
        writes.push({
          method: req.method(),
          body: req.postDataJSON(),
          csrf: req.headers()["x-csrf-token"],
        });
        if (conflict || writeStatus)
          return route.fulfill({
            status: writeStatus || 409,
            json: { error: { message: "Configuration changed" } },
          });
        version++;
        if (req.method() === "DELETE") {
          source = "yaml";
          threshold = 3;
          ms = 30000;
        } else {
          source = "console";
          threshold =
            req.postDataJSON().resiliency.circuit_breaker.failure_threshold;
          ms = 5000;
        }
        return route.fulfill({ status: 204 });
      }
      return route.fulfill({
        json: {
          version,
          source,
          resiliency: {
            circuit_breaker: {
              failure_threshold: threshold,
              open_duration: `${ms}ms`,
            },
          },
          effective: { failure_threshold: threshold, open_duration_ms: ms },
          ...(config.features.boot_settings_view
            ? {
                settings: [
                  {
                    key: "resiliency.circuit_breaker.failure_threshold",
                    group: "resilience",
                    value: String(threshold),
                    default: "3",
                    source: source === "console" ? "console" : "yaml",
                    restart_required: source !== "console",
                  },
                  {
                    key: "resiliency.circuit_breaker.open_duration",
                    group: "resilience",
                    value: `${ms}ms`,
                    default: "30s",
                    source: source === "console" ? "console" : "yaml",
                    restart_required: source !== "console",
                  },
                ],
              }
            : {}),
          ...responseOverride,
        },
      });
    }
    if (path === "/stream-timeouts" && streamRefresh) {
      if (req.method() !== "GET") {
        version++;
        config.version = version;
        if (poisonOnStreamSave) {
          config.infrastructure.parameter_catalog = {
            version: 6,
            parameters: [],
          };
          return route.fulfill({ status: 204 });
        }
        config.admin_role = "viewer";
        config.permissions = config.permissions.filter(
          (p) => p !== "resilience:manage",
        );
        return route.fulfill({ status: 204 });
      }
      return route.fulfill({
        json: {
          version,
          override: null,
          effective: {
            first_byte: "1m",
            idle: "2m",
            max_duration: "30m",
            write_stall: "1m",
          },
          sources: {
            first_byte: "default",
            idle: "default",
            max_duration: "default",
            write_stall: "default",
          },
        },
      });
    }
    if (req.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Unexpected write" } },
      });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/resilience"
              ? {
                  scope: "process",
                  process_instance_id: "synthetic",
                  observed_at: fixtures.event.at,
                  failure_threshold: 3,
                  open_duration_ms: 30000,
                  items: [],
                }
              : path === "/keys"
                ? { data: fixtures.keys }
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Providers", exact: true })
    .click();
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  return {
    writes,
    config,
    updateVersion: () => version++,
    panel: page.getByRole("region", {
      name: "Circuit breaker policy",
      exact: true,
    }),
  };
}
for (const width of [1440, 390])
  test(`circuit policy editor uses captured version and keeps layout at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { writes, panel } = await openPolicy(page);
    await panel
      .getByRole("button", { name: "Edit circuit policy", exact: true })
      .click();
    await panel.getByLabel("Consecutive failures", { exact: true }).fill("2");
    await panel.getByLabel("Open duration", { exact: true }).fill("5s");
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth <=
          document.documentElement.clientWidth,
      ),
    ).toBe(true);
    await panel
      .getByRole("button", { name: "Save circuit policy", exact: true })
      .click();
    await expect(panel).toContainText("Source: console");
    expect(writes[0]).toEqual({
      method: "PUT",
      csrf: "synthetic-csrf",
      body: {
        version: 7,
        resiliency: {
          circuit_breaker: { failure_threshold: 2, open_duration: "5s" },
        },
      },
    });
    await panel
      .getByRole("button", {
        name: "Revert circuit policy to YAML",
        exact: true,
      })
      .click();
    await expect(panel).toContainText("Source: yaml");
    expect(writes[1].body).toEqual({ version: 8 });
  });
test("a catalog with active resilience metadata replaces the circuit-only editor", async ({
  page,
}) => {
  expect(current.version).toBeGreaterThan(22);
  const { panel } = await openPolicy(page, { metadata: current });
  const active = page.getByRole("region", {
    name: "Resilience policy",
    exact: true,
  });
  // The active editor, not the read-only fallback that shares its title.
  await expect(active).toContainText("Versioned configuration for new work.");
  await expect(active).not.toContainText("remain read only");
  await expect(panel).toHaveCount(0);
});
test("circuit policy conflict preserves draft, read-only roles cannot edit and flag hides panel", async ({
  page,
}) => {
  let { panel, writes } = await openPolicy(page, { conflict: true });
  await panel
    .getByRole("button", { name: "Edit circuit policy", exact: true })
    .click();
  await panel.getByLabel("Open duration", { exact: true }).fill("5s");
  await panel
    .getByRole("button", { name: "Save circuit policy", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText("Configuration changed");
  await expect(panel.getByLabel("Open duration", { exact: true })).toHaveValue(
    "5s",
  );
  expect(writes).toHaveLength(1);
  await page.unrouteAll();
  ({ panel } = await openPolicy(page, { viewer: true }));
  await expect(panel).toBeVisible();
  await expect(
    panel.getByRole("button", { name: "Edit circuit policy", exact: true }),
  ).toHaveCount(0);
  await page.unrouteAll();
  ({ panel } = await openPolicy(page, { disabled: true }));
  await expect(panel).toHaveCount(0);
});

test("W1 circuit rejects unsafe policy versions before offering an edit", async ({
  page,
}) => {
  const { panel } = await openPolicy(page, {
    responseOverride: { version: Number.MAX_SAFE_INTEGER + 1 },
  });
  await expect(
    panel.getByRole("button", { name: "Edit circuit policy", exact: true }),
  ).toHaveCount(0);
  await expect(panel.getByRole("alert")).toContainText(
    "Invalid resilience policy response",
  );
});
test("W1 circuit rejects unknown source and invalid bounds without echoing canaries", async ({
  page,
}) => {
  const { panel } = await openPolicy(page, {
    responseOverride: {
      source: "PRIVATE_SOURCE",
      effective: { failure_threshold: 101, open_duration_ms: 999 },
    },
  });
  await expect(panel.getByRole("alert")).toContainText(
    "Invalid resilience policy response",
  );
  await expect(panel).not.toContainText("PRIVATE_SOURCE");
  await expect(
    panel.getByRole("button", { name: "Edit circuit policy", exact: true }),
  ).toHaveCount(0);
});
test("W1 observed policy denial clears snapshot and correction draft", async ({
  page,
}) => {
  for (const status of [401, 403, 404]) {
    await page.unrouteAll();
    const { panel } = await openPolicy(page, { writeStatus: status });
    await panel
      .getByRole("button", { name: "Edit circuit policy", exact: true })
      .click();
    await panel.getByLabel("Open duration", { exact: true }).fill("5s");
    await panel
      .getByRole("button", { name: "Save circuit policy", exact: true })
      .click();
    await expect(
      panel.getByLabel("Open duration", { exact: true }),
    ).toHaveCount(0);
    await expect(
      panel.getByRole("button", { name: "Edit circuit policy", exact: true }),
    ).toHaveCount(0);
  }
});
test("W1 manage permission loss observed from another editor clears circuit draft", async ({
  page,
}) => {
  const { panel } = await openPolicy(page, { streamRefresh: true });
  await panel
    .getByRole("button", { name: "Edit circuit policy", exact: true })
    .click();
  await panel.getByLabel("Open duration", { exact: true }).fill("5s");
  const stream = page.getByRole("region", {
    name: "Stream timeouts",
    exact: true,
  });
  await stream
    .getByRole("button", { name: "Edit stream timeouts", exact: true })
    .click();
  await stream.getByLabel("Idle between bytes", { exact: true }).fill("0s");
  await stream
    .getByRole("button", { name: "Save stream timeouts", exact: true })
    .click();
  await expect(panel).toContainText("configuration version 8");
  await expect(panel.getByLabel("Open duration", { exact: true })).toHaveCount(
    0,
  );
});

test("W1 an obsolete policy response cannot restore a draft after observed access loss", async ({
  page,
}) => {
  const { panel } = await openPolicy(page, { streamRefresh: true });
  await panel
    .getByRole("button", { name: "Edit circuit policy", exact: true })
    .click();
  await panel.getByLabel("Open duration", { exact: true }).fill("5s");
  let release, arrived;
  const held = new Promise((resolve) => {
    release = resolve;
  });
  const started = new Promise((resolve) => {
    arrived = resolve;
  });
  let intercept = true;
  await page.route("**/api/v1/admin/resiliency", async (route) => {
    if (!intercept || route.request().method() !== "GET")
      return route.fallback();
    intercept = false;
    arrived();
    await held;
    await route.fulfill({
      json: {
        version: 7,
        source: "yaml",
        resiliency: {
          circuit_breaker: { failure_threshold: 3, open_duration: "30s" },
        },
        effective: { failure_threshold: 3, open_duration_ms: 30000 },
      },
    });
  });
  await panel
    .getByRole("button", { name: "Reload circuit policy", exact: true })
    .click();
  await started;
  const aborted = page.waitForEvent("requestfailed", {
    predicate: (request) =>
      new URL(request.url()).pathname.endsWith("/resiliency"),
  });
  const stream = page.getByRole("region", {
    name: "Stream timeouts",
    exact: true,
  });
  await stream
    .getByRole("button", { name: "Edit stream timeouts", exact: true })
    .click();
  await stream.getByLabel("Idle between bytes", { exact: true }).fill("0s");
  await stream
    .getByRole("button", { name: "Save stream timeouts", exact: true })
    .click();
  await aborted;
  await expect(panel).toContainText("configuration version 8");
  release();
  await expect(panel.getByLabel("Open duration", { exact: true })).toHaveCount(
    0,
  );
  await expect(
    panel.getByRole("button", { name: "Edit circuit policy", exact: true }),
  ).toHaveCount(0);
  await expect(panel).toContainText("configuration version 8");
  await expect(panel).not.toContainText("configuration version 7");
});

for (const width of [1440, 390]) {
  test(`W1 circuit metadata keeps defaults and hot override distinct at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { panel, writes } = await openPolicy(page, { initialVersion: 0 });
    await expect(panel).toContainText("configuration version 0");
    await expect(
      panel.getByLabel("Failure threshold value", { exact: true }),
    ).toHaveText("3");
    await expect(
      panel.getByLabel("Failure threshold default", { exact: true }),
    ).toHaveText("3");
    await expect(
      panel.getByLabel("Failure threshold source", { exact: true }),
    ).toHaveText("YAML");
    await expect(
      panel.getByLabel("Open duration default", { exact: true }),
    ).toHaveText("30s");
    await expect(
      panel.getByLabel("Open duration source", { exact: true }),
    ).toHaveText("YAML");
    await expect(panel).toContainText("YAML file edits require a rollout");
    await panel.screenshot({
      path: testInfo.outputPath(`circuit-yaml-${width}.png`),
    });
    await panel
      .getByRole("button", { name: "Edit circuit policy", exact: true })
      .click();
    await panel.getByLabel("Open duration", { exact: true }).fill("5s");
    await panel
      .getByRole("button", { name: "Save circuit policy", exact: true })
      .click();
    await expect(
      panel.getByLabel("Open duration source", { exact: true }),
    ).toHaveText("Console");
    await expect(panel).toContainText("Runtime override");
    expect(writes[0].body.version).toBe(0);
    await panel.screenshot({
      path: testInfo.outputPath(`circuit-console-${width}.png`),
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await panel
      .getByRole("button", {
        name: "Revert circuit policy to YAML",
        exact: true,
      })
      .click();
    await expect(
      panel.getByLabel("Open duration source", { exact: true }),
    ).toHaveText("YAML");
    expect(errors).toEqual([]);
  });
  test(`W1 unknown circuit metadata is read-only safe and boot view is independent at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const unknown = [
      {
        key: "resiliency.circuit_breaker.failure_threshold",
        group: "resilience",
        value: null,
        default: "3",
        source: null,
        restart_required: true,
      },
      {
        key: "resiliency.circuit_breaker.open_duration",
        group: "resilience",
        value: null,
        default: "30s",
        source: null,
        restart_required: true,
      },
    ];
    let { panel } = await openPolicy(page, {
      viewer: true,
      responseOverride: { settings: unknown },
    });
    await expect(
      panel.getByLabel("Failure threshold value", { exact: true }),
    ).toHaveText("Unavailable");
    await expect(
      panel.getByLabel("Open duration source", { exact: true }),
    ).toHaveText("Unavailable");
    await expect(
      panel.getByRole("button", { name: "Edit circuit policy", exact: true }),
    ).toHaveCount(0);
    await panel.screenshot({
      path: testInfo.outputPath(`circuit-unavailable-${width}.png`),
    });
    await page.unrouteAll();
    ({ panel } = await openPolicy(page, { bootView: false }));
    await expect(
      panel.getByLabel("Circuit policy metadata", { exact: true }),
    ).toHaveCount(0);
    await expect(
      panel.getByRole("button", { name: "Edit circuit policy", exact: true }),
    ).toBeVisible();
  });
}
for (const status of [400, 409, 422])
  test(`W1 authorized ${status} correction keeps version zero draft without rebase`, async ({
    page,
  }) => {
    const { panel, writes, updateVersion } = await openPolicy(page, {
      initialVersion: 0,
      writeStatus: status,
    });
    await panel
      .getByRole("button", { name: "Edit circuit policy", exact: true })
      .click();
    await panel.getByLabel("Open duration", { exact: true }).fill("5s");
    updateVersion();
    await panel
      .getByRole("button", { name: "Reload circuit policy", exact: true })
      .click();
    await expect(panel).toContainText("configuration version 1");
    await panel
      .getByRole("button", { name: "Save circuit policy", exact: true })
      .click();
    await expect(panel.getByRole("alert")).toContainText(
      "Configuration changed",
    );
    await expect(
      panel.getByLabel("Open duration", { exact: true }),
    ).toHaveValue("5s");
    expect(writes[0].body.version).toBe(0);
    await panel
      .getByRole("button", { name: "Save circuit policy", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes).toHaveLength(2);
    expect(writes[1].body.version).toBe(0);
  });

for (const width of [1440, 390])
  test(`V6 observed poisoned catalog clears managed drafts at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { panel, writes } = await openPolicy(page, {
      streamRefresh: true,
      poisonOnStreamSave: true,
    });
    await panel
      .getByRole("button", { name: "Edit circuit policy", exact: true })
      .click();
    await panel
      .getByLabel("Open duration", { exact: true })
      .fill("0".repeat(100) + "1s");
    await expect(
      panel.getByLabel("Open duration", { exact: true }),
    ).toHaveValue("0".repeat(100) + "1s");
    const stream = page.getByRole("region", {
      name: "Stream timeouts",
      exact: true,
    });
    await stream
      .getByRole("button", { name: "Edit stream timeouts", exact: true })
      .click();
    await stream.getByLabel("Idle between bytes", { exact: true }).fill("0s");
    await stream
      .getByRole("button", { name: "Save stream timeouts", exact: true })
      .click();
    await expect(panel.getByRole("alert")).toContainText(
      "Policy metadata unavailable",
    );
    await expect(
      panel.getByLabel("Open duration", { exact: true }),
    ).toHaveCount(0);
    await expect(
      panel.getByRole("button", { name: "Edit circuit policy", exact: true }),
    ).toHaveCount(0);
    expect(writes).toHaveLength(0);
  });
