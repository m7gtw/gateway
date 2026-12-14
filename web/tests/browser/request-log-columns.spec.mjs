import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
async function setup(page, { enabled = true, handler } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.request_log_columns = enabled;
  config.features.usage_tags = true;
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url()),
      path = url.pathname.replace("/api/v1/admin", "");
    if (route.request().method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic fixture denies writes" } },
      });
    if (path === "/logs/export") {
      requests.push({ path, params: url.searchParams });
      return route.fulfill({
        body: "request_id,status\nsynthetic-log,200\n",
        contentType: "text/csv",
        headers: {
          "Content-Disposition": "attachment; filename=synthetic.csv",
        },
      });
    }
    if (path === "/logs") {
      requests.push({ path, params: url.searchParams });
      if (
        handler &&
        (await handler(
          route,
          url.searchParams,
          requests.filter((r) => r.path === "/logs").length,
        ))
      )
        return;
      return route.fulfill({
        json: {
          items: [
            {
              ...fixtures.event,
              request_id:
                "synthetic-log-request-012345678901234567890123456789",
              trace_id: "01234567890123456789012345678901",
              input_tokens: undefined,
              output_tokens: 9,
            },
          ],
          has_more: Number(url.searchParams.get("offset")) === 0,
          next_offset: Number(url.searchParams.get("offset")) + 50,
        },
      });
    }
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : { data: [], items: [] },
    });
  });
  await page.goto("/ui/");
  if (page.viewportSize().width < 800)
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Logs", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Matching requests", exact: true }),
  ).toBeVisible();
  if (page.viewportSize().width < 800)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(1);
  return requests;
}
for (const width of [1440, 390])
  test(`log column controls and correlation remain usable at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await setup(page);
    await page.getByText("Columns · 9 selected", { exact: true }).click();
    const id = page.getByRole("checkbox", {
      name: "Show Request ID column",
      exact: true,
    });
    await expect(id).toBeChecked();
    await expect(id).toBeDisabled();
    await page
      .getByRole("checkbox", { name: "Show Principal column", exact: true })
      .uncheck();
    await expect(
      page.getByRole("columnheader", { name: "Principal", exact: true }),
    ).toHaveCount(0);
    await page
      .getByRole("checkbox", { name: "Show Trace ID column", exact: true })
      .check();
    await page
      .getByRole("checkbox", { name: "Show Input tokens column", exact: true })
      .check();
    await expect(
      page.getByRole("columnheader", { name: "Trace ID", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("cell", { name: "Not reported", exact: true }),
    ).toBeVisible();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width + 1);
    const select = page.getByRole("combobox", {
      name: "Log sort by",
      exact: true,
    });
    expect(
      await select.evaluate((el) =>
        parseFloat(getComputedStyle(el).borderRadius),
      ),
    ).toBeGreaterThanOrEqual(8);
    await scrollPageTop(page);
    await page.screenshot({
      path: test.info().outputPath(`log-columns-${width}.png`),
      fullPage: true,
    });
    await page
      .getByRole("button", { name: "Reset columns", exact: true })
      .click();
    await expect(
      page.getByRole("columnheader", { name: "Principal", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("columnheader", { name: "Input tokens", exact: true }),
    ).toHaveCount(0);
    // Columns do not persist; only the panel preferences (filters-open:,
    // filters-more:) and the theme choice do.
    expect(
      await page.evaluate(() =>
        Object.keys(localStorage).filter(
          (k) =>
            !k.startsWith("filters-open:") &&
            !k.startsWith("filters-more:") &&
            k !== "starlight-theme",
        ),
      ),
    ).toEqual([]);
  });
test("applied log sort resets pagination and CSV carries the identical window and ordering", async ({
  page,
}) => {
  const requests = await setup(page);
  await page.getByRole("button", { name: "Next", exact: true }).click();
  await expect.poll(() => requests.at(-1)?.params.get("offset")).toBe("50");
  const before = requests.length;
  await page
    .getByRole("combobox", { name: "Log sort by", exact: true })
    .selectOption("duration_ms");
  await page
    .getByRole("combobox", { name: "Log order", exact: true })
    .selectOption("asc");
  expect(requests.length).toBe(before);
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await expect
    .poll(() => requests.at(-1)?.params.get("sort"))
    .toBe("duration_ms");
  const query = new URLSearchParams(requests.at(-1).params);
  expect(query.get("offset")).toBe("0");
  expect(query.get("order")).toBe("asc");
  const download = page.waitForEvent("download");
  await page.getByRole("button", { name: "Export CSV", exact: true }).click();
  await download;
  const exported = requests.find((r) => r.path === "/logs/export").params;
  for (const field of ["from", "to", "sort", "order", "status"])
    expect(exported.get(field)).toBe(query.get(field));
  expect(exported.has("offset")).toBe(false);
  expect(exported.has("limit")).toBe(false);
});
test("flag off retains legacy log table and never sends unsupported sort parameters", async ({
  page,
}) => {
  const requests = await setup(page, { enabled: false });
  await expect(
    page.getByRole("combobox", { name: "Log sort by", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByText("Columns · 9 selected", { exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("columnheader", { name: "PRINCIPAL", exact: true }),
  ).toBeVisible();
  expect(requests[0].params.has("sort")).toBe(false);
  expect(requests[0].params.has("order")).toBe(false);
  const download = page.waitForEvent("download");
  await page.getByRole("button", { name: "Export CSV", exact: true }).click();
  await download;
  expect(
    requests.find((r) => r.path === "/logs/export").params.has("sort"),
  ).toBe(false);
});
test("a malformed log DTO clears previous rows and renders an error rather than broken table children", async ({
  page,
}) => {
  await setup(page, {
    handler: async (route, params, n) => {
      if (n === 1) return false;
      await route.fulfill({
        json: {
          items: [
            { ...fixtures.event, principal: { secret: "syntheticinvalid" } },
          ],
          has_more: false,
          next_offset: 0,
        },
      });
      return true;
    },
  });
  await expect(
    // The cell shows the ID shortened in the middle; the row's
    // open button names it in full.
    page.getByRole("button", {
      name: "Open request synthetic-log-request-012345678901234567890123456789",
      exact: true,
    }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Refresh logs", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText(
    "Invalid request log response",
  );
  await expect(
    // The cell shows the ID shortened in the middle; the row's
    // open button names it in full.
    page.getByRole("button", {
      name: "Open request synthetic-log-request-012345678901234567890123456789",
      exact: true,
    }),
  ).toHaveCount(0);
});
test("a late previous log result cannot replace a newer denial", async ({
  page,
}) => {
  let release, finished;
  const wait = new Promise((resolve) => (release = resolve));
  const completed = new Promise((resolve) => (finished = resolve));
  await setup(page, {
    handler: async (route, params, n) => {
      if (n === 1) return false;
      if (n === 2) {
        await wait;
        try {
          await route.fulfill({
            json: {
              items: [
                { ...fixtures.event, principal: "late-foreign-principal" },
              ],
              has_more: false,
              next_offset: 0,
            },
          });
        } catch {}
        finished();
        return true;
      }
      await route.fulfill({
        status: 403,
        json: { error: { message: "Synthetic membership removed" } },
      });
      return true;
    },
  });
  await page
    .getByRole("combobox", { name: "Log sort by", exact: true })
    .selectOption("status");
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await page.getByRole("button", { name: "Refresh logs", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText(
    "Synthetic membership removed",
  );
  release();
  await completed;
  await expect(
    page.getByRole("cell", { name: "late-foreign-principal", exact: true }),
  ).toHaveCount(0);
});

test("historical timeout kinds remain readable with independent clocks omitted", async ({
  page,
}) => {
  const labels = [
    "First byte",
    "Idle stream",
    "Stream maximum",
    "Client stalled",
    "Request deadline",
  ];
  await setup(page, {
    handler: async (route) => {
      await route.fulfill({
        json: {
          items: [
            "first_byte",
            "idle",
            "max_duration",
            "client_stall",
            "request",
            undefined,
          ].map((timeout_kind, i) => ({
            ...fixtures.event,
            request_id: `timeout-${i}`,
            timeout_kind,
          })),
          has_more: false,
          next_offset: 0,
        },
      });
      return true;
    },
  });
  await page.getByText("Columns · 9 selected", { exact: true }).click();
  await page
    .getByRole("checkbox", { name: "Show Timeout column", exact: true })
    .check();
  for (const label of labels)
    await expect(
      page.getByRole("cell", { name: label, exact: true }),
    ).toBeVisible();
  await expect(
    page.getByRole("cell", { name: "None", exact: true }),
  ).toBeVisible();
});
