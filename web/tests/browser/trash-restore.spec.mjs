import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Trash_restore: a restorable tombstone has a Restore action; a
// restored key shows its new secret once.
async function mock(page, width) {
  await page.setViewportSize({ width, height: 1000 });
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.recycle_bin = true;
  config.features.reversible_disable = true;
  config.features.trash_restore = true;
  config.permissions = [
    ...config.permissions,
    "recycle_bin:read",
    "recycle_bin:restore",
  ];
  let restored = false;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (req.method() === "POST") {
      writes.push({ path, csrf: req.headers()["x-csrf-token"] });
      restored = true;
      return route.fulfill({
        json: { key: { id: "vk_1" }, secret: "gw_new_synthetic_secret" },
      });
    }
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/recycle-bin")
      return route.fulfill({
        json: {
          items: restored
            ? [
                {
                  kind: "workload",
                  id: "wl_1",
                  name: "Old workload",
                  deleted_at: "2026-11-16T09:00:00Z",
                },
              ]
            : [
                {
                  kind: "key",
                  id: "vk_1",
                  name: "old-key",
                  team_id: "team_1",
                  deleted_at: "2026-11-16T09:00:00Z",
                  deleted_by: "admin:usr_1",
                  request_id: "req-8",
                  restorable_until: "2026-12-16T09:00:00Z",
                },
                {
                  kind: "workload",
                  id: "wl_1",
                  name: "Old workload",
                  deleted_at: "2026-11-16T09:00:00Z",
                },
              ],
          has_more: false,
          next_offset: 2,
          restore: true,
          retention_days: 30,
        },
      });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/price-book")
      return route.fulfill({
        json: { version: 1, source: "yaml", prices: config.price_book },
      });
    return route.fulfill({ json: { data: [], items: [] } });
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
    .getByRole("button", { name: "Recycle bin", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Recycle bin");
  return writes;
}

for (const width of [1440, 390]) {
  test(`a restorable key is restored with a new secret shown once at ${width}px`, async ({
    page,
  }) => {
    const writes = await mock(page, width);
    const list = page.getByLabel("Deleted items");
    // Only restorable kinds inside the window have the action.
    await expect(list.getByRole("button")).toHaveCount(1);
    page.once("dialog", (d) => void d.accept());
    await list.getByRole("button", { name: /^Manage / }).click();
    await page.getByRole("button", { name: "Restore key vk_1" }).click();
    await expect(
      page.getByText("gw_new_synthetic_secret", { exact: true }),
    ).toBeVisible();
    expect(writes).toEqual([
      { path: "/recycle-bin/key/vk_1/restore", csrf: "synthetic-csrf" },
    ]);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
  });
}
