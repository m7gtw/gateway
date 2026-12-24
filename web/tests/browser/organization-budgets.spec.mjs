import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// An organization admin manages the budgets, rate limits and model
// aliases of its own organization next to its read-only tenant ceilings; a
// global administrator manages any organization's model aliases.
const alias = (id, alias_of, extra = {}) => ({
  organization_id: "org_acme",
  id,
  alias_of,
  disabled: false,
  source: "console",
  version: 1,
  serving: true,
  ...extra,
});

async function openPage(page, name) {
  await page.goto("/ui/");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
}

async function mockOrgAdmin(page) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    organizations: true,
    organization_admins: true,
    organization_model_aliases: true,
    model_aliases: true,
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
    "quotas:manage",
    "rates:manage",
    "organization_aliases:manage",
    "session:read",
    "config:read",
  ];
  const own = {
    organization: { id: "org_acme", name: "Acme", teams: 1 },
    ceilings: {
      restricted: true,
      allowed_models: ["chat-default"],
      quota_policies: [
        { id: "acme-ceiling", budget_usd: "500", budget_period: "month" },
      ],
      rate_policies: [{ id: "acme-tenant", rpm: 600 }],
      read_only: true,
    },
    teams: [{ id: "team_acme_a", name: "Acme apps" }],
    budgets: {
      quota_policies: [
        {
          id: "acme-team",
          subject: "team",
          subject_id: "team_acme_a",
          budget_usd: "50",
          budget_period: "month",
        },
      ],
      quota_version: 7,
      base_fingerprint: "f".repeat(64),
      rate_policies: [
        { id: "acme-rpm", subject: "team", subject_id: "team_acme_a", rpm: 60 },
      ],
      rate_read_only: [],
      configuration_version: 12,
      quota_management: true,
      rate_policy_management: true,
    },
    model_aliases: [],
  };
  const aliases = [alias("fast", "chat-default", { shadows: "public-legacy" })];
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      const body = req.postDataJSON?.();
      writes.push({ method: req.method(), path, body });
      // The server refuses a subject of another organization.
      if (body?.policy?.subject_id === "team_globex")
        return route.fulfill({
          status: 403,
          json: {
            error: {
              code: "organization_forbidden",
              message: "The policy or its subject is outside your organization",
            },
          },
        });
      return route.fulfill({ status: 200, json: {} });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/organization") data = own;
    else if (path === "/organizations/org_acme/model-aliases")
      data = { organization_id: "org_acme", items: aliases, active: true };
    else if (path.startsWith("/organizations/"))
      return route.fulfill({
        status: 404,
        json: { error: { code: "organization_not_found" } },
      });
    else if (path === "/teams") data = { data: own.teams };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await openPage(page, "My organization");
  return { writes };
}

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`the organization admin manages its budgets and aliases at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height });
    const { writes } = await mockOrgAdmin(page);
    await expect(page.locator(".content h1")).toHaveAccessibleName("Acme");
    await expect(
      page.locator('[aria-label="Organization ceilings"]'),
    ).toContainText("Global admin · read only");
    const budgets = page.locator('[aria-label="Organization budgets"]');
    const editor = formDialog(page, /^((New|Edit) quota policy)$/);
    await expect(budgets).toContainText("acme-team");
    await expect(budgets).toContainText("US$ 50 per month");

    // A new budget offers only its teams, keys and users.
    await page.getByRole("button", { name: "Add budget" }).click();
    await expect(
      editor.getByLabel("Subject", { exact: true }).locator("option"),
    ).toHaveText(["Team", "API key", "Key owner (user)"]);
    await editor.getByLabel("Policy ID").fill("acme-new");
    await editor.getByLabel("Budget USD").fill("20");
    await editor.getByRole("button", { name: "Save quota policy" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0]).toMatchObject({
      method: "PUT",
      path: "/quota-policies/acme-new",
      body: {
        version: 7,
        base_fingerprint: "f".repeat(64),
        policy: {
          id: "acme-new",
          subject: "team",
          subject_id: "team_acme_a",
          budget_usd: "20",
        },
      },
    });

    // Another organization's team is refused by the server, and said so.
    await page.getByRole("button", { name: "Add budget" }).click();
    await editor.getByLabel("Policy ID").fill("acme-foreign");
    await editor.getByLabel("Subject ID").fill("team_globex");
    await editor.getByLabel("TPM ceiling").fill("10");
    await editor.getByRole("button", { name: "Save quota policy" }).click();
    await expect(
      page
        .locator(".identity-message")
        .filter({ hasText: "outside your organization" }),
    ).toContainText("outside your organization");

    await editor.getByRole("button", { name: "Close", exact: true }).click();

    // Rate limits carry the configuration version.
    await page.locator("summary").filter({ hasText: "Rate limits" }).click();
    const rates = page.locator('[aria-label="Organization rate limits"]');
    await expect(rates).toContainText("60 requests per minute");
    await page
      .getByRole("button", { name: "Manage rate limit acme-rpm", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit rate limit acme-rpm" })
      .click();
    const rateEditor = formDialog(page, "Edit acme-rpm");
    await rateEditor.getByLabel("Requests per minute").fill("30");
    await rateEditor.getByRole("button", { name: "Save rate limit" }).click();
    await expect(rateEditor).toHaveCount(0);
    await expect
      .poll(() => writes.find((w) => w.path === "/rate-policies/acme-rpm"))
      .toMatchObject({
        method: "PUT",
        body: {
          version: 12,
          policy: { id: "acme-rpm", subject: "team", rpm: 30 },
        },
      });

    // Its model aliases, with the gateway alias each one shadows.
    await page.locator("summary").filter({ hasText: "Model aliases" }).click();
    const panel = page.locator('[aria-label="Organization model aliases"]');
    await expect(panel).toContainText("fast");
    await expect(panel).toContainText(
      "Shadows the gateway alias of public-legacy",
    );
    await panel.getByRole("button", { name: "Add alias" }).click();
    await panel.getByLabel("Alias name").fill("cheap");
    await panel.getByLabel("Target model").selectOption("chat-default");
    await panel.getByRole("button", { name: "Save alias" }).click();
    await expect
      .poll(() =>
        writes.find(
          (w) => w.path === "/organizations/org_acme/model-aliases/cheap",
        ),
      )
      .toMatchObject({
        method: "PUT",
        body: { alias_of: "chat-default", disabled: false },
      });
    expect(writes.some((w) => w.path.includes("org_globex"))).toBe(false);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
  });
}

test("a global admin sees and edits any organization's model aliases", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    organizations: true,
    organization_management: true,
    organization_model_aliases: true,
    model_aliases: true,
  });
  config.permissions = [
    ...(config.permissions || []),
    "organizations:read",
    "organizations:manage",
  ];
  const orgs = [
    {
      id: "org_acme",
      name: "Acme",
      source: "console",
      restricted: false,
      allowed_models: [],
      version: 1,
      teams: 1,
    },
    {
      id: "org_globex",
      name: "Globex",
      source: "console",
      restricted: false,
      allowed_models: [],
      version: 1,
      teams: 1,
    },
  ];
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON?.() });
      return route.fulfill({ status: 200, json: {} });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/organizations") data = { data: orgs };
    else if (path === "/organizations/org_acme/model-aliases")
      data = { items: [alias("fast", "chat-default")] };
    else if (path === "/organizations/org_globex/model-aliases")
      data = {
        items: [
          alias("slow", "chat-default", {
            organization_id: "org_globex",
            version: 3,
          }),
        ],
      };
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await openPage(page, "Organizations");
  await page.locator("summary").filter({ hasText: "Model aliases" }).click();
  const panel = page.locator('[aria-label="Organization model aliases"]');
  await expect(panel).toContainText("fast");
  await page
    .getByLabel("Model aliases of organization")
    .selectOption("org_globex");
  await expect(panel).toContainText("slow");
  await panel.getByRole("button", { name: "Edit alias slow" }).click();
  await panel.getByLabel("Disabled").check();
  await panel.getByRole("button", { name: "Save alias" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toEqual({
    method: "PUT",
    path: "/organizations/org_globex/model-aliases/slow",
    body: { alias_of: "chat-default", disabled: true, version: 3 },
  });
});
