import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// IdP groups to team membership.
const team = fixtures.teams[0];

async function mockAdmin(page) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.idp_team_sync = true;
  config.features.identity_inventory = false;
  const users = [
    {
      id: "usr_" + "a".repeat(32),
      name: "Synced Ana",
      role: "user",
      team_ids: [team.id, "team_manual"],
      memberships: [
        { team_id: "team_manual", role: "member", source: "manual" },
        { team_id: team.id, role: "member", source: "idp:cn=eng" },
      ],
      version: 3,
      created_at: fixtures.event.at,
    },
  ];
  const envelope = {
    version: 2,
    source: "console",
    effective: {
      source: "login",
      oidc_groups_claim: "groups",
      saml_groups_attribute: "groups",
      mappings: [{ group: "cn=eng", team: team.id }],
    },
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      const body = req.postDataJSON?.();
      writes.push({ method: req.method(), path, body });
      if (path === "/idp-team-sync")
        return route.fulfill({
          json: { ...envelope, version: 3, effective: body },
        });
      return route.fulfill({ status: 204, body: "" });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/users") data = { data: users };
    else if (path === "/idp-team-sync") data = envelope;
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

test("the users list shows where each membership comes from", async ({
  page,
}) => {
  await mockAdmin(page);
  const row = page.locator(".identity-row", { hasText: "Synced Ana" });
  await expect(row).toContainText(`${team.name} (IdP group cn=eng)`);
  await expect(row).toContainText("team_manual");
  await expect(row).not.toContainText("team_manual (");
});

test("the user editor never freezes synced teams as manual ones", async ({
  page,
}) => {
  const { writes } = await mockAdmin(page);
  page.on("dialog", (d) => d.accept());
  await page
    .getByRole("button", { name: "Manage Synced Ana", exact: true })
    .click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const note = page.getByTestId("synced-teams");
  await expect(note).toContainText("kept as they are");
  await expect(note).toContainText(`${team.name} (IdP group cn=eng)`);
  // Kept while the sync manages the user.
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.team_ids.sort()).toEqual(
    [team.id, "team_manual"].sort(),
  );
  // Promoted to team administrator: the synced team is dropped, never
  // rewritten as a manual administrator membership.
  await page
    .getByRole("button", { name: "Manage Synced Ana", exact: true })
    .click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await page.getByLabel("Access role").last().selectOption("team_admin");
  await expect(note).toContainText("removed by this edit");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1].body.team_ids).toEqual(["team_manual"]);
});

test("the mapping editor saves exact groups and existing teams only", async ({
  page,
}) => {
  const { writes } = await mockAdmin(page);
  await page.locator("summary").filter({ hasText: "IdP team sync" }).click();
  const panel = page.getByLabel("IdP team sync");
  await expect(panel).toContainText("From the console");
  await expect(panel).toContainText("no role or team is ever created");
  await panel.getByRole("button", { name: "Add mapping" }).click();
  const save = panel.getByRole("button", { name: "Save mapping" });
  // An incomplete row cannot be saved.
  await expect(save).toBeDisabled();
  const rows = panel.getByLabel("Group mappings").locator(".identity-row");
  await rows.nth(1).getByLabel("IdP group ID").fill("  cn=ops  ");
  await rows.nth(1).getByLabel("Team").selectOption(team.id);
  await panel.getByLabel("Groups come from").selectOption("scim");
  await save.click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toEqual({
    method: "PUT",
    path: "/idp-team-sync",
    body: {
      version: 2,
      source: "scim",
      oidc_groups_claim: "groups",
      saml_groups_attribute: "groups",
      mappings: [
        { group: "cn=eng", team: team.id },
        { group: "cn=ops", team: team.id },
      ],
    },
  });
  await panel.getByRole("button", { name: "Remove mapping 1" }).click();
  await expect(rows).toHaveCount(1);
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`IdP team sync panel fits at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height });
    await mockAdmin(page);
    await page.locator("summary").filter({ hasText: "IdP team sync" }).click();
    await expect(page.getByLabel("IdP team sync")).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
  });
}
