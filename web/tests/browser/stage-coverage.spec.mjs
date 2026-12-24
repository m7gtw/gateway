import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Coverage per stage on the analytics page (stage_denominators).
async function mock(page, { enabled = true, role = "admin" } = {}) {
  const reads = [];
  const config = structuredClone(fixtures.config);
  config.features.stage_denominators = enabled;
  config.admin_role = role;
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    reads.push(path);
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/analytics/stages")
      data = {
        from: "2026-11-16T03:00:00Z",
        to: "2026-11-17T03:00:00Z",
        flush_seconds: 15,
        stages: [
          ["received", 200],
          ["authenticated", 180],
          ["admitted", 150],
          ["responded", 140],
          ["persisted", 139],
          ["valued", 100],
          ["reconciled", 0],
        ].map(([stage, count]) => ({ stage, count, coverage: count / 200 })),
      };
    else if (path === "/price-book")
      data = { version: 1, source: "yaml", prices: config.price_book };
    else if (path === "/pricing") data = { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Usage", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Usage");
  return { reads };
}

for (const width of [1440, 390])
  test(`coverage per stage reads at ${width}px`, async ({ page }) => {
    await mock(page);
    // Opened from the desktop menu, then read at the tested width.
    await page.setViewportSize({ width, height: 1000 });
    await page
      .locator("summary")
      .getByText("Analytics storage and coverage", { exact: true })
      .click();
    const panel = page.getByRole("region", { name: "Stage coverage" });
    await expect(panel).toContainText("flushed every 15 s");
    for (const [label, count, share] of [
      ["Received", "200", "100.0%"],
      ["Authenticated", "180", "90.0%"],
      ["Persisted", "139", "69.5%"],
      ["Reconciled", "0", "0.0%"],
    ]) {
      const row = panel.getByRole("listitem", { name: label, exact: true });
      await expect(row).toContainText(count);
      await expect(row).toContainText(share);
    }
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `../.playwright-mcp/stage-coverage-${width}.png`,
      fullPage: true,
    });
  });

test("stage coverage is absent without the flag and for team-scoped roles", async ({
  page,
}) => {
  const { reads } = await mock(page, { enabled: false });
  await expect(page.locator(".analysis-window")).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Stage coverage" }),
  ).toHaveCount(0);
  expect(reads).not.toContain("/analytics/stages");
});

test("a team viewer never reads installation-wide stage counts", async ({
  page,
}) => {
  const { reads } = await mock(page, { role: "team_viewer" });
  await expect(page.locator(".analysis-window")).toBeVisible();
  expect(reads).not.toContain("/analytics/stages");
});
