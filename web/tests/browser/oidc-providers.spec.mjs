import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { oidcCatalog } from "../oidcProvidersFixtures.mjs";
async function open(
  page,
  { denied = false, held = false, overridden = false, drift = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.version = 7;
  config.permissions.push("oidc_providers:manage");
  config.features.oidc_provider_management = true;
  config.features.oidc_providers = false;
  config.features.identity_inventory = false;
  const requests = [];
  let heldRoute = null;
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      path = new URL(r.url()).pathname.replace("/api/v1/admin", "");
    requests.push({ path, method: r.method(), body: r.postDataJSON() });
    if (path === "/oidc-providers" && r.method() === "GET") {
      if (held) {
        held = false;
        heldRoute = route;
        return;
      }
      const catalog = oidcCatalog();
      if (overridden) {
        catalog.items[0].override = structuredClone(catalog.items[0].effective);
        catalog.items[0].override.label = "Overridden work";
        catalog.items[0].effective = structuredClone(catalog.items[0].override);
        catalog.items[0].source = "console";
      }
      if (drift) {
        catalog.base_mismatch = true;
        catalog.stored_base_fingerprint = "b".repeat(64);
      }
      return route.fulfill({ json: catalog });
    }
    if (path.startsWith("/oidc-providers/") && r.method() !== "GET")
      return route.fulfill({
        status: denied ? 403 : 409,
        json: {
          error: {
            message: denied
              ? "Current administrator denied"
              : "Reviewed OIDC version conflict",
          },
        },
      });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/users"
            ? { data: [] }
            : path === "/teams"
              ? { data: fixtures.teams }
              : path === "/analytics"
                ? fixtures.report
                : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/users");
  await page
    .locator("summary")
    .filter({ hasText: "Named OIDC providers" })
    .click();
  await expect(
    page.getByRole("heading", { name: "Console users", exact: true }),
  ).toBeVisible();
  return {
    requests,
    held: () => heldRoute,
    release: () => heldRoute.fulfill({ json: oidcCatalog() }),
  };
}
for (const width of [1440, 390])
  test(`named OIDC typed policy at ${width} preserves reviewed conflict without a host-secret writer`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const f = await open(page);
    const panel = page.getByRole("region", {
      name: "Named OIDC providers",
      exact: true,
    });
    await expect(panel).toContainText("disabled (policy is staged)");
    await panel
      .getByRole("button", { name: "Review OIDC work", exact: true })
      .click();
    const form = page.getByRole("form", {
      name: "Named OIDC access policy",
      exact: true,
    });
    await form
      .getByText("Configured trust · YAML/restart required", { exact: true })
      .click();
    await expect(
      form.getByText("OIDC_WORK_SECRET", { exact: true }),
    ).toBeVisible();
    expect(await form.locator("input").count()).toBe(7);
    await form
      .getByRole("textbox", { name: "Provider label", exact: true })
      .fill("Reviewed work login");
    await form
      .getByRole("button", { name: "Save OIDC access policy", exact: true })
      .click();
    await expect(panel.getByRole("alert")).toContainText(
      "Reviewed OIDC version conflict",
    );
    await expect(
      form.getByRole("textbox", { name: "Provider label", exact: true }),
    ).toHaveValue("Reviewed work login");
    const put = f.requests.find((r) => r.method === "PUT");
    expect(put.body).toEqual({
      version: 7,
      expected_base_fingerprint: "a".repeat(64),
      provider: {
        label: "Reviewed work login",
        disabled: false,
        session_epoch: "epoch-1",
        subject_users: { "immutable-sub": "usr_" + "b".repeat(32) },
        group_policy: null,
      },
    });
    expect(put.body.provider.issuer_url).toBeUndefined();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
test("known management denial discards access drafts and cannot rearm from same-config remount", async ({
  page,
}) => {
  const f = await open(page, { denied: true });
  const panel = page.getByRole("region", {
    name: "Named OIDC providers",
    exact: true,
  });
  await panel
    .getByRole("button", { name: "Review OIDC work", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Save OIDC access policy", exact: true })
    .click();
  await expect(
    panel.getByText(
      "Access changed. Recheck permissions and reload the console to restore editing.",
      { exact: false },
    ),
  ).toBeVisible();
  await expect(formDialog(page, "Named OIDC access policy")).toHaveCount(0);
  await page.evaluate(() => (location.hash = "#/access"));
  await expect(
    page.getByRole("heading", { name: "API reference", exact: true }),
  ).toBeVisible();
  await page.evaluate(() => (location.hash = "#/users"));
  await page
    .locator("summary")
    .filter({ hasText: "Named OIDC providers" })
    .click();
  await page
    .getByRole("button", { name: "Review OIDC work", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Save OIDC access policy", exact: true }),
  ).toBeDisabled();
  expect(f.requests.filter((r) => r.method === "PUT")).toHaveLength(1);
});
test("a late OIDC catalog cannot restore a closed management surface", async ({
  page,
}) => {
  const f = await open(page, { held: true });
  await expect.poll(() => !!f.held()).toBe(true);
  await page.evaluate(() => (location.hash = "#/access"));
  await expect(
    page.getByRole("heading", { name: "API reference", exact: true }),
  ).toBeVisible();
  await f.release();
  await expect(
    page.getByRole("region", { name: "Named OIDC providers", exact: true }),
  ).toHaveCount(0);
  expect(f.requests.filter((r) => r.method !== "GET")).toHaveLength(0);
});
test("anonymous named provider buttons stay same-origin text and never fetch management", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 1000 });
  const requests = [];
  await page.route("**/api/v1/admin/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    requests.push(path);
    if (path.endsWith("/auth/providers"))
      return route.fulfill({
        json: {
          providers: [
            {
              id: "work",
              label: "Work <script>literal</script>",
              login_url: "/api/v1/admin/auth/oidc/work/start",
            },
            {
              id: "oidc",
              label: "Legacy",
              login_url: "/api/v1/admin/auth/oidc/start",
            },
            {
              id: "other",
              label: "Hostile",
              login_url: "https://evil.example",
            },
          ],
        },
      });
    return route.fulfill({
      status: 401,
      json: { error: { message: "Sign in required" } },
    });
  });
  await page.goto("/ui/");
  const login = page.getByRole("link", {
    name: "Continue with Work <script>literal</script>",
    exact: true,
  });
  await expect(login).toHaveAttribute(
    "href",
    "/api/v1/admin/auth/oidc/work/start",
  );
  await expect(
    page.getByRole("link", { name: "Continue with Legacy" }),
  ).toBeVisible();
  await expect(page.getByText("Hostile", { exact: true })).toHaveCount(0);
  expect(requests.some((p) => p.includes("/oidc-providers"))).toBe(false);
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
});

test("OIDC revert and reviewed adoption send only their current CAS guards and retain conflict review", async ({
  page,
}) => {
  page.on("dialog", (dialog) => dialog.accept());
  const revert = await open(page, { overridden: true });
  let panel = page.getByRole("region", {
    name: "Named OIDC providers",
    exact: true,
  });
  await panel
    .getByRole("button", { name: "Review OIDC work", exact: true })
    .click();
  await panel
    .getByRole("button", { name: "Revert OIDC override", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText(
    "Reviewed OIDC version conflict",
  );
  await expect(
    panel.getByRole("textbox", { name: "Provider label", exact: true }),
  ).toHaveValue("Overridden work");
  expect(revert.requests.find((r) => r.method === "DELETE")).toMatchObject({
    path: "/oidc-providers/work",
    body: { version: 7, expected_base_fingerprint: "a".repeat(64) },
  });
  const other = await page.context().newPage();
  try {
    other.on("dialog", (dialog) => dialog.accept());
    const adopt = await open(other, { drift: true });
    panel = other.getByRole("region", {
      name: "Named OIDC providers",
      exact: true,
    });
    await panel
      .getByRole("button", { name: "Adopt reviewed OIDC YAML", exact: true })
      .click();
    await expect(
      panel
        .getByRole("alert")
        .filter({ hasText: "Reviewed OIDC version conflict" }),
    ).toBeVisible();
    await expect(
      panel.getByRole("button", {
        name: "Adopt reviewed OIDC YAML",
        exact: true,
      }),
    ).toBeEnabled();
    expect(adopt.requests.find((r) => r.method === "POST")).toMatchObject({
      path: "/oidc-providers/adopt-base",
      body: { version: 7, expected_base_fingerprint: "a".repeat(64) },
    });
  } finally {
    await other.close();
  }
});

test("requested scopes travel in the policy and a list without openid is refused", async ({
  page,
}) => {
  const f = await open(page);
  const panel = page.getByRole("region", {
    name: "Named OIDC providers",
    exact: true,
  });
  await panel
    .getByRole("button", { name: "Review OIDC work", exact: true })
    .click();
  const form = page.getByRole("form", {
    name: "Named OIDC access policy",
    exact: true,
  });
  const scopes = form.getByRole("textbox", {
    name: "Requested scopes · space separated",
    exact: true,
  });
  const save = form.getByRole("button", {
    name: "Save OIDC access policy",
    exact: true,
  });
  await expect(scopes).toHaveValue("");
  await scopes.fill("profile groups");
  await expect(save).toBeDisabled();
  await expect(form.getByRole("status")).toContainText("include openid");
  // Typed with a trailing space, as a person types the next scope.
  await scopes.fill("openid profile email groups ");
  await expect(scopes).toHaveValue("openid profile email groups ");
  await save.click();
  await expect(panel.getByRole("alert")).toContainText(
    "Reviewed OIDC version conflict",
  );
  const put = f.requests.find((r) => r.method === "PUT");
  expect(put.body.provider.scopes).toEqual([
    "openid",
    "profile",
    "email",
    "groups",
  ]);
  expect(Object.keys(put.body.provider).sort()).toEqual([
    "disabled",
    "group_policy",
    "label",
    "scopes",
    "session_epoch",
    "subject_users",
  ]);
});
