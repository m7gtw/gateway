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
    await expect(page).toHaveURL(/#\/home$/);
    await expect(
      page.getByTitle("Global viewer", { exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("heading", { name: "Home", exact: true }),
    ).toBeVisible();
    const access = page.getByRole("note", { name: "Session access" });
    await expect(access).toBeVisible();
    await expect(access).toHaveText(
      "Read-only viewer · changes require an administrator session",
    );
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
// The gateway's database did not answer the session check (503): the
// console says the storage is unavailable and keeps the person signed in,
// instead of showing the sign-in form, and a retry opens the console.
test("a session the database could not check shows storage unavailable, not the sign-in form", async ({
  page,
  baseURL,
}) => {
  const f = await setup(page, baseURL);
  let storageDown = true;
  await page.route("**/api/v1/admin/session", async (route) => {
    f.calls.push({ path: "/session", method: route.request().method() });
    if (storageDown)
      return route.fulfill({
        status: 503,
        json: {
          error: {
            code: "storage_unavailable",
            message:
              "Console session storage unavailable; sign-in is kept, retry shortly",
          },
        },
      });
    return route.fallback();
  });
  await page.goto("/ui/#/analytics");
  await expect(
    page.getByRole("heading", { name: "Storage unavailable", exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("alert")).toHaveText(
    "Console session storage unavailable; sign-in is kept, retry shortly",
  );
  await expect(page.getByLabel("Console access token")).toHaveCount(0);
  storageDown = false;
  await page.getByRole("button", { name: "Try again", exact: true }).click();
  await expect(page.locator(".app-shell")).toBeVisible();
  expect(f.calls.filter((r) => r.method !== "GET")).toEqual([]);
  const retained = (await page.context().cookies()).find(
    (c) => c.name === "gateway_admin",
  );
  expect(retained?.value).toBe("synthetic-prior-google-session");
});
// Named OIDC providers the gateway could not read are reported on the
// sign-in page; a page without the field (older gateways, or every
// provider read) says nothing.
for (const [providers, text] of [
  [
    [],
    "Single sign-on could not be loaded: the gateway cannot reach its database right now. Reload the page in a moment.",
  ],
  [
    [
      {
        id: "saml",
        label: "Corporate SAML",
        login_url: "/api/v1/admin/saml/start",
      },
    ],
    "Some single sign-on options could not be loaded: the gateway cannot reach its database right now. Reload the page in a moment.",
  ],
])
  test(`sign-in page says single sign-on is unavailable with ${providers.length} provider(s) listed`, async ({
    page,
    baseURL,
  }) => {
    await setup(page, baseURL, { authenticated: false });
    let unavailable = 1;
    await page.route("**/api/v1/admin/auth/providers", (route) =>
      route.fulfill({
        json: {
          providers,
          token_login: true,
          personal_tokens: true,
          ...(unavailable ? { sso_unavailable: unavailable } : {}),
        },
      }),
    );
    await page.goto("/ui/");
    await expect(
      page.getByRole("status").filter({ hasText: text }),
    ).toBeVisible();
    for (const p of providers)
      await expect(
        page.getByRole("link", { name: `Continue with ${p.label}` }),
      ).toBeVisible();
    await expect(page.getByLabel("Console access token")).toBeVisible();
    unavailable = 0;
    await page.reload();
    await expect(page.getByLabel("Console access token")).toBeVisible();
    await expect(page.getByText(text)).toHaveCount(0);
  });
