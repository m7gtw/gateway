import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, revealHelp } from "./fixtures.mjs";
import { skillFixture } from "./skill-fixture.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
async function setup(
  page,
  { admin = false, ceiling = true, empty = true } = {},
) {
  const config = structuredClone(fixtures.config);
  config.admin_role = admin ? "admin" : "user";
  config.can_manage = admin;
  config.viewer_team_ids = admin ? [] : ["team_reader"];
  config.features.skill_registry = true;
  config.features.skill_entitlements = ceiling;
  config.features.plan_entitlements = true;
  config.features.entitlement_management = true;
  config.permissions = admin
    ? [...config.permissions, "entitlements:manage"]
    : ["session:read", "config:read", "skills:read", "analytics:read"];
  const value = skillFixture({ scoped: !admin });
  const calls = [];
  const catalog = {
    base_fingerprint: "a".repeat(64),
    rights: [
      "mcp_execution",
      "exact_cache",
      "prompt_scoped_read",
      "skill_registry",
    ],
    plans: [
      {
        id: "starter",
        name: "Starter",
        rights: [],
        disabled: false,
        source: "yaml",
        version: 0,
      },
    ],
    team_bindings: [],
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    calls.push({
      path,
      method: request.method(),
      body: request.postDataJSON(),
    });
    if (admin && path === "/entitlements/plans" && request.method() === "PUT") {
      const body = request.postDataJSON();
      catalog.plans = [
        { ...body.plan, version: body.version + 1, source: "console" },
      ];
      return route.fulfill({ status: 204 });
    }
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: {
          error: { message: "Synthetic fixtures deny unrelated writes" },
        },
      });
    const json =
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
                : path === "/skills"
                  ? empty
                    ? { ...value.page, items: [], total: 0 }
                    : value.page
                  : path === "/skills/review-request"
                    ? value.detail
                    : path === "/skills/review-request/versions"
                      ? value.history
                      : { data: [], items: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  return { calls, config };
}
async function menu(page, name) {
  if (page.viewportSize().width < 800)
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
  if (page.viewportSize().width < 800)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(1);
}
for (const width of [1440, 390])
  test(`skill plan ceiling explains an authorized empty inventory without exposing plans at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { calls } = await setup(page);
    await menu(page, "Skill registry");
    await expect(
      page.getByText("No authorized skills match these filters.", {
        exact: true,
      }),
    ).toBeVisible();
    const inventory = page.getByRole("region", { name: "Skill inventory" });
    await expect(
      await revealHelp(inventory, "plan must also allow skill reading"),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: "Plans & entitlements", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "New skill", exact: true }),
    ).toHaveCount(0);
    expect(
      calls.filter((call) => call.path.startsWith("/entitlements")),
    ).toEqual([]);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width + 1);
    await scrollPageTop(page);
    await page.screenshot({
      path: test.info().outputPath(`empty-${width}.png`),
      fullPage: true,
    });
  });
test("disabling skill plan ceiling keeps server-authorized published reading and hides entitlement guidance", async ({
  page,
}) => {
  const { calls } = await setup(page, { ceiling: false, empty: false });
  await menu(page, "Skill registry");
  await page
    .getByRole("button")
    .filter({ hasText: "Request review and release readiness" })
    .click();
  await expect(
    page.getByRole("heading", { name: "Text bundle preview", exact: true }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("region", { name: "Skill inventory" })
      .getByRole("tooltip", { includeHidden: true })
      .filter({ hasText: /plan must also allow skill reading/ }),
  ).toHaveCount(0);
  expect(calls.filter((call) => call.path.startsWith("/entitlements"))).toEqual(
    [],
  );
});
for (const width of [1440, 390])
  test(`plan editor offers explicit skill_registry right and preserves reviewed mutation at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { calls } = await setup(page, { admin: true });
    await menu(page, "Plans & entitlements");
    await page
      .locator('tr:has(strong[title="starter"])')
      .getByRole("button", { name: /^Manage / })
      .click();
    await page
      .getByRole("button", { name: "Edit plan starter", exact: true })
      .click();
    const editor = formDialog(page, /^(New|Edit) plan$/);
    await editor
      .getByRole("checkbox", { name: "skill_registry", exact: true })
      .check();
    await expect(
      editor.getByRole("checkbox", { name: "mcp_execution", exact: true }),
    ).not.toBeChecked();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width + 1);
    await scrollPageTop(page);
    await page.screenshot({
      path: test.info().outputPath(`plan-${width}.png`),
      fullPage: true,
    });
    await editor
      .getByRole("button", { name: "Save plan", exact: true })
      .click();
    await expect(editor).toHaveCount(0);
    const write = calls.find((call) => call.method === "PUT");
    expect(write.body).toEqual({
      plan: {
        id: "starter",
        name: "Starter",
        rights: ["skill_registry"],
        disabled: false,
      },
      version: 0,
      base_fingerprint: "a".repeat(64),
    });
  });
