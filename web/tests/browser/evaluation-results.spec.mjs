import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Evaluation results on the request log (chips under the request
// ID), in the trace drawer (an eval count on the judged span and the
// span's results, an ERROR result with its reason, an edited result with
// its history) and on the session card, at 1440 and 390 px, with no page
// or container overflow.

const requestID = fixtures.event.request_id;
const traceID = fixtures.event.trace_id;
const sessionID = "sess-checkout-42";
const at = (ms) => new Date(Date.parse(fixtures.event.at) + ms).toISOString();
const team = fixtures.event.team;

const results = [
  {
    id: "score_pass_helpfulness_0001",
    team_id: team,
    name: "helpfulness",
    data_type: "numeric",
    metric_type: "score",
    value: 0.92,
    source: "llm",
    scope: "span",
    target_type: "request",
    target_id: requestID,
    trace_id: traceID,
    span_id: "bbbbbbbbbbbbbbb1",
    request_id: requestID,
    session_id: sessionID,
    assessment: "pass",
    status: "ok",
    evaluator_id: "ev_helpful",
    evaluator_version: 3,
    valid: true,
    revision: 0,
    edited: false,
    created_by: "rule:r1",
    created_at: at(5000),
    reasoning_state: "reader_grant_required",
  },
  {
    id: "score_error_judge_timeout_0002",
    team_id: team,
    name: "groundedness-with-a-long-evaluator-name",
    data_type: "numeric",
    metric_type: "score",
    source: "llm",
    scope: "span",
    target_type: "request",
    target_id: requestID,
    trace_id: traceID,
    span_id: "bbbbbbbbbbbbbbb1",
    request_id: requestID,
    assessment: "none",
    status: "error",
    status_reason: "judge_failed",
    error: { type: "judge_failed", message: "judge model timed out after 30s" },
    evaluator_id: "ev_grounded",
    evaluator_version: 1,
    valid: true,
    revision: 0,
    edited: false,
    created_by: "rule:r2",
    created_at: at(6000),
  },
  {
    id: "score_human_tone_0003",
    team_id: team,
    name: "tone",
    data_type: "categorical",
    metric_type: "categorical",
    string_value: "good",
    value: 1,
    comment: "polite and to the point",
    source: "human",
    scope: "span",
    target_type: "request",
    target_id: requestID,
    trace_id: traceID,
    span_id: "bbbbbbbbbbbbbbb1",
    request_id: requestID,
    assessment: "fail",
    status: "ok",
    valid: true,
    revision: 2,
    edited: true,
    updated_by: "user_reviewer",
    updated_at: at(9000),
    created_by: "user_reviewer",
    created_at: at(7000),
  },
];
const sessionResult = {
  id: "score_feedback_csat_0004",
  team_id: team,
  name: "csat",
  data_type: "numeric",
  metric_type: "score",
  value: 4,
  source: "feedback",
  submitter: "end-user-7",
  scope: "session",
  target_type: "session",
  target_id: sessionID,
  session_id: sessionID,
  assessment: "none",
  status: "ok",
  valid: true,
  revision: 0,
  edited: false,
  created_by: "key:app",
  created_at: at(8000),
};

const base = {
  trace_id: traceID,
  trace_source: "gateway",
  request_id: requestID,
  origin: "app",
  written_at: at(2000),
};
const trace = {
  trace_id: traceID,
  spans: [
    {
      ...base,
      span_id: "bbbbbbbbbbbbbbb1",
      kind: "request",
      name: "POST /v1/chat/completions",
      started_at: at(0),
      duration_us: 412000,
      status: "ok",
      http_status: 200,
      cost_state: "known",
      cost_usd: "0.0001",
      attributes: {
        "gateway.evaluation.count": 3,
        "gateway.evaluation.fail_count": 1,
      },
      events: [
        {
          name: "gen_ai.evaluation.result",
          time: at(5000),
          attributes: { "gen_ai.evaluation.name": "helpfulness" },
        },
      ],
    },
    {
      ...base,
      span_id: "bbbbbbbbbbbbbbb2",
      parent_span_id: "bbbbbbbbbbbbbbb1",
      kind: "provider_attempt",
      name: "chat gpt-4o-mini",
      attempt: 1,
      started_at: at(2),
      duration_us: 400000,
      status: "ok",
      http_status: 200,
      cost_state: "known",
      cost_usd: "0.0001",
    },
  ],
  truncated: false,
  retained: false,
  valuation_shown: true,
  links: {},
  evaluations: results,
};
const revisions = [
  {
    evaluation_id: "score_human_tone_0003",
    revision: 0,
    string_value: "bad",
    assessment: "none",
    status: "ok",
    valid: true,
    edited_by: "user_reviewer",
    edited_at: at(8000),
    reason: "misread the reply",
  },
  {
    evaluation_id: "score_human_tone_0003",
    revision: 1,
    string_value: "neutral",
    assessment: "pass",
    status: "ok",
    valid: true,
    edited_by: "user_lead",
    edited_at: at(9000),
  },
];

async function setup(page, width) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    span_store: true,
    request_journey: true,
    request_logs: true,
    usage_analytics: true,
    session_tracking: true,
    evals: true,
    evaluation_results: true,
  });
  config.permissions = [...config.permissions, "evals:read"];
  const asked = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs")
      return route.fulfill({
        json: {
          items: [{ ...fixtures.event, session_id: sessionID }],
          has_more: false,
          next_offset: 0,
        },
      });
    if (path === "/evaluations") {
      asked.push(url.searchParams.get("request_id"));
      return route.fulfill({ json: { data: results, limit: 200 } });
    }
    if (path === "/evaluations/score_human_tone_0003/revisions")
      return route.fulfill({
        json: {
          evaluation_id: "score_human_tone_0003",
          revision: 2,
          data: revisions,
        },
      });
    if (path === `/traces/${traceID}`) return route.fulfill({ json: trace });
    if (path === `/requests/${requestID}/trace`)
      return route.fulfill({
        json: {
          request_id: requestID,
          trace_id: traceID,
          span_id: "bbbbbbbbbbbbbbb1",
          source: "database",
        },
      });
    if (path === `/sessions/${sessionID}`)
      return route.fulfill({
        json: {
          session_id: sessionID,
          requests: 1,
          errors: 0,
          first_at: at(0),
          last_at: at(412),
          duration_ms: 412,
          input_tokens: 120,
          output_tokens: 40,
          models: ["chat-default"],
          keys: 1,
          end_users: [],
          evaluations: [sessionResult, ...results],
        },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return asked;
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

// overflow measures the page and every chip or result row against its box.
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
        left: parent.left - r.left,
        inner: el.scrollWidth - el.clientWidth,
      });
    }
    return out;
  }, selector);
}

for (const width of [1440, 390]) {
  test(`evaluation chips on the request log at ${width}px`, async ({
    page,
  }) => {
    const asked = await setup(page, width);
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    const chips = page.getByLabel("Evaluation results").first();
    await expect(chips).toBeVisible();
    await expect(chips.getByText("ERROR")).toBeVisible();
    await expect(chips.getByText("edited")).toBeVisible();
    await expect(chips.getByText("0.92")).toBeVisible();
    // One read for every request on the page.
    expect(asked).toContain(requestID);
    const g = await overflow(page, ".evaluation-chips");
    expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
    for (const item of g.items) {
      expect(item.right, "chips leave their cell").toBeLessThanOrEqual(0.5);
    }
    const chipBoxes = await overflow(page, ".evaluation-chip");
    for (const item of chipBoxes.items)
      expect(item.right, "a chip leaves the chip row").toBeLessThanOrEqual(0.5);
  });

  test(`evaluation results in the trace drawer at ${width}px`, async ({
    page,
  }) => {
    await setup(page, width);
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    await page
      .getByRole("button", { name: `Open trace of request ${requestID}` })
      .click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    await expect(drawer).toBeVisible();
    const root = drawer.getByRole("treeitem").first();
    await expect(root.getByText("3 eval")).toBeVisible();
    await root.click();
    const list = drawer.getByRole("region", { name: "Evaluations" });
    await expect(list.getByText("helpfulness")).toBeVisible();
    await expect(list.getByText("Pass")).toBeVisible();
    // The error result is visible with its reason, never as a value.
    await expect(list.getByText("Error", { exact: true })).toBeVisible();
    await expect(
      list.getByText(/judge failed — judge model timed out/),
    ).toBeVisible();
    await expect(
      list.getByText(
        "Reasoning hidden: reading it needs the sent view of this team (content_sent:read).",
      ),
    ).toBeVisible();
    // The edited result opens its history.
    await list.getByRole("button", { name: "edited" }).click();
    const history = list.getByRole("list", { name: "Earlier values" });
    await expect(history.getByText("Revision 0:")).toBeVisible();
    await expect(history.getByText(/misread the reply/)).toBeVisible();
    // The evaluation event is not listed twice among the span events.
    await expect(
      drawer.getByRole("region", { name: "Span events" }),
    ).toHaveCount(0);
    const g = await overflow(page, ".evaluation-list li");
    expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
    for (const item of g.items) {
      expect(item.right, "a result leaves its list").toBeLessThanOrEqual(0.5);
      expect(item.inner, "a result overflows").toBeLessThanOrEqual(0);
    }
    const drawerBox = await drawer.boundingBox();
    expect(drawerBox.x + drawerBox.width).toBeLessThanOrEqual(width + 0.5);
  });

  test(`session evaluations at ${width}px`, async ({ page }) => {
    await setup(page, width);
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    const filters = page.locator("details.filter-panel, .filter-panel").first();
    if (
      await filters
        .locator("summary")
        .isVisible()
        .catch(() => false)
    ) {
      const open = await filters.evaluate(
        (el) => el.tagName !== "DETAILS" || el.open,
      );
      if (!open) await filters.locator("summary").click();
    }
    await page.getByLabel("Session", { exact: true }).fill(sessionID);
    await page.getByRole("button", { name: "Apply filters" }).click();
    const card = page.getByRole("region", { name: "Session summary" });
    await expect(card).toBeVisible();
    const list = card.getByRole("region", { name: "Session evaluations" });
    await expect(list.getByText("csat")).toBeVisible();
    await expect(list.getByText("by end-user-7")).toBeVisible();
    await expect(list.getByText("on the session")).toBeVisible();
    const g = await overflow(page, ".session-evaluations .evaluation-list li");
    expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
    for (const item of g.items)
      expect(
        item.right,
        "a session result leaves the card",
      ).toBeLessThanOrEqual(0.5);
  });
}
