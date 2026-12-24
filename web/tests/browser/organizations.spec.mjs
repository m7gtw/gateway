import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const orgs = [
  {
    id: "org_default",
    name: "Default",
    source: "default",
    restricted: false,
    allowed_models: [],
    version: 0,
    teams: 1,
  },
  {
    id: "org_" + "a".repeat(32),
    name: "Acme",
    source: "console",
    restricted: true,
    allowed_models: [],
    version: 2,
    teams: 0,
  },
  {
    id: "platform-org",
    name: "Platform",
    source: "yaml",
    restricted: false,
    allowed_models: [],
    version: 1,
    teams: 0,
  },
];

async function mock(page, { manage = true, orgAdmins = false } = {}) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.organizations = true;
  config.features.organization_management = true;
  config.features.organization_admins = orgAdmins;
  config.permissions = [
    ...(config.permissions || []).filter((p) => p !== "organizations:manage"),
    "organizations:read",
    ...(manage ? ["organizations:manage"] : []),
  ];
  const team = {
    ...fixtures.teams[0],
    organization_id: "org_default",
    version: 3,
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      return route.fulfill({ status: 200, json: orgs[1] });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/organizations") data = { data: orgs };
    else if (path === "/teams")
      data = {
        data: [
          team,
          { ...fixtures.teams[1], organization_id: "platform-org", version: 1 },
        ],
      };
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
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Organizations", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Organizations",
  );
  return { writes, team };
}

test("organizations list ceilings, create restricted orgs and move teams", async ({
  page,
}) => {
  const { writes, team } = await mock(page);
  const list = page
    .getByRole("region", { name: "Organization results" })
    .or(page.locator('[aria-label="Organization results"]'));
  await expect(list).toContainText("No ceiling");
  await expect(list).toContainText("No models");
  // YAML organizations change in YAML; Default cannot be deleted.
  await expect(
    page.getByRole("button", { name: "Manage Platform", exact: true }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: "Manage Default", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Delete Default" }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "Create organization" }).click();
  await page.getByLabel("Name", { exact: true }).fill("Research");
  await page
    .locator("summary")
    .filter({ hasText: "Model ceiling and sign-in domains" })
    .click();
  await page.getByRole("checkbox", { name: /Restrict models/ }).check();
  const firstModel = fixtures.config.models.find((m) => !m.disabled).id;
  await formDialog(page, /^(New organization|Edit .+)$/)
    .getByLabel(firstModel, { exact: true })
    .check();
  await page.getByRole("button", { name: "Save organization" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toEqual({
    method: "POST",
    path: "/organizations",
    body: { name: "Research", allowed_models: [firstModel] },
  });
  await page
    .locator("summary")
    .filter({ hasText: "Team organizations" })
    .click();
  await page
    .getByLabel(`Organization of ${team.name}`)
    .selectOption(orgs[1].id);
  await expect.poll(() => writes.length).toBe(2);
  // A team assigned by a YAML organization is changed in YAML only.
  await expect(
    page.getByLabel(`Organization of ${fixtures.teams[1].name}`),
  ).toBeDisabled();
  expect(writes[1]).toEqual({
    method: "PUT",
    path: `/teams/${team.id}/organization`,
    body: { organization_id: orgs[1].id, version: 3 },
  });
});

test("viewers see organizations without write controls", async ({ page }) => {
  await mock(page, { manage: false });
  await expect(
    page.getByRole("button", { name: "Create organization" }),
  ).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^Edit / })).toHaveCount(0);
  await expect(page.locator('[aria-label="Team organizations"]')).toContainText(
    "Default",
  );
});

test("F012-02 organization preserves80Unicode code points in the existing payload", async ({
  page,
}) => {
  const { writes } = await mock(page);
  await page.getByRole("button", { name: "Create organization" }).click();
  const name = "😀".repeat(80);
  const field = page.getByLabel("Name", { exact: true });
  await field.fill(name);
  await expect(field).toHaveValue(name);
  await page
    .getByRole("button", { name: "Save organization", exact: true })
    .click();
  await expect.poll(() => writes.some((w) => w.method === "POST")).toBe(true);
  expect(writes.find((w) => w.method === "POST").body.name).toBe(name);
});

test("JIT e-mail domains route new users with organization admins", async ({
  page,
}) => {
  const { writes } = await mock(page, { orgAdmins: true });
  await page.getByRole("button", { name: "Manage Acme", exact: true }).click();
  await page.getByRole("button", { name: "Edit Acme" }).click();
  await page
    .locator("summary")
    .filter({ hasText: "Model ceiling and sign-in domains" })
    .click();
  await page.getByLabel("JIT e-mail domains").fill("acme.example, acme.test");
  await page.getByRole("button", { name: "Save organization" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toEqual({
    name: "Acme",
    allowed_models: [],
    version: 2,
    jit_email_domains: ["acme.example", "acme.test"],
  });
});

test("without organization admins there is no JIT routing field", async ({
  page,
}) => {
  await mock(page);
  await page.getByRole("button", { name: "Manage Acme", exact: true }).click();
  await page.getByRole("button", { name: "Edit Acme" }).click();
  await expect(page.getByLabel("JIT e-mail domains")).toHaveCount(0);
});
