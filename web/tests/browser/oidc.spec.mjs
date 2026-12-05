import { test, expect } from "./audited.mjs";

for (const width of [1440, 390]) {
  test(`federated login at ${width}px only advertises configured same-origin flow`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 844 });
    await page.route("**/api/v1/admin/**", async (route) => {
      if (route.request().url().endsWith("/auth/providers")) {
        await route.fulfill({
          json: {
            providers: [
              {
                id: "oidc",
                label: "Corporate Keycloak",
                login_url: "/api/v1/admin/auth/oidc/start",
              },
              {
                id: "oidc",
                label: "Untrusted redirect",
                login_url: "https://evil.example/start",
              },
            ],
          },
        });
      } else
        await route.fulfill({
          status: 401,
          json: { error: { message: "Sign in required" } },
        });
    });
    await page.goto("/ui/");
    const login = page.getByRole("link", {
      name: "Continue with Corporate Keycloak",
    });
    await expect(login).toBeVisible();
    await expect(login).toHaveAttribute(
      "href",
      "/api/v1/admin/auth/oidc/start",
    );
    await expect(page.getByText("Untrusted redirect")).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Open console" }),
    ).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `test-results/oidc-login-${width}.png`,
      fullPage: true,
    });
  });
}

test("disabled federation leaves only local login", async ({ page }) => {
  await page.route("**/api/v1/admin/**", (route) =>
    route.request().url().endsWith("/auth/providers")
      ? route.fulfill({ json: { providers: [] } })
      : route.fulfill({
          status: 401,
          json: { error: { message: "Sign in required" } },
        }),
  );
  await page.goto("/ui/");
  await expect(
    page.getByRole("button", { name: "Open console" }),
  ).toBeVisible();
  await expect(page.getByRole("link", { name: /Continue with/ })).toHaveCount(
    0,
  );
});
