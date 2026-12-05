import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

test("analytics export keeps the report window, active identity filters and read-only session", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.analytics_export = true;
  const exports = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/analytics/export") {
      exports.push({
        query: Object.fromEntries(url.searchParams),
        method: request.method(),
      });
      return route.fulfill({
        status: 200,
        headers: {
          "content-type": "text/csv; charset=utf-8",
          "content-disposition":
            "attachment; filename=m7gtw-analytics-summary.csv",
          "cache-control": "no-store",
        },
        body: "dimension,name,requests\nsummary,all,40\n",
      });
    }
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Read-only test" } },
      });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Usage", exact: true })
    .click();
  await page
    .getByLabel("Principal", { exact: true })
    .fill(fixtures.report.by_principal[0].name);
  await page
    .getByRole("button", { name: "Apply analytics filters", exact: true })
    .click();
  await expect(
    page.getByText("Persisted events · on-demand refresh", { exact: false }),
  ).toBeVisible();
  const button = page.getByRole("button", {
    name: "Export summary CSV",
    exact: true,
  });
  await expect(button).toBeEnabled();
  const received = page.waitForEvent("download");
  await button.click();
  const download = await received;
  expect(download.suggestedFilename()).toBe("m7gtw-analytics-summary.csv");
  expect(exports).toHaveLength(1);
  expect(exports[0]).toEqual({
    method: "GET",
    query: {
      from: fixtures.report.from,
      to: fixtures.report.to,
      principal: fixtures.report.by_principal[0].name,
    },
  });
});
