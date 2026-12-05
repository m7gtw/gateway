import { test, expect } from "./audited.mjs";

// admin.token_login: the login screen offers only the token field the
// gateway accepts. Discovery and login are synthetic; the server contract is
// covered by the Go tests.
async function loginPage(page, discovery, loginReply) {
  const logins = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (path.endsWith("/auth/providers"))
      return route.fulfill({ json: discovery });
    if (path.endsWith("/login") && request.method() === "POST") {
      logins.push(request.postDataJSON());
      return route.fulfill(loginReply);
    }
    return route.fulfill({
      status: 401,
      json: { error: { code: "unauthorized", message: "Sign in required" } },
    });
  });
  await page.goto("/ui/");
  return logins;
}

const refused = {
  status: 401,
  json: {
    error: {
      code: "unauthorized",
      message:
        "Invalid console token. Shared admin and viewer tokens cannot sign in to this console; use your personal access token or single sign-on",
    },
  },
};

test("default discovery keeps the shared admin token field", async ({
  page,
}) => {
  await loginPage(
    page,
    { providers: [], token_login: true, personal_tokens: false },
    refused,
  );
  await expect(page.getByLabel("Console access token")).toHaveAttribute(
    "placeholder",
    "Enter your admin token",
  );
  await expect(page.getByLabel("Personal access token")).toHaveCount(0);
});

test("older discovery without the fields keeps the shared token field", async ({
  page,
}) => {
  await loginPage(page, { providers: [] }, refused);
  await expect(page.getByLabel("Console access token")).toBeVisible();
});

for (const width of [1440, 390]) {
  test(`token_login false shows only personal token and SSO at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 844 });
    const logins = await loginPage(
      page,
      {
        providers: [
          {
            id: "oidc",
            label: "Company SSO",
            login_url: "/api/v1/admin/auth/oidc/start",
          },
        ],
        token_login: false,
        personal_tokens: true,
      },
      refused,
    );
    await expect(
      page.getByRole("link", { name: "Continue with Company SSO" }),
    ).toBeVisible();
    await expect(page.getByLabel("Console access token")).toHaveCount(0);
    await expect(page.locator("#admin-token")).toHaveCount(0);
    await expect(page.getByPlaceholder("Enter your admin token")).toHaveCount(
      0,
    );
    const field = page.getByLabel("Personal access token");
    await expect(field).toHaveAttribute(
      "placeholder",
      "Enter your personal access token",
    );
    await expect(field).toHaveAttribute("type", "password");
    await expect(page.locator(".login-hint")).toHaveText(
      "The shared admin token cannot open this console. Use the token you received for your own user, or single sign-on above.",
    );
    await field.fill("gw_synthetic_shared_token_value_0001");
    await page.getByRole("button", { name: "Open console" }).click();
    await expect(page.locator(".form-error")).toHaveText(
      refused.json.error.message,
    );
    expect(logins).toEqual([{ token: "gw_synthetic_shared_token_value_0001" }]);
    // A refused login opens no session: the form stays.
    await expect(field).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `test-results/token-login-off-${width}.png`,
      fullPage: true,
    });
  });
}

test("no token method leaves only single sign-on", async ({ page }) => {
  await loginPage(
    page,
    {
      providers: [
        {
          id: "saml",
          label: "Company SAML",
          login_url: "/api/v1/admin/saml/start",
        },
      ],
      token_login: false,
      personal_tokens: false,
    },
    refused,
  );
  await expect(
    page.getByRole("link", { name: "Continue with Company SAML" }),
  ).toBeVisible();
  await expect(page.locator("form input")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Open console" })).toHaveCount(
    0,
  );
  await expect(page.locator(".login-hint")).toHaveText(
    "Sign in with single sign-on.",
  );
});

// admin.login_lockout: a locked-out address gets 429 with the
// server's message; the form stays and offers no session.
for (const width of [1440, 390]) {
  test(`a locked-out sign-in shows the lockout message at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 844 });
    const message =
      "Too many failed sign-ins from this address. Try again in 15 minutes, or use single sign-on";
    const logins = await loginPage(
      page,
      { providers: [], token_login: true, personal_tokens: false },
      {
        status: 429,
        headers: { "Retry-After": "900" },
        json: { error: { code: "login_locked_out", message } },
      },
    );
    const field = page.getByLabel("Console access token");
    await field.fill("gw_synthetic_shared_token_value_0002");
    await page.getByRole("button", { name: "Open console" }).click();
    await expect(page.locator(".form-error")).toHaveText(message);
    expect(logins).toEqual([{ token: "gw_synthetic_shared_token_value_0002" }]);
    await expect(field).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `test-results/login-locked-out-${width}.png`,
      fullPage: true,
    });
  });
}
