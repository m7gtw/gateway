import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const groups = [
  {
    id: "grp_1",
    displayName: "Engineers",
    externalId: "okta-eng",
    members: ["usr_a", "usr_b"],
  },
  {
    id: "grp_2",
    displayName: "Finance",
    members: [],
    team_id: "team_platform",
  },
];

async function open(page, features = {}) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  Object.assign(
    config.features,
    { console_users: true, scim: true, scim_groups: true },
    features,
  );
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      return route.fulfill({ json: groups[0] });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/scim-groups") data = { data: groups };
    else if (path === "/teams")
      data = {
        data: [
          { id: "team_platform", name: "Platform" },
          { id: "team_research", name: "Research" },
        ],
      };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Console users", exact: true })
    .click();
  return writes;
}

test("binding a SCIM group to a team is an explicit console decision", async ({
  page,
}) => {
  const writes = await open(page);
  await page.locator("summary").filter({ hasText: "SCIM groups" }).click();
  const panel = page.getByRole("region", { name: "SCIM groups" });
  await expect(panel).toContainText("2 from the identity provider");
  await expect(panel).toContainText("2 members · IdP okta-eng");
  await expect(panel.getByLabel("Team for Finance")).toHaveValue(
    "team_platform",
  );
  await panel.getByLabel("Team for Engineers").selectOption("team_research");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toMatchObject({
    method: "PUT",
    path: "/scim-groups/grp_1/team",
    body: { team_id: "team_research" },
  });
  await panel.getByLabel("Team for Finance").selectOption("");
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1].body).toEqual({ team_id: "" });
});

test("the panel is absent while scim_groups is off", async ({ page }) => {
  await open(page, { scim_groups: false });
  await expect(page.getByRole("region", { name: "SCIM groups" })).toHaveCount(
    0,
  );
});
