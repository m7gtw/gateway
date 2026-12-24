import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { controlHeight, fixtures } from "./fixtures.mjs";
import { scrollPageTop } from "./page-scroll.mjs";

const fingerprint = "a".repeat(64);
const base = () => ({
  base_fingerprint: fingerprint,
  rights: ["mcp_execution", "exact_cache", "prompt_scoped_read"],
  plans: [
    {
      id: "starter",
      name: "Starter",
      rights: ["mcp_execution"],
      disabled: false,
      source: "yaml",
      version: 0,
    },
  ],
  team_bindings: [
    {
      team_id: fixtures.teams[0].id,
      plan_id: "starter",
      disabled: false,
      source: "yaml",
      version: 0,
    },
  ],
});
async function setup(
  page,
  { role = "admin", disabled = false, conflict = false, error = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.features.plan_entitlements = true;
  config.features.entitlement_management = !disabled;
  if (role === "admin") config.permissions.push("entitlements:manage");
  if (role !== "admin")
    config.permissions = [
      "session:read",
      "config:read",
      "analytics:read",
      "models:read",
    ];
  if (["user", "team_viewer", "team_admin"].includes(role))
    config.viewer_team_ids = [fixtures.teams[0].id];
  let catalog = base();
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    const body = request.postData() ? JSON.parse(request.postData()) : null;
    requests.push({
      path,
      method: request.method(),
      body,
      csrf: request.headers()["x-csrf-token"],
    });
    if (path.startsWith("/entitlements") && request.method() !== "GET") {
      if (conflict)
        return route.fulfill({
          status: 409,
          json: { error: { message: "Reviewed entitlement version changed" } },
        });
      if (request.method() === "DELETE") catalog = base();
      else if (body.plan)
        catalog.plans = [
          { ...body.plan, source: "console", version: body.version + 1 },
        ];
      else if (body.binding)
        catalog.team_bindings = [
          { ...body.binding, source: "console", version: body.version + 1 },
        ];
      return route.fulfill({ status: 204 });
    }
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: {
          error: { message: "No unrelated writes in synthetic fixture" },
        },
      });
    if (path === "/entitlements" && error)
      return route.fulfill({
        status: 503,
        json: { error: { message: "Synthetic entitlement outage" } },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/entitlements"
                ? catalog
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : { items: [] },
    });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  const menu = page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Plans & entitlements", exact: true });
  if (role === "admin" && !disabled) {
    await menu.click();
    if (await nav.isVisible()) {
      await expect(nav).toHaveAttribute("aria-expanded", "false");
      await expect
        .poll(() =>
          page
            .locator(".sidebar")
            .evaluate((el) => el.getBoundingClientRect().right),
        )
        .toBeLessThanOrEqual(0);
    }
  }
  return {
    requests,
    menu,
    advance: () => {
      catalog = {
        ...catalog,
        base_fingerprint: "b".repeat(64),
        plans: catalog.plans.map((p) => ({ ...p, version: p.version + 1 })),
      };
    },
  };
}

async function controlTheme(control) {
  return control.evaluate((el) => {
    const style = getComputedStyle(el);
    return {
      background: style.backgroundColor,
      color: style.color,
      radius: parseFloat(style.borderRadius),
      height: el.getBoundingClientRect().height,
    };
  });
}
function isThemed(style, minimumHeight) {
  const rgb = (value) => (value.match(/[\d.]+/g) || []).slice(0, 3).map(Number);
  const luminance = (values) =>
    values
      .map((v) => {
        const n = v / 255;
        return n <= 0.04045 ? n / 12.92 : ((n + 0.055) / 1.055) ** 2.4;
      })
      .reduce((sum, n, i) => sum + n * [0.2126, 0.7152, 0.0722][i], 0);
  const background = rgb(style.background),
    color = rgb(style.color);
  const contrast = (luminance(color) + 0.05) / (luminance(background) + 0.05);
  return (
    background.length === 3 &&
    color.length === 3 &&
    background.every((v) => v < 80) &&
    color.every((v) => v > 180) &&
    contrast >= 7 &&
    style.radius >= 8 &&
    style.height >= minimumHeight
  );
}

for (const width of [1440, 390])
  test(`plan catalog and assignment forms preserve rights, CSRF and reviewed versions at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await setup(page);
    const minimumHeight = await controlHeight(page);
    await expect(
      page.getByRole("heading", { name: "Plans & entitlements", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("region", { name: "Plan catalog" }),
    ).toContainText("mcp_execution");
    await page
      .locator('tr:has(strong[title="starter"])')
      .getByRole("button", { name: /^Manage / })
      .click();
    await page
      .getByRole("button", { name: "Edit plan starter", exact: true })
      .click();
    const editor = formDialog(page, /^(New|Edit) plan$/);
    await expect(editor.getByLabel("Plan ID", { exact: true })).toBeDisabled();
    for (const label of ["Plan ID", "Plan name"])
      expect(
        isThemed(
          await controlTheme(editor.getByLabel(label, { exact: true })),
          minimumHeight,
        ),
      ).toBe(true);

    await editor
      .getByLabel("Plan name", { exact: true })
      .fill("Starter updated");
    await editor.getByLabel("exact_cache", { exact: true }).check();
    await editor.getByLabel("prompt_scoped_read", { exact: true }).check();
    await editor
      .getByRole("button", { name: "Save plan", exact: true })
      .click();
    await expect(editor).toHaveCount(0);
    const put = requests.findLast((x) => x.method === "PUT");
    expect(put).toMatchObject({
      path: "/entitlements/plans",
      csrf: "synthetic-csrf",
      body: {
        base_fingerprint: fingerprint,
        version: 0,
        plan: {
          id: "starter",
          name: "Starter updated",
          disabled: false,
          rights: ["mcp_execution", "exact_cache", "prompt_scoped_read"],
        },
      },
    });
    await page
      .locator("summary")
      .filter({ hasText: "Team assignments" })
      .click();
    await page
      .getByRole("button", {
        name: `Manage ${fixtures.teams[0].name}`,
        exact: true,
      })
      .click();
    await page
      .getByRole("button", {
        name: "Edit team plan " + fixtures.teams[0].id,
        exact: true,
      })
      .click();
    const assignment = formDialog(page, "Assign team plan");
    await expect(assignment.getByLabel("Team ID", { exact: true })).toHaveValue(
      fixtures.teams[0].id,
    );
    await expect(
      assignment.getByLabel("Team ID", { exact: true }),
    ).toBeDisabled();
    for (const label of ["Team ID", "Assigned plan"])
      expect(
        isThemed(
          await controlTheme(assignment.getByLabel(label, { exact: true })),
          minimumHeight,
        ),
      ).toBe(true);
    await page
      .locator("summary")
      .filter({ hasText: "Assignment status" })
      .click();
    await assignment
      .getByLabel("Disable team assignment", { exact: true })
      .check();
    await assignment
      .getByRole("button", { name: "Save team assignment", exact: true })
      .click();
    await expect(assignment).toHaveCount(0);
    expect(requests.findLast((x) => x.method === "PUT")).toMatchObject({
      path: "/entitlements/teams",
      csrf: "synthetic-csrf",
      body: {
        version: 0,
        binding: {
          team_id: fixtures.teams[0].id,
          plan_id: "starter",
          disabled: true,
        },
      },
    });
    await page
      .getByRole("button", { name: "Create plan", exact: true })
      .click();
    await expect(
      formDialog(page, /^(New|Edit) plan$/).getByRole("checkbox", {
        checked: true,
      }),
    ).toHaveCount(0);

    if (width === 390) {
      // Recreate native white controls through the CSP-authorized sheet.
      const rule = await page.evaluate(() => {
        const sheet = document.styleSheets[0],
          index = sheet.cssRules.length;
        sheet.insertRule(
          '.entitlement-editor input:not([type="checkbox"]), .entitlement-editor select { background: white !important; color: black !important; border-radius: 0 !important; }',
          index,
        );
        return index;
      });
      const input = formDialog(page, /^(New|Edit) plan$/).getByLabel(
        "Plan name",
        { exact: true },
      );
      expect(isThemed(await controlTheme(input), minimumHeight)).toBe(false);
      await page.evaluate(
        (index) => document.styleSheets[0].deleteRule(index),
        rule,
      );
      expect(isThemed(await controlTheme(input), minimumHeight)).toBe(true);
    }
    const metrics = await page.evaluate(() => ({
      width: innerWidth,
      scroll: document.documentElement.scrollWidth,
      native: [...document.querySelectorAll(".entitlements-page button")].some(
        (el) => getComputedStyle(el).borderTopStyle === "outset",
      ),
    }));
    expect(metrics).toEqual({ width, scroll: width, native: false });
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/entitlements-${width}.png`,
      fullPage: true,
    });
  });

test("open entitlement draft never silently adopts refreshed entity or YAML versions", async ({
  page,
}) => {
  const { requests, advance } = await setup(page, { conflict: true });
  await page
    .locator('tr:has(strong[title="starter"])')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page
    .getByRole("button", { name: "Edit plan starter", exact: true })
    .click();
  advance();
  await formDialog(page, "Edit plan")
    .getByRole("button", { name: "Refresh entitlements", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Plan catalog" }),
  ).toContainText("v1");
  await page.getByRole("button", { name: "Save plan", exact: true }).click();
  await expect(page.getByRole("alert")).toHaveText(
    "Reviewed entitlement version changed",
  );
  await expect(formDialog(page, /^(New|Edit) plan$/)).toBeVisible();
  expect(requests.findLast((x) => x.method === "PUT").body).toMatchObject({
    version: 0,
    base_fingerprint: fingerprint,
  });
});

test("reverting a plan requires confirmation and its current reviewed version", async ({
  page,
}) => {
  const { requests } = await setup(page);
  await page
    .locator('tr:has(strong[title="starter"])')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page
    .getByRole("button", { name: "Edit plan starter", exact: true })
    .click();
  await page.getByRole("button", { name: "Save plan", exact: true }).click();
  await page
    .locator('tr:has(strong[title="starter"])')
    .getByRole("button", { name: /^Manage / })
    .click();
  await expect(
    page.getByRole("button", { name: "Revert plan starter", exact: true }),
  ).toBeVisible();
  page.once("dialog", (dialog) => dialog.dismiss());
  await page
    .getByRole("button", { name: "Revert plan starter", exact: true })
    .click();
  expect(requests.filter((x) => x.method === "DELETE")).toHaveLength(0);
  page.once("dialog", (dialog) => dialog.accept());
  await page
    .locator('tr:has(strong[title="starter"])')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page
    .getByRole("button", { name: "Revert plan starter", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Plan catalog" }),
  ).toContainText("yaml · v0");
  await page
    .locator('tr:has(strong[title="starter"])')
    .getByRole("button", { name: /^Manage / })
    .click();
  await expect(
    page.getByRole("button", { name: "Revert plan starter", exact: true }),
  ).toHaveCount(0);
  expect(requests.findLast((x) => x.method === "DELETE")).toMatchObject({
    csrf: "synthetic-csrf",
    body: { id: "starter", version: 1, base_fingerprint: fingerprint },
  });
});

test("scoped and operational roles, and a disabled flag, never fetch entitlement inventory", async ({
  page,
}) => {
  for (const role of [
    "viewer",
    "operator",
    "user",
    "team_admin",
    "team_viewer",
  ]) {
    const { requests, menu } = await setup(page, { role });
    await expect(menu).toHaveCount(0);
    expect(
      requests.filter((x) => x.path.startsWith("/entitlements")),
    ).toHaveLength(0);
    await page.unrouteAll({ behavior: "wait" });
  }
  const { requests, menu } = await setup(page, { disabled: true });
  await expect(menu).toHaveCount(0);
  expect(
    requests.filter((x) => x.path.startsWith("/entitlements")),
  ).toHaveLength(0);
});

test("catalog outage has no editable fabricated plans", async ({ page }) => {
  await setup(page, { error: true });
  await expect(page.getByRole("alert")).toHaveText(
    "Synthetic entitlement outage",
  );
  await expect(
    page.getByRole("button", { name: "Create plan", exact: true }),
  ).toHaveCount(0);
});
