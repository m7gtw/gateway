import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const [teamA, teamB] = fixtures.teams;

async function mock(page, role = "admin") {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.membership_roles = true;
  config.features.identity_inventory = false;
  config.admin_role = role;
  if (role === "team_admin") {
    config.permissions = [
      "session:read",
      "config:read",
      "keys:read",
      "keys:manage",
      "teams:read",
    ];
    config.can_manage = false;
    config.can_manage_keys = true;
    config.viewer_team_ids = [teamA.id, teamB.id];
    config.admin_team_ids = [teamA.id];
  }
  if (role === "team_viewer") {
    // A plain member whose team B delegates key creation.
    config.permissions = [
      "session:read",
      "config:read",
      "keys:read",
      "teams:read",
    ];
    config.can_manage = false;
    config.can_manage_keys = true;
    config.viewer_team_ids = [teamA.id, teamB.id];
    config.admin_team_ids = [];
    config.member_key_actions = { [teamB.id]: ["keys:create"] };
  }
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      return route.fulfill({
        status: 201,
        json: { user: fixtures.users[0], secret: "gw_console_once" },
      });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/users") data = { data: fixtures.users };
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path.endsWith("/member-permissions"))
      data = {
        member_permissions: ["keys:create"],
        available: ["keys:create", "keys:rotate", "keys:revoke", "keys:delete"],
      };
    else if (path === "/keys") data = { data: fixtures.keys };
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/price-book")
      data = { version: 1, source: "yaml", prices: config.price_book };
    else if (path === "/pricing") data = { items: [] };
    else if (path === "/logs")
      data = { items: [], has_more: false, next_offset: 0 };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return { writes };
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

test("team administrator membership roles are sent per team", async ({
  page,
}) => {
  const { writes } = await mock(page);
  await open(page, "Console users");
  await page.getByRole("button", { name: "Create user", exact: true }).click();
  await page.getByLabel("Display name").first().fill("Mixed admin");
  await page.getByLabel("Access role").first().selectOption("team_admin");
  await page.getByLabel(teamA.name, { exact: false }).first().check();
  await page.getByLabel(teamB.name, { exact: false }).first().check();
  await page
    .locator("summary")
    .filter({ hasText: "Role in each team" })
    .click();
  await page.getByLabel(`Role in ${teamB.name}`).selectOption("member");
  await page.getByRole("button", { name: "Save user" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.memberships).toEqual([
    { team_id: teamA.id, role: "admin" },
    { team_id: teamB.id, role: "member" },
  ]);
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`team administrator only picks admin teams for new keys at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height });
    await mock(page, "team_admin");
    await open(page, "Virtual keys");
    await page.getByRole("button", { name: "Create key" }).click();
    const team = page.getByRole("combobox", { name: "Team", exact: true });
    await expect(team.locator("option")).toHaveText([
      "Select a team",
      teamA.name,
    ]);
    await expect(team.locator("option").last()).toHaveAttribute(
      "value",
      teamA.id,
    );
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
  });
}

test("a member issues keys only in the team that delegates it", async ({
  page,
}) => {
  await mock(page, "team_viewer");
  await open(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key" }).click();
  const team = page.getByRole("combobox", { name: "Team", exact: true });
  await expect(team.locator("option")).toHaveText([
    "Select a team",
    teamB.name,
  ]);
  await expect(team.locator("option").last()).toHaveAttribute(
    "value",
    teamB.id,
  );
});

test("a team administrator delegates key actions to members", async ({
  page,
}) => {
  const { writes } = await mock(page, "team_admin");
  await open(page, "Teams");
  // Only teams the session administers offer the editor.
  await expect(
    page.getByRole("button", { name: `Manage ${teamB.name}` }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: `Manage ${teamA.name}`, exact: true })
    .click();
  await page
    .getByRole("button", { name: `Member permissions of ${teamA.name}` })
    .click();
  const form = page.getByRole("dialog", {
    name: `Member permissions form ${teamA.name}`,
    exact: true,
  });
  await expect(form.getByLabel("Create keys")).toBeChecked();
  await form.getByLabel("Revoke keys").check();
  await form.getByRole("button", { name: "Save member permissions" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toEqual({
    method: "PUT",
    path: `/teams/${teamA.id}/member-permissions`,
    body: { member_permissions: ["keys:create", "keys:revoke"] },
  });
});
