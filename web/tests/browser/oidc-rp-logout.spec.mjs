import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

async function mock(page, logoutBody) {
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "c" } });
    if (path === "/config") return route.fulfill({ json: fixtures.config });
    if (path === "/logout")
      return logoutBody
        ? route.fulfill({ json: logoutBody })
        : route.fulfill({ status: 204 });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/auth/providers")
      return route.fulfill({ json: { providers: [] } });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.route("https://idp.example.test/**", (route) =>
    route.fulfill({
      contentType: "text/html",
      body: "<h1>Signed out at provider</h1>",
    }),
  );
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toBeVisible();
}

test("federated sign-out continues to the identity provider", async ({
  page,
}) => {
  await mock(page, {
    end_session_url:
      "https://idp.example.test/logout?client_id=gateway&post_logout_redirect_uri=x",
  });
  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page).toHaveURL(/idp\.example\.test\/logout\?client_id=gateway/);
  await expect(page.locator("h1")).toHaveText("Signed out at provider");
});

test("local sign-out stays on the console login", async ({ page }) => {
  await mock(page, null);
  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(
    page.getByRole("button", { name: /Open console/ }),
  ).toBeVisible();
  expect(page.url()).toContain("/ui/");
});
