import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const valuation = {
  currency: "USD",
  unit: "estimated_text_token_cost",
  coverage: { events: 4, known: 1, partial: 1, unknown: 1, unvalued: 1 },
  known_amount_usd: "0.000175000000000000000000",
  items: [
    {
      event_id: "event1",
      request_id: "request-priced",
      model: "chat-default",
      state: "known",
      reason: "text_token_estimate",
      amount_usd: "0.000175000000000000000000",
      rate: {
        source: "manual",
        manual_fallback: true,
        override: true,
        input_per_million: "1.25",
        output_per_million: "2.5",
      },
    },
    {
      event_id: "event2",
      request_id: "request-incomplete",
      model: "chat-default",
      state: "partial",
      reason: "partial_counters",
      amount_usd: null,
    },
    {
      event_id: "event3",
      request_id: "request-unknown",
      model: "chat-default",
      state: "unknown",
      reason: "stream_unvalued",
      amount_usd: null,
    },
  ],
  has_more: false,
  next_offset: 0,
};

// A retried request whose first send got no answer.
const retried = {
  event_id: "event0",
  request_id: "request-retried",
  model: "chat-default",
  state: "partial",
  reason: "attempt_unknown",
  amount_usd: null,
  charge_lines: [
    {
      attempt: 1,
      provider: "primary",
      model: "upstream-a",
      outcome: "transport_failure",
      final: false,
      state: "unknown",
      reason: "attempt_outcome_unknown",
      amount_usd: null,
    },
    {
      attempt: 2,
      provider: "backup",
      model: "upstream-b",
      outcome: "answered",
      status: 200,
      final: true,
      state: "known",
      reason: "text_token_estimate",
      amount_usd: "0.000120000000000000000000",
    },
  ],
};

// The budget charge beside the estimate, per window.
const window = (start, values) => ({
  start,
  events: 0,
  linked: 0,
  consistent: 0,
  reconciliation: 0,
  margin: 0,
  rate: 0,
  only_budget_known: 0,
  only_estimate_known: 0,
  neither_known: 0,
  unlinked: 0,
  archived: 0,
  tokens_only: 0,
  estimated_usd: "0",
  budget_charged_usd: "0",
  ...values,
});
const consistency = {
  bucket_seconds: 3600,
  charge_accounting: { consistency_tolerance_usd: "0.000001" },
  totals: window(undefined, {
    events: 3,
    linked: 3,
    consistent: 1,
    margin: 1,
    only_estimate_known: 1,
    estimated_usd: "0.000351",
    budget_charged_usd: "0.00032",
  }),
  windows: [
    window("2026-10-23T18:00:00Z", { events: 1, linked: 1, consistent: 1 }),
    window("2026-10-23T19:00:00Z", {
      events: 2,
      linked: 2,
      margin: 1,
      only_estimate_known: 1,
    }),
  ],
  estimate_unknown_reasons: [],
};

async function openValuation(
  page,
  {
    disabled = false,
    error = false,
    empty = false,
    lines = false,
    budget = false,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.usage_valuation = !disabled;
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Read only fixture" } },
      });
    if (path === "/valuation/consistency") {
      requests.push({
        consistency: true,
        ...Object.fromEntries(url.searchParams),
      });
      return route.fulfill({ json: consistency });
    }
    if (path === "/valuation") {
      requests.push(Object.fromEntries(url.searchParams));
      if (error)
        return route.fulfill({
          status: 503,
          json: { error: { message: "Valuation temporarily unavailable" } },
        });
      return route.fulfill({
        json: empty
          ? {
              ...valuation,
              known_amount_usd: null,
              coverage: {
                events: 0,
                known: 0,
                partial: 0,
                unknown: 0,
                unvalued: 0,
              },
              items: [],
            }
          : lines
            ? { ...valuation, items: [retried, ...valuation.items] }
            : budget
              ? {
                  ...valuation,
                  budget_charge: {
                    charged_usd: "0.00016",
                    charged: 1,
                    held: 1,
                  },
                  items: valuation.items.map((item, i) => ({
                    ...item,
                    budget_charge:
                      i === 0
                        ? { state: "settled", amount_usd: "0.00016" }
                        : {
                            state: "held",
                            amount_usd: null,
                            held_usd: "0.0002",
                          },
                  })),
                }
              : valuation,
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
              : { items: [] },
    });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Usage", exact: true })
    .click();
  if (await nav.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  if (!disabled)
    await page
      .getByRole("tab", { name: "Cost estimates", exact: true })
      .click();
  return {
    panel: page.getByRole("region", { name: "Estimated usage valuation" }),
    requests,
  };
}

for (const width of [1440, 1280, 390])
  test(`valuation shows incomplete coverage honestly and filters server queries at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 960 });
    const { panel, requests } = await openValuation(page);
    await expect(
      panel.getByRole("heading", { name: "Estimated cost", exact: true }),
    ).toBeVisible();
    await expect(
      panel.getByText("0.000175", { exact: true }).first(),
    ).toBeVisible();
    await expect(panel.getByText("Unknown", { exact: true })).toHaveCount(3);
    await expect(
      panel.getByText("Manual price (overrides the catalog)", { exact: true }),
    ).toBeVisible();
    await page
      .getByLabel("Principal", { exact: true })
      .fill(fixtures.report.by_principal[0].name);
    await page
      .getByRole("button", { name: "Apply analytics filters", exact: true })
      .click();
    await expect
      .poll(() => requests.at(-1)?.principal)
      .toBe(fixtures.report.by_principal[0].name);
    expect(requests.at(-1)).toMatchObject({
      from: fixtures.report.from,
      to: fixtures.report.to,
      offset: "0",
    });
    const size = await page.evaluate(() => ({
      width: window.innerWidth,
      scroll: document.documentElement.scrollWidth,
    }));
    expect(size.scroll).toBeLessThanOrEqual(size.width);
    if (width === 390) {
      // Inverse control: recreate the shared-width + local-margin regression.
      const rule = await page.evaluate(() => {
        const sheet = document.styleSheets[0];
        const index = sheet.cssRules.length;
        sheet.insertRule(
          ".valuation-panel .table-scroll { width: 100% !important; max-width: none !important; }",
          index,
        );
        return index;
      });
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth),
      ).toBeGreaterThan(width);
      await page.evaluate(
        (index) => document.styleSheets[0].deleteRule(index),
        rule,
      );
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth),
      ).toBeLessThanOrEqual(width);
    }
    await panel.screenshot({
      path: `test-results/usage-valuation-${width}.png`,
    });
  });

test("valuation flag prevents fetching; missing data and errors never appear as free usage", async ({
  page,
}) => {
  let fixture = await openValuation(page, { disabled: true });
  await expect(fixture.panel).toHaveCount(0);
  expect(fixture.requests).toHaveLength(0);
  await page.unrouteAll({ behavior: "wait" });
  fixture = await openValuation(page, { empty: true });
  await expect(
    fixture.panel.getByText("Unknown", { exact: true }).first(),
  ).toBeVisible();
  await expect(
    fixture.panel.getByText("No persisted events in this selection."),
  ).toBeVisible();
  await page.unrouteAll({ behavior: "wait" });
  fixture = await openValuation(page, { error: true });
  await expect(fixture.panel.getByRole("alert")).toHaveText(
    "Valuation temporarily unavailable",
  );
  await expect(fixture.panel.locator(".valuation-summary")).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`valuation lists the charge line of each provider send at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 960 });
    const { panel } = await openValuation(page, { lines: true });
    const lines = panel.getByRole("list", {
      name: "Charge lines of request-retried",
    });
    await expect(lines.getByRole("listitem")).toHaveCount(2);
    await expect(lines).toContainText("Send 1: primary / upstream-a");
    await expect(lines).toContainText(
      "transport failure · unknown (attempt outcome unknown)",
    );
    await expect(lines).toContainText("Answer: backup / upstream-b");
    await expect(lines).toContainText("answered 200 · 0.00012");
    // Requests without lines show none.
    await expect(
      panel.getByRole("list", { name: /Charge lines of/ }),
    ).toHaveCount(1);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `../.playwright-mcp/valuation-charge-lines-${width}.png`,
      fullPage: true,
    });
  });

for (const width of [1440, 390])
  test(`valuation shows the budget charge beside the estimate at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 960 });
    const { panel, requests } = await openValuation(page, { budget: true });
    await expect(
      panel.getByText(/Charged against budget: 0\.00016 USD/),
    ).toBeVisible();
    await expect(panel.getByText("Budget: settled 0.00016")).toBeVisible();
    await expect(panel.getByText("Budget: held (0.0002 reserved)")).toHaveCount(
      2,
    );
    const compare = panel.getByRole("region", {
      name: "Budget charge beside the estimate",
    });
    for (const [label, value] of [
      ["Both known and agreeing", "1"],
      ["Differ: discount or margin", "1"],
      ["Only the estimate known (budget held)", "1"],
    ]) {
      const term = compare.getByText(label, { exact: true });
      await expect(term).toBeVisible();
      await expect(term.locator("xpath=following-sibling::dd")).toHaveText(
        value,
      );
    }
    const windows = compare.getByRole("table", {
      name: "Windows where the budget charge and the estimate differ",
    });
    // Only the window with a difference is listed.
    await expect(windows.getByRole("row")).toHaveCount(2);
    await expect(windows).toContainText("2026-10-23 19:00");
    const asked = requests.find((r) => r.consistency);
    expect(asked && asked.offset).toBeUndefined();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `../.playwright-mcp/valuation-budget-charge-${width}.png`,
      fullPage: true,
    });
  });

test("valuation has no budget side without budget_charge_reports", async ({
  page,
}) => {
  const { panel, requests } = await openValuation(page);
  await expect(panel.getByText("Captured estimates by request")).toBeVisible();
  await expect(panel.getByText(/Charged against budget/)).toHaveCount(0);
  await expect(
    panel.getByRole("region", { name: "Budget charge beside the estimate" }),
  ).toHaveCount(0);
  expect(requests.some((r) => r.consistency)).toBe(false);
});
