import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Users the identity provider provisions through SCIM are marked, so an
// operator knows disabling them in the console races the IdP's own state.
test("console users list marks SCIM-provisioned users", async ({ page }) => {
  const users = [
    {
      ...fixtures.users[0],
      id: "usr_" + "a".repeat(32),
      name: "ana@example.com",
      role: "user",
      team_ids: [],
      provisioning: "scim",
    },
    {
      ...fixtures.users[0],
      id: "usr_" + "b".repeat(32),
      name: "Local operator",
      provisioning: undefined,
    },
  ];
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = false;
  config.features.scim = true;
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/users") data = { data: users };
    else if (path === "/teams") data = { data: fixtures.teams };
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
    .getByRole("button", { name: "Console users", exact: true })
    .click();
  const scim = page.locator(".identity-row", { hasText: "ana@example.com" });
  await expect(scim).toContainText("Provisioned by SCIM");
  await expect(
    page.locator(".identity-row", { hasText: "Local operator" }),
  ).not.toContainText("SCIM");
});
