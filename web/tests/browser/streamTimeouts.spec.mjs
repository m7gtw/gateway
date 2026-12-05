import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

async function openStreamTimeouts(
  page,
  {
    viewer = false,
    editorOnly = false,
    revokeCatalogOnProviderSave = false,
    disabled = false,
    parentOff = false,
    conflict = false,
    malformed = false,
    responseOverride,
    denied = false,
    bootView = true,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.boot_settings_view = bootView;
  config.features.stream_timeouts = !parentOff;
  config.features.stream_timeout_management = !disabled;
  config.features.circuit_breaker = false;
  config.features.latency_routing = false;
  config.features.resilience_management = false;
  config.features.weighted_routing = false;
  config.features.destination_limits = false;
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (x) => !x.endsWith(":manage"),
    );
  }
  config.permissions.push("resilience:read");
  if (!viewer) config.permissions.push("resilience:manage");
  if (editorOnly) {
    config.features = Object.fromEntries(
      Object.keys(config.features).map((key) => [key, false]),
    );
    Object.assign(config.features, {
      ui: true,
      stream_timeouts: true,
      stream_timeout_management: true,
    });
    config.permissions = [
      "session:read",
      "config:read",
      "resilience:read",
      ...(viewer ? [] : ["resilience:manage"]),
    ];
  }
  const requests = [];
  const writes = [];
  let version = 4,
    override = null,
    denyRefresh = false;
  const effective = () => ({
    first_byte: "1m0s",
    idle: override?.idle ?? "2m0s",
    max_duration: "30m0s",
    write_stall: "1m0s",
  });
  const sources = () => ({
    first_byte: "default",
    idle: override?.idle ? "console" : "yaml",
    max_duration: "default",
    write_stall: "default",
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    requests.push({ path, method: req.method() });
    if (
      path.startsWith("/providers/") &&
      req.method() === "PUT" &&
      revokeCatalogOnProviderSave
    ) {
      config.features.provider_catalog = false;
      return route.fulfill({ status: 204 });
    }
    if (path === "/stream-timeouts") {
      if (req.method() !== "GET") {
        writes.push({
          method: req.method(),
          body: req.postDataJSON(),
          csrf: req.headers()["x-csrf-token"],
        });
        if (conflict || denied)
          return route.fulfill({
            status: denied ? 403 : 409,
            json: {
              error: {
                message: denied ? "Access withdrawn" : "Configuration changed",
              },
            },
          });
        version++;
        override =
          req.method() === "DELETE" ? null : req.postDataJSON().stream_timeouts;
        return route.fulfill({ status: 204 });
      }
      if (denyRefresh)
        return route.fulfill({
          status: 403,
          json: { error: { message: "Access withdrawn" } },
        });
      return route.fulfill({
        json: malformed
          ? {
              version: 1.5,
              override: null,
              effective: effective(),
              sources: sources(),
            }
          : {
              version,
              override,
              effective: effective(),
              sources: sources(),
              ...(config.features.boot_settings_view
                ? {
                    defaults: {
                      first_byte: "60s",
                      idle: "120s",
                      max_duration: "30m0s",
                      write_stall: "1m",
                    },
                  }
                : {}),
              ...responseOverride,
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
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  if (page.viewportSize().width < 768) {
    await expect(nav).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
  return {
    writes,
    requests,
    config,
    updateVersion: () => version++,
    denyRefresh: () => (denyRefresh = true),
    panel: page.getByRole("region", { name: "Stream timeouts", exact: true }),
  };
}

for (const width of [1440, 390])
  test(`stream timeouts editor shows sources and sends the captured version at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { writes, panel } = await openStreamTimeouts(page);
    await expect(panel).toContainText("Idle between bytes 2m0s (from YAML)");
    await expect(panel).toContainText("First byte 1m0s (default)");
    await panel
      .getByRole("button", { name: "Edit stream timeouts", exact: true })
      .click();
    const input = panel.getByLabel("Idle between bytes", { exact: true });
    await input.fill("5m");
    const style = await input.evaluate((el) => {
      const s = getComputedStyle(el);
      return {
        radius: parseFloat(s.borderRadius),
        border: s.borderStyle,
        background: s.backgroundColor,
        color: s.color,
      };
    });
    expect(style.radius).toBeGreaterThanOrEqual(8);
    expect(style.border).toBe("solid");
    expect(style.background).not.toBe("rgba(0, 0, 0, 0)");
    expect(style.background).not.toBe(style.color);
    await input.focus();
    expect(
      await input.evaluate((el) => getComputedStyle(el).outlineStyle),
    ).not.toBe("none");
    await panel.screenshot({
      path: test.info().outputPath(`timeouts-stream-ui-editor-${width}.png`),
    });
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth <=
          document.documentElement.clientWidth,
      ),
    ).toBe(true);
    await panel
      .getByRole("button", { name: "Save stream timeouts", exact: true })
      .click();
    await expect(panel).toContainText("Idle between bytes 5m (from console)");
    expect(writes[0]).toEqual({
      method: "PUT",
      csrf: "synthetic-csrf",
      body: { version: 4, stream_timeouts: { idle: "5m" } },
    });
    await panel
      .getByRole("button", {
        name: "Revert stream timeouts to YAML",
        exact: true,
      })
      .click();
    await expect(panel).toContainText("Idle between bytes 2m0s (from YAML)");
    expect(writes[1].body).toEqual({ version: 5 });
  });

test("read-only roles see stream timeouts without editing, and the flag hides them", async ({
  page,
}) => {
  let { panel } = await openStreamTimeouts(page, { viewer: true });
  await expect(panel).toContainText("Idle between bytes 2m0s (from YAML)");
  await expect(
    panel.getByRole("button", { name: "Edit stream timeouts", exact: true }),
  ).toHaveCount(0);
  await page.unrouteAll();
  ({ panel } = await openStreamTimeouts(page, { disabled: true }));
  await expect(panel).toHaveCount(0);
});

test("an editor-only deployment has a reachable tab and parent off hides the editor", async ({
  page,
}) => {
  let { panel } = await openStreamTimeouts(page);
  await expect(panel).toContainText("configuration version 4");
  await page.unrouteAll();
  ({ panel } = await openStreamTimeouts(page, { parentOff: true }));
  await expect(panel).toHaveCount(0);
});

test("conflicts and reload preserve the captured draft; empty fields inherit and zero idle survives", async ({
  page,
}) => {
  const { panel, writes, updateVersion } = await openStreamTimeouts(page, {
    conflict: true,
  });
  await panel
    .getByRole("button", { name: "Edit stream timeouts", exact: true })
    .click();
  await panel.getByLabel("Idle between bytes", { exact: true }).fill("0s");
  updateVersion();
  await panel
    .getByRole("button", { name: "Reload stream timeouts", exact: true })
    .click();
  await expect(panel).toContainText("configuration version 5");
  await panel
    .getByRole("button", { name: "Save stream timeouts", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText("Configuration changed");
  await expect(
    panel.getByLabel("Idle between bytes", { exact: true }),
  ).toHaveValue("0s");
  expect(writes[0].body).toEqual({
    version: 4,
    stream_timeouts: { idle: "0s" },
  });
});

test("403 during save or refresh clears settings and draft", async ({
  page,
}) => {
  for (const save of [false, true]) {
    await page.unrouteAll();
    const { panel, denyRefresh } = await openStreamTimeouts(page, {
      denied: save,
    });
    await panel
      .getByRole("button", { name: "Edit stream timeouts", exact: true })
      .click();
    await panel.getByLabel("Idle between bytes", { exact: true }).fill("10m");
    if (save)
      await panel
        .getByRole("button", { name: "Save stream timeouts", exact: true })
        .click();
    else {
      denyRefresh();
      await panel
        .getByRole("button", { name: "Reload stream timeouts", exact: true })
        .click();
    }
    await expect(panel.getByRole("alert")).toContainText("Access withdrawn");
    await expect(
      panel.getByLabel("Idle between bytes", { exact: true }),
    ).toHaveCount(0);
    await expect(panel).not.toContainText("configuration version");
  }
});

test("invalid DTO never offers editing", async ({ page }) => {
  const { panel } = await openStreamTimeouts(page, { malformed: true });
  await expect(panel.getByRole("alert")).toContainText(
    "Invalid stream timeout response",
  );
  await expect(
    panel.getByRole("button", { name: "Edit stream timeouts", exact: true }),
  ).toHaveCount(0);
});

test("all-blank fields refuse PUT while individual empty fields inherit and zero idle remains valid", async ({
  page,
}) => {
  const { panel, writes } = await openStreamTimeouts(page);
  await panel
    .getByRole("button", { name: "Edit stream timeouts", exact: true })
    .click();
  await panel.getByLabel("First byte", { exact: true }).fill("  ");
  await panel
    .getByRole("button", { name: "Save stream timeouts", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText(
    "Set at least one clock",
  );
  expect(writes).toHaveLength(0);
  await panel.getByLabel("Idle between bytes", { exact: true }).fill("0s");
  await panel
    .getByRole("button", { name: "Save stream timeouts", exact: true })
    .click();
  await expect(panel).toContainText("Idle between bytes 0s (from console)");
  expect(writes[0].body).toEqual({
    version: 4,
    stream_timeouts: { idle: "0s" },
  });
  await panel
    .getByRole("button", {
      name: "Revert stream timeouts to YAML",
      exact: true,
    })
    .click();
  await expect(panel).toContainText("Idle between bytes 2m0s (from YAML)");
  expect(writes[1]).toEqual({
    method: "DELETE",
    csrf: "synthetic-csrf",
    body: { version: 5 },
  });
});

for (const access of ["flag", "permission"])
  test(`a refreshed ${access} revocation removes the editor`, async ({
    page,
  }) => {
    const { panel, config } = await openStreamTimeouts(page);
    await panel
      .getByRole("button", { name: "Edit stream timeouts", exact: true })
      .click();
    await panel.getByLabel("Idle between bytes", { exact: true }).fill("9m");
    if (access === "flag") config.features.stream_timeouts = false;
    else
      config.permissions = config.permissions.filter(
        (p) => p !== "resilience:read",
      );
    await panel
      .getByRole("button", { name: "Save stream timeouts", exact: true })
      .click();
    await expect(panel).toHaveCount(0);
  });

for (const responseOverride of [
  { override: [] },
  { override: {} },
  { override: { future: "1s" } },
  { effective: { first_byte: "1s" } },
  {
    sources: {
      first_byte: "default",
      idle: "future",
      max_duration: "yaml",
      write_stall: "default",
    },
  },
  { version: -1 },
  { future: "private" },
])
  test(`malformed clock DTO ${JSON.stringify(responseOverride)} is contained`, async ({
    page,
  }) => {
    const { panel } = await openStreamTimeouts(page, { responseOverride });
    await expect(panel.getByRole("alert")).toContainText(
      "Invalid stream timeout response",
    );
    await expect(panel).not.toContainText("private");
  });

test("computed control detector rejects the inverse unthemed field", async ({
  page,
}) => {
  const { panel } = await openStreamTimeouts(page);
  await panel
    .getByRole("button", { name: "Edit stream timeouts", exact: true })
    .click();
  const input = panel.getByLabel("Idle between bytes", { exact: true });
  const themed = () =>
    input.evaluate(
      (el) =>
        parseFloat(getComputedStyle(el).borderRadius) >= 8 &&
        getComputedStyle(el).borderStyle === "solid",
    );
  expect(await themed()).toBe(true);
  await page.evaluate(() => {
    const sheet = [...document.styleSheets].find((s) => {
      try {
        return !!s.cssRules;
      } catch {
        return false;
      }
    });
    sheet.insertRule(
      ".resiliency-policy .resiliency-form input {border-radius:0!important;border-style:inset!important}",
      sheet.cssRules.length,
    );
  });
  expect(await themed()).toBe(false);
});

for (const width of [1440, 390])
  test(`editor alone is reachable without provider catalog or provider permissions at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { panel, requests, config } = await openStreamTimeouts(page, {
      editorOnly: true,
    });
    await expect(panel).toContainText("configuration version 4");
    await expect(
      page.getByRole("tab", { name: "Resilience", exact: true }),
    ).toHaveAttribute("aria-selected", "true");
    for (const tab of ["Connections", "Integrations", "Cache"])
      await expect(
        page.getByRole("tab", { name: tab, exact: true }),
      ).toHaveCount(0);
    await expect(page.locator(".catalog-card,.catalog-grid")).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Add provider", exact: true }),
    ).toHaveCount(0);
    await expect(page.locator(".count-pill")).toHaveCount(0);
    expect(
      requests.some(({ path }) =>
        [
          "/provider-presets",
          "/resilience",
          "/routing-status",
          "/cache",
        ].includes(path),
      ),
    ).toBe(false);
    await panel
      .getByRole("button", { name: "Edit stream timeouts", exact: true })
      .click();
    await panel.getByLabel("Idle between bytes", { exact: true }).fill("3m");
    await panel.screenshot({
      path: test
        .info()
        .outputPath(`timeouts-stream-ui-editor-only-${width}.png`),
    });
    config.features.stream_timeouts = false;
    await panel
      .getByRole("button", { name: "Save stream timeouts", exact: true })
      .click();
    await expect(panel).toHaveCount(0);
    await expect(page.locator(".catalog-card,.catalog-grid")).toHaveCount(0);
  });

test("a catalog revocation synchronously leaves Connections for the authorized editor", async ({
  page,
}) => {
  const { panel, requests } = await openStreamTimeouts(page, {
    revokeCatalogOnProviderSave: true,
  });
  await page.getByRole("tab", { name: "Connections", exact: true }).click();
  await page
    .locator(".catalog-card")
    .first()
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect(panel).toContainText("configuration version");
  await expect(
    page.getByRole("tab", { name: "Resilience", exact: true }),
  ).toHaveAttribute("aria-selected", "true");
  await expect(
    page.getByRole("tab", { name: "Connections", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("tab", { name: "Integrations", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.locator(".catalog-card,.catalog-grid,.identity-form"),
  ).toHaveCount(0);
  expect(
    requests.filter(({ path }) => path === "/provider-presets"),
  ).toHaveLength(1);
});

test("an empty persisted override on refresh discards the former snapshot and draft", async ({
  page,
}) => {
  const responseOverride = {};
  const { panel } = await openStreamTimeouts(page, { responseOverride });
  await panel
    .getByRole("button", { name: "Edit stream timeouts", exact: true })
    .click();
  await panel.getByLabel("Idle between bytes", { exact: true }).fill("10m");
  responseOverride.override = {};
  await panel
    .getByRole("button", { name: "Reload stream timeouts", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText(
    "Invalid stream timeout response",
  );
  await expect(
    panel.getByLabel("Idle between bytes", { exact: true }),
  ).toHaveCount(0);
  await expect(panel).not.toContainText("configuration version");
});

for (const width of [1440, 390])
  test(`W1 stream default metadata stays separate from runtime clocks at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    let { panel } = await openStreamTimeouts(page);
    await expect(
      panel.getByLabel("Stream clock defaults", { exact: true }),
    ).toContainText("First byte 60s");
    await expect(
      panel.getByLabel("Stream clock defaults", { exact: true }),
    ).toContainText("Idle between bytes 120s");
    await expect(panel).toContainText("Idle between bytes 2m0s (from YAML)");
    await panel.screenshot({
      path: testInfo.outputPath(`stream-defaults-${width}.png`),
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.unrouteAll();
    ({ panel } = await openStreamTimeouts(page, { bootView: false }));
    await expect(panel).toContainText("configuration version 4");
    await expect(
      panel.getByLabel("Stream clock defaults", { exact: true }),
    ).toHaveCount(0);
    await expect(
      panel.getByRole("button", { name: "Edit stream timeouts", exact: true }),
    ).toBeVisible();
  });
test("W1 malformed stream defaults clear prior reader and draft without echo", async ({
  page,
}) => {
  const response = {};
  const { panel } = await openStreamTimeouts(page, {
    responseOverride: response,
  });
  await panel
    .getByRole("button", { name: "Edit stream timeouts", exact: true })
    .click();
  await panel.getByLabel("Idle between bytes", { exact: true }).fill("0s");
  response.defaults = {
    first_byte: "PRIVATE_DEFAULT",
    idle: "2m",
    max_duration: "30m",
    write_stall: "1m",
  };
  await panel
    .getByRole("button", { name: "Reload stream timeouts", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText(
    "Invalid stream timeout response",
  );
  await expect(
    panel.getByLabel("Idle between bytes", { exact: true }),
  ).toHaveCount(0);
  await expect(panel).not.toContainText("PRIVATE_DEFAULT");
});
