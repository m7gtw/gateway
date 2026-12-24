import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

async function open(
  page,
  {
    width = 1440,
    viewer = false,
    disabled = false,
    unowned = false,
    malformed = false,
    unknownCapture = false,
    env = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.boot_settings_management = !disabled;
  config.permissions.push("boot_settings:read");
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (value) => !value.endsWith(":manage"),
    );
  } else config.permissions.push("boot_settings:manage");
  config.feature_catalog.push({
    id: "boot_settings_management",
    group: "Observability",
    description: "Restart-required HTTP policy",
    enabled: !disabled,
    base_enabled: false,
    source: "console",
    runtime_mutable: true,
  });
  let version = 4,
    override = null,
    status = 204,
    held = null,
    holdNext = false;
  const reads = [],
    writes = [],
    errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const base = {
    read_timeout: "30s",
    read_header_timeout: "5s",
    idle_timeout: "1m",
    listen_backlog: 4096,
  };
  let applied = { ...base, read_timeout: env ? "45s" : "30s" },
    appliedSources = {
      read_timeout: env ? "environment" : "yaml",
      read_header_timeout: "yaml",
      idle_timeout: "yaml",
      listen_backlog: "yaml",
    },
    instance = "a".repeat(32);
  // The server omits a default backlog from the override; desired is
  // always the normalized value.
  const next = () =>
    Object.fromEntries(
      Object.entries({ ...base, ...(override ?? {}) }).map(([k, v]) => [
        k,
        k === "read_timeout" && env ? "45s" : v || base[k],
      ]),
    );
  const nextSources = () => ({
    read_timeout: env ? "environment" : override ? "console" : "yaml",
    read_header_timeout: override ? "console" : "yaml",
    idle_timeout: override ? "console" : "yaml",
    listen_backlog: override ? "console" : "yaml",
  });
  const snapshot = () => ({
    version,
    process_instance_id: instance,
    override,
    desired: unknownCapture ? null : next(),
    desired_sources: unknownCapture ? null : nextSources(),
    applied: unknownCapture ? null : applied,
    applied_sources: unknownCapture ? null : appliedSources,
    pending_restart: unknownCapture
      ? null
      : Object.keys(base).some(
          (k) =>
            next()[k] !== applied[k] || nextSources()[k] !== appliedSources[k],
        ),
    restart_required: true,
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/boot-settings") {
      if (request.method() === "GET") {
        // The console opts in to the V25 restart DTO with the backlog.
        expect(new URL(request.url()).search).toBe(
          "?parameter_catalog_version=25",
        );
        reads.push(path);
        const value = malformed
          ? {
              ...snapshot(),
              desired: "PRIVATE_VALUE",
              endpoint: "PRIVATE_URL",
            }
          : snapshot();
        if (holdNext) {
          holdNext = false;
          await new Promise((resolve) => {
            held = { release: resolve };
          });
        }
        return route.fulfill({ json: value });
      }
      writes.push({
        method: request.method(),
        body: request.postDataJSON(),
        csrf: request.headers()["x-csrf-token"],
      });
      if (status !== 204)
        return route.fulfill({
          status,
          json: { error: { message: "PRIVATE_DIAGNOSTIC" } },
        });
      expect(request.postDataJSON().version).toBe(version);
      version++;
      override =
        request.method() === "DELETE" ? null : request.postDataJSON().server;
      return route.fulfill({ status: 204 });
    }
    if (
      path === "/features/boot_settings_management" &&
      request.method() === "PUT"
    ) {
      config.features.boot_settings_management = request.postDataJSON().enabled;
      config.feature_catalog.at(-1).enabled =
        config.features.boot_settings_management;
      version++;
      return route.fulfill({ status: 204 });
    }
    if (request.method() !== "GET")
      return route.fulfill({ status: 405, json: {} });
    config.version = version;
    if (path === "/price-book")
      return route.fulfill({ json: { version, source: "yaml", prices: [] } });
    const value =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/keys"
              ? { data: fixtures.keys }
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [] };
    return route.fulfill({ json: value });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  await openSettingsGroup(page, "Gateway");
  if (width < 768) {
    await expect(nav).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((node) => node.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
  return {
    restart: () => {
      applied = next();
      appliedSources = nextSources();
      instance = instance[0] === "a" ? "b".repeat(32) : "c".repeat(32);
    },
    panel: page.getByRole("region", {
      name: "Restart-required settings",
      exact: true,
    }),
    reads,
    writes,
    errors,
    conflict: () => {
      version++;
      status = 409;
    },
    allowWrites: () => {
      status = 204;
    },
    denyWrites: () => {
      status = 403;
    },
    demote: () => {
      status = 403;
      config.admin_role = "viewer";
      config.can_manage = false;
      config.permissions = config.permissions.filter(
        (value) => !value.endsWith(":manage"),
      );
    },
    hold: () => {
      holdNext = true;
    },
    held: () => held,
  };
}

for (const width of [1440, 390]) {
  test(`boot policy save is not hot, restart adopts and reversion waits at ${width}`, async ({
    page,
  }, info) => {
    const { panel, writes, errors, restart } = await open(page, { width });
    const input = panel.getByLabel("Next request read timeout", {
      exact: true,
    });
    await expect(input).toHaveValue("30s");
    await input.fill("1m");
    await panel
      .getByRole("button", { name: "Save for next startup", exact: true })
      .click();
    await expect(panel).toContainText("Restart pending");
    const read = panel.getByRole("region", {
      name: "Request read timeout",
      exact: true,
    });
    await expect(read).toContainText("30s · yaml");
    await expect(read).toContainText("1m · console");
    expect(writes[0]).toEqual({
      method: "PUT",
      body: {
        version: 4,
        server: {
          read_timeout: "1m",
          read_header_timeout: "5s",
          idle_timeout: "1m",
        },
      },
      csrf: "synthetic-csrf",
    });
    restart();
    await panel
      .getByRole("button", { name: "Reload restart state", exact: true })
      .click();
    await expect(panel).toContainText("Current values and sources match");
    await expect(read).not.toContainText("30s · yaml");
    await expect(panel).toContainText("legacy Boot settings table");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(errors).toEqual([]);
    await panel.scrollIntoViewIfNeeded();
    await panel.screenshot({ path: info.outputPath(`boot-${width}.png`) });
    await panel
      .getByRole("button", { name: "Revert next startup to YAML", exact: true })
      .click();
    await expect(panel).toContainText("Restart pending");
    await expect(read).toContainText("1m · console");
    await expect(read).toContainText("30s · yaml");
    restart();
    await panel
      .getByRole("button", { name: "Reload restart state", exact: true })
      .click();
    await expect(panel).toContainText("Current values and sources match");
    expect(writes[1]).toEqual({
      method: "DELETE",
      body: { version: 5 },
      csrf: "synthetic-csrf",
    });
  });
  test(`boot policy conflict requires version review at ${width}`, async ({
    page,
  }) => {
    const { panel, writes, conflict, allowWrites } = await open(page, {
      width,
    });
    await expect(
      panel.getByLabel("Next header read timeout", { exact: true }),
    ).toHaveValue("5s");
    await panel
      .getByLabel("Next header read timeout", { exact: true })
      .fill("1s");
    conflict();
    await panel
      .getByRole("button", { name: "Save for next startup", exact: true })
      .click();
    await expect(panel.getByRole("alert")).toContainText(
      "Your draft is preserved",
    );
    await panel
      .getByRole("button", { name: "Reload restart state", exact: true })
      .click();
    await expect(panel.getByRole("status")).toContainText(
      "Draft version 4; current version 5",
    );
    await panel
      .getByRole("button", {
        name: "Keep draft with current version",
        exact: true,
      })
      .click();
    allowWrites();
    await panel
      .getByRole("button", { name: "Save for next startup", exact: true })
      .click();
    await expect(panel).toContainText("Restart pending");
    expect(writes.map((w) => w.body.version)).toEqual([4, 5]);
  });
}
test("boot policy viewer, disabled feature, unknown factory and malformed state never write", async ({
  page,
}) => {
  for (const options of [
    { viewer: true },
    { disabled: true },
    { unknownCapture: true },
    { malformed: true },
  ]) {
    await page.unrouteAll({ behavior: "wait" });
    const { panel, reads, writes } = await open(page, options);
    if (options.disabled) {
      await expect(panel).toHaveCount(0);
      expect(reads).toEqual([]);
    } else {
      await expect(panel).toBeVisible();
      await expect(panel.locator("form")).toHaveCount(0);
      if (options.unknownCapture)
        await expect(panel).toContainText("no owned HTTP startup observation");
      if (options.malformed)
        await expect(panel.getByRole("alert")).toContainText("unavailable");
    }
    expect(writes).toEqual([]);
    await expect(page.locator("body")).not.toContainText("PRIVATE_VALUE");
  }
});
test("boot policy keeps raw masked choice and empty default without zero acceptance", async ({
  page,
}) => {
  const { panel, writes, restart } = await open(page, { env: true });
  const input = panel.getByLabel("Next request read timeout", { exact: true });
  await expect(input).toHaveValue("45s");
  await input.fill("0s");
  await expect(
    panel.getByRole("button", { name: "Save for next startup", exact: true }),
  ).toBeDisabled();
  await input.fill("");
  await panel
    .getByRole("button", { name: "Save for next startup", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.server.read_timeout).toBe("");
  await expect(input).toHaveValue("");
  await expect(panel).toContainText("An environment override wins");
  restart();
  await panel
    .getByRole("button", { name: "Reload restart state", exact: true })
    .click();
  await expect(panel).toContainText("Current values and sources match");
  await expect(
    panel.getByRole("region", { name: "Request read timeout", exact: true }),
  ).toContainText("45s · environment");
});
test("boot policy management cannot return from a viewer-only read after denial", async ({
  page,
}) => {
  const { panel, writes, demote } = await open(page);
  await expect(
    panel.getByLabel("Next header read timeout", { exact: true }),
  ).toHaveValue("5s");
  await panel
    .getByLabel("Next header read timeout", { exact: true })
    .fill("1s");
  demote();
  await panel
    .getByRole("button", { name: "Save for next startup", exact: true })
    .click();
  await expect(panel.locator("form")).toHaveCount(0);
  await panel
    .getByRole("button", { name: "Reload restart state", exact: true })
    .click();
  await expect(panel).toContainText("Current values and sources match");
  await expect(panel.locator("form")).toHaveCount(0);
  expect(writes).toHaveLength(1);
  await expect(page.locator("body")).not.toContainText("PRIVATE_DIAGNOSTIC");
});
