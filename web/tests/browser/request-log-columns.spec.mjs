import { test, expect } from "./audited.mjs";
import { fixtures, openRequestLogFilters } from "./fixtures.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
const logID = "synthetic-log-request-012345678901234567890123456789";
const logTrace = "01234567890123456789012345678901";
const spanID = "0000000000000001";
const identity = {
  organization_id: "acme",
  organization_name: "Acme Research",
  team: "finance",
  team_name: "Finance Team",
  project_id: "billing",
  project_name: "Billing Project",
  key_id: "key-billing",
  owner_kind: "workload",
  owner_id: "billing-agent",
  owner_name: "Billing Agent",
  created_by: "creator-01",
  created_by_name: "Sam Rivera",
  principal: "invoice-service",
};
const valuation = {
  state: "estimated",
  amount_usd: "0.000027",
  reason: "token_count_estimate",
  basis: ["input from output"],
  price_rule: "higher_of_disagreeing",
  rate_snapshot_id: "frozen-price-snapshot",
};

async function setup(
  page,
  { enabled = true, handler, withIdentity = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.request_log_columns = enabled;
  config.features.usage_tags = true;
  if (withIdentity) {
    config.features.organizations = true;
    config.features.usage_valuation = true;
    config.features.span_store = true;
    config.features.trace_explorer = false;
    config.features.request_journey = false;
  }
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
        body:
          url.searchParams.get("format") === "json"
            ? JSON.stringify([{ ...fixtures.event, ...identity, valuation }])
            : "request_id,status\nsynthetic-log,200\n",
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
              request_id: logID,
              trace_id: logTrace,
              ...(withIdentity ? { ...identity, valuation } : {}),
              input_tokens: undefined,
              output_tokens: 9,
            },
          ],
          has_more: Number(url.searchParams.get("offset")) === 0,
          next_offset: Number(url.searchParams.get("offset")) + 50,
        },
      });
    }
    if (withIdentity && path.endsWith("/trace")) {
      return route.fulfill({
        json: { trace_id: "abcdefabcdefabcdefabcdefabcdefab", span_id: spanID },
      });
    }
    if (withIdentity && path === `/traces/${logTrace}`) {
      return route.fulfill({
        json: {
          root_identity: identity,
          spans: [
            {
              trace_id: logTrace,
              span_id: spanID,
              request_id: logID,
              kind: "request",
              trace_source: "gateway",
              name: "Billing request",
              origin: "app",
              started_at: fixtures.event.at,
              duration_us: 12000,
              status: "ok",
            },
          ],
          summary: {
            root_name: "Billing request",
            spans: 1,
            requests: 1,
            llm_calls: 1,
            errors: 0,
            cost_state: valuation.state,
            cost_usd: valuation.amount_usd,
          },
          valuation_shown: true,
          links: {},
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
    await page.getByText("Columns · 10 selected", { exact: true }).click();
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
test("captured log ownership and estimated cost reach filters, drawer, trace and exports", async ({
  page,
}) => {
  const requests = await setup(page, { withIdentity: true });
  const table = page.locator(".request-log-table");
  await expect(
    table.getByRole("columnheader", { name: "Organization", exact: true }),
  ).toBeVisible();
  await expect(table.getByTitle("acme")).toHaveText("Acme Research");
  await expect(
    table.getByRole("columnheader", { name: "Project", exact: true }),
  ).toHaveCount(0);
  await page.getByText("Columns · 10 selected", { exact: true }).click();
  for (const name of ["Created by", "Owner", "Project"])
    await page
      .getByRole("checkbox", { name: `Show ${name} column`, exact: true })
      .check();
  const headers = await table.getByRole("columnheader").allTextContents();
  const fields = headers
    .map((header) => header.trim())
    .filter((header) =>
      ["Organization", "Team", "Project", "Owner", "Created by"].includes(
        header,
      ),
    );
  expect(fields).toEqual([
    "Organization",
    "Team",
    "Project",
    "Owner",
    "Created by",
  ]);
  // The project cell shows the name with its ID in the title ("billing" is
  // also another cell's title, so match the name and check the title).
  await expect(
    table.getByText("Billing Project", { exact: true }),
  ).toHaveAttribute("title", "billing");
  await expect(table.getByTitle("workload:billing-agent")).toHaveText(
    "Billing Agent",
  );
  await expect(table.getByTitle("creator-01")).toHaveText("Sam Rivera");

  const form = await openRequestLogFilters(page);
  await form
    .getByRole("textbox", { name: "Organization", exact: true })
    .fill("acme");
  await form
    .getByRole("textbox", { name: "Project", exact: true })
    .fill("billing");
  await form
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  const lastLog = () =>
    requests.filter((item) => item.path === "/logs").at(-1)?.params;
  await expect.poll(() => lastLog()?.get("project_id")).toBe("billing");
  expect(lastLog()?.get("organization")).toBe("acme");

  for (const format of ["CSV", "JSON"]) {
    const download = page.waitForEvent("download");
    await page
      .getByRole("button", { name: `Export ${format}`, exact: true })
      .click();
    expect((await download).suggestedFilename()).toBe(
      `m7gtw-requests.${format.toLowerCase()}`,
    );
    const params = requests.at(-1)?.params;
    expect(params?.get("format") ?? "csv").toBe(format.toLowerCase());
    expect(params?.get("project_id")).toBe("billing");
    expect(params?.get("organization")).toBe("acme");
  }

  await table
    .getByRole("button", { name: /^Open request synthetic-log-request/ })
    .click();
  const drawer = page.getByRole("dialog", { name: "Request details" });
  const chain = drawer.getByRole("region", { name: "Request identity" });
  for (const text of [
    "Acme Research",
    "Finance Team",
    "Billing Project",
    "key-billing",
    "Billing Agent",
    "Sam Rivera",
    "invoice-service",
  ])
    await expect(chain.getByText(text, { exact: true })).toBeVisible();
  const cost = drawer.getByRole("region", { name: "Cost", exact: true });
  await expect(cost.getByText("Estimated", { exact: true })).toBeVisible();
  await expect(cost).toContainText("US$0.000027");
  await expect(cost).toContainText("token_count_estimate");
  await expect(cost).toContainText("Highest of compared sources");
  await expect(cost).toContainText("frozen-price-snapshot");

  await drawer.getByRole("button", { name: "Open trace", exact: true }).click();
  const trace = page.getByRole("dialog", { name: "Trace", exact: true });
  await expect(
    trace.getByRole("region", { name: "Trace root identity" }),
  ).toContainText("Billing Project");
  await expect(
    trace.getByLabel("Trace summary").getByText("Estimated", { exact: true }),
  ).toBeVisible();
});

test("applied log sort resets pagination and CSV carries the identical window and ordering", async ({
  page,
}) => {
  const requests = await setup(page);
  await page.getByRole("button", { name: "Next", exact: true }).click();
  await expect.poll(() => requests.at(-1)?.params.get("offset")).toBe("50");
  const before = requests.length;
  const form = await openRequestLogFilters(page);
  await form
    .getByRole("combobox", { name: "Log sort by", exact: true })
    .selectOption("duration_ms");
  await form
    .getByRole("combobox", { name: "Log order", exact: true })
    .selectOption("asc");
  expect(requests.length).toBe(before);
  await form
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
    page.getByText("Columns · 10 selected", { exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("columnheader", { name: "PRINCIPAL", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("columnheader", { name: "ORGANIZATION", exact: true }),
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
  await page.getByText("Columns · 10 selected", { exact: true }).click();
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

test("a page change closes the request details drawer so it never covers the next page", async ({
  page,
}) => {
  await setup(page, { withIdentity: true });
  await page
    .locator(".request-log-table")
    .getByRole("button", { name: /^Open request synthetic-log-request/ })
    .click();
  const drawer = page.getByRole("dialog", { name: "Request details" });
  await expect(drawer).toBeVisible();
  await page.evaluate(() => {
    window.location.hash = "#/home";
  });
  await expect(drawer).toHaveCount(0);
  await expect(page.locator(".content h1")).toHaveText("Home");
});
