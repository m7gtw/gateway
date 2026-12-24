import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// A global administrator creates an organization admin.
async function mockAdmin(page, features) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, features, { identity_inventory: false });
  const users = [
    {
      id: "usr_" + "b".repeat(32),
      name: "Acme admin",
      role: "org_admin",
      organization_id: "org_acme",
      team_ids: [],
      version: 1,
      created_at: fixtures.event.at,
    },
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON?.() });
      return route.fulfill({
        status: 201,
        json: { user: users[0], secret: "gw_console_" + "c".repeat(64) },
      });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/users") data = { data: users };
    else if (path === "/organizations")
      data = { data: [{ id: "org_acme", name: "Acme" }] };
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/price-book")
      data = { version: 1, source: "yaml", prices: config.price_book };
    else if (path === "/pricing") data = { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Console users", exact: true })
    .click();
  return { writes };
}

test("the organization admin role needs its flag and one organization", async ({
  page,
}) => {
  const { writes } = await mockAdmin(page, {
    organizations: true,
    organization_admins: true,
    team_admin_console: true,
  });
  await expect(
    page.locator(".identity-row", { hasText: "Acme admin" }),
  ).toContainText("Acme");
  await page.getByRole("button", { name: "Create user", exact: true }).click();
  await page.getByLabel("Display name").first().fill("Globex admin");
  await page.getByLabel("Access role").first().selectOption("org_admin");
  const create = page.getByRole("button", { name: "Save user" });
  await expect(create).toBeDisabled();
  await page
    .getByRole("combobox", { name: "Organization", exact: true })
    .selectOption("org_acme");
  await create.click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toEqual({
    name: "Globex admin",
    role: "org_admin",
    organization_id: "org_acme",
  });
});

test("a global admin renames an organization admin without resending its organization", async ({
  page,
}) => {
  const { writes } = await mockAdmin(page, {
    organizations: true,
    organization_admins: true,
    team_admin_console: true,
  });
  await page
    .getByRole("button", { name: "Manage Acme admin", exact: true })
    .click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await expect(page.getByLabel("Access role").last()).toHaveValue("org_admin");
  await expect(page.getByText("Remove from organization")).toHaveCount(0);
  await page.getByLabel("Display name").last().fill("Acme chief");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toEqual({
    version: 1,
    name: "Acme chief",
    role: "org_admin",
  });
});

test("without the multi-tenant flag the role is not offered", async ({
  page,
}) => {
  await mockAdmin(page, { organizations: true, team_admin_console: true });
  await page.getByRole("button", { name: "Create user", exact: true }).click();
  await expect(
    page.getByLabel("Access role").first().locator("option[value=org_admin]"),
  ).toHaveCount(0);
});

// The organization admin's own organization, read-only ceilings.
async function mockOrgAdmin(page) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    organizations: true,
    organization_admins: true,
    team_scoped_console: true,
    team_admin_console: true,
    identity_inventory: false,
  });
  config.admin_role = "team_admin";
  config.admin_organization_id = "org_acme";
  config.can_manage = false;
  config.permissions = [
    "teams:read",
    "keys:read",
    "keys:manage",
    "users:manage",
    "session:read",
    "config:read",
  ];
  const own = {
    organization: { id: "org_acme", name: "Acme", teams: 2 },
    ceilings: {
      restricted: true,
      allowed_models: ["public"],
      quota_policies: [
        { id: "acme-budget", budget_usd: "500", budget_period: "month" },
      ],
      rate_policies: [{ id: "acme-rpm", rpm: 600 }],
      read_only: true,
    },
    teams: [
      { id: "team_acme_a", name: "Acme apps" },
      { id: "team_acme_b", name: "Acme research" },
    ],
  };
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push(path);
      return route.fulfill({ status: 403, json: {} });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/organization") data = own;
    else if (path === "/teams") data = { data: own.teams };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  const nav = page.locator(".sidebar nav");
  await expect(
    nav.getByRole("button", { name: "Organizations", exact: true }),
  ).toHaveCount(0);
  await nav
    .getByRole("button", { name: "My organization", exact: true })
    .click();
  return { writes };
}

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`the organization admin sees its read-only ceilings at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height });
    const { writes } = await mockOrgAdmin(page);
    await expect(page.locator(".content h1")).toHaveAccessibleName("Acme");
    await page
      .locator("summary")
      .filter({ hasText: "Organization ceilings" })
      .click();
    const ceilings = page.locator('[aria-label="Organization ceilings"]');
    await expect(ceilings).toContainText("public");
    await expect(ceilings).toContainText("US$ 500 per month");
    await expect(ceilings).toContainText("600 requests per minute");
    await expect(ceilings).toContainText("Global admin · read only");
    await expect(
      page.locator('[aria-label="Organization teams"]'),
    ).toContainText("Acme research");
    await expect(
      page
        .locator(".organizations-page")
        .getByRole("button", { name: /^(Add|Manage) / }),
    ).toHaveCount(0);
    expect(writes).toEqual([]);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
  });
}
