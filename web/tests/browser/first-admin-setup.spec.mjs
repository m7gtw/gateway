import { test, expect } from "./audited.mjs";

// setup_token: while the gateway has no administrator, the first visit
// creates one instead of asking for a sign-in. The API is synthetic; the
// server contract (one use, concurrency, lockout) is covered by the Go tests.
const typedToken = ["platform", "generated", "value", "0123456789"].join("-");
const issued = "gw_console_" + "ab12".repeat(16);

async function firstVisit(page, { state, setupReply, loginReply }) {
  const calls = { setup: [], login: [] };
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (path.endsWith("/auth/providers"))
      return route.fulfill({
        json: { providers: [], token_login: true, personal_tokens: true },
      });
    if (path.endsWith("/setup") && request.method() === "GET")
      return route.fulfill(state);
    if (path.endsWith("/setup") && request.method() === "POST") {
      calls.setup.push(request.postDataJSON());
      return route.fulfill(setupReply);
    }
    if (path.endsWith("/login") && request.method() === "POST") {
      calls.login.push(request.postDataJSON());
      return route.fulfill(loginReply);
    }
    return route.fulfill({
      status: 401,
      json: { error: { code: "unauthorized", message: "Sign in required" } },
    });
  });
  await page.goto("/ui/");
  return calls;
}

const required = { json: { required: true } };
const created = {
  status: 201,
  json: {
    user: { id: "usr_first", name: "Ann Admin", role: "admin" },
    secret: issued,
  },
};
const refusedLogin = {
  status: 401,
  json: { error: { code: "unauthorized", message: "Invalid admin token" } },
};

for (const width of [1440, 390]) {
  test(`the first visit creates the administrator and shows the token once at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 844 });
    const calls = await firstVisit(page, {
      state: required,
      setupReply: created,
      loginReply: refusedLogin,
    });
    await expect(
      page.getByRole("heading", { name: "Set up your gateway." }),
    ).toBeVisible();
    // No sign-in form: nobody has a token yet.
    await expect(page.getByLabel("Console access token")).toHaveCount(0);
    await expect(page.getByLabel("Personal access token")).toHaveCount(0);
    const token = page.getByLabel("Setup token");
    await expect(token).toHaveAttribute("type", "password");
    await expect(token).toHaveAttribute("autocomplete", "off");
    await expect(page.locator(".login-hint")).toContainText(
      "GATEWAY_SETUP_TOKEN",
    );
    await token.fill(typedToken);
    await page.getByLabel("Your name").fill("Ann Admin");
    await page.getByRole("button", { name: "Create administrator" }).click();

    const panel = page.getByRole("alert", { name: "Your access token" });
    await expect(panel).toContainText("You are the administrator, Ann Admin.");
    await expect(panel).toContainText("The setup token no longer works.");
    await expect(panel.locator(".invite-secret")).toHaveText(issued);
    expect(calls.setup).toEqual([
      { setup_token: typedToken, name: "Ann Admin" },
    ]);
    // The setup form is gone with the token typed into it, and the page
    // keeps neither secret in the address or in browser storage.
    await expect(page.getByLabel("Setup token")).toHaveCount(0);
    expect(page.url()).not.toContain(typedToken);
    expect(
      await page.evaluate(
        ([a, b]) =>
          [localStorage, sessionStorage].some((store) =>
            Object.keys(store).some((key) => {
              const value = store.getItem(key) || "";
              return value.includes(a) || value.includes(b);
            }),
          ),
        [typedToken, issued],
      ),
    ).toBe(false);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `test-results/first-admin-setup-${width}.png`,
      fullPage: true,
    });
    // "Open console" signs in with the issued token, the ordinary way.
    await panel.getByRole("button", { name: "Open console" }).click();
    await expect(panel.locator(".form-error")).toHaveText(
      "Invalid admin token",
    );
    expect(calls.login).toEqual([{ token: issued }]);
  });
}

test("a wrong setup token is reported and nothing is shown", async ({
  page,
}) => {
  const calls = await firstVisit(page, {
    state: required,
    setupReply: {
      status: 401,
      json: {
        error: { code: "unauthorized", message: "Invalid setup token" },
      },
    },
    loginReply: refusedLogin,
  });
  await page.getByLabel("Setup token").fill(typedToken);
  await page.getByLabel("Your name").fill("Ann Admin");
  await page.getByRole("button", { name: "Create administrator" }).click();
  await expect(page.locator(".form-error")).toHaveText("Invalid setup token");
  await expect(page.getByLabel("Setup token")).toBeVisible();
  await expect(page.locator(".invite-secret")).toHaveCount(0);
  expect(calls.setup).toHaveLength(1);
  expect(calls.login).toHaveLength(0);
});

test("a locked-out address sees the wait, not a token", async ({ page }) => {
  await firstVisit(page, {
    state: required,
    setupReply: {
      status: 429,
      headers: { "Retry-After": "900" },
      json: {
        error: {
          code: "login_locked_out",
          message:
            "Too many failed sign-ins from this address. Try again in 15 minutes, or use single sign-on",
        },
      },
    },
    loginReply: refusedLogin,
  });
  await page.getByLabel("Setup token").fill(typedToken);
  await page.getByLabel("Your name").fill("Ann Admin");
  await page.getByRole("button", { name: "Create administrator" }).click();
  await expect(page.locator(".form-error")).toContainText(
    "Try again in 15 minutes",
  );
  await expect(page.locator(".invite-secret")).toHaveCount(0);
});

test("setup finished by someone else falls back to the sign-in form", async ({
  page,
}) => {
  await firstVisit(page, {
    state: required,
    setupReply: {
      status: 409,
      json: {
        error: {
          code: "setup_unavailable",
          message:
            "Setup is not available: this gateway already has an administrator, or no setup token is configured. Sign in instead",
        },
      },
    },
    loginReply: refusedLogin,
  });
  await page.getByLabel("Setup token").fill(typedToken);
  await page.getByLabel("Your name").fill("Ann Admin");
  await page.getByRole("button", { name: "Create administrator" }).click();
  await expect(page.getByLabel("Setup token")).toHaveCount(0);
  await expect(page.getByLabel("Console access token")).toBeVisible();
  await expect(page.locator(".form-error")).toContainText("Sign in instead");
  await expect(
    page.getByRole("heading", { name: "See the whole journey." }),
  ).toBeVisible();
});

for (const [name, state] of [
  ["an administrator exists", { json: { required: false } }],
  [
    "an older gateway has no setup route",
    {
      status: 404,
      json: { error: { code: "not_found", message: "Not found" } },
    },
  ],
  [
    "the setup state is unavailable",
    {
      status: 503,
      json: {
        error: {
          code: "storage_unavailable",
          message: "Setup state unavailable",
        },
      },
    },
  ],
]) {
  test(`${name}: the sign-in form, no setup screen`, async ({ page }) => {
    const calls = await firstVisit(page, {
      state,
      setupReply: created,
      loginReply: refusedLogin,
    });
    await expect(page.getByLabel("Console access token")).toBeVisible();
    await expect(page.getByLabel("Setup token")).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Create administrator" }),
    ).toHaveCount(0);
    expect(calls.setup).toHaveLength(0);
  });
}
