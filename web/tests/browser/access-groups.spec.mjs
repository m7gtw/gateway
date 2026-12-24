import { openFold } from "./fixtures.mjs";
import { fillKeyPrincipal, formDialog, newKeyDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const group = {
  id: "chat-models",
  name: "Chat models",
  models: [fixtures.config.models[0].id],
  source: "console",
  declared: false,
  managed_key_references: 2,
  yaml_key_references: 0,
  team_policy_references: 1,
};

async function mock(page, role = "admin") {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.access_groups = true;
  config.features.access_group_management = true;
  config.features.identity_inventory = false;
  config.access_groups = [
    { id: group.id, name: group.name, models: group.models },
  ];
  config.admin_role = role;
  config.permissions.push("access_groups:read");
  if (role === "admin") config.permissions.push("access_groups:manage");
  else {
    config.permissions = config.permissions.filter(
      (x) => !x.endsWith(":manage"),
    );
    config.can_manage = false;
    config.can_manage_keys = false;
  }
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      if (path === "/keys")
        return route.fulfill({
          status: 201,
          json: { key: fixtures.keys[0], secret: "gw_synthetic" },
        });
      return route.fulfill({ json: { version: 9, group } });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/access-groups")
      data = { version: config.version, data: [group] };
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/keys") data = { data: fixtures.keys };
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/price-book")
      data = { version: 1, source: "yaml", prices: config.price_book };
    else if (path === "/pricing") data = { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return { writes, config };
}

async function open(page, label) {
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
  await expect(page.locator(".content h1")).toHaveAccessibleName(label);
  if (await toggle.isVisible()) {
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
}

test("editing a referenced group confirms impact and sends the exact group", async ({
  page,
}) => {
  const dialogs = [];
  page.on("dialog", (d) => {
    dialogs.push(d.message());
    d.accept();
  });
  const { writes, config } = await mock(page);
  await open(page, "Access groups");
  await expect(page.getByLabel("Access group results")).toContainText(
    "2 managed key(s)",
  );
  const results = page.getByLabel("Access group results");
  const listBefore = await results.boundingBox();
  const manage = page.getByRole("button", {
    name: `Manage ${group.name}`,
    exact: true,
  });
  await manage.click();
  await page.getByRole("button", { name: "Edit" }).click();
  const form = formDialog(page, `Edit ${group.id}`);
  await expect(form).toBeVisible();
  expect(await results.boundingBox()).toEqual(listBefore);
  await form
    .locator("summary")
    .filter({ hasText: "Description and status" })
    .click();
  await form.getByLabel(/Disabled/).check();
  await form.getByRole("button", { name: "Save group" }).click();
  await expect(form).toHaveCount(0);
  await expect(manage).toBeFocused();
  await expect.poll(() => writes.length).toBe(1);
  expect(dialogs[0]).toContain("3 referencing");
  expect(writes[0]).toEqual({
    method: "PUT",
    path: `/access-groups/${group.id}`,
    body: {
      version: config.version,
      group: {
        id: group.id,
        name: group.name,
        models: group.models,
        disabled: true,
      },
    },
  });
});

test("keys can reference a group instead of listing aliases", async ({
  page,
}) => {
  const { writes } = await mock(page);
  await open(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key" }).click();
  await newKeyDialog(page)
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("grouped");
  await fillKeyPrincipal(newKeyDialog(page), "app");
  await page
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(fixtures.teams[0].id);
  const checked = page.locator(".identity-checks input[type=checkbox]:checked");
  while (await checked.count()) await checked.first().uncheck();
  await page.getByLabel(/group:chat-models/).check();
  await newKeyDialog(page)
    .getByRole("button", { name: "Create key", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.allowed_models).toEqual(["group:chat-models"]);
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`viewer reads access groups without editors at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height });
    const { writes } = await mock(page, "viewer");
    await open(page, "Access groups");
    await expect(page.getByLabel("Access group results")).toContainText(
      "Chat models",
    );
    await expect(
      page.getByRole("button", { name: `Manage ${group.name}` }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Create group" }),
    ).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
    expect(writes).toEqual([]);
    await page.screenshot({
      path: `test-results/screenshots/access-groups-${width}.png`,
      fullPage: true,
    });
  });
}

test("a group can grant MCP servers and sends them exactly", async ({
  page,
}) => {
  page.on("dialog", (d) => d.accept());
  const { writes, config } = await mock(page);
  await open(page, "Access groups");
  await page
    .getByRole("button", { name: `Manage ${group.name}`, exact: true })
    .click();
  await page.getByRole("button", { name: "Edit" }).click();
  const form = formDialog(page, `Edit ${group.id}`);
  await form.getByRole("button", { name: "About MCP servers" }).click();
  await expect(
    form
      .getByRole("tooltip")
      .filter({ hasText: `must also require group:${group.id}` }),
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(form).toBeVisible();
  await form
    .getByRole("checkbox", { name: config.mcp_servers[0].id, exact: true })
    .check();
  await openFold(form, "Description, status and toolset");
  await form
    .getByLabel(/MCP toolset/)
    .fill(
      `${config.mcp_servers[0].id}/search, ${config.mcp_servers[0].id}/fetch`,
    );
  const name = await form
    .getByLabel("Description", { exact: true })
    .boundingBox();
  const toolset = await form
    .getByRole("textbox", { name: "MCP toolset", exact: true })
    .boundingBox();
  expect(Math.abs(name.x - toolset.x)).toBeLessThanOrEqual(1);
  await form.screenshot({
    path: "test-results/screenshots/access-group-toolset.png",
  });
  await form.getByRole("button", { name: "Save group", exact: true }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.group.mcp_servers).toEqual([config.mcp_servers[0].id]);
  expect(writes[0].body.group.mcp_tools).toEqual([
    `${config.mcp_servers[0].id}/search`,
    `${config.mcp_servers[0].id}/fetch`,
  ]);
});
