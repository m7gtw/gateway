import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The console warns while the session is the shared admin token's
// (bootstrap_admin: role admin, no user ID), on every page, and never for a
// named administrator or the shared viewer token.
async function setup(page, baseURL, { role = "admin", userID = "" } = {}) {
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.admin_user_id = userID;
  config.can_manage = role === "admin";
  config.docs_site_url = "https://m7gtw.com/docs/";
  await page.context().addCookies([
    {
      name: "gateway_admin",
      value: "synthetic-session",
      url: baseURL,
      httpOnly: true,
      sameSite: "Lax",
    },
  ]);
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/session")
      return route.fulfill({
        json: {
          authenticated: true,
          csrf_token: "synthetic-csrf",
          role,
          user_id: userID,
          team_ids: [],
          permissions: config.permissions,
        },
      });
    const json =
      path === "/config"
        ? config
        : path === "/analytics"
          ? fixtures.report
          : { items: [] };
    return route.fulfill({ json });
  });
  return config;
}

const banner = (page) => page.locator("[data-shared-token-banner]");

test("the shared admin token's session shows a warning on every page until a named user signs in", async ({
  page,
  baseURL,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await setup(page, baseURL);
  await page.goto("/ui/#/analytics");
  await expect(banner(page)).toBeVisible();
  await expect(banner(page)).toContainText(
    "You are signed in with the shared admin token.",
  );
  await expect(banner(page)).toContainText("admin.token_login: false");
  await expect(
    banner(page).getByRole("link", { name: "Console users" }),
  ).toHaveAttribute("href", "#/users");
  await expect(
    banner(page).getByRole("link", { name: "How to turn it off" }),
  ).toHaveAttribute(
    "href",
    "https://m7gtw.com/docs/features/console/#turn-off-the-shared-token-sign-in",
  );
  // It has no dismiss button: it lasts as long as the shared token signs in.
  await expect(banner(page).getByRole("button")).toHaveCount(0);
  await page.evaluate(() => (location.hash = "#/keys"));
  await expect(banner(page)).toBeVisible();
});

test("without console_users the warning names the flag to turn on", async ({
  page,
  baseURL,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const config = await setup(page, baseURL);
  config.features = { ...config.features, console_users: false };
  await page.goto("/ui/#/analytics");
  await expect(banner(page)).toContainText(
    "Console users (turn on console_users)",
  );
  await expect(
    banner(page).getByRole("link", { name: "Console users" }),
  ).toHaveCount(0);
});

for (const [who, options] of [
  ["a named administrator", { userID: "usr_" + "a".repeat(32) }],
  ["the shared viewer token", { role: "viewer" }],
])
  test(`${who} sees no shared-token warning`, async ({ page, baseURL }) => {
    await page.setViewportSize({ width: 1440, height: 1000 });
    await setup(page, baseURL, options);
    await page.goto("/ui/#/analytics");
    await expect(page.locator(".content")).toBeVisible();
    await expect(page.locator(".avatar")).not.toHaveText("…");
    await expect(banner(page)).toHaveCount(0);
  });
