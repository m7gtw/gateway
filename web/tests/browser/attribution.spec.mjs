import { fillKeyPrincipal, newKeyDialog } from "./form-dialog.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { keySetting, openKeySettings, openManageIfAny } from "./row-menu.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

// Attribution requirements: keys and teams carry a require block,
// edited from the key list and the team cards, sent as {require, version}.
const [consoleTeam, yamlTeam] = fixtures.teams;
const key = fixtures.keys[0];

async function mockAttribution(page, flags = {}) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  config.admin_role = "admin";
  config.can_manage = true;
  config.can_manage_keys = true;
  config.features.identity_inventory = false;
  config.features.attribution_requirements = true;
  config.features.end_user_tracking = true;
  config.features.usage_tags = true;
  Object.assign(config.features, flags);
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        method: req.method(),
        path,
        body: req.postDataJSON?.() ?? null,
      });
      if (path === "/keys")
        return route.fulfill({
          status: 201,
          json: { key, secret: "gw_synthetic_once" },
        });
      return route.fulfill({ json: {} });
    }
    let data;
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/keys")
      data = {
        data: fixtures.keys.map((k, i) =>
          i === 0
            ? {
                ...k,
                require: { end_user: true, tags: ["project"] },
                require_version: 3,
              }
            : k,
        ),
      };
    else if (path === "/teams")
      data = {
        data: [
          { ...consoleTeam, require: { end_user: true, tags: [] } },
          {
            ...yamlTeam,
            require: { end_user: false, tags: [] },
            yaml_require: { end_user: false, tags: ["cost_center"] },
          },
        ],
      };
    else data = { data: [], items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return { writes };
}

async function open(page, label, heading = label) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: label, exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(heading);
  if (await toggle.isVisible())
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
}

test("key creation sends require only when set, and the key editor sends its version", async ({
  page,
}) => {
  const { writes } = await mockAttribution(page);
  await open(page, "Virtual keys");
  const detail = await openKeySettings(page, key.alias);
  await expect(keySetting(detail, "Attribution")).toContainText(
    "end user · tags project",
  );
  await detail
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await page.getByRole("button", { name: "Create key" }).click();
  await newKeyDialog(page)
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("attributed-key");
  await fillKeyPrincipal(newKeyDialog(page), "support-bot");
  await page
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(consoleTeam.id);
  await openFold(page, "Restrictions");
  const fields = page.getByRole("group", {
    name: "Attribution every request must declare",
  });
  await fields.getByLabel("Require X-Gateway-End-User").check();
  await fields.getByLabel("Required usage tags").fill("project, cost_center");
  await newKeyDialog(page)
    .getByRole("button", { name: "Create key", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.require).toEqual({
    end_user: true,
    tags: ["project", "cost_center"],
  });
  await page.getByRole("button", { name: "Dismiss key" }).click();

  // A second key without a requirement sends no require field.
  await page.getByRole("button", { name: "Create key" }).click();
  await newKeyDialog(page)
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("plain-key");
  await fillKeyPrincipal(newKeyDialog(page), "support-bot");
  await page
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(consoleTeam.id);
  await newKeyDialog(page)
    .getByRole("button", { name: "Create key", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1].body).not.toHaveProperty("require");
  await page.getByRole("button", { name: "Dismiss key" }).click();

  await keySetting(await openKeySettings(page, key.alias), "Attribution")
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  const editor = page.getByLabel("Key attribution editor");
  await expect(editor).toContainText("never relax it");
  await expect(editor.getByLabel("Require X-Gateway-End-User")).toBeChecked();
  await expect(editor.getByLabel("Required usage tags")).toHaveValue("project");
  await editor.getByLabel("Require X-Gateway-End-User").uncheck();
  await editor.getByLabel("Required usage tags").fill("");
  await editor.getByRole("button", { name: "Save attribution" }).click();
  await expect.poll(() => writes.length).toBe(3);
  expect(writes[2]).toEqual({
    method: "PUT",
    path: `/keys/${key.id}/require`,
    body: { require: { end_user: false, tags: [] }, version: 3 },
  });
});

test("team rows show both sources and only console teams are editable", async ({
  page,
}) => {
  const { writes } = await mockAttribution(page);
  await open(page, "Teams");
  const consoleRow = page.locator('[aria-label="Team results"] .identity-row', {
    hasText: consoleTeam.name,
  });
  const yamlRow = page.locator('[aria-label="Team results"] .identity-row', {
    hasText: yamlTeam.name,
  });
  await expect(consoleRow).toContainText("end user (console)");
  await expect(yamlRow).toContainText("tags cost_center (YAML)");
  await yamlRow
    .getByRole("button", { name: `Manage ${yamlTeam.name}` })
    .click();
  await expect(
    page.getByRole("button", { name: `Attribution of ${yamlTeam.name}` }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: `Manage ${consoleTeam.name}`, exact: true })
    .click();
  await page
    .getByRole("button", { name: `Attribution of ${consoleTeam.name}` })
    .click();
  const form = page.getByLabel(`Attribution form ${consoleTeam.name}`);
  await expect(form).toContainText("keys issued before the change included");
  await form.getByLabel("Required usage tags").fill("project");
  await form.getByRole("button", { name: "Save attribution" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toEqual({
    method: "PUT",
    path: `/teams/${consoleTeam.id}/require`,
    body: {
      require: { end_user: true, tags: ["project"] },
      version: consoleTeam.version,
    },
  });
});

test("with the flag off no attribution control or chip appears", async ({
  page,
}) => {
  await mockAttribution(page, { attribution_requirements: false });
  await open(page, "Virtual keys");
  await openManageIfAny(page);
  await expect(
    page.getByRole("button", { name: /^Attribution of/ }),
  ).toHaveCount(0);
  await expect(
    page.locator(".owner-chip", { hasText: "Requires" }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "Create key" }).click();
  await expect(
    page.getByRole("group", { name: "Attribution every request must declare" }),
  ).toHaveCount(0);
});

test("the key attribution editor fits a narrow screen", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mockAttribution(page);
  await open(page, "Virtual keys");
  await keySetting(await openKeySettings(page, key.alias), "Attribution")
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  const editor = page.getByLabel("Key attribution editor");
  await expect(editor.getByLabel("Required usage tags")).toBeVisible();
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - window.innerWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
  const box = await editor.getByLabel("Required usage tags").boundingBox();
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(390);
});
