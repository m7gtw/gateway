import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold, controlHeight } from "./fixtures.mjs";
import {
  activeCatalog,
  policyV2,
  statusV2,
  activeFlags,
} from "../activeResilienceFixtures.mjs";
async function open(
  page,
  {
    width = 1440,
    denied = false,
    malformed = false,
    held = false,
    viewer = false,
    disabled = false,
    refresh = null,
  } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  config.infrastructure = { parameter_catalog: activeCatalog() };
  Object.assign(config.features, activeFlags(), {
    resilience_management: !disabled,
  });
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (x) => !x.endsWith(":manage"),
    );
  }
  // Another editor's save refreshes the configuration this panel reads.
  if (refresh)
    Object.assign(config.features, {
      stream_timeouts: true,
      stream_timeout_management: true,
    });
  config.resilience_access = { health_write: true, shared_write: true };
  config.target_health_access = { write: true };
  config.models[0].targets[0].health_check = {
    method: "GET",
    path: "/health",
    success_statuses: [200],
  };
  const policy = policyV2(config.version),
    status = statusV2(config.version);
  if (malformed) status.health.items[0].checked_at = null;
  const writes = [],
    queries = [],
    errors = [];
  let release, complete, started;
  const completed = new Promise((r) => (complete = r));
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      u = new URL(request.url()),
      path = u.pathname.replace("/api/v1/admin", "");
    if (refresh && path === "/stream-timeouts") {
      if (request.method() !== "GET") {
        refresh(config);
        return route.fulfill({ status: 204 });
      }
      return route.fulfill({
        json: {
          version: config.version,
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
    if (request.method() !== "GET") {
      writes.push({ path, body: request.postDataJSON() });
      if (held) {
        held = false;
        started = true;
        await new Promise((r) => (release = r));
      }
      return route
        .fulfill({
          status: denied ? 403 : 409,
          json: {
            error: {
              message: denied ? "Policy denied" : "Reviewed policy conflict",
            },
          },
        })
        .catch(() => {})
        .finally(() => complete());
    }
    queries.push(path + u.search);
    return route.fulfill({
      json:
        path === "/config"
          ? config
          : path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/resiliency"
              ? policy
              : path === "/resilience"
                ? status
                : path === "/analytics"
                  ? fixtures.report
                  : path === "/catalog/models"
                    ? fixtures.catalog
                    : { items: [], data: [] },
    });
  });
  await page.goto("/ui/#/providers");
  await page.locator(".app-shell").waitFor();
  await page.getByRole("tablist", { name: "Provider views" }).waitFor();
  const tab = page.getByRole("tab", { name: "Resilience", exact: true });
  if (await tab.count()) await tab.click();
  if (!viewer && !disabled)
    await page
      .getByRole("button", { name: "Edit resilience policy", exact: true })
      .waitFor();
  return {
    config,
    writes,
    queries,
    errors,
    held: () => !!started,
    release: async () => {
      release?.();
      await completed;
    },
  };
}
for (const width of [1440, 390])
  test(`active resilience policy and target edits retain reviewed CAS and responsive theme at ${width}`, async ({
    page,
  }) => {
    const state = await open(page, { width }),
      panel = page.getByRole("region", {
        name: "Resilience policy",
        exact: true,
      });
    await page
      .getByRole("button", { name: "Edit resilience policy", exact: true })
      .click();
    await panel
      .getByRole("button", { name: "Set probe defaults", exact: true })
      .click();
    await panel
      .getByRole("textbox", { name: "health_checks.interval", exact: true })
      .fill("1s");
    await panel
      .getByRole("textbox", { name: "health_checks.timeout", exact: true })
      .fill("100ms");
    await panel
      .getByRole("textbox", { name: "health_checks.stale_after", exact: true })
      .fill("3s");
    const input = panel.getByRole("textbox", {
      name: "health_checks.interval",
      exact: true,
    });
    const style = await input.evaluate((el) => ({
      height: el.getBoundingClientRect().height,
      box: getComputedStyle(el).boxSizing,
      background: getComputedStyle(el).backgroundColor,
    }));
    expect(style.height).toBeGreaterThanOrEqual(await controlHeight(page));
    expect(style.box).toBe("border-box");
    expect(style.background).not.toBe("rgb(255, 255, 255)");
    await page
      .getByRole("heading", {
        name: "Active endpoint observations",
        exact: true,
      })
      .waitFor();
    await panel.screenshot({
      path: test.info().outputPath(`loaded-resilience-policy-${width}.png`),
    });
    await page
      .getByRole("region", {
        name: "Destination health and circuit state",
        exact: true,
      })
      .screenshot({
        path: test.info().outputPath(`loaded-resilience-status-${width}.png`),
      });
    await panel
      .getByRole("button", { name: "Save resilience policy", exact: true })
      .click();
    await expect(panel.getByRole("alert")).toContainText(
      "Reviewed policy conflict",
    );
    expect(state.writes[0].body.version).toBe(state.config.version);
    expect(state.writes[0].body.resiliency.health_checks).toMatchObject({
      interval: "1s",
      timeout: "100ms",
      stale_after: "3s",
    });
    await expect(input).toHaveValue("1s");
    expect(state.queries).toContain("/resiliency?version=2");
    expect(state.queries).toContain("/resilience?version=2");
    await page.goto("/ui/#/models");
    await page.locator(".app-shell").waitFor();
    await editModel(page);
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Routing and health",
    );
    const group = page
      .getByRole("group", { name: "Active target health", exact: true })
      .first();
    await expect(
      group.getByRole("textbox", { name: "Health path", exact: true }),
    ).toHaveValue("/health");
    const box = await group.getByRole("checkbox").boundingBox();
    expect(box.width).toBeGreaterThanOrEqual(12);
    expect(box.width).toBeLessThanOrEqual(24);
    await group
      .getByRole("textbox", { name: "Successful HTTP statuses", exact: true })
      .fill("200,204");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "Reviewed policy conflict",
    );
    expect(
      state.writes[1].body.model.targets[0].health_check.success_statuses,
    ).toEqual([200, 204]);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(state.errors).toEqual([]);
  });
test("invalid completed-health evidence clears operational state instead of implying healthy availability", async ({
  page,
}) => {
  await open(page, { malformed: true });
  const panel = page.getByRole("region", {
    name: "Destination health and circuit state",
    exact: true,
  });
  await expect(panel.getByRole("alert")).toContainText("Status unavailable");
  await expect(panel.locator(".insight-row")).toHaveCount(0);
  await expect(panel).not.toContainText("healthy · 0 consecutive failures");
});
test("observed write denial discards drafts and fences stale authority across panel remount", async ({
  page,
}) => {
  const state = await open(page, { denied: true }),
    panel = page.getByRole("region", {
      name: "Resilience policy",
      exact: true,
    });
  await panel
    .getByRole("button", { name: "Edit resilience policy", exact: true })
    .click();
  await panel
    .getByRole("textbox", { name: "Open duration", exact: true })
    .fill("20s");
  await panel
    .getByRole("button", { name: "Save resilience policy", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText("Policy denied");
  await expect(
    panel.getByText(
      "Access changed. Recheck permissions and reload the console to restore editing.",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(
    panel.getByRole("textbox", { name: "Open duration", exact: true }),
  ).toHaveCount(0);
  await page.getByRole("tab", { name: "Connections", exact: true }).click();
  await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  await expect(
    panel.getByRole("button", { name: "Edit resilience policy", exact: true }),
  ).toHaveCount(0);
  await expect(
    panel.getByText(
      "Access changed. Recheck permissions and reload the console to restore editing.",
      { exact: true },
    ),
  ).toBeVisible();
  expect(state.writes).toHaveLength(1);
});
test("cancelled in-flight policy save cannot replace a new reviewed draft", async ({
  page,
}) => {
  const state = await open(page, { held: true }),
    panel = page.getByRole("region", {
      name: "Resilience policy",
      exact: true,
    });
  await panel
    .getByRole("button", { name: "Edit resilience policy", exact: true })
    .click();
  await panel
    .getByRole("textbox", { name: "Open duration", exact: true })
    .fill("20s");
  await panel
    .getByRole("button", { name: "Save resilience policy", exact: true })
    .click();
  await expect.poll(state.held).toBe(true);
  await panel
    .getByRole("button", { name: "Cancel resilience policy", exact: true })
    .click();
  await panel
    .getByRole("button", { name: "Edit resilience policy", exact: true })
    .click();
  await panel
    .getByRole("textbox", { name: "Open duration", exact: true })
    .fill("10s");
  await state.release();
  await expect(
    panel.getByRole("textbox", { name: "Open duration", exact: true }),
  ).toHaveValue("10s");
  expect(state.writes).toHaveLength(1);
  expect(state.errors).toEqual([]);
});

test("read-only roles see the active policy without an editor and the flag hides it", async ({
  page,
}) => {
  await open(page, { viewer: true });
  const panel = page.getByRole("region", {
    name: "Resilience policy",
    exact: true,
  });
  await expect(panel).toContainText("configuration version 4");
  await expect(
    panel.getByRole("button", { name: "Edit resilience policy", exact: true }),
  ).toHaveCount(0);
  await page.unrouteAll();
  // A fresh document: the same hash route would not reload the console.
  await page.goto("about:blank");
  const state = await open(page, { disabled: true });
  await expect(
    page.getByRole("region", {
      name: "Destination health and circuit state",
      exact: true,
    }),
  ).toBeVisible();
  await expect(panel).toHaveCount(0);
  expect(state.queries.some((q) => q.startsWith("/resiliency"))).toBe(false);
});
for (const [name, change, after] of [
  [
    "manage permission loss",
    (config) => {
      config.admin_role = "viewer";
      config.permissions = config.permissions.filter(
        (x) => x !== "resilience:manage",
      );
    },
    "configuration version 4",
  ],
  [
    "poisoned catalog",
    (config) => {
      config.infrastructure.parameter_catalog = { version: 6, parameters: [] };
    },
    "New resilience profiles remain read only without their typed metadata.",
  ],
])
  test(`observed ${name} from another editor clears the active policy draft`, async ({
    page,
  }) => {
    const state = await open(page, { refresh: change }),
      panel = page.getByRole("region", {
        name: "Resilience policy",
        exact: true,
      });
    const configReads = () =>
      state.queries.filter((q) => q.startsWith("/config?")).length;
    const reads = configReads();
    const stream = page.getByRole("region", {
      name: "Stream timeouts",
      exact: true,
    });
    let release;
    const refreshGate = new Promise((resolve) => {
      release = resolve;
    });
    await page.route("**/api/v1/admin/config{,?*}", async (route) => {
      await refreshGate;
      await route.fallback();
    });
    await stream
      .getByRole("button", { name: "Edit stream timeouts", exact: true })
      .click();
    await stream.getByLabel("Idle between bytes", { exact: true }).fill("0s");
    try {
      await stream
        .getByRole("button", { name: "Save stream timeouts", exact: true })
        .click();
      await panel
        .getByRole("button", { name: "Edit resilience policy", exact: true })
        .click();
      await panel
        .getByRole("textbox", { name: "Open duration", exact: true })
        .fill("20s");
    } finally {
      release();
    }
    await expect.poll(configReads).toBeGreaterThan(reads);
    await expect(panel).toContainText(after);
    await expect(
      panel.getByRole("textbox", { name: "Open duration", exact: true }),
    ).toHaveCount(0);
    await expect(
      panel.getByRole("button", {
        name: "Edit resilience policy",
        exact: true,
      }),
    ).toHaveCount(0);
    expect(state.writes).toEqual([]);
    expect(state.errors).toEqual([]);
  });
