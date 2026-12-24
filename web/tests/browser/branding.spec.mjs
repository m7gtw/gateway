import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

// 1x1 transparent PNG.
const logo =
  "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=";
const declared = {
  product_name: "Acme AI",
  accent_color: "#9ca8ff",
  logo_data_uri: logo,
  support_url: "https://help.example.com",
};

async function mock(
  page,
  { session = true, role = "admin", width = 1440 } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.features.console_branding = true;
  config.features.branding_management = true;
  config.permissions = [...config.permissions, "branding:manage"];
  if (role !== "admin")
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  let state = {
    version: 4,
    branding: declared,
    source: "yaml",
    declared: true,
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        method: req.method(),
        path,
        csrf: req.headers()["x-csrf-token"],
        body: req.postDataJSON(),
      });
      const body = req.postDataJSON();
      state =
        req.method() === "DELETE"
          ? { version: state.version + 1, branding: declared, source: "yaml" }
          : {
              version: state.version + 1,
              branding: body.branding,
              source: "console",
            };
      return route.fulfill({ json: state });
    }
    if (path === "/session")
      return session
        ? route.fulfill({ json: { csrf_token: "c" } })
        : route.fulfill({ status: 401, json: { error: { message: "no" } } });
    if (path === "/branding/public")
      return route.fulfill({ json: state.branding });
    if (path === "/branding") return route.fulfill({ json: state });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/auth/providers")
      return route.fulfill({ json: { providers: [] } });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/price-book")
      return route.fulfill({
        json: { version: 1, source: "yaml", prices: config.price_book },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/");
  return writes;
}

async function openSettings(page) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  await openSettingsGroup(page, "Settings");
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Settings & sources",
  );
  if (await toggle.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
}

test("login shows the configured name, logo and support link before any session", async ({
  page,
}) => {
  await mock(page, { session: false });
  await expect(page.locator(".login-brand-name span")).toHaveText("Acme AI");
  await expect(page.locator(".login-brand .brand-logo")).toHaveAttribute(
    "src",
    logo,
  );
  await expect(page.getByRole("link", { name: "Get help" })).toHaveAttribute(
    "href",
    "https://help.example.com",
  );
  await expect(page).toHaveTitle("Acme AI · Console");
  await expect(page.locator("html")).toHaveClass(/branded/);
});

test("sidebar uses the brand and the editor saves exact fields", async ({
  page,
}) => {
  const writes = await mock(page);
  await expect(page.locator(".sidebar .brand strong")).toHaveText("Acme AI");
  // A custom logo wins over m7.
  const mark = page.locator(".sidebar .brand .m7-live");
  await expect(page.locator(".sidebar .brand .brand-logo")).toBeVisible();
  await expect(mark).toHaveCount(0);
  await openSettings(page);
  const editor = page.getByRole("region", { name: "Console branding" });
  await expect(editor.locator(".badge")).toHaveText("YAML base");
  await editor.getByLabel("Product name").fill("Beta Labs");
  await editor.getByLabel("Accent color hex").fill("#1a1f3a");
  await expect(editor.getByRole("status")).toContainText("needs 4.5:1");
  await expect(
    editor.getByRole("button", { name: "Save branding" }),
  ).toBeDisabled();
  await editor.getByLabel("Accent color hex").fill("#7ee0c3");
  await editor.getByRole("button", { name: "Remove logo" }).click();
  await editor.getByRole("button", { name: "Save branding" }).click();
  await expect(editor.locator(".badge")).toHaveText("Console override");
  expect(writes).toEqual([
    {
      method: "PUT",
      path: "/branding",
      csrf: "c",
      body: {
        version: 4,
        branding: {
          product_name: "Beta Labs",
          accent_color: "#7ee0c3",
          support_url: "https://help.example.com",
        },
      },
    },
  ]);
  await expect(page.locator(".sidebar .brand strong")).toHaveText("Beta Labs");
  // Without a logo the live m7 is the mark, on no tile.
  await expect(mark).toHaveAttribute("data-m7", "");
  await expect(page.locator(".sidebar .brand .brand-icon")).toHaveClass(/bot/);
  await editor.getByRole("button", { name: "Revert" }).click();
  await expect(editor.locator(".badge")).toHaveText("YAML base");
  await expect(page.locator(".sidebar .brand .brand-logo")).toBeVisible();
  await expect(mark).toHaveCount(0);
  expect(writes.at(-1)).toMatchObject({
    method: "DELETE",
    body: { version: 5 },
  });
});

test("viewer does not see the editor", async ({ page }) => {
  await mock(page, { role: "viewer" });
  await openSettings(page);
  await expect(
    page.getByRole("region", { name: "Console branding" }),
  ).toHaveCount(0);
});

test("editor fits at mobile width", async ({ page }) => {
  await mock(page, { width: 390 });
  await openSettings(page);
  const editor = page.getByRole("region", { name: "Console branding" });
  await editor.scrollIntoViewIfNeeded();
  const box = await editor.boundingBox();
  for (const el of await editor
    .locator("input, .branding-preview, button")
    .all()) {
    const b = await el.boundingBox();
    if (!b) continue;
    expect(b.x).toBeGreaterThanOrEqual(box.x);
    expect(b.x + b.width).toBeLessThanOrEqual(box.x + box.width + 0.5);
  }
  await editor.screenshot({
    path: "test-results/screenshots/branding-390.png",
  });
});

test("F012-01 branding preserves48Unicode code points in the existing payload", async ({
  page,
}) => {
  const writes = await mock(page);
  await openSettings(page);
  const editor = page.getByRole("region", { name: "Console branding" });
  const name = "😀".repeat(48);
  await editor.getByLabel("Product name").fill(name);
  await expect(editor.getByLabel("Product name")).toHaveValue(name);
  await editor
    .getByRole("button", { name: "Save branding", exact: true })
    .click();
  await expect.poll(() => writes.some((w) => w.method === "PUT")).toBe(true);
  expect(
    writes.find((w) => w.method === "PUT").body.branding.product_name,
  ).toBe(name);
});
