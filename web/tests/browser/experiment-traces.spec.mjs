import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import fs from "node:fs";
import { openFold, fixtures } from "./fixtures.mjs";

// The dataset's version
// history, diff and item history, the experiments list's evaluator
// columns, judging past runs again with an estimate, the dataset version
// picker and review, the suites and their verdicts, the trace's experiment
// box and the span mapping of Add to dataset; at 1440 and 390 px with an
// overflow probe of the page and of each panel.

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

const versions = [
  {
    version: 3,
    at: "2026-11-25T10:00:00.000003Z",
    added: 0,
    changed: 1,
    removed: 0,
    items: 2,
    actor: "admin",
    source: "manual",
    note: "fix the answer of fr with a rather long note for the narrow screen",
  },
  {
    version: 2,
    at: "2026-11-25T09:00:00.000002Z",
    added: 1,
    changed: 0,
    removed: 0,
    items: 2,
    actor: "admin",
    source: "span",
  },
  {
    version: 1,
    at: "2026-11-25T08:00:00.000001Z",
    added: 1,
    changed: 0,
    removed: 0,
    items: 1,
    source: "csv",
  },
];
const items = [
  {
    id: "fr",
    input: "Capital of France?",
    expected_output: "Paris",
    metadata: { region: "eu", difficulty: "easy" },
    valid_from: versions[0].at,
    source: "manual",
    created_by: "admin",
  },
  {
    id: "span-0123456789abcdef",
    input: { messages: [{ role: "user", content: "Where is the order?" }] },
    expected_output: "It ships today",
    metadata: { region: "us" },
    valid_from: versions[1].at,
    source: "span",
    source_trace_id: "a".repeat(32),
    source_span_id: "0123456789abcdef",
    created_by: "admin",
  },
];
const aggs = (p, a) => ({
  "helpfulness-with-a-long-evaluator-name": {
    avg: 0.75,
    count: 4,
    passed: p,
    assessed: a,
  },
  topic: { avg: null, count: 4, labels: { billing: 1, support: 3 } },
});
const runs = [
  {
    id: "run_b",
    team_id: team.id,
    name: "capitals · 2026-11-25 10:30:00",
    dataset_id: "ds_1",
    model: "chat-default",
    status: "completed",
    total: 4,
    done: 3,
    failed: 1,
    created_at: "2026-11-25T10:30:00Z",
    input_tokens: 40,
    output_tokens: 20,
    average_latency_ms: 320,
    score_aggregates: aggs(3, 4),
    traced: true,
    dataset_as_of: versions[0].at,
    evaluators: [
      {
        id: "ev_1",
        name: "helpfulness-with-a-long-evaluator-name",
        version: 2,
      },
    ],
  },
  {
    id: "run_a",
    team_id: team.id,
    name: "baseline",
    dataset_id: "ds_1",
    model: "chat-default",
    status: "completed",
    total: 4,
    done: 4,
    failed: 0,
    created_at: "2026-11-25T09:30:00Z",
    input_tokens: 40,
    output_tokens: 20,
    average_latency_ms: 300,
    score_aggregates: aggs(2, 4),
    traced: true,
    dataset_as_of: versions[1].at,
  },
];
const suite = {
  id: "suite_1",
  team_id: team.id,
  name: "release gate",
  dataset_id: "ds_1",
  model: "chat-default",
  judge_model: "chat-default",
  assertions: [
    { name: "helpful", evaluator_id: "ev_1" },
    { name: "short", text: "The answer is one sentence" },
  ],
  runs_per_item: 3,
  pass_threshold: 2,
  min_pass_rate: 0.9,
  version: 2,
  updated_at: "2026-11-25T10:00:00Z",
};
const verdict = {
  run_id: "run_s",
  suite_id: "suite_1",
  verdict: "failed",
  exit_code: 1,
  items: 5,
  passed_items: 4,
  pass_rate: 0.8,
  min_pass_rate: 0.9,
  assertions: [
    { name: "helpful", passed: 14, judged: 15, pass_rate: 0.93 },
    { name: "short", passed: 15, judged: 15, pass_rate: 1 },
  ],
  failed_items: [
    {
      item_id: "flaky-item-with-a-long-identifier",
      trials: 3,
      passed_trials: 1,
      pass_threshold: 2,
      failing: ["names a city"],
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
    regression_suites: true,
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
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname.replace("/api/v1/admin", "");
    calls.push({ path: p, method: req.method(), body: req.postData() });
    if (p.endsWith("/evaluations") && req.method() === "POST") {
      const body = JSON.parse(req.postData() || "{}");
      if (body.dry_run)
        return route.fulfill({
          json: {
            run_id: p.split("/")[3],
            estimate: {
              items: 3,
              judge_calls: 3,
              code_checks: 0,
              estimated_usd: "0.00033",
              state: "known",
              evaluators: [],
            },
          },
        });
      return route.fulfill({
        status: 201,
        json: { evaluation: { id: "reval_1" }, estimate: {} },
      });
    }
    if (
      p === "/evals/runs" &&
      req.method() === "POST" &&
      JSON.parse(req.postData() || "{}").dry_run
    )
      return route.fulfill({
        json: {
          items: 2,
          valid: 1,
          invalid: [
            { item_id: "fr", error: "prompt variable question is missing" },
          ],
          judge_estimate: {
            estimated_usd: "0.00022",
            state: "known",
            judge_calls: 1,
          },
        },
      });
    if (req.method() !== "GET")
      return route.fulfill({ json: { name: "release gate · now" } });
    let data = { data: [], items: [] };
    if (p === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (p === "/config") data = config;
    else if (p === "/teams") data = { data: fixtures.teams };
    else if (p === "/evals/runs") data = { data: runs };
    else if (p === "/evals/mentions") data = { data: [], unread: 0 };
    else if (p === "/evals/evaluators")
      data = {
        data: [
          {
            id: "ev_1",
            team_id: team.id,
            name: "helpfulness-with-a-long-evaluator-name",
            judge_model: "chat-default",
            prompt: "Judge {{output}}",
            output: { data_type: "boolean" },
            version: 2,
          },
        ],
      };
    else if (p === "/evals/datasets")
      data = {
        data: [
          {
            id: "ds_1",
            team_id: team.id,
            name: "capitals",
            item_count: 2,
            created_at: "2026-11-25T08:00:00Z",
          },
        ],
        stats: {
          ds_1: {
            versions: 3,
            experiments: 2,
            last_run_id: "run_b",
            last_run_name: runs[0].name,
            last_run_at: runs[0].created_at,
          },
        },
      };
    else if (p === "/evals/datasets/ds_1")
      data = {
        dataset: {
          id: "ds_1",
          team_id: team.id,
          name: "capitals",
          item_count: 2,
          created_at: "2026-11-25T08:00:00Z",
        },
        items: url.searchParams.get("as_of") ? items.slice(1) : items,
      };
    else if (p === "/evals/datasets/ds_1/versions")
      data = { dataset_id: "ds_1", versions, total: 3 };
    else if (p === "/evals/datasets/ds_1/diff")
      data = {
        changes: [
          {
            item_id: "fr",
            change: "changed",
            fields: ["expected_output"],
            before: { ...items[0], expected_output: "city of light" },
            after: items[0],
          },
        ],
        summary: { added: 0, changed: 1, removed: 0 },
      };
    else if (p === "/evals/datasets/ds_1/items/fr/history")
      data = {
        versions: [
          items[0],
          {
            ...items[0],
            expected_output: "city of light",
            valid_from: versions[2].at,
            valid_to: versions[0].at,
            source: "csv",
          },
        ],
        runs: [
          {
            run_id: "run_b",
            run_name: runs[0].name,
            status: "completed",
            item_status: "completed",
            trace_id: "b".repeat(32),
            item_version: versions[0].at,
            created_at: runs[0].created_at,
          },
        ],
      };
    else if (p === "/evals/runs/run_b")
      data = {
        run: runs[0],
        items: [
          {
            item_id: "fr",
            status: "completed",
            input: "Capital of France?",
            expected_output: "Paris",
            output: "Paris",
            latency_ms: 300,
            request_id: "eval.run_b.fr",
            trace_id: "b".repeat(32),
            span_id: "1".repeat(16),
            item_version: versions[0].at,
            scores: [],
          },
        ],
      };
    else if (p === "/evals/suites") data = { data: [suite] };
    else if (p === "/evals/suites/suite_1")
      data = {
        suite,
        runs: [
          {
            id: "run_s",
            name: "release gate · 2026-11-25 11:00:00",
            status: "completed",
            created_at: "2026-11-25T11:00:00Z",
            verdict,
          },
        ],
      };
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
  test(`dataset versions, diff and item history at ${width}px`, async ({
    page,
  }) => {
    await mock(page, width);
    await openEvals(page);
    await page.getByRole("tab", { name: /Datasets/ }).click();
    const list = page.getByLabel("Dataset results", { exact: true });
    await expect(list.getByText("3", { exact: true }).first()).toBeVisible();
    await list
      .getByRole("button", { name: "Manage capitals", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Open dataset capitals", exact: true })
      .click();
    const panel = page.getByLabel("Dataset items", { exact: true });
    await expect(panel.getByText("v3 latest")).toBeVisible();
    await expect(
      panel.getByRole("link", { name: "Source span" }),
    ).toHaveAttribute(
      "href",
      `#/traces/${"a".repeat(32)}?span=0123456789abcdef`,
    );
    await panel.getByLabel("Search items").fill("metadata.region:eu");
    await expect(panel.locator(".evals-item")).toHaveCount(1);
    await panel.getByLabel("Search items").fill("");
    await panel.getByRole("button", { name: "Version history" }).click();
    const history = page.getByLabel("Version history", { exact: true });
    await expect(
      history.getByLabel("Version 3", { exact: true }),
    ).toContainText("+0 ~1 −0");
    await expect(
      history.getByLabel("Version 3", { exact: true }),
    ).toContainText("fix the answer of fr");
    await history
      .getByRole("button", { name: "Compare version 3 with version 2" })
      .click();
    const diff = page.getByLabel("Version diff");
    await expect(diff).toContainText("fr · changed (expected_output)");
    await expect(diff.locator("del")).toHaveText(
      '"city of light"'.replaceAll('"', ""),
    );
    await shot(page, "dataset-history", width);
    expectNoOverflow(
      await overflow(page, [
        ".dataset-history",
        ".dataset-diff",
        ".evals-items",
      ]),
    );
    await history
      .getByLabel("Version 2")
      .getByRole("button", { name: "View items" })
      .click();
    await expect(panel.getByText(/as of/)).toBeVisible();
    await panel.getByRole("button", { name: "Back to latest" }).click();
    await panel.getByRole("button", { name: "History of fr" }).click();
    const item = page.getByLabel("Item fr", { exact: true });
    await expect(
      item.getByRole("button", { name: "Restore this version" }),
    ).toBeVisible();
    await expect(item.getByRole("link", { name: "Trace" })).toHaveAttribute(
      "href",
      `#/traces/${"b".repeat(32)}`,
    );
    await shot(page, "dataset-item", width);
    expectNoOverflow(await overflow(page, [".dataset-item-page"]));
  });

  test(`experiments: evaluator columns, run evaluator estimate, version picker at ${width}px`, async ({
    page,
  }) => {
    const calls = await mock(page, width);
    await openEvals(page);
    const list = page.getByLabel("Experiment results", { exact: true });
    await openFold(page, "Experiment trends");
    const chart = page.getByLabel("Chart across experiments");
    await expect(chart.getByRole("img")).toBeVisible();
    await chart.getByLabel("Chart metric").selectOption("topic");
    await expect(chart.getByLabel("Legend")).toContainText("billing");
    expectNoOverflow(await overflow(page, [".experiments-trend"]));
    // The evaluator's name exactly as defined, and its pass rate.
    await expect(
      list.getByLabel(
        `helpfulness-with-a-long-evaluator-name of ${runs[0].name}`,
      ),
    ).toHaveText("75% pass (3/4)");
    await expect(list.getByLabel(`Items of ${runs[0].name}`)).toContainText(
      "1 errors",
    );
    await list.getByLabel(`Select run ${runs[0].name} for comparison`).check();
    await list.getByLabel("Select run baseline for comparison").check();
    await page.getByRole("button", { name: "Run evaluator (2)" }).click();
    const dialog = page.getByRole("dialog", { name: "Run evaluator" });
    await dialog
      .getByLabel("Evaluate with helpfulness-with-a-long-evaluator-name")
      .check();
    await dialog.getByRole("button", { name: "Estimate" }).click();
    await expect(dialog.getByLabel("Cost estimate")).toContainText(
      "6 items, 6 judge calls · about $0.000660",
    );
    await shot(page, "run-evaluator", width);
    expectNoOverflow(await overflow(page, [".traces-dialog"]));
    await dialog
      .getByRole("button", { name: "Run evaluation with 1 evaluator" })
      .click();
    await expect
      .poll(
        () =>
          calls.filter(
            (c) =>
              c.method === "POST" &&
              c.path.endsWith("/evaluations") &&
              !JSON.parse(c.body).dry_run,
          ).length,
      )
      .toBe(2);
    // The run detail links each item to its trace and the run to Traces.
    await page.getByRole("button", { name: `Manage ${runs[0].name}` }).click();
    await page
      .getByRole("button", { name: `Open run ${runs[0].name}` })
      .click();
    const detail = page.getByLabel("Run detail");
    await expect(
      detail.getByRole("link", { name: "Trace of item fr" }),
    ).toHaveAttribute(
      "href",
      `#/traces/${"b".repeat(32)}?span=${"1".repeat(16)}`,
    );
    await expect(
      detail.getByRole("link", { name: "Traces of this run" }),
    ).toHaveAttribute("href", /request_id%3A%22eval\.run_b\.%22\*/);
    await expect(detail).toContainText(
      "helpfulness-with-a-long-evaluator-name v2",
    );
    expectNoOverflow(await overflow(page, [".run-trace-actions"]));
    // New experiment: a version of the dataset, and the review.
    await page.getByRole("button", { name: "New experiment" }).click();
    const form = formDialog(page, "New experiment");
    await form.getByLabel("Dataset version").selectOption(versions[1].at);
    await form.getByRole("button", { name: "Check items" }).click();
    await expect(form.getByLabel("Item check")).toContainText(
      "1/2 items match the prompt variables",
    );
    await expect(form.getByLabel("Item check")).toContainText(
      "fr prompt variable question is missing",
    );
    await expect(form.getByLabel("Review")).toContainText("v2 (2 items)");
    await shot(page, "new-experiment", width);
    expectNoOverflow(await overflow(page, [".experiment-review"]));
    await form.getByRole("button", { name: "Start" }).click();
    await expect
      .poll(
        () =>
          calls.find((c) => c.method === "POST" && c.path === "/evals/runs")
            ?.body,
      )
      .toContain(`"dataset_as_of":"${versions[1].at}"`);
  });

  test(`suites and their verdicts at ${width}px`, async ({ page }) => {
    await mock(page, width);
    await openEvals(page);
    await page.getByRole("tab", { name: /Suites/ }).click();
    await page
      .getByRole("button", { name: "Manage release gate", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Open suite release gate", exact: true })
      .click();
    const runsPanel = page.getByLabel("Suite runs");
    await expect(runsPanel).toContainText("failed · exit 1");
    await expect(runsPanel).toContainText("4/5 items passed (80%, needs 90%)");
    await expect(runsPanel).toContainText(
      "flaky-item-with-a-long-identifier: 1/3 trials (needs 2)",
    );
    await shot(page, "suites", width);
    expectNoOverflow(await overflow(page, [".suite-run"]));
    await page.getByRole("button", { name: "New suite" }).click();
    const form = formDialog(page, /^(New|Edit) suite$/);
    await form.getByRole("button", { name: "Add sentence assertion" }).click();
    await expect(form.getByLabel("Assertion 1 sentence")).toBeVisible();
    expectNoOverflow(await overflow(page, [".suite-assertion"]));
  });
}
