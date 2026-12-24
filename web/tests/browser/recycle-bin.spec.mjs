import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

async function mock(page, width = 1440) {
  await page.setViewportSize({ width, height: 1000 });
  const reads = [];
  const config = structuredClone(fixtures.config);
  config.features.recycle_bin = true;
  config.permissions = [...config.permissions, "recycle_bin:read"];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "c" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/recycle-bin") {
      reads.push(Object.fromEntries(url.searchParams));
      return route.fulfill({
        json: {
          items: [
            {
              kind: "team",
              id: "team_1",
              name: "Old team",
              deleted_at: "2026-10-25T10:00:00Z",
              deleted_by: "admin:usr_1",
              request_id: "req-9",
            },
            {
              kind: "key",
              id: "vk_1",
              name: "old-key",
              team_id: "team_1",
              deleted_at: "2026-10-25T09:00:00Z",
              deleted_by: "admin:usr_1",
              request_id: "req-8",
            },
          ],
          has_more: false,
          next_offset: 2,
          restore: false,
          trash: { retention_days: 30 },
        },
      });
    }
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/price-book")
      return route.fulfill({
        json: { version: 1, source: "yaml", prices: config.price_book },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toBeVisible();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Recycle bin", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Recycle bin");
  return reads;
}

test("lists tombstones read-only and filters by kind", async ({ page }) => {
  const reads = await mock(page);
  const list = page.getByLabel("Deleted items");
  await expect(list).toContainText("Old team");
  await page.getByRole("button", { name: "About Recycle bin" }).click();
  await expect(
    page
      .getByRole("tooltip")
      .filter({ hasText: "kept 30 days (trash.retention_days)" }),
  ).toBeVisible();
  await expect(list).toContainText("req-8");
  await expect(list.getByRole("button")).toHaveCount(0);
  await page.getByLabel("Deleted kind").selectOption("key");
  await expect.poll(() => reads.at(-1)?.kind).toBe("key");
});

test("fits at mobile width", async ({ page }) => {
  await mock(page, 390);
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - window.innerWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
});

test("a page that fails to render does not blank the console", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.recycle_bin = true;
  config.permissions = [...config.permissions, "recycle_bin:read"];
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "c" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/recycle-bin") return route.fulfill({ json: {} });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Recycle bin", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText(
    "This page failed to render",
  );
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Model catalog",
  );
});
