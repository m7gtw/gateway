import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// A result links to its judge trace and
// the judge trace back to what it judged; the judged span shows its
// Evaluated by link; the request log tags and filters by origin; the
// evaluators list shows health and 7-day cost; Usage splits requests and
// Cost estimates split spend by origin. At 1440 and 390 px, with no page
// or container overflow.

const requestID = fixtures.event.request_id;
const traceID = fixtures.event.trace_id;
const team = fixtures.event.team;
const judgeTrace = "7d3c1a9e5b2f48c6a1d07e3b9c5f2a14";
const judgeSpan = judgeTrace.slice(0, 16);
const judgeRequest = `evalrule.rule_helpful_0001.${requestID}.0`;
const at = (ms) => new Date(Date.parse(fixtures.event.at) + ms).toISOString();

const result = {
  id: "rule_result_helpfulness_0001",
  team_id: team,
  name: "helpfulness",
  data_type: "boolean",
  metric_type: "boolean",
  value: 1,
  source: "llm",
  scope: "span",
  target_type: "request",
  target_id: requestID,
  trace_id: traceID,
  span_id: "bbbbbbbbbbbbbbb1",
  request_id: requestID,
  assessment: "pass",
  status: "ok",
  evaluator_id: "ev_helpful",
  evaluator_version: 3,
  judge_trace_id: judgeTrace,
  judge_request_id: judgeRequest,
  judge_cost_usd: "0.000110000000000000000000",
  judge_cost_state: "known",
  valid: true,
  revision: 0,
  edited: false,
  created_by: "rule:rule_helpful_0001",
  created_at: at(5000),
};
const span = {
  trace_source: "gateway",
  origin: "app",
  written_at: at(2000),
  status: "ok",
};
const judgedTrace = {
  trace_id: traceID,
  spans: [
    {
      ...span,
      trace_id: traceID,
      span_id: "bbbbbbbbbbbbbbb1",
      request_id: requestID,
      kind: "request",
      name: "POST /v1/chat/completions",
      started_at: at(0),
      duration_us: 412000,
      http_status: 200,
      cost_state: "known",
      cost_usd: "0.000011",
      attributes: { "gateway.evaluation.count": 1 },
      links: [
        { trace_id: judgeTrace, span_id: judgeSpan, relation: "evaluated_by" },
      ],
    },
  ],
  truncated: false,
  retained: false,
  valuation_shown: true,
  links: {},
  evaluations: [result],
};
const judgeTraceView = {
  trace_id: judgeTrace,
  summary: {
    trace_id: judgeTrace,
    first_at: at(4000),
    last_at: at(4900),
    root_name: "judge helpfulness v3",
    spans: 3,
    requests: 1,
    llm_calls: 1,
    tool_calls: 0,
    errors: 0,
    fell_back: false,
    cache_hits: 0,
    guardrail_flags: 0,
    dropped_spans: 0,
    cost_state: "known",
    cost_usd: "0.00011",
    models: ["judge"],
  },
  spans: [
    {
      ...span,
      origin: "evaluation",
      trace_id: judgeTrace,
      span_id: judgeSpan,
      kind: "judge",
      subkind: "llm_judge",
      name: "judge helpfulness v3",
      started_at: at(4000),
      duration_us: 900000,
      cost_state: "none",
      attributes: {
        "gateway.evaluation.evaluator.id": "ev_helpful",
        "gateway.evaluation.evaluator.version": 3,
        "gateway.evaluation.status": "ok",
      },
      links: [
        {
          trace_id: traceID,
          span_id: "bbbbbbbbbbbbbbb1",
          relation: "evaluates",
        },
      ],
    },
    {
      ...span,
      origin: "evaluation",
      trace_id: judgeTrace,
      span_id: "cccccccccccccc01",
      parent_span_id: judgeSpan,
      request_id: judgeRequest,
      kind: "request",
      name: "POST /v1/chat/completions",
      started_at: at(4010),
      duration_us: 880000,
      http_status: 200,
      cost_state: "known",
      cost_usd: "0.00011",
    },
    {
      ...span,
      origin: "evaluation",
      trace_id: judgeTrace,
      span_id: "cccccccccccccc02",
      parent_span_id: "cccccccccccccc01",
      request_id: judgeRequest,
      kind: "provider_attempt",
      name: "chat gpt-4o-mini",
      attempt: 1,
      started_at: at(4020),
      duration_us: 850000,
      http_status: 200,
      cost_state: "known",
      cost_usd: "0.00011",
    },
  ],
  truncated: false,
  retained: false,
  valuation_shown: true,
  links: {},
  judge_of: {
    evaluation_id: result.id,
    evaluator_id: "ev_helpful",
    evaluator_name: "helpfulness",
    evaluator_version: 3,
    scope: "span",
    trace_id: traceID,
    span_id: "bbbbbbbbbbbbbbb1",
    request_id: requestID,
    status: "ok",
  },
};
const judgeEvent = {
  ...fixtures.event,
  request_id: judgeRequest,
  trace_id: judgeTrace,
  principal: "eval:rule:rule_helpful_0001",
  key_id: "eval:rule:rule_helpful_0001",
  model: "judge",
  origin: "evaluation",
  at: at(4010),
};
// A helper call (a moderation guardrail) made for the
// product request, linked to it.
const helperEvent = {
  ...fixtures.event,
  request_id: `${requestID}.guardrail`,
  model: "moderation",
  origin: "helper",
  helper_kind: "guardrail",
  parent_request_id: requestID,
  at: at(1010),
};
const evaluator = (id, name) => ({
  id,
  team_id: team,
  name,
  judge_model: "judge",
  prompt: "Judge {{output}}",
  output: { data_type: "boolean" },
  version: 3,
});
const healthBase = {
  window_hours: 24,
  cost_window_days: 7,
  skipped: 0,
  skipped_7d: 0,
};
const health = {
  ev_helpful: {
    ...healthBase,
    state: "ok",
    results: 30,
    errors: 0,
    error_rate: 0,
    results_7d: 120,
    errors_7d: 0,
    cost_7d: {
      state: "known",
      known_usd: "0.013200000000000000000000",
      requests: 120,
      unvalued_requests: 0,
    },
    cost_per_result_usd: "0.00011",
  },
  ev_grounded: {
    ...healthBase,
    state: "degraded",
    reason: "judge_errors",
    results: 28,
    errors: 2,
    error_rate: 2 / 30,
    results_7d: 28,
    errors_7d: 2,
    cost_7d: {
      state: "partial",
      known_usd: "0.0031",
      requests: 34,
      unvalued_requests: 2,
    },
    cost_per_result_usd: "0.000103333333",
  },
  ev_tone: {
    ...healthBase,
    state: "blocked",
    reason: "judge model refused (404): model_not_found",
    results: 0,
    errors: 0,
    results_7d: 4,
    errors_7d: 0,
    reason: "judge model refused (404): model_not_found",
    cost_7d: {
      state: "known",
      known_usd: "0",
      requests: 0,
      unvalued_requests: 0,
    },
  },
};
const coverage = (events, known = events) => ({
  events,
  known,
  partial: 0,
  unknown: events - known,
  unvalued: 0,
});
const breakdown = (name, requests) => ({
  name,
  requests,
  errors: 0,
  success: requests,
  input_tokens: 0,
  output_tokens: 0,
  token_reports: 0,
  average_latency_ms: 100,
  p95_latency_ms: 200,
});

async function setup(page, width) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    span_store: true,
    request_journey: true,
    request_logs: true,
    usage_analytics: true,
    usage_valuation: true,
    evals: true,
    evaluation_results: true,
    evaluation_tracing: true,
    evaluators: true,
  });
  config.permissions = [...config.permissions, "evals:read"];
  const asked = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    asked.push({ path, query: Object.fromEntries(url.searchParams) });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics")
      return route.fulfill({
        json: {
          ...structuredClone(fixtures.report),
          from: url.searchParams.get("from"),
          to: url.searchParams.get("to"),
          by_origin: [
            breakdown("app", 31),
            breakdown("evaluation", 8),
            breakdown("helper", 5),
            breakdown("experiment", 1),
          ],
          by_helper_kind: [breakdown("guardrail", 3), breakdown("ask_ai", 2)],
        },
      });
    if (path === "/valuation")
      return route.fulfill({
        json: {
          currency: "USD",
          unit: "estimated_text_token_cost",
          coverage: coverage(40, 39),
          known_amount_usd: "0.001232",
          has_more: false,
          next_offset: 0,
          // An experiment judge's request: its ID is longer than the column.
          items: [
            {
              event_id: "ev-judge-1",
              request_id:
                "eval.run_0cff23f92a0ac462bfbed7f2.i17.judge.ev_64a4c96a1c31471017d87872.0",
              model: "judge",
              team,
              state: "known",
              reason: "text_token_estimate",
              amount_usd: "0.00011",
            },
          ],
          timeline: [],
          by_model: [],
          by_team: [],
          by_provider: [],
          by_origin: [
            {
              name: "app",
              coverage: coverage(31),
              known_amount_usd: "0.000341",
            },
            {
              name: "evaluation",
              coverage: coverage(8, 7),
              known_amount_usd: "0.00088",
            },
            {
              name: "helper",
              coverage: coverage(5),
              known_amount_usd: "0.000055",
            },
            {
              name: "experiment",
              coverage: coverage(1),
              known_amount_usd: "0.000011",
            },
          ],
          by_helper_kind: [
            {
              name: "guardrail",
              coverage: coverage(3),
              known_amount_usd: "0.000033",
            },
            {
              name: "ask_ai",
              coverage: coverage(2),
              known_amount_usd: "0.000022",
            },
          ],
        },
      });
    if (path === "/logs") {
      const origin = url.searchParams.get("origin");
      const kind = url.searchParams.get("helper_kind");
      const items = [fixtures.event, helperEvent, judgeEvent].filter(
        (e) =>
          (!origin || (e.origin ?? "app") === origin) &&
          (!kind || e.helper_kind === kind),
      );
      return route.fulfill({
        json: { items, has_more: false, next_offset: 0 },
      });
    }
    if (path === "/evaluations")
      return route.fulfill({ json: { data: [result], limit: 200 } });
    if (path === `/requests/${judgeRequest}/journey`)
      return route.fulfill({
        json: {
          request_id: judgeRequest,
          permalink: `/#/logs/request/${judgeRequest}`,
          event: judgeEvent,
          events: [judgeEvent],
          events_truncated: false,
          stages: [{ id: "received", state: "recorded", facts: [] }],
          trace: { trace_id: judgeTrace, related: [], truncated: false },
          gaps: [],
          valuation_shown: true,
          stored_trace: { trace_id: judgeTrace, span_id: judgeSpan },
          judge_of: judgeTraceView.judge_of,
        },
      });
    if (path === `/traces/${traceID}`)
      return route.fulfill({ json: judgedTrace });
    if (path === `/traces/${judgeTrace}`)
      return route.fulfill({ json: judgeTraceView });
    if (path === "/evals/evaluators")
      return route.fulfill({
        json: {
          data: [
            evaluator("ev_helpful", "helpfulness"),
            evaluator("ev_grounded", "groundedness-with-a-long-evaluator-name"),
            evaluator("ev_tone", "tone"),
          ],
          health,
        },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return asked;
}

// openFilters shows a filter panel a narrow screen collapsed on apply.
async function openFilters(page) {
  const show = page.getByRole("button", { name: "Show filters" });
  if (await show.isVisible()) await show.click();
}

async function select(page, name) {
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
}

// overflow measures the page and every matching element against its box.
async function overflow(page, selector) {
  return page.evaluate((sel) => {
    const out = {
      page: document.documentElement.scrollWidth - window.innerWidth,
      items: [],
    };
    for (const el of document.querySelectorAll(sel)) {
      const parent = el.parentElement.getBoundingClientRect();
      const r = el.getBoundingClientRect();
      out.items.push({
        right: r.right - parent.right,
        inner: el.scrollWidth - el.clientWidth,
      });
    }
    return out;
  }, selector);
}

async function expectFits(page, selector, what) {
  const g = await overflow(page, selector);
  expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
  for (const item of g.items) {
    expect(item.right, `${what} leaves its box`).toBeLessThanOrEqual(0.5);
    expect(item.inner, `${what} overflows`).toBeLessThanOrEqual(0);
  }
}

for (const width of [1440, 390]) {
  test(`judge trace links both ways at ${width}px`, async ({ page }) => {
    await setup(page, width);
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    await page
      .getByRole("button", {
        name: `Open trace of request ${requestID}`,
        exact: true,
      })
      .click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    await expect(drawer).toBeVisible();
    await drawer.getByRole("treeitem").first().click();
    // The judged span names the judge run on its other side.
    const links = drawer.getByRole("region", { name: "Span links" });
    await expect(links.getByText("Evaluated by")).toBeVisible();
    await expect(
      links.getByRole("button", { name: "View judge trace" }),
    ).toBeVisible();
    // The result carries its judge cost and opens the judge trace.
    const list = drawer.getByRole("region", { name: "Evaluations" });
    await expect(list.getByText("Judge cost US$0.00011")).toBeVisible();
    await expectFits(page, ".evaluation-list li", "a result");
    await list
      .getByRole("button", { name: "View judge trace of helpfulness" })
      .click();
    await expect(
      drawer.getByRole("heading", {
        name: "judge helpfulness v3",
        exact: true,
        level: 2,
      }),
    ).toBeVisible();
    await expect(
      drawer.getByText("Judge trace", { exact: true }),
    ).toBeVisible();
    await expect(drawer.getByText("Origin: Evaluation traffic")).toBeVisible();
    const judgeOf = drawer.getByRole("region", { name: "Judge of" });
    await expect(judgeOf.getByText("helpfulness v3")).toBeVisible();
    await expect(
      judgeOf.getByRole("button", { name: "View evaluator" }),
    ).toBeVisible();
    // The judge span is selected and links to the span it evaluates.
    await expect(
      drawer.getByRole("region", { name: "Span links" }).getByText("Evaluates"),
    ).toBeVisible();
    await expectFits(page, ".trace-judge-of p", "the Judge of block");
    await expectFits(page, ".trace-links li", "a span link");
    const box = await drawer.boundingBox();
    expect(box.x + box.width).toBeLessThanOrEqual(width + 0.5);
    // And back to the evaluated trace.
    await judgeOf.getByRole("button", { name: "View evaluated trace" }).click();
    await expect(drawer.getByRole("region", { name: "Judge of" })).toHaveCount(
      0,
    );
    await expect(
      drawer.getByRole("region", { name: "Evaluations" }).getByText("Pass"),
    ).toBeVisible();
  });

  test(`request log origin tag and filter at ${width}px`, async ({ page }) => {
    const asked = await setup(page, width);
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    const tags = page.locator(".log-origin-tag");
    // The judge's own request and the helper call are tagged; app rows
    // carry none. The helper names its sub-kind and the request it was
    // made for.
    await expect(tags).toHaveCount(2);
    await expect(tags.filter({ hasText: "evaluation" })).toHaveCount(1);
    await expect(tags.filter({ hasText: "helper · guardrail" })).toHaveCount(1);
    await expectFits(page, ".log-origin-tag", "the origin tag");
    await expect(
      page.locator(".log-judge-of").filter({ hasText: "For " }),
    ).toHaveCount(1);
    // The judge row names what it judged, from one read of the page's
    // judge traces.
    const judgeOf = page.locator(".log-judge-of").filter({
      hasText: "Judge of",
    });
    await expect(judgeOf).toHaveCount(1);
    await expect(judgeOf).toContainText("Judge of");
    expect(
      asked.some(
        (x) =>
          x.path === "/evaluations" && x.query.judge_trace_id === judgeTrace,
      ),
    ).toBe(true);
    await expectFits(page, ".log-judge-of", "the Judge of line");
    await page.getByLabel("Origin", { exact: true }).selectOption("evaluation");
    await page.getByRole("button", { name: "Apply filters" }).click();
    await expect
      .poll(() =>
        asked.some(
          (x) => x.path === "/logs" && x.query.origin === "evaluation",
        ),
      )
      .toBe(true);
    await expect(page.locator(".log-origin-tag")).toHaveCount(1);
    await expect(
      page.getByRole("button", {
        name: `Open trace of request ${requestID}`,
        exact: true,
      }),
    ).toHaveCount(0);
    const g = await overflow(page, ".log-origin-tag");
    expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
    // A helper sub-kind is sent as origin=helper and helper_kind.
    await openFilters(page);
    await page
      .getByLabel("Origin", { exact: true })
      .selectOption("helper:guardrail");
    await page.getByRole("button", { name: "Apply filters" }).click();
    await expect
      .poll(() =>
        asked.some(
          (x) =>
            x.path === "/logs" &&
            x.query.origin === "helper" &&
            x.query.helper_kind === "guardrail",
        ),
      )
      .toBe(true);
    await expect(page.locator(".log-origin-tag")).toHaveText([
      "helper · guardrail",
    ]);
    await openFilters(page);
    await page.getByLabel("Origin", { exact: true }).selectOption("evaluation");
    await page.getByRole("button", { name: "Apply filters" }).click();
    await expect(page.locator(".log-origin-tag")).toHaveText(["evaluation"]);
    // Its journey says the same, with the way back to the judged request.
    await page.getByRole("row").filter({ hasText: "evaluation" }).click();
    const journey = page.getByRole("region", { name: "Request journey" });
    await expect(journey).toBeVisible();
    const judged = journey.getByLabel("Judge of", { exact: true });
    await expect(judged).toContainText("Evaluator helpfulness v3");
    await expect(
      judged.getByRole("button", { name: "Open evaluated request" }),
    ).toBeVisible();
    await expectFits(page, ".journey-judge-of", "the journey's Judge of");
  });

  test(`evaluator health and cost at ${width}px`, async ({ page }) => {
    await setup(page, width);
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Evals");
    await page.getByRole("tab", { name: /^Evaluators/ }).click();
    const list = page.getByLabel("Evaluator results", { exact: true });
    await expect(list.getByText("Healthy", { exact: true })).toBeVisible();
    await expect(list.getByText("Degraded · 6.7% errors")).toBeVisible();
    await expect(list.getByText("Blocked", { exact: true })).toBeVisible();
    await expect(
      list.locator('[title="judge model refused (404): model_not_found"]'),
    ).toBeVisible();
    await expect(
      list.getByText("cost US$0.0132", { exact: true }),
    ).toBeVisible();
    await expect(list.getByText("cost US$0.0031 (partial)")).toBeVisible();
    await expectFits(page, ".evaluator-health", "a health cell");
  });

  test(`requests and spend by origin at ${width}px`, async ({ page }) => {
    const asked = await setup(page, width);
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Usage");
    const byOrigin = page.getByRole("region", { name: "Requests by origin" });
    await expect(byOrigin.getByText("evaluation")).toBeVisible();
    await expect(byOrigin.getByText("8 calls")).toBeVisible();
    // The helper sub-kinds follow helper, counted in calls.
    await expect(byOrigin.getByText("m7 ai", { exact: true })).toBeVisible();
    await expect(byOrigin.locator(".origin-sub")).toHaveCount(2);
    await expectFits(
      page,
      '.analysis-status[aria-label="Requests by origin"] .analysis-status-grid > div',
      "an origin line",
    );
    await page
      .getByRole("tab", { name: "Cost estimates", exact: true })
      .click();
    const spend = page.getByRole("region", { name: "Spend by origin" });
    await expect(spend.getByText("US$0.00088")).toBeVisible();
    await expect(spend.getByText("US$0.000341")).toBeVisible();
    await expect(
      spend.getByText("8 calls · 1 without a known cost"),
    ).toBeVisible();
    await expect(spend.getByText("guardrail", { exact: true })).toBeVisible();
    await expect(spend.getByText("US$0.000033")).toBeVisible();
    await expect(spend.locator(".origin-sub")).toHaveCount(2);
    await expectFits(
      page,
      ".valuation-origin .analysis-status-grid > div",
      "a spend line",
    );
    // A long judge request ID stays inside its cell.
    await expect(
      page.locator(".valuation-events-title + .table-scroll tbody td"),
    ).toHaveCount(4);
    await expectFits(
      page,
      ".valuation-events-title + .table-scroll tbody td",
      "a captured estimate's cell",
    );
    // The origin filter reaches the report and the valuation.
    await page.getByLabel("Origin", { exact: true }).selectOption("evaluation");
    await page.getByRole("button", { name: "Apply analytics filters" }).click();
    await expect
      .poll(() =>
        ["/analytics", "/valuation"].every((p) =>
          asked.some((x) => x.path === p && x.query.origin === "evaluation"),
        ),
      )
      .toBe(true);
    await openFilters(page);
    await page
      .getByLabel("Origin", { exact: true })
      .selectOption("helper:ask_ai");
    await page.getByRole("button", { name: "Apply analytics filters" }).click();
    await expect
      .poll(() =>
        ["/analytics", "/valuation"].every((p) =>
          asked.some(
            (x) =>
              x.path === p &&
              x.query.origin === "helper" &&
              x.query.helper_kind === "ask_ai",
          ),
        ),
      )
      .toBe(true);
    const g = await overflow(page, ".analysis-status-grid");
    expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
  });
}
