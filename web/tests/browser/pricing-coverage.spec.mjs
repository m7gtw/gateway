import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Usage → Tools, the KPI
// cards of the Quality tab with the previous period, the pricing coverage
// of Cost estimates and the evaluators an alias judges for. Each screen is
// checked at 1440 and 390 px with an overflow probe per container.

async function overflow(page, selectors) {
  return page.evaluate((list) => {
    const out = {
      page: document.documentElement.scrollWidth - window.innerWidth,
    };
    for (const sel of list) {
      const el = document.querySelector(sel);
      if (!el) {
        out[sel] = "missing";
        continue;
      }
      const r = el.getBoundingClientRect();
      out[sel] = Math.max(
        0,
        Math.round(r.right - window.innerWidth),
        Math.round(-r.left),
      );
    }
    return out;
  }, selectors);
}
function expectNoOverflow(o) {
  for (const [name, value] of Object.entries(o))
    expect(value, `overflow of ${name}`).toBeLessThanOrEqual(1);
}
// S7_SHOTS names a folder for the evidence screenshots (kept out of Git).
async function shot(page, name, width) {
  if (!process.env.S7_SHOTS) return;
  await page.screenshot({
    path: `${process.env.S7_SHOTS}/${name}-${width}.png`,
    fullPage: true,
  });
}

const now = Date.parse("2026-11-25T12:00:00Z");
const at = (h) => new Date(now - h * 3600000).toISOString();

const tools = {
  from: at(24),
  to: at(0),
  query: "",
  step_seconds: 900,
  totals: {
    calls: 5,
    errors: 1,
    success_rate: 0.8,
    error_rate: 0.2,
    avg_latency_ms: 153.2,
    tools: 3,
  },
  tools: [
    {
      tool: "get_order_status",
      name: "execute_tool get_order_status",
      server: "orders-service-with-a-long-name",
      calls: 3,
      errors: 1,
      success_rate: 0.6667,
      error_rate: 0.3333,
      avg_latency_ms: 36.3,
      timed_calls: 3,
    },
    {
      tool: "search_web",
      name: "execute_tool search_web",
      server: "web",
      calls: 1,
      errors: 0,
      success_rate: 1,
      error_rate: 0,
      avg_latency_ms: 252,
      timed_calls: 1,
    },
    {
      tool: "client tool",
      name: "client tool",
      calls: 1,
      errors: 0,
      success_rate: 1,
      error_rate: 0,
      avg_latency_ms: null,
      timed_calls: 0,
    },
  ],
  series: [
    {
      key: "orders-service-with-a-long-name · get_order_status",
      points: [
        { at: at(5), calls: 2, errors: 1 },
        { at: at(2), calls: 1, errors: 0 },
      ],
    },
    { key: "web · search_web", points: [{ at: at(2), calls: 1, errors: 0 }] },
    { key: "client tool", points: [{ at: at(1), calls: 1, errors: 0 }] },
  ],
  truncated: false,
  read_store: "database",
};

async function setup(page, width, features) {
  await page.setViewportSize({ width, height: 1000 });
  await page.clock.setFixedTime(new Date(now));
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  Object.assign(config.features, {
    usage_analytics: true,
    span_store: true,
    trace_explorer: true,
    ...features,
  });
  config.permissions = [
    ...new Set([...config.permissions, "logs:read", "evals:read"]),
  ];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const q = Object.fromEntries(url.searchParams);
    calls.push({ path, q, method: route.request().method() });
    if (path === "/traces/tools") return route.fulfill({ json: tools });
    if (path === "/analytics/query") {
      if (q.compare === "previous")
        return route.fulfill({
          json: {
            columns: ["requests", "avg_latency_ms", "error_rate", "cost_usd"],
            rows: [[150, 1200, 0.02, "0.25"]],
            previous: {
              from: at(336),
              to: at(168),
              columns: ["requests", "avg_latency_ms", "error_rate", "cost_usd"],
              rows: [[100, 1500, 0.04, "0.25"]],
              total_groups: 1,
              truncated: false,
            },
            total_groups: 1,
            truncated: false,
            source: "usage_events",
          },
        });
      if (q.group_by === "pricing_status")
        return route.fulfill({
          json: {
            columns: ["pricing_status", "calls"],
            rows: [
              ["complete", 90],
              ["partial", 6],
              ["inconsistent", 1],
              ["unavailable", 3],
            ],
            total_groups: 4,
            truncated: false,
            source: "usage_events",
          },
        });
      return route.fulfill({
        json: {
          columns: ["evaluator_id", "evaluation", "evaluations"],
          rows: [],
          total_groups: 0,
          truncated: false,
          source: "evaluation_results",
        },
      });
    }
    if (path.endsWith("/evaluators") && path.startsWith("/models/"))
      return route.fulfill({
        json: {
          model: "chat-default",
          count: 2,
          truncated: false,
          evaluators: [
            {
              id: "ev_help",
              name: "helpfulness with a rather long evaluator name for the narrow screen",
              team_id: "team-a",
              type: "llm",
              status: "active",
              scope: "span",
              published_version: 3,
            },
            {
              id: "ev_tone",
              name: "tone",
              team_id: "team-a",
              type: "llm",
              status: "paused",
              paused_reason: "judge_refused",
              scope: "trace",
            },
          ],
        },
      });
    if (path === "/valuation")
      return route.fulfill({
        json: {
          currency: "USD",
          unit: "estimated_text_token_cost",
          coverage: {
            events: 100,
            known: 90,
            partial: 6,
            unknown: 4,
            unvalued: 0,
          },
          known_amount_usd: "0.0215",
          items: [],
          has_more: false,
          next_offset: 0,
        },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/catalog/models"
                ? fixtures.catalog
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : { data: [], items: [] },
    });
  });
  return { calls, config };
}

async function navigate(page, label) {
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: label, exact: true })
    .click();
  if (await nav.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
}

for (const width of [1440, 390]) {
  test(`Usage → Tools shows calls, rates and latency per tool at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await setup(page, width, { tool_call_analytics: true });
    await page.goto("/ui/#/analytics?tab=Tools&range=24h");
    const panel = page.getByTestId("tool-calls-panel");
    await expect(panel).toBeVisible();
    await expect(panel).toContainText("Tool calls");
    await expect(panel).toContainText("153.2 ms");
    await expect(panel).toContainText("80.0%");
    await expect(panel).toContainText("Error rate 20.0%");
    const table = panel.getByRole("region", { name: "Tool performance" });
    await expect(table).toContainText(
      "orders-service-with-a-long-name · get_order_status",
    );
    await expect(table).toContainText("66.7%");
    await expect(table).toContainText("36.3 ms");
    // A client-reported tool has no duration: a dash, never 0 ms.
    await expect(table).not.toContainText("0 ms");
    await expect(
      panel.getByRole("region", { name: "Tool usage over time" }),
    ).toContainText("Succeeded");
    const read = calls.find((c) => c.path === "/traces/tools");
    expect(Date.parse(read.q.to) - Date.parse(read.q.from)).toBe(86400000);
    expectNoOverflow(
      await overflow(page, [
        "[data-testid='tool-calls-panel']",
        "[aria-label='Tool performance']",
        "[aria-label='Tool usage over time']",
      ]),
    );
    await shot(page, "tools", width);
  });

  test(`the Quality tab compares the selection with the previous period at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await setup(page, width, {
      evals: true,
      evaluation_results: true,
      evaluation_metrics: true,
      usage_valuation: true,
      quality_kpi_cards: true,
    });
    await page.goto("/ui/#/analytics?tab=Quality&range=7d");
    const cards = page.getByRole("region", {
      name: "Traffic and previous period",
    });
    await expect(cards).toContainText("Requests");
    await expect(cards.locator("[data-kpi='requests']")).toContainText("150");
    await expect(cards.locator("[data-kpi='requests']")).toContainText(
      "Previous period 100 · +50.0%",
    );
    await expect(cards.locator("[data-kpi='avg_latency_ms']")).toContainText(
      "−20.0% (better)",
    );
    await expect(cards.locator("[data-kpi='error_rate']")).toContainText(
      "2.0%",
    );
    await expect(cards.locator("[data-kpi='cost_usd']")).toContainText(
      "no change",
    );
    const asked = calls.find((c) => c.q.compare === "previous");
    expect(asked.q.metrics).toBe(
      "requests,avg_latency_ms,error_rate,cost_usd,priced_requests,unpriced_requests",
    );
    expectNoOverflow(
      await overflow(page, ["[aria-label='Traffic and previous period']"]),
    );
    await shot(page, "quality-kpis", width);
  });

  test(`the model editor lists the evaluators judging through the alias at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await setup(page, width, {
      admin_model_editor: true,
      evals: true,
      evaluators: true,
      alias_evaluator_usage: true,
    });
    await page.goto("/ui/");
    await navigate(page, "Model catalog");
    await page
      .getByRole("button", { name: "Edit routing", exact: true })
      .first()
      .click();
    const panel = page.getByRole("region", {
      name: "Evaluators using this alias",
    });
    await expect(panel).toContainText("Used by evaluators");
    await expect(panel).toContainText("tone");
    await expect(panel).toContainText("paused (judge_refused)");
    await expect(
      panel.getByRole("link", { name: /helpfulness with a rather long/ }),
    ).toHaveAttribute("href", "#/evals/evaluators/ev_help");
    expect(
      calls.some((c) => /^\/models\/[^/]+\/evaluators$/.test(c.path)),
    ).toBe(true);
    expectNoOverflow(
      await overflow(page, ["[aria-label='Evaluators using this alias']"]),
    );
    await shot(page, "alias-evaluators", width);
  });
}

test("Cost estimates shows the pricing coverage of the calls", async ({
  page,
}) => {
  const { calls } = await setup(page, 1440, {
    usage_valuation: true,
    pricing_coverage: true,
  });
  await page.goto("/ui/");
  await navigate(page, "Usage");
  await page.getByRole("tab", { name: "Cost estimates", exact: true }).click();
  const coverage = page.getByRole("region", { name: "Pricing coverage" });
  await expect(coverage.locator("[data-status='complete']")).toContainText(
    "90 calls",
  );
  await expect(coverage.locator("[data-status='complete']")).toContainText(
    "90.0%",
  );
  await expect(coverage.locator("[data-status='inconsistent']")).toContainText(
    "1 call",
  );
  const asked = calls.find((c) => c.q.group_by === "pricing_status");
  expect(asked.q).toMatchObject({
    non_empty: "pricing_status",
    metrics: "calls",
  });
  expectNoOverflow(await overflow(page, ["[aria-label='Pricing coverage']"]));
});

test("with the flags off there is no Tools tab, no KPI cards and no evaluators of the alias", async ({
  page,
}) => {
  const { calls } = await setup(page, 1440, {
    evals: true,
    evaluation_results: true,
    evaluation_metrics: true,
    admin_model_editor: true,
    evaluators: true,
  });
  await page.goto("/ui/#/analytics?tab=Tools");
  await expect(page.getByRole("tab", { name: "Usage" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await expect(page.getByRole("tab", { name: "Tools" })).toHaveCount(0);
  await page.getByRole("tab", { name: "Quality" }).click();
  await expect(page.getByTestId("quality-panel")).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Traffic and previous period" }),
  ).toHaveCount(0);
  await navigate(page, "Model catalog");
  await page
    .getByRole("button", { name: "Edit routing", exact: true })
    .first()
    .click();
  await expect(
    page.getByRole("region", { name: "Evaluators using this alias" }),
  ).toHaveCount(0);
  expect(calls.some((c) => c.q.compare)).toBe(false);
  expect(calls.some((c) => c.path === "/traces/tools")).toBe(false);
  expect(calls.some((c) => /\/models\/.+\/evaluators$/.test(c.path))).toBe(
    false,
  );
});
