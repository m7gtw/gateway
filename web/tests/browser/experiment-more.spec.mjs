import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import fs from "node:fs";
import { fixtures } from "./fixtures.mjs";

// The remote
// endpoints panel with its signing secret, New experiment executed by an
// endpoint, trials and sessions, the task and judge cost columns, the run's
// trials and sessions panels, two traces side by side and the comparison
// summary; at 1440 and 390 px with an overflow probe of the page and of
// each panel.

const team = fixtures.teams[0];
const SHOTS = process.env.CONSOLE_SHOTS || "";
async function shot(page, name, width) {
  if (!SHOTS) return;
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({
    path: `${SHOTS}/${name}-${width}.png`,
    fullPage: true,
  });
}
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
    expect(value, `overflow of ${name}`).toBe(0);
}

const cost = (usd, requests) => ({
  state: "known",
  known_usd: usd,
  requests,
  unvalued_requests: 0,
});
const aggs = (p) => ({
  helpful: { avg: p / 4, count: 4, passed: p, assessed: 4 },
});
const runs = [
  {
    id: "run_t",
    team_id: team.id,
    name: "trials and sessions",
    dataset_id: "ds_1",
    model: "chat-default",
    status: "completed",
    total: 6,
    done: 6,
    failed: 0,
    created_at: "2026-11-26T10:30:00Z",
    input_tokens: 60,
    output_tokens: 30,
    average_latency_ms: 310,
    score_aggregates: aggs(3),
    traced: true,
    trials: 2,
    sessions: true,
    metadata: { agent_eval_id: "aev_1" },
    cost: cost("0.0014", 14),
    task_cost: cost("0.0006", 6),
    judge_cost: cost("0.0008", 8),
  },
  {
    id: "run_r",
    team_id: team.id,
    name: "remote app",
    dataset_id: "ds_1",
    model: "remote:app",
    status: "completed",
    total: 3,
    done: 3,
    failed: 0,
    created_at: "2026-11-26T09:30:00Z",
    input_tokens: 0,
    output_tokens: 0,
    average_latency_ms: 120,
    score_aggregates: aggs(2),
    traced: true,
    trials: 1,
    cost: cost("0.0003", 3),
    task_cost: cost("0", 0),
    judge_cost: cost("0.0003", 3),
  },
];
// The agent evaluation of run_t: one target per metrics state.
const agentTarget = (label, metrics_state, extra = {}) => ({
  label,
  kind: "model",
  model: "chat-default",
  run_id: label === "settled" ? "run_t" : `run_${label}`,
  planned: 6,
  recorded: 6,
  passed: 6,
  failed: 0,
  errors: 0,
  missing: 0,
  pass_rate: 1,
  pass_at_k: 1,
  pass_all_k: 1,
  agent_cost: cost("0.0006", 6),
  judge_cost: cost("0.0008", 8),
  cost_per_success_usd: "0.000233",
  cost_per_success_state: "known",
  model_calls: 6,
  tool_calls: 0,
  latency: { mean_ms: 300, p50_ms: 300, p95_ms: 320 },
  failure_classes: {},
  pending_calls: 0,
  metrics_state,
  metrics_complete: metrics_state === "complete",
  ...extra,
});
const agentScorecard = {
  agent_eval: {
    id: "aev_1",
    name: "nightly",
    trials: 2,
    task_ids: ["a", "b", "c"],
  },
  scorecard: {
    targets: [
      agentTarget("settled", "complete"),
      agentTarget("writing", "pending", {
        pending_calls: 2,
        model_calls: 4,
        cost_per_success_state: "partial",
      }),
      agentTarget("short", "incomplete", { recorded: 5, missing: 1 }),
      agentTarget("unproven", "unverified"),
    ],
    recommended: "settled",
    recommended_reason:
      "lowest cost per success within five points of the best pass rate",
  },
};
const span = (id, name, kind, ms) => ({
  span_id: id,
  name,
  kind,
  duration_us: ms * 1000,
  status: "ok",
  input_tokens: 10,
  output_tokens: 5,
});
const traces = {
  ["a".repeat(32)]: {
    trace_id: "a".repeat(32),
    spans: [
      span("1", "experiment item b1", "app", 400),
      span("2", "guardrail", "guardrail", 20),
      span("3", "chat-default", "llm", 300),
      span("4", "judge helpful", "evaluator", 50),
    ],
    evaluations: [{ id: "e1", name: "helpful", value: 1, assessment: "pass" }],
  },
  ["b".repeat(32)]: {
    trace_id: "b".repeat(32),
    spans: [
      span("5", "experiment item b1", "app", 200),
      span("6", "remote app", "app", 150),
      span("7", "judge helpful", "evaluator", 40),
    ],
    evaluations: [{ id: "e2", name: "helpful", value: 0, assessment: "fail" }],
  },
};
const cmpRun = (r) => ({
  ...r,
  completed: r.done,
  scores: {
    helpful: {
      data_type: "boolean",
      count: 4,
      avg: 0.5,
      passed: 2,
      assessed: 4,
    },
  },
});
const comparison = {
  baseline: "run_t",
  runs: [cmpRun(runs[0]), cmpRun(runs[1])],
  same_items: true,
  total_items: 1,
  items: [
    {
      item_id: "b1:t1",
      input: "Capital of France?",
      expected_output: "Paris",
      item_differs: false,
      regressed: true,
      changed: false,
      runs: {
        run_t: {
          status: "completed",
          output: "Paris",
          latency_ms: 300,
          trace_id: "a".repeat(32),
          scores: {},
        },
        run_r: {
          status: "completed",
          output: "remote answer",
          latency_ms: 120,
          trace_id: "b".repeat(32),
          scores: {},
        },
      },
    },
  ],
};

async function mock(page, width) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    evals: true,
    evaluation_results: true,
    evaluation_tracing: true,
    experiment_traces: true,
    remote_experiments: true,
    experiment_summaries: true,
    span_store: true,
    trace_explorer: true,
    usage_valuation: true,
  });
  config.permissions = [
    ...new Set([
      ...config.permissions,
      "evals:read",
      "evals:manage",
      "analytics:read",
      "logs:read",
    ]),
  ];
  const calls = [];
  const endpoints = [];
  let summaryModel = "";
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname.replace("/api/v1/admin", "");
    const body = JSON.parse(req.postData() || "{}");
    calls.push({ path: p, method: req.method(), body });
    if (p === "/evals/remote-endpoints" && req.method() === "POST") {
      const ep = {
        id: "rep_1",
        team_id: body.team_id,
        name: body.name,
        url: body.url,
        mode: body.mode,
        batch_size: body.batch_size,
        timeout_ms: body.timeout_ms,
        max_retries: 2,
        concurrency: body.concurrency,
        version: 1,
      };
      endpoints.push(ep);
      return route.fulfill({
        status: 201,
        json: { endpoint: ep, signing_secret: "whsec_" + "0".repeat(48) },
      });
    }
    if (p === "/evals/runs" && req.method() === "POST")
      return route.fulfill({
        status: 201,
        json: {
          ...runs[1],
          id: "run_new",
          name: body.name || "new",
          total: 3,
          run_token: "rrt_" + "1".repeat(48),
        },
      });
    if (p === `/evals/summary-settings/${team.id}` && req.method() === "PUT") {
      summaryModel = body.model;
      return route.fulfill({ json: { team_id: team.id, model: body.model } });
    }
    if (p === "/evals/compare-summary") {
      if (!summaryModel)
        return route.fulfill({
          status: 409,
          json: {
            error: {
              type: "summary_not_configured",
              message:
                "Choose the team's summary alias first; there is no default",
            },
          },
        });
      return route.fulfill({
        json: body.dry_run
          ? {
              model: summaryModel,
              estimate: { input_tokens: 412, max_usd: "0.00041" },
            }
          : {
              model: summaryModel,
              summary:
                "The remote app regressed helpful on one item against the baseline.",
              request_id: "req_sum",
            },
      });
    }
    if (req.method() !== "GET") return route.fulfill({ json: {} });
    let data = { data: [], items: [] };
    if (p === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (p === "/config") data = config;
    else if (p === "/teams") data = { data: fixtures.teams };
    else if (p === "/evals/runs") data = { data: runs };
    else if (p === "/evals/mentions") data = { data: [], unread: 0 };
    else if (p === "/evals/remote-endpoints")
      data = {
        data: endpoints,
        bounds: {
          timeout_ms: 30000,
          max_timeout_ms: 120000,
          max_retries: 2,
          max_concurrency: 8,
          max_batch_items: 20,
          callback_wait: "10m",
        },
      };
    else if (p === "/evals/evaluators")
      data = {
        data: [
          {
            id: "ev_1",
            team_id: team.id,
            name: "helpful",
            judge_model: "chat-default",
            prompt: "Judge {{output}}",
            output: { data_type: "boolean" },
            version: 1,
          },
        ],
      };
    else if (p === "/evals/datasets")
      data = {
        data: [
          {
            id: "ds_1",
            team_id: team.id,
            name: "turns",
            item_count: 3,
            created_at: "2026-11-26T08:00:00Z",
          },
        ],
      };
    else if (p === "/evals/runs/run_t")
      data = {
        run: runs[0],
        items: ["a2:t1", "a1:t1", "b1:t1"].map((id) => ({
          item_id: id,
          status: "completed",
          input: "x",
          output: "y",
          latency_ms: 300,
          session_id: id.startsWith("a") ? "s1:t1" : "",
          trial: 1,
          trace_id: "a".repeat(32),
          task_cost: cost("0.0001", 1),
          judge_cost: cost("0.0001", 1),
          scores: [],
        })),
      };
    else if (p === "/evals/runs/run_t/trials")
      data = {
        trials: 2,
        items: [
          {
            item_id: "b1-with-a-rather-long-item-identifier",
            trials: 2,
            evaluators: {
              helpful: {
                mean: 0.5,
                stddev: 0.5,
                passed: 1,
                assessed: 2,
                pass_at_k: true,
                pass_all_k: false,
              },
            },
          },
        ],
        evaluators: { helpful: { items: 1, pass_at_k: 1, pass_all_k: 0 } },
      };
    else if (p === "/evals/agent-evals/aev_1") data = agentScorecard;
    else if (p === "/evals/runs/run_t/sessions")
      data = {
        sessions: [
          {
            session_id: "s1:t1",
            items: ["a2:t1", "a1:t1"],
            completed: 2,
            results: [
              {
                id: "r1",
                name: "helpful",
                value: 1,
                assessment: "pass",
                status: "ok",
              },
            ],
          },
        ],
      };
    else if (p === "/evals/compare") data = comparison;
    else if (p.startsWith("/traces/")) data = traces[p.split("/")[2]];
    else if (p === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  return calls;
}

async function openEvals(page) {
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Evals", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Evals");
}

for (const width of [1440, 390]) {
  test(`remote endpoints and an experiment executed by one at ${width}px`, async ({
    page,
  }) => {
    const calls = await mock(page, width);
    await openEvals(page);
    await page.getByText("Remote endpoints", { exact: true }).click();
    const panel = page.getByLabel("Remote endpoints", { exact: true });
    await expect(panel.getByText("No remote endpoint yet.")).toBeVisible();
    await panel.getByRole("button", { name: "New endpoint" }).click();
    const endpoint = formDialog(page, "New remote endpoint");
    await endpoint.getByLabel("Name").fill("app");
    await endpoint
      .getByLabel("URL (https)")
      .fill("https://app.example.com/eval");
    await endpoint.getByLabel("Mode").selectOption("callback");
    await endpoint.getByRole("button", { name: "Create endpoint" }).click();
    await expect(panel.getByLabel("Signing secret")).toContainText("whsec_");
    await expect(panel.getByText("https://app.example.com/eval")).toBeVisible();
    await shot(page, "remote-endpoints", width);
    expectNoOverflow(await overflow(page, [".settings-list"]));
    await page.getByRole("button", { name: "Close remote endpoints" }).click();

    await page.getByRole("button", { name: "New experiment" }).click();
    const form = formDialog(page, "New experiment");
    await form.getByLabel("Trials per item").fill("3");
    await form.getByLabel("Run sessions as conversations").check();
    await form.getByLabel("Judge sessions with helpful").check();
    await form.getByLabel("Executed by").selectOption("rep_1");
    // A remote run takes no sessions: its endpoint keeps the conversation.
    await expect(form.getByLabel("Run sessions as conversations")).toHaveCount(
      0,
    );
    await shot(page, "new-remote-experiment", width);
    expectNoOverflow(await overflow(page, [".experiment-review"]));
    await form.getByRole("button", { name: "Start" }).click();
    await expect(page.getByLabel("Run token")).toContainText("rrt_");
    const sent = calls.find(
      (c) => c.method === "POST" && c.path === "/evals/runs",
    ).body;
    expect(sent.remote_endpoint_id).toBe("rep_1");
    expect(sent.trials).toBe(3);
    expect(sent.sessions).toBeUndefined();
    expect(sent.session_evaluator_ids).toBeUndefined();
  });

  test(`cost split, trials and sessions of a run at ${width}px`, async ({
    page,
  }) => {
    await mock(page, width);
    await openEvals(page);
    const list = page.getByLabel("Experiment results", { exact: true });
    await expect(list.getByLabel(`Task cost of ${runs[0].name}`)).toContainText(
      "$0.0006",
    );
    await expect(
      list.getByLabel(`Judge cost of ${runs[0].name}`),
    ).toContainText("$0.0008");
    await page.getByRole("button", { name: `Manage ${runs[0].name}` }).click();
    await page
      .getByRole("button", { name: `Open run ${runs[0].name}` })
      .click();
    const detail = page.getByLabel("Run detail");
    await expect(detail.getByLabel("Run cost split")).toContainText("Task");
    const trials = detail.getByLabel("Trials", { exact: true });
    await expect(trials).toContainText("2 trials per item");
    await expect(trials).toContainText("mean 0.50 ± 0.50");
    const sessions = detail.getByLabel("Sessions", { exact: true });
    await expect(sessions).toContainText("a2:t1 → a1:t1");
    await expect(sessions).toContainText("helpful: 1 (pass)");
    // The agent evaluation's scorecard names each target's metrics state.
    const card = detail.getByLabel("Agent evaluation scorecard");
    await expect(card.getByLabel("Metrics of settled")).toHaveText("Complete");
    await expect(card.getByLabel("Metrics of writing")).toHaveText(
      "Pending: 2 calls not in the ledger yet",
    );
    await expect(card.getByLabel("Metrics of short")).toHaveText(
      "Incomplete: 1 trial missing",
    );
    await expect(card.getByLabel("Metrics of unproven")).toHaveText(
      "Unverified: durable usage is off",
    );
    await expect(card.getByLabel("Metrics of unproven")).toHaveAttribute(
      "title",
      /durable_usage off/,
    );
    await expect(card).not.toContainText("metrics incomplete");
    expectNoOverflow(await overflow(page, [".run-trials"]));
    await shot(page, "run-trials-sessions", width);
    expectNoOverflow(
      await overflow(page, [".run-trials", ".run-sessions", ".run-cost"]),
    );
  });

  test(`two traces side by side and the comparison summary at ${width}px`, async ({
    page,
  }) => {
    const calls = await mock(page, width);
    await openEvals(page);
    const list = page.getByLabel("Experiment results", { exact: true });
    await list.getByLabel(`Select run ${runs[0].name} for comparison`).check();
    await list.getByLabel(`Select run ${runs[1].name} for comparison`).check();
    await page
      .getByRole("button", { name: /^Compare/ })
      .first()
      .click();
    const cmp = page.getByLabel("Run comparison");
    await cmp
      .getByRole("button", { name: "Compare the traces of b1:t1" })
      .click();
    const side = page.getByLabel("Traces side by side", { exact: true });
    const rows = side.getByLabel("Aligned spans").locator("tbody tr");
    // LCS alignment: the item root and the judge pair; the guardrail, the
    // model call and the remote span stay on their sides.
    await expect(rows).toHaveCount(6);
    await expect(rows.nth(0)).toContainText("400 ms");
    await expect(rows.nth(0)).toContainText("200 ms");
    await expect(side).toContainText("helpful: 1 (pass)");
    await expect(side).toContainText("helpful: 0 (fail)");
    await shot(page, "traces-side-by-side", width);
    expectNoOverflow(await overflow(page, [".trace-side-by-side"]));

    const summary = cmp.getByLabel("Comparison summary");
    await summary
      .getByRole("button", { name: "Summarize the comparison" })
      .click();
    await expect(summary).toContainText("no summary alias");
    await summary.getByLabel("Summary alias").selectOption("chat-default");
    await summary.getByRole("button", { name: "Use for this team" }).click();
    await expect(summary).toContainText("about 412 input tokens");
    await summary.getByRole("button", { name: "Generate summary" }).click();
    await expect(summary.getByLabel("Summary")).toContainText(
      "regressed helpful",
    );
    await shot(page, "compare-summary", width);
    expectNoOverflow(await overflow(page, [".compare-summary"]));
    expect(
      calls.filter((c) => c.path === "/evals/compare-summary").length,
    ).toBe(3);
  });
}
