import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { scrollPageTop } from "./page-scroll.mjs";

// All data and identities are synthetic. Every write is rejected by the fixture.
const modelRows = [
  {
    name: "alpha-chat",
    requests: 25,
    errors: 1,
    input_tokens: 100,
    output_tokens: 25,
    token_reports: 20,
    calls: 25,
    average_latency_ms: 140,
    p95_latency_ms: 210,
  },
  {
    name: "beta-reasoning",
    requests: 10,
    errors: 5,
    input_tokens: 1000,
    output_tokens: 500,
    token_reports: 10,
    calls: 10,
    average_latency_ms: 700,
    p95_latency_ms: 900,
  },
  {
    name: "gamma-legacy",
    requests: 5,
    errors: 0,
    input_tokens: 0,
    output_tokens: 0,
  },
];
const coverage = { events: 2, known: 1, partial: 0, unknown: 1, unvalued: 0 };
const cost = {
  currency: "USD",
  unit: "estimated_text_token_cost",
  coverage,
  known_amount_usd: "0.000000000000000000",
  has_more: false,
  next_offset: 0,
  items: [
    {
      event_id: "synthetic-zero",
      request_id: "request-zero",
      model: "alpha-chat",
      state: "known",
      reason: "text_token_estimate",
      amount_usd: "0.000000000000000000",
    },
    {
      event_id: "synthetic-unknown",
      request_id: "request-unknown",
      model: "beta-reasoning",
      state: "unknown",
      reason: "stream_unvalued",
      amount_usd: null,
    },
  ],
};
function reportFor(query, changes = {}) {
  return {
    ...structuredClone(fixtures.report),
    from: query.from,
    to: query.to,
    summary: {
      ...fixtures.report.summary,
      success: 34,
      errors: 6,
      input_tokens: 1100,
      output_tokens: 525,
      token_reports: 30,
    },
    timeline: [
      {
        time: new Date(
          Math.floor(
            (Date.parse(query.from) + Date.parse(query.to)) / 2 / 3600000,
          ) * 3600000,
        ).toISOString(),
        requests: 40,
        errors: 2,
        input_tokens: 4800,
        output_tokens: 1600,
        token_reports: 30,
        average_latency_ms: 185,
        p95_latency_ms: 320,
      },
    ],
    by_model: structuredClone(modelRows),
    by_provider: [{ ...modelRows[0], name: "provider-synthetic" }],
    by_operation: [{ ...modelRows[0], name: "chat" }],
    by_team: [{ ...modelRows[0], name: fixtures.teams[0].id }],
    by_principal: [{ ...modelRows[0], name: "workload-synthetic" }],
    by_key: [{ ...modelRows[0], name: fixtures.keys[0].id }],
    ...changes,
  };
}
async function mockAnalytics(
  page,
  { config: overrides = {}, analytics, valuation = cost, entry = "/ui/" } = {},
) {
  const config = { ...structuredClone(fixtures.config), ...overrides };
  const requests = [];
  config.features.usage_valuation ??= true;
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url());
    const path = url.pathname.replace("/api/v1/admin", ""),
      query = Object.fromEntries(url.searchParams);
    requests.push({ path, query, method: request.method() });
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Read-only synthetic fixture" } },
      });
    if (path === "/analytics") {
      if (analytics) return analytics(route, query);
      return route.fulfill({ json: reportFor(query) });
    }
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/valuation"
              ? {
                  ...valuation,
                  timeline: [
                    {
                      time: new Date(
                        Math.floor(
                          (Date.parse(query.from) + Date.parse(query.to)) /
                            2 /
                            3600000,
                        ) * 3600000,
                      ).toISOString(),
                      coverage,
                      known_amount_usd: valuation.known_amount_usd,
                    },
                  ],
                  by_model: [
                    {
                      name: "alpha-chat",
                      coverage: { ...coverage, events: 1, unknown: 0 },
                      known_amount_usd: "0.000000",
                    },
                    {
                      name: "beta-reasoning",
                      coverage: { ...coverage, events: 1, known: 0 },
                      known_amount_usd: null,
                    },
                  ],
                }
              : path === "/logs"
                ? { items: [], has_more: false, next_offset: 0 }
                : path === "/keys"
                  ? { data: config.keys }
                  : path === "/teams"
                    ? { data: fixtures.teams }
                    : { items: [] },
    });
  });
  await page.goto(entry);
  return { requests, config };
}
async function navigate(page, label) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: label, exact: true })
    .click();
  if (await toggle.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
}
const analyticsCalls = (requests) =>
  requests.filter((x) => x.path === "/analytics");
const lastAnalytics = (requests) => analyticsCalls(requests).at(-1)?.query;
async function openAnalytics(page) {
  await navigate(page, "Usage");
  await expect(
    page.getByRole("heading", { name: "Usage", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Model comparison", exact: true }),
  ).toBeVisible();
}
async function customWindow(page) {
  await page.getByLabel("Time range", { exact: true }).selectOption("custom");
  await page.getByLabel("From", { exact: true }).fill("2026-10-20T09:00");
  await page.getByLabel("To", { exact: true }).fill("2026-10-21T09:00");
}
const apply = (page) =>
  page
    .getByRole("button", { name: "Apply analytics filters", exact: true })
    .click();

test("Home leads to Usage, which owns its tabs and applies server filters", async ({
  page,
}) => {
  const { requests } = await mockAnalytics(page);
  await expect(
    page.getByRole("heading", { name: "Home", exact: true }),
  ).toBeVisible();
  await openAnalytics(page);
  await expect(
    page.getByRole("heading", { name: "Usage", exact: true }),
  ).toBeVisible();
  await expect(page).toHaveURL(/#\/analytics$/);
  await expect(
    page.getByRole("region", { name: "Model comparison" }),
  ).toBeVisible();
  await expect(page.getByLabel("Time range", { exact: true })).toHaveValue(
    "24h",
  );
  const count = analyticsCalls(requests).length;
  await customWindow(page);
  for (const [label, value] of [
    ["Principal", "workload-synthetic"],
    ["Model", "alpha-chat"],
    ["Provider", "provider-synthetic"],
    ["API key ID", fixtures.keys[0].id],
    ["Operation", "chat"],
    ["Team", fixtures.teams[0].id],
  ])
    await page.getByLabel(label, { exact: true }).fill(value);
  expect(analyticsCalls(requests)).toHaveLength(count);
  await expect(page.getByText(/unapplied changes/i)).toBeVisible();
  await apply(page);
  await expect
    .poll(() => lastAnalytics(requests)?.principal)
    .toBe("workload-synthetic");
  const query = lastAnalytics(requests);
  expect(query).toMatchObject({
    model: "alpha-chat",
    provider: "provider-synthetic",
    key_id: fixtures.keys[0].id,
    operation: "chat",
    team: fixtures.teams[0].id,
  });
  expect(Date.parse(query.to) - Date.parse(query.from)).toBe(86400000);
  await expect(
    page.getByRole("tab", { name: "Usage", exact: true }),
  ).toHaveAttribute("aria-selected", "true");
  await page.getByRole("tab", { name: "Performance", exact: true }).click();
  await expect(
    page.getByRole("heading", {
      name: "Latency over time",
      exact: true,
    }),
  ).toBeVisible();
  await page.getByRole("tab", { name: "Consumers", exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Consumer attribution" }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Reset analytics filters", exact: true })
    .click();
  await expect.poll(() => lastAnalytics(requests)?.principal ?? "").toBe("");
  await expect(page.getByLabel("Principal", { exact: true })).toHaveValue("");
  expect(requests.every((x) => x.method === "GET")).toBe(true);
});

test("authorized breakdown search/sort stays local and log drilldown preserves exact applied IDs and window", async ({
  page,
}) => {
  const { requests } = await mockAnalytics(page);
  await openAnalytics(page);
  const table = page.getByRole("region", { name: "Model comparison" });
  const rows = table.locator("tbody tr");
  await expect(rows.first()).toContainText("alpha-chat");
  const count = analyticsCalls(requests).length;
  await page
    .getByLabel("Sort breakdown", { exact: true })
    .selectOption("errors");
  await expect(rows.first()).toContainText("beta-reasoning");
  await page.getByLabel("Search breakdown", { exact: true }).fill("GAMMA");
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toContainText("Not reported");
  await expect(rows.first()).toContainText("Coverage unavailable");
  await page.getByLabel("Group by", { exact: true }).selectOption("provider");
  await expect(
    page.getByLabel("Search breakdown", { exact: true }),
  ).toHaveValue("");
  await expect(rows.first()).toContainText("provider-synthetic");
  expect(analyticsCalls(requests)).toHaveLength(count);
  await page.getByLabel("Group by", { exact: true }).selectOption("model");
  await customWindow(page);
  await page
    .getByLabel("Principal", { exact: true })
    .fill("workload-synthetic");
  await page.getByLabel("Provider", { exact: true }).fill("provider-synthetic");
  await page
    .getByLabel("API key ID", { exact: true })
    .fill(fixtures.keys[0].id);
  await page.getByLabel("Team", { exact: true }).fill(fixtures.teams[0].id);
  await page.getByLabel("Operation", { exact: true }).fill("chat");
  await apply(page);
  await expect
    .poll(() => lastAnalytics(requests)?.principal)
    .toBe("workload-synthetic");
  await expect(table).toBeVisible();
  const applied = lastAnalytics(requests);
  await page
    .getByRole("button", { name: "Manage beta-reasoning", exact: true })
    .click();
  await page
    .getByRole("button", {
      name: "Inspect requests for beta-reasoning",
      exact: true,
    })
    .click();
  await expect(
    page.getByRole("heading", { name: "Request logs", exact: true }),
  ).toBeVisible();
  await expect
    .poll(() => requests.findLast((x) => x.path === "/logs")?.query?.model)
    .toBe("beta-reasoning");
  expect(requests.findLast((x) => x.path === "/logs").query).toMatchObject({
    ...applied,
    model: "beta-reasoning",
  });
});

test("applying a newer filter cancels stale rendering and invalid custom windows send no request", async ({
  page,
}) => {
  let releaseSlow;
  const slow = new Promise((resolve) => {
    releaseSlow = resolve;
  });
  const { requests } = await mockAnalytics(page, {
    analytics: async (route, query) => {
      if (query.principal === "slow-workload") await slow;
      try {
        await route.fulfill({
          json: reportFor(query, {
            by_model: [
              { ...modelRows[0], name: query.principal || "initial-model" },
            ],
          }),
        });
      } catch {
        /* An aborted request cannot update the UI. */
      }
    },
  });
  await openAnalytics(page);
  await page.getByLabel("Principal", { exact: true }).fill("slow-workload");
  await apply(page);
  await expect
    .poll(() => lastAnalytics(requests)?.principal)
    .toBe("slow-workload");
  await expect(
    page.getByRole("status").filter({ hasText: "Loading analytics" }),
  ).toBeVisible();
  await page.getByLabel("Principal", { exact: true }).fill("latest-workload");
  await apply(page);
  await expect(
    page.getByRole("region", { name: "Model comparison" }),
  ).toContainText("latest-workload");
  releaseSlow();
  await expect(
    page.getByRole("region", { name: "Model comparison" }),
  ).not.toContainText("slow-workload");
  await customWindow(page);
  await page.getByLabel("To", { exact: true }).fill("2026-10-19T09:00");
  const count = analyticsCalls(requests).length;
  await apply(page);
  await expect(page.getByRole("alert")).toHaveText(
    "Select a valid time range of up to 90 days",
  );
  expect(analyticsCalls(requests)).toHaveLength(count);
  await expect(
    page.getByRole("region", { name: "Model comparison" }),
  ).toContainText("latest-workload");
});

test("missing, empty and failed measurements remain explicit rather than zero-valued performance", async ({
  page,
}) => {
  const { requests } = await mockAnalytics(page, {
    analytics: async (route, query) => {
      if (query.principal === "failed")
        return route.fulfill({
          status: 503,
          json: { error: { message: "Synthetic analytics outage" } },
        });
      const empty = query.principal === "empty";
      return route.fulfill({
        json: reportFor(
          query,
          empty
            ? {
                summary: {
                  requests: 0,
                  success: 0,
                  errors: 0,
                  average_latency_ms: 0,
                  p95_latency_ms: 0,
                  input_tokens: 0,
                  output_tokens: 0,
                  token_reports: 0,
                  calls: 0,
                },
                by_model: [],
                timeline: [],
              }
            : {},
        ),
      });
    },
  });
  await openAnalytics(page);
  await page.getByLabel("Principal", { exact: true }).fill("empty");
  await apply(page);
  await expect(
    page.getByText(
      "No persisted requests. Try a wider range or clear a filter.",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(page.getByLabel("Principal", { exact: true })).toHaveValue(
    "empty",
  );
  await page.getByRole("tab", { name: "Performance", exact: true }).click();
  await expect(page.locator(".metric-grid")).not.toContainText("0 ms");
  await expect(page.locator(".metric-grid")).not.toContainText("0.0%");
  await expect(
    page.getByText("No measurements reported in this interval.", {
      exact: true,
    }),
  ).toHaveCount(2);
  await page.getByLabel("Principal", { exact: true }).fill("failed");
  await apply(page);
  await expect(page.getByRole("alert")).toContainText(
    "Synthetic analytics outage",
  );
  await expect(page.locator(".metric-grid")).toHaveCount(0);
  await page
    .getByRole("button", { name: "Reset analytics filters", exact: true })
    .click();
  await expect.poll(() => lastAnalytics(requests)?.principal ?? "").toBe("");
  await expect(page.getByRole("alert")).toHaveCount(0);
});

test("cost estimates are opt-in, preserve real zero and exclude unknown from amount", async ({
  page,
}) => {
  const { requests } = await mockAnalytics(page, { entry: "/ui/#/analytics" });
  await expect(
    page.getByRole("heading", { name: "Usage", exact: true }),
  ).toBeVisible();
  expect(requests.filter((x) => x.path === "/valuation")).toHaveLength(0);
  await page.getByRole("tab", { name: "Cost estimates", exact: true }).click();
  const panel = page.getByRole("region", { name: "Estimated usage valuation" });
  await expect(panel.locator(".valuation-summary strong")).toHaveText("0");
  await expect(
    panel.locator("tbody tr").filter({ hasText: "request-zero" }),
  ).toContainText("known");
  await expect(
    panel.locator("tbody tr").filter({ hasText: "request-unknown" }),
  ).toContainText("Unknown");
  await expect(panel).toContainText(
    "Estimates show the available price and usage evidence for each request.",
  );
  await expect(
    panel.getByRole("img", { name: "Known estimated cost chart" }),
  ).toBeVisible();
  const attribution = panel.getByRole("region", {
    name: "Estimated cost attribution",
  });
  await expect(
    attribution
      .locator("tbody tr")
      .filter({ hasText: "alpha-chat" })
      .locator("td")
      .nth(1),
  ).toHaveText("0");
  await expect(
    attribution
      .locator("tbody tr")
      .filter({ hasText: "beta-reasoning" })
      .locator("td")
      .nth(1),
  ).toHaveText("Unknown");
  await expect(
    panel.getByRole("region", { name: "Estimation coverage" }),
  ).toContainText("50.0%");
  expect(
    requests.filter((x) => x.path === "/valuation").at(-1).query,
  ).toMatchObject(lastAnalytics(requests));
});

for (const role of ["team_viewer", "user", "team_admin"])
  test(`analytics ${role} restricts team selection and sends only assigned IDs`, async ({
    page,
  }) => {
    const config = structuredClone(fixtures.config);
    config.admin_role = role;
    config.features.metadata_retention = true;
    config.viewer_team_ids = [fixtures.teams[1].id];
    config.permissions = [
      "session:read",
      "config:read",
      "analytics:read",
      "logs:read",
    ];
    config.models = [];
    config.providers = [];
    config.keys = [];
    const { requests } = await mockAnalytics(page, { config });
    await openAnalytics(page);
    const details = page.locator(".analysis-footer");
    await details.getByRole("button", { name: "More information" }).click();
    await expect(details.getByRole("tooltip")).toBeVisible();
    await expect(details.getByRole("tooltip")).toContainText(
      "Retention can remove earlier metadata",
    );
    expect(requests.some((x) => x.path.startsWith("/retention"))).toBe(false);
    const team = page.getByLabel("Team", { exact: true });
    await expect(team.locator("option")).toHaveCount(1);
    await expect(team).toHaveValue(fixtures.teams[1].id);
    await expect(team).not.toContainText("All teams");
    await page
      .getByRole("button", { name: "Reset analytics filters", exact: true })
      .click();
    await expect
      .poll(() => lastAnalytics(requests)?.team)
      .toBe(fixtures.teams[1].id);
    expect(
      analyticsCalls(requests).every(
        (x) => x.query.team === fixtures.teams[1].id,
      ),
    ).toBe(true);
    // A team role never asks for an organization.
    expect(requests.some((x) => "organization" in x.query)).toBe(false);
  });

test("disabled analytics or missing grant never fetches hidden analytics or cost data", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.admin_role = "operator";
  config.permissions = [
    "session:read",
    "config:read",
    "models:read",
    "providers:read",
  ];
  let fixture = await mockAnalytics(page, { config });
  await expect(
    page.getByRole("heading", { name: "Home", exact: true }),
  ).toBeVisible();
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Usage", exact: true }),
  ).toHaveCount(0);
  expect(
    fixture.requests.filter((x) =>
      ["/analytics", "/valuation"].includes(x.path),
    ),
  ).toHaveLength(0);
  await page.unrouteAll({ behavior: "wait" });
  const disabled = structuredClone(fixtures.config);
  disabled.features.usage_analytics = false;
  disabled.features.usage_valuation = false;
  fixture = await mockAnalytics(page, {
    config: disabled,
    entry: "/ui/?fixture=analytics-disabled",
  });
  await navigate(page, "Usage");
  await expect(
    page.getByText("Usage analytics is disabled or unavailable for this role", {
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("tablist", { name: "Analytics views" }),
  ).toHaveCount(0);
  expect(
    fixture.requests.filter((x) =>
      ["/analytics", "/valuation"].includes(x.path),
    ),
  ).toHaveLength(0);
});

for (const width of [1440, 390])
  test(`analytics charts, filters and scrollable tables have no document overflow at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await mockAnalytics(page);
    await openAnalytics(page);
    const panel = page.getByRole("region", { name: "Model comparison" });
    await expect(panel).toBeVisible();
    const geometry = () =>
      page.evaluate(() => {
        const rects = [
          ...document.querySelectorAll(".analysis-filter-grid label"),
        ].map((el) => el.getBoundingClientRect());
        const overlap = rects.some((a, i) =>
          rects
            .slice(i + 1)
            .some(
              (b) =>
                Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
                Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1,
            ),
        );
        return {
          width: innerWidth,
          scroll: document.documentElement.scrollWidth,
          overlap,
        };
      });
    expect(await geometry()).toMatchObject({
      width,
      scroll: width,
      overlap: false,
    });
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/analytics-experience-${width}.png`,
      fullPage: true,
    });
    for (const tab of ["Performance", "Consumers", "Cost estimates"]) {
      await page.getByRole("tab", { name: tab, exact: true }).click();
      if (tab === "Cost estimates")
        await expect(page.locator(".valuation-summary")).toBeVisible();
      expect((await geometry()).scroll).toBe(width);
      await scrollPageTop(page);
      await page.screenshot({
        path: `test-results/analytics-${tab.toLowerCase().replaceAll(" ", "-")}-${width}.png`,
        fullPage: true,
      });
    }
    if (width === 390) {
      const rule = await page.evaluate(() => {
        const sheet = document.styleSheets[0],
          i = sheet.cssRules.length;
        sheet.insertRule(
          ".analysis-filter-grid { display: flex !important; flex-wrap: nowrap !important; min-width: 1000px !important; }",
          i,
        );
        return i;
      });
      expect((await geometry()).scroll).toBeGreaterThan(width);
      await page.evaluate((i) => document.styleSheets[0].deleteRule(i), rule);
      expect((await geometry()).scroll).toBe(width);
    }
  });

test("viewer without log access can inspect analytics but receives no log action or disabled cost tab", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.admin_role = "viewer";
  config.can_manage = false;
  config.permissions = ["session:read", "config:read", "analytics:read"];
  config.features.usage_valuation = false;
  const { requests } = await mockAnalytics(page, { config });
  await openAnalytics(page);
  await expect(
    page.getByRole("tab", { name: "Cost estimates", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: /^Inspect requests for / }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", {
      name: "Inspect this selection in logs",
      exact: true,
    }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: "Manage beta-reasoning", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Filter model beta-reasoning", exact: true })
    .click();
  await expect
    .poll(() => lastAnalytics(requests)?.model)
    .toBe("beta-reasoning");
  await expect(page.getByLabel("Model", { exact: true })).toHaveValue(
    "beta-reasoning",
  );
  expect(
    requests.filter((x) => ["/logs", "/valuation"].includes(x.path)),
  ).toHaveLength(0);
  expect(requests.every((x) => x.method === "GET")).toBe(true);
});

test("isolated reported buckets stay visible without connecting unknown token or latency gaps", async ({
  page,
}) => {
  await mockAnalytics(page);
  await openAnalytics(page);
  const tokens = page.getByRole("img", {
    name: "Input & output tokens chart",
    exact: true,
  });
  await expect(tokens.locator("circle")).toHaveCount(2);
  await tokens.focus();
  await tokens.press("ArrowLeft");
  await expect(
    page.getByRole("region", { name: "Input & output tokens", exact: true }),
  ).toContainText("Not reported");
  await page.getByRole("tab", { name: "Performance", exact: true }).click();
  const latency = page.getByRole("img", {
    name: "Latency over time chart",
    exact: true,
  });
  await expect(latency.locator("circle")).toHaveCount(2);
  await expect(
    page
      .getByRole("img", { name: "Error rate over time chart", exact: true })
      .locator("circle"),
  ).toHaveCount(1);
});

test("literal filters and custom-window refresh stay equivalent across analytics, estimates and logs", async ({
  page,
}) => {
  const { requests } = await mockAnalytics(page);
  await openAnalytics(page);
  await customWindow(page);
  const literal = {
    principal: " workload-synthetic ",
    model: " alpha-chat ",
    provider: " provider-synthetic ",
    key_id: " synthetic-key ",
    operation: " chat ",
    team: " synthetic-team ",
  };
  for (const [label, key] of [
    ["Principal", "principal"],
    ["Model", "model"],
    ["Provider", "provider"],
    ["API key ID", "key_id"],
    ["Operation", "operation"],
    ["Team", "team"],
  ])
    await page.getByLabel(label, { exact: true }).fill(literal[key]);
  await apply(page);
  await expect
    .poll(() => lastAnalytics(requests)?.principal)
    .toBe(literal.principal);
  expect(lastAnalytics(requests)).toMatchObject(literal);
  await expect(page.getByLabel("Principal", { exact: true })).toHaveValue(
    literal.principal,
  );
  await page.getByRole("tab", { name: "Cost estimates", exact: true }).click();
  await expect(page.locator(".valuation-summary")).toBeVisible();
  const valuationCalls = () => requests.filter((x) => x.path === "/valuation");
  const first = valuationCalls().at(-1).query;
  expect(first).toMatchObject({ ...lastAnalytics(requests), ...literal });
  const count = valuationCalls().length;
  await page
    .getByRole("button", { name: "Refresh analytics", exact: true })
    .click();
  await expect.poll(() => valuationCalls().length).toBe(count + 1);
  expect(valuationCalls().at(-1).query).toEqual(first);
  await expect(page.locator(".valuation-summary")).toBeVisible();
  await page
    .getByRole("button", {
      name: "Inspect this selection in logs",
      exact: true,
    })
    .click();
  await expect(
    page.getByRole("heading", { name: "Request logs", exact: true }),
  ).toBeVisible();
  await expect
    .poll(() => requests.findLast((x) => x.path === "/logs")?.query.principal)
    .toBe(literal.principal);
  expect(requests.findLast((x) => x.path === "/logs").query).toMatchObject({
    ...lastAnalytics(requests),
    ...literal,
  });
});

test("rollup-backed analytics names its source and never shows a merged P95", async ({
  page,
}) => {
  const flagged = (rows) =>
    rows.map((row) => ({ ...row, p95_latency_ms: 0, p95_unavailable: true }));
  await mockAnalytics(page, {
    analytics: (route, query) => {
      const base = reportFor(query);
      return route.fulfill({
        json: {
          ...base,
          summary: {
            ...base.summary,
            p95_latency_ms: 0,
            p95_unavailable: true,
          },
          timeline: flagged(base.timeline),
          by_model: flagged(base.by_model),
          rollup_coverage: {
            from: "2026-10-10T00:00:00Z",
            to: "2026-10-20T00:00:00Z",
            days: 10,
            built_at: "2026-10-21T00:05:00Z",
          },
        },
      });
    },
  });
  await openAnalytics(page);
  await expect(
    page.locator(".analysis-experience, .analytics-experience"),
  ).toContainText("10 complete days from rollups");
  await page.getByRole("tab", { name: "Performance", exact: true }).click();
  const p95 = page.locator(".metric-grid .metric-card", {
    hasText: "P95 latency",
  });
  await expect(p95).toContainText("—");
  await expect(p95).toContainText(
    "Unavailable: complete days read from rollups",
  );
  await expect(p95).not.toContainText("0 ms");
});

// An organization administrator picks a team that left its organization:
// the selector lists it with the day it left, and the report asks for that
// team, at a desktop and at a phone width.
for (const viewport of [
  { width: 1440, height: 900 },
  { width: 390, height: 844 },
])
  test(`analytics offers an organization administrator the teams that left at ${viewport.width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize(viewport);
    const config = structuredClone(fixtures.config);
    config.admin_role = "team_admin";
    config.admin_organization_id = "org_acme";
    config.viewer_team_ids = [fixtures.teams[1].id];
    config.former_teams = [
      { id: "team_gone", name: "Research", left_at: "2026-11-20T15:00:00Z" },
    ];
    config.permissions = [
      "session:read",
      "config:read",
      "analytics:read",
      "logs:read",
    ];
    config.models = [];
    config.providers = [];
    config.keys = [];
    const { requests } = await mockAnalytics(page, { config });
    await openAnalytics(page);
    const team = page.getByLabel("Team", { exact: true });
    // "All teams" (organization-usage.spec.mjs), its team and the one that
    // left.
    await expect(team.locator("option")).toHaveCount(3);
    await expect(team.locator("optgroup")).toHaveAttribute(
      "label",
      "Left the organization",
    );
    await expect(team.locator("optgroup option")).toHaveText(
      /^Research \(left on .*2026\)$/,
    );
    await team.selectOption("team_gone");
    // The selector, with the longer label chosen, stays inside the page at
    // either width (a phone folds the filters away once they are applied).
    const box = await team.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(viewport.width);
    await page.screenshot({
      path: testInfo.outputPath(`former-team-${viewport.width}.png`),
    });
    await page
      .getByRole("button", { name: "Apply analytics filters", exact: true })
      .click();
    await expect.poll(() => lastAnalytics(requests)?.team).toBe("team_gone");
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth <=
          document.documentElement.clientWidth,
      ),
    ).toBe(true);
  });

// Token_reports is counted over every row, helper calls and fallback
// attempts included; requests leaves those rows out. Here 40 client
// requests made 46 calls (m7 ai's own model calls, a fallback attempt) and
// 43 of them reported tokens: over requests the tile read "107.5%".
test("token coverage is the share of the calls and never passes 100%", async ({
  page,
}) => {
  await mockAnalytics(page, {
    analytics: (route, query) =>
      route.fulfill({
        json: reportFor(query, {
          summary: {
            ...fixtures.report.summary,
            requests: 40,
            token_reports: 43,
            calls: 46,
          },
          by_model: [
            { ...modelRows[0], requests: 25, token_reports: 28, calls: 30 },
          ],
        }),
      }),
  });
  await openAnalytics(page);
  const tile = page.locator(".metric-card", { hasText: "Token coverage" });
  await expect(tile).toContainText("93.5%");
  await expect(tile).toContainText("43 of 46 calls");
  await expect(tile).not.toContainText("107.5%");
  const row = page
    .getByRole("region", { name: "Model comparison" })
    .locator("tbody tr")
    .first();
  await expect(row).toContainText("93.3%");
  await expect(row).toContainText("28 of 30 calls reported tokens");
  await expect(row).not.toContainText("112.0%");
});
