import {
  featureRow,
  fixtures,
  openSettingsGroup,
  controlHeight,
} from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";

async function open(
  page,
  {
    width = 1440,
    viewer = false,
    disabled = false,
    unowned = false,
    malformed = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.logging_management = !disabled;
  config.permissions.push("logging:read");
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (value) => !value.endsWith(":manage"),
    );
  } else config.permissions.push("logging:manage");
  config.feature_catalog.push({
    id: "logging_management",
    group: "Observability",
    description: "Runtime severity",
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
  const snapshot = () => ({
    version,
    override,
    effective: {
      level: override ?? "info",
      source: override ? "console" : "yaml",
    },
    applied: unowned
      ? { level: null, source: null }
      : { level: override ?? "info", source: override ? "console" : "yaml" },
    restart_required: false,
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/logging") {
      if (request.method() === "GET") {
        reads.push(path);
        const value = malformed
          ? {
              ...snapshot(),
              override: "PRIVATE_VALUE",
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
        request.method() === "DELETE" ? null : request.postDataJSON().level;
      return route.fulfill({ status: 204 });
    }
    if (path === "/features/logging_management" && request.method() === "PUT") {
      config.features.logging_management = request.postDataJSON().enabled;
      config.feature_catalog.at(-1).enabled =
        config.features.logging_management;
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
  await openSettingsGroup(page, "Observability");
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
    panel: page.getByRole("region", { name: "Runtime logging", exact: true }),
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
  test(`runtime logging saves and reverts the captured version at ${width}`, async ({
    page,
  }, testInfo) => {
    const { panel, writes, errors } = await open(page, { width });
    await expect(panel).toContainText("info · yaml");
    const select = panel.getByLabel("Minimum logging level", { exact: true });
    await select.selectOption("warn");
    await panel
      .getByRole("button", { name: "Save logging level", exact: true })
      .click();
    await expect(panel.getByRole("definition").first()).toHaveText(
      "warn · console",
    );
    expect(writes).toEqual([
      {
        method: "PUT",
        body: { version: 4, level: "warn" },
        csrf: "synthetic-csrf",
      },
    ]);
    await panel
      .getByRole("button", { name: "Revert logging to YAML", exact: true })
      .click();
    await expect(panel.getByRole("definition").first()).toHaveText(
      "info · yaml",
    );
    expect(writes[1]).toEqual({
      method: "DELETE",
      body: { version: 5 },
      csrf: "synthetic-csrf",
    });
    expect(errors).toEqual([]);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    const css = await select.evaluate((node) => {
      const style = getComputedStyle(node);
      return {
        background: style.backgroundColor,
        border: style.borderStyle,
        height: node.getBoundingClientRect().height,
      };
    });
    expect(css.background).not.toBe("rgb(255, 255, 255)");
    expect(css.border).toBe("solid");
    expect(css.height).toBeGreaterThanOrEqual(await controlHeight(page));
    await panel.scrollIntoViewIfNeeded();
    await panel.screenshot({
      path: testInfo.outputPath(`logging-${width}.png`),
    });
  });

  test(`logging conflict keeps the draft and requires explicit version review at ${width}`, async ({
    page,
  }) => {
    const { panel, writes, conflict, allowWrites } = await open(page, {
      width,
    });
    const select = panel.getByLabel("Minimum logging level", { exact: true });
    await expect(select).toHaveValue("info");
    await select.selectOption("error");
    conflict();
    const save = panel.getByRole("button", {
      name: "Save logging level",
      exact: true,
    });
    await save.click();
    await expect(panel.getByRole("alert")).toContainText(
      "Your draft is preserved",
    );
    await expect(select).toHaveValue("error");
    await expect(save).toBeDisabled();
    await expect(page.locator("body")).not.toContainText("PRIVATE_DIAGNOSTIC");
    await panel
      .getByRole("button", { name: "Reload current logging", exact: true })
      .click();
    await expect(select).toHaveValue("error");
    await expect(panel.getByRole("status")).toContainText(
      "Draft version 4; current version 5",
    );
    await expect(save).toBeDisabled();
    await panel
      .getByRole("button", {
        name: "Keep draft with current version",
        exact: true,
      })
      .click();
    allowWrites();
    await save.click();
    await expect(panel.getByRole("definition").first()).toHaveText(
      "error · console",
    );
    expect(writes.map((write) => write.body.version)).toEqual([4, 5]);
  });
}

test("viewer, disabled flag, unavailable controller and malformed state never issue logging mutations", async ({
  page,
}) => {
  for (const options of [
    { viewer: true },
    { disabled: true },
    { unowned: true },
    { malformed: true },
  ]) {
    await page.unrouteAll({ behavior: "wait" });
    const { panel, writes, reads } = await open(page, options);
    if (options.disabled) {
      await expect(panel).toHaveCount(0);
      expect(reads).toEqual([]);
    } else {
      await expect(panel).toBeVisible();
      if (options.malformed)
        await expect(panel.getByRole("alert")).toContainText("unavailable");
      else
        await expect(panel).toContainText(
          options.unowned
            ? "no available owned logging controller"
            : "info · yaml",
        );
      await expect(panel.locator("form")).toHaveCount(0);
    }
    expect(writes).toEqual([]);
    await expect(page.locator("body")).not.toContainText("PRIVATE_VALUE");
    await expect(page.locator("body")).not.toContainText("PRIVATE_URL");
  }
});

test("revoked logging authority clears the draft and cannot echo server diagnostics", async ({
  page,
}) => {
  const { panel, writes, denyWrites } = await open(page);
  await panel
    .getByLabel("Minimum logging level", { exact: true })
    .selectOption("warn");
  denyWrites();
  await panel
    .getByRole("button", { name: "Save logging level", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText(
    "Update outcome unavailable",
  );
  await expect(panel.locator("form")).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("PRIVATE_DIAGNOSTIC");
  expect(writes).toHaveLength(1);
});

test("viewer read recovery cannot recreate a management form after downgrade", async ({
  page,
}) => {
  const state = await open(page);
  await state.panel
    .getByLabel("Minimum logging level", { exact: true })
    .selectOption("warn");
  state.demote();
  await state.panel
    .getByRole("button", { name: "Save logging level", exact: true })
    .click();
  await expect(state.panel.locator("form")).toHaveCount(0);
  await state.panel
    .getByRole("button", { name: "Reload current logging", exact: true })
    .click();
  await expect(state.panel.getByRole("definition").first()).toHaveText(
    "info · yaml",
  );
  await expect(state.panel.locator("form")).toHaveCount(0);
  expect(state.writes).toHaveLength(1);
});

test("late logging reads cannot resurrect a draft after feature off/on", async ({
  page,
}) => {
  // A test-only transport inverse removes GET cancellation to exercise the
  // component's generation/authority guard even when an old reply arrives.
  await page.addInitScript(() => {
    const original = window.fetch;
    window.fetch = (input, init) =>
      original(
        input,
        String(input).endsWith("/logging") &&
          (!init?.method || init.method === "GET")
          ? { ...init, signal: undefined }
          : init,
      );
  });
  const state = await open(page);
  await state.panel
    .getByLabel("Minimum logging level", { exact: true })
    .selectOption("warn");
  state.hold();
  await state.panel
    .getByRole("button", { name: "Reload current logging", exact: true })
    .click();
  await expect.poll(() => !!state.held()).toBe(true);
  const flag = await featureRow(page, "logging management");
  await flag.getByRole("button", { name: "Disable", exact: true }).click();
  await expect(state.panel).toHaveCount(0);
  await flag.getByRole("button", { name: "Enable", exact: true }).click();
  await expect(
    state.panel.getByLabel("Minimum logging level", { exact: true }),
  ).toHaveValue("info");
  const response = page.waitForResponse(
    (value) => new URL(value.url()).pathname === "/api/v1/admin/logging",
  );
  state.held().release();
  await response;
  await expect(state.panel.getByRole("definition").last()).toHaveText("6");
  await expect(
    state.panel.getByLabel("Minimum logging level", { exact: true }),
  ).toHaveValue("info");
  await expect(
    state.panel.getByRole("button", {
      name: "Save logging level",
      exact: true,
    }),
  ).toBeDisabled();
  expect(state.writes).toEqual([]);
});
