import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
const message = "Sign-in failed; current session unchanged.";
async function setup(page, baseURL, { authenticated = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.admin_role = "viewer";
  config.admin_user_id = "usr_" + "a".repeat(32);
  config.can_manage = false;
  config.permissions = [
    "config:read",
    "session:read",
    "analytics:read",
    "endpoints:read",
  ];
  const calls = [];
  if (authenticated)
    await page.context().addCookies([
      {
        name: "gateway_admin",
        value: "synthetic-prior-google-session",
        url: baseURL,
        httpOnly: true,
        sameSite: "Lax",
      },
    ]);
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      path = new URL(r.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ path, method: r.method() });
    if (path === "/session")
      return route.fulfill(
        authenticated
          ? {
              json: {
                authenticated: true,
                csrf_token: "synthetic-existing-csrf",
                role: "viewer",
                user_id: config.admin_user_id,
                permissions: config.permissions,
              },
            }
          : { status: 401, json: { error: { message: "Login required" } } },
      );
    if (path === "/login" && r.method() === "POST") {
      authenticated = true;
      return route.fulfill({ json: { csrf_token: "synthetic-fresh-csrf" } });
    }
    const json =
      path === "/config"
        ? config
        : path === "/analytics"
          ? fixtures.report
          : path === "/auth/providers"
            ? { providers: [], token_login: true, personal_tokens: true }
            : { items: [] };
    return route.fulfill({ json });
  });
  return { calls };
}
for (const width of [1440, 390])
  test(`existing Google session at ${width} keeps a failed new sign-in visible through normalization and navigation`, async ({
    page,
    baseURL,
  }, info) => {
    await page.setViewportSize({ width, height: 1000 });
    await page.clock.install();
    const f = await setup(page, baseURL);
    await page.goto("/ui/#login=failed");
    const alert = page.getByRole("alert").filter({ hasText: message });
    await expect(alert).toBeVisible();
    await expect(page).toHaveURL(/#\/analytics$/);
    await expect(
      page.getByText(
        "Read-only viewer · changes require an administrator session",
        { exact: true },
      ),
    ).toBeVisible();
    await page.evaluate(() => (location.hash = "#/access"));
    await expect(
      page.getByRole("heading", { name: "API reference", exact: true }),
    ).toBeVisible();
    await expect(alert).toBeVisible();
    await page.clock.runFor(6000);
    await expect(alert).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: info.outputPath(`failed-sign-in-${width}.png`),
    });
    expect(f.calls.filter((r) => r.method !== "GET")).toEqual([]);
    const retained = (await page.context().cookies()).find(
      (c) => c.name === "gateway_admin",
    );
    expect(retained?.value).toBe("synthetic-prior-google-session");
    await alert
      .getByRole("button", {
        name: "Dismiss sign-in failure notice",
        exact: true,
      })
      .click();
    await expect(alert).toHaveCount(0);
    await page.evaluate(() => (location.hash = "#/analytics"));
    await expect(
      page.getByRole("heading", { name: "API reference", exact: true }),
    ).toHaveCount(0);
    await expect(alert).toHaveCount(0);
  });
test("a failure fragment arriving in an already mounted authenticated console is retained until dismissal or a new document", async ({
  page,
  baseURL,
}) => {
  await setup(page, baseURL);
  await page.goto("/ui/#/analytics");
  await expect(page.locator(".app-shell")).toBeVisible();
  await expect(
    page.getByRole("alert").filter({ hasText: message }),
  ).toHaveCount(0);
  await page.evaluate(() => (location.hash = "#login=failed"));
  await expect(
    page.getByRole("alert").filter({ hasText: message }),
  ).toBeVisible();
  await page.evaluate(() => (location.hash = "#/access"));
  await expect(
    page.getByRole("heading", { name: "API reference", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("alert").filter({ hasText: message }),
  ).toBeVisible();
  // Changing only the fragment is same-document navigation. Force the actual
  // new-document boundary of an SSO callback after the normalized route.
  await page.reload();
  await expect(page.locator(".app-shell")).toBeVisible();
  await expect(
    page.getByRole("alert").filter({ hasText: message }),
  ).toHaveCount(0);
});
test("unauthenticated failed-login text stays unchanged and a successful manual login clears the pending notice", async ({
  page,
  baseURL,
}) => {
  const f = await setup(page, baseURL, { authenticated: false });
  await page.goto("/ui/#login=failed");
  await expect(
    page.getByText(
      "Federated sign-in failed. Restart sign-in, or ask an administrator to check your access.",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(
    page.getByRole("alert").filter({ hasText: message }),
  ).toHaveCount(0);
  await page
    .getByLabel("Console access token", { exact: true })
    .fill("synthetic-new-login-token");
  await page.getByRole("button", { name: "Open console", exact: true }).click();
  await expect(page.locator(".app-shell")).toBeVisible();
  await expect(
    page.getByRole("alert").filter({ hasText: message }),
  ).toHaveCount(0);
  expect(f.calls.filter((r) => r.method === "POST").map((r) => r.path)).toEqual(
    ["/login"],
  );
});
