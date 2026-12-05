import { expect, test } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

test("independent CSV result from a superseded query cannot download under new filters", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.request_log_columns = true;
  config.features.request_log_export = true;
  let exportCount = 0,
    releaseExport,
    exportFinished;
  const wait = new Promise((resolve) => {
    releaseExport = resolve;
  });
  const completed = new Promise((resolve) => {
    exportFinished = resolve;
  });
  const downloads = [];
  page.on("download", (download) => downloads.push(download));
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (route.request().method() !== "GET")
      return route.fulfill({ status: 405, json: {} });
    if (path === "/logs/export") {
      if (++exportCount === 1) {
        await wait;
        try {
          await route.fulfill({
            body: "request_id\nold-query-private-row\n",
            contentType: "text/csv",
          });
        } catch {}
        exportFinished();
        return;
      }
      return route.fulfill({
        body: "request_id\ncurrent-query-row\n",
        contentType: "text/csv",
      });
    }
    return route.fulfill({
      json:
        path === "/config"
          ? config
          : path === "/session"
            ? { csrf_token: "synthetic-review" }
            : path === "/analytics"
              ? fixtures.report
              : path === "/logs"
                ? { items: [fixtures.event], has_more: false, next_offset: 0 }
                : { items: [], data: [] },
    });
  });
  await page.goto("/ui/");
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Logs", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Matching requests", exact: true }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Export CSV", exact: true }).click();
  await expect.poll(() => exportCount).toBe(1);
  await page
    .getByRole("combobox", { name: "Log sort by", exact: true })
    .selectOption("duration_ms");
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  releaseExport();
  await completed;
  await expect(
    page.getByRole("button", { name: "Export CSV", exact: true }),
  ).toBeEnabled();
  expect(downloads).toHaveLength(0);
  const download = page.waitForEvent("download");
  await page.getByRole("button", { name: "Export CSV", exact: true }).click();
  await download;
  expect(downloads).toHaveLength(1);
});
