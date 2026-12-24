import { newKeyDialog, openKeyAccess } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

async function prepare(page, enabled) {
  const config = structuredClone(fixtures.config);
  config.features.prompt_api = enabled;
  config.features.prompt_api_render = enabled;
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    let data = { data: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/keys") data = { data: fixtures.keys };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await openFold(page.locator(".identity-form"), "Access");
  await (await openKeyAccess(newKeyDialog(page))).selectOption("custom");
}

for (const width of [1440, 390]) {
  test(`prompt scopes remain distinct and selectable at ${width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 960 });
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await prepare(page, true);
    const checks = page.locator(".identity-checks");
    for (const scope of ["prompts:read", "prompts:render"]) {
      const row = checks.locator("label", {
        has: page.getByText(scope, { exact: true }),
      });
      await expect(row).toBeVisible();
      await row.getByRole("checkbox").check();
      await expect(row.getByRole("checkbox")).toBeChecked();
    }
    expect(errors).toEqual([]);
    await page.screenshot({
      path: testInfo.outputPath(`prompt-scopes-${width}.png`),
      fullPage: true,
    });
  });
}

test("disabled prompt API offers no credential scope", async ({ page }) => {
  await prepare(page, false);
  await expect(
    newKeyDialog(page).getByRole("checkbox", {
      name: /^List accessible models/,
    }),
  ).toBeVisible();
  await expect(page.getByText("prompts:read", { exact: true })).toHaveCount(0);
  await expect(page.getByText("prompts:render", { exact: true })).toHaveCount(
    0,
  );
});
