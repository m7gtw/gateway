import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Run comparison, evaluator templates and score analytics.
const team = fixtures.teams[0];
const run = (id, name, dataset_id, avg, created_at) => ({
  id,
  team_id: team.id,
  name,
  dataset_id,
  model: "chat-default",
  status: "completed",
  total: 2,
  done: 2,
  failed: 0,
  created_at,
  input_tokens: 100,
  output_tokens: 40,
  average_latency_ms: 500,
  score_aggregates: { correct: { avg, count: 2 } },
});
const runs = [
  run("run_b", "fun-fact", "ds_1", 0.5, "2026-10-26T04:00:00Z"),
  run("run_a", "city-only", "ds_1", 1, "2026-10-26T03:00:00Z"),
  run("run_c", "other-data", "ds_2", 1, "2026-10-26T05:00:00Z"),
];
const summary = (r, extra = {}) => ({
  ...r,
  completed: 2,
  p50_latency_ms: 400,
  p95_latency_ms: 900,
  scores: {
    correct: {
      data_type: "boolean",
      count: 2,
      avg: r.id === "run_a" ? 1 : 0.5,
    },
  },
  ...extra,
});
const cell = (output, value, delta) => ({
  status: "completed",
  output,
  latency_ms: 450,
  scores: {
    correct: { data_type: "boolean", value, comment: "judge says so" },
  },
  ...(delta === undefined ? {} : { delta: { correct: delta } }),
});
const items = [
  {
    item_id: "de",
    input: "Capital of Germany?",
    expected_output: "Berlin",
    item_differs: false,
    regressed: true,
    changed: true,
    runs: {
      run_a: cell("Berlin", 1),
      run_b: cell("Munich, home of beer", 0, -1),
    },
  },
  {
    item_id: "fr",
    input: "Capital of France?",
    expected_output: "Paris",
    item_differs: true,
    regressed: false,
    changed: false,
    runs: { run_a: cell("Paris", 1), run_b: cell("Paris", 1, 0) },
  },
];

async function mock(page, { manage = true, live = false } = {}) {
  const calls = [];
  const config = structuredClone(fixtures.config);
  config.features.evals = true;
  if (live) config.features.eval_capture = true;
  config.permissions = [
    ...(config.permissions || []),
    "evals:read",
    ...(manage
      ? ["evals:manage", "review_queues:manage", "reviews:annotate"]
      : []),
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    calls.push({
      method: req.method(),
      path,
      query: Object.fromEntries(url.searchParams),
      body: req.postData() ? req.postDataJSON() : null,
    });
    if (path.endsWith("/backfill"))
      return route.fulfill({ json: { scanned: 12, matched: 4, queued: 3 } });
    if (req.method() !== "GET")
      return route.fulfill({
        json: { id: "ev_new", name: "tone", version: 1 },
      });
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/evals/runs") data = { data: runs };
    else if (live && path === "/evals/evaluators")
      data = {
        data: [
          {
            id: "ev_live",
            team_id: team.id,
            name: "correct",
            judge_model: "gpt-4o-mini",
            prompt: "Is {{output}} correct?",
            output: { data_type: "boolean" },
            version: 1,
          },
        ],
      };
    else if (live && path === "/evals/rules/rule_1/jobs")
      data = {
        data: [
          {
            id: 9,
            request_id: "req-9",
            status: "failed",
            attempts: 3,
            created_at: "2026-10-27T10:00:00Z",
            next_at: "2026-10-27T10:00:00Z",
            error: "judge model refused (403): model_not_allowed",
          },
          {
            id: 8,
            request_id: "req-8",
            status: "done",
            attempts: 1,
            created_at: "2026-10-27T09:00:00Z",
            next_at: "2026-10-27T09:00:00Z",
            value: 1,
            explanation: "names Paris",
          },
        ],
      };
    else if (live && path === "/evals/rules")
      data = {
        data: [
          {
            id: "rule_1",
            team_id: team.id,
            name: "prod-support",
            evaluator_id: "ev_live",
            sample_rate: 0.5,
            models: ["gpt-4o-mini"],
            filter: {
              tags: { env: "prod", app: "*" },
              session_required: true,
            },
            status: "active",
            pending_jobs: 0,
            done_jobs: 3,
            failed_jobs: 0,
          },
          {
            id: "rule_2",
            team_id: team.id,
            name: "everything",
            evaluator_id: "ev_live",
            sample_rate: 1,
            models: [],
            filter: {},
            status: "active",
            pending_jobs: 0,
            done_jobs: 0,
            failed_jobs: 0,
          },
        ],
      };
    else if (path === "/evals/datasets")
      data = {
        data: [
          {
            id: "ds_1",
            team_id: team.id,
            name: "capitals",
            item_count: 2,
            created_at: "2026-10-26T02:00:00Z",
          },
        ],
      };
    else if (path === "/evals/compare") {
      const q = url.searchParams;
      const base = q.get("baseline");
      const shown =
        q.get("filter") === "regressed"
          ? items.filter((i) => i.regressed)
          : items;
      const offset = Number(q.get("offset"));
      data = {
        baseline: base,
        same_items: false,
        runs: [
          summary(runs[1]),
          summary(runs[0], {
            vs_baseline: {
              correct: {
                improved: 0,
                regressed: 1,
                unchanged: 1,
                changed: 0,
                missing: 1,
              },
            },
          }),
        ],
        total_items: shown.length,
        items: shown.slice(offset, offset + 1),
        charts: {
          scores: {
            correct: {
              data_type: "boolean",
              bins: [
                { label: "false", counts: { run_b: 1 } },
                { label: "true", counts: { run_a: 2, run_b: 1 } },
              ],
            },
          },
          latency: {
            data_type: "latency",
            bins: [
              { lower: 300, upper: 600, counts: { run_a: 2, run_b: 1 } },
              { lower: 600, upper: 900, counts: { run_b: 1 } },
            ],
          },
        },
      };
    } else if (path === "/evals/evaluator-templates")
      data = {
        data: [
          {
            id: "tone",
            name: "tone",
            description: "The tone of the answer towards the user.",
            prompt: "User: {{input}}\nAnswer: {{output}}\nChoose the tone.",
            output: {
              data_type: "categorical",
              categories: ["rude", "neutral", "polite"],
            },
            variables: ["input", "output"],
          },
          {
            id: "correctness",
            name: "correctness",
            description: "Agrees with the reference.",
            prompt: "Ref {{expected}} answer {{output}} q {{input}}",
            output: { data_type: "boolean" },
            variables: ["input", "expected", "output"],
          },
        ],
      };
    else if (path === "/evals/scores")
      data = {
        data: [
          {
            id: "s1",
            team_id: team.id,
            name: "helpfulness",
            data_type: "numeric",
            value: 4,
            source: "annotation",
            target_type: "request",
            target_id: "req-1",
            created_at: "2026-10-26T01:00:00Z",
          },
          {
            id: "s2",
            team_id: team.id,
            name: "mixed",
            data_type: "numeric",
            value: 1,
            source: "api",
            target_type: "request",
            target_id: "req-2",
            created_at: "2026-10-26T01:00:00Z",
          },
        ],
      };
    else if (path === "/evals/score-analytics") {
      if (url.searchParams.get("name") === "mixed")
        return route.fulfill({
          status: 400,
          json: {
            error: {
              code: "mixed_data_types",
              message:
                "This score has values of several data types (categorical, numeric); choose data_type",
            },
          },
        });
      data = {
        name: "helpfulness",
        team_id: team.id,
        data_type: "numeric",
        data_types: { numeric: 6 },
        from: "2026-10-19T00:00:00Z",
        to: "2026-10-26T00:00:00Z",
        interval: "day",
        count: 6,
        mean: 2.5,
        std: 1.87,
        min: 0,
        max: 5,
        histogram: Array.from({ length: 10 }, (_, i) => ({
          lower: i / 2,
          upper: (i + 1) / 2,
          count: i % 2 === 0 || i === 9 ? 1 : 0,
        })),
        by_source: { annotation: 6 },
        trend: [0, 2, 1, 3, 0].map((count, i) => ({
          at: `2026-10-2${i}T00:00:00Z`,
          count,
          avg: count ? 2 : null,
        })),
      };
    } else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Evals", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Evals");
  return calls;
}

test("compares runs of one dataset against a baseline, filtered and paged", async ({
  page,
}) => {
  const calls = await mock(page, { manage: false });
  // Read-only roles compare too; runs of another dataset cannot be mixed in.
  // Picked newest first; the oldest run still becomes the default baseline.
  await page.getByLabel("Select run fun-fact for comparison").check();
  await expect(
    page.getByLabel("Select run other-data for comparison"),
  ).toBeDisabled();
  await expect(
    page.getByRole("button", { name: "Compare runs (1)" }),
  ).toBeDisabled();
  await page.getByLabel("Select run city-only for comparison").check();
  await page.getByRole("button", { name: "Compare runs (2)" }).click();
  const panel = page.locator('[aria-label="Run comparison"]');
  await expect(panel.getByLabel("Run summary")).toContainText("400 · 900 ms");
  await expect(panel.getByLabel("fun-fact correct")).toContainText("0.50 (2)");
  await expect(panel.getByLabel("fun-fact correct")).toContainText("↘ 1");
  await expect(panel.getByLabel("fun-fact correct")).toContainText("1 missing");
  await expect(panel.getByRole("note")).toContainText(
    "different versions of some items",
  );
  const de = panel.getByLabel("Compared item de");
  await expect(de).toContainText("Munich, home of beer");
  await expect(de.locator("span.down")).toHaveText("correct: false (-1.00)");
  let compare = calls.filter((c) => c.path === "/evals/compare").at(-1);
  expect(compare.query).toMatchObject({
    runs: "run_a,run_b",
    baseline: "run_a",
    filter: "all",
    offset: "0",
  });
  // The next page is appended, never replaces what is on screen.
  await panel.getByRole("button", { name: "Load more (1 of 2)" }).click();
  await expect(panel.getByLabel("Compared item fr")).toContainText(
    "item version differs",
  );
  await expect(de).toBeVisible();
  await panel.getByLabel("Comparison filter").selectOption("regressed");
  await expect(panel.getByLabel("Compared item fr")).toHaveCount(0);
  await panel.getByLabel("Comparison baseline").selectOption("run_b");
  await expect
    .poll(
      () =>
        calls.filter((c) => c.path === "/evals/compare").at(-1)?.query.baseline,
    )
    .toBe("run_b");
  compare = calls.filter((c) => c.path === "/evals/compare").at(-1);
  expect(compare.query).toMatchObject({
    baseline: "run_b",
    filter: "regressed",
    offset: "0",
  });
  // On a phone the tables scroll inside their box, not the page.
  await page.setViewportSize({ width: 390, height: 844 });
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          document.documentElement.scrollWidth -
          document.documentElement.clientWidth,
      ),
    )
    .toBe(0);
  const overflow = await panel
    .locator(".evals-cmp-scroll .scroll-table-box")
    .first()
    .evaluate((el) => getComputedStyle(el).overflowX);
  expect(overflow).toBe("auto");
  await panel.getByRole("button", { name: "Close comparison" }).click();
  await expect(panel).toHaveCount(0);
});

test("comparison charts share bins, keep each run's color and show their data", async ({
  page,
}) => {
  await mock(page, { manage: false });
  await page.getByLabel("Select run fun-fact for comparison").check();
  await page.getByLabel("Select run city-only for comparison").check();
  await page.getByRole("button", { name: "Compare runs (2)" }).click();
  const charts = page.locator('[aria-label="Comparison charts"]');
  await expect(charts.getByLabel("Runs")).toContainText("(baseline)");
  // A boolean score reads as the share of true, then its distribution.
  const avg = charts.getByLabel("correct · average");
  await expect(avg).toContainText("share of true");
  await expect(avg.getByRole("img")).toHaveCount(2);
  const dist = charts.getByLabel("correct · distribution");
  await expect(dist.locator(".evals-chart-axis")).toHaveText("falsetrue");
  // Hover and keyboard focus both show the value; the table has it too.
  const bar = dist.getByRole("img", { name: /: 2 items$/ });
  await bar.hover();
  await expect(dist.getByRole("tooltip")).toHaveText(/· true: 2 items/);
  await page.mouse.move(0, 0);
  await expect(dist.getByRole("tooltip")).toHaveCount(0);
  await bar.focus();
  await expect(dist.getByRole("tooltip")).toBeVisible();
  await dist.getByText("Data").click();
  await expect(dist.locator("table")).toContainText("true21");
  const lat = charts.getByLabel("Latency · distribution");
  await expect(lat.locator(".evals-chart-axis")).toHaveText("300–600600–900");
  await expect(charts.getByLabel("Tokens")).toBeVisible();
  // A run keeps its color when the baseline changes.
  const colors = () =>
    charts
      .getByLabel("Runs")
      .locator("i")
      .evaluateAll((els) =>
        els.map((e) => getComputedStyle(e).backgroundColor),
      );
  const before = await colors();
  expect(new Set(before).size).toBe(2);
  await page.getByLabel("Comparison baseline").selectOption("run_b");
  await expect(charts.getByLabel("Runs")).toContainText("(baseline)");
  expect(await colors()).toEqual(before);
  // On a phone the charts fit the screen.
  await page.setViewportSize({ width: 390, height: 844 });
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          document.documentElement.scrollWidth -
          document.documentElement.clientWidth,
      ),
    )
    .toBe(0);
  // The toggle is a checkbox beside its label, not a full-width box.
  const toggle = await page
    .getByRole("checkbox", { name: "Charts" })
    .boundingBox();
  expect(toggle.width).toBeLessThan(30);
  await page.getByRole("checkbox", { name: "Charts" }).uncheck();
  await expect(charts).toHaveCount(0);
});

test("score analytics shows statistics, distribution and trend", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("tab", { name: /Analytics/ }).click();
  const section = page.locator('[aria-label="Score analytics"]');
  await section.getByLabel("Analytics team").selectOption(team.id);
  await section.getByLabel("Analytics score").selectOption("helpfulness");
  await section.getByLabel("Analytics period").selectOption("7");
  await section.getByLabel("Analytics source").selectOption("annotation");
  await page.getByRole("button", { name: "Analyze", exact: true }).click();
  await expect(section.getByLabel("Score statistics")).toContainText(
    "Mean2.500",
  );
  await expect(section.getByLabel("Score statistics")).toContainText(
    "Range0.00 – 5.00",
  );
  await expect(section.locator(".evals-bar")).toHaveCount(10);
  // The trend is a time-series chart with axes and one tooltip
  // target per bucket.
  const trend = section.getByRole("img", { name: /^Scores per / });
  await expect(trend.locator(".ts-hit")).toHaveCount(5);
  await expect(trend.locator(".ts-axis-x text").first()).toBeVisible();
  const sent = calls.find((c) => c.path === "/evals/score-analytics").query;
  expect(sent).toMatchObject({
    team_id: team.id,
    name: "helpfulness",
    source: "annotation",
  });
  const span = Date.parse(sent.to) - Date.parse(sent.from);
  expect(span).toBe(7 * 86400000);
  // The tallest bar fills its track; bars are drawn, not just counted.
  const widths = await section
    .locator(".evals-bar b")
    .evaluateAll((els) => els.map((el) => el.getBoundingClientRect().width));
  expect(Math.max(...widths)).toBeGreaterThan(20);
  // A changed question removes the previous answer.
  await section.getByLabel("Analytics period").selectOption("30");
  await expect(section.getByLabel("Score statistics")).toHaveCount(0);
});

test("score analytics explains a score with several data types", async ({
  page,
}) => {
  await mock(page);
  await page.getByRole("tab", { name: /Analytics/ }).click();
  const section = page.locator('[aria-label="Score analytics"]');
  await section.getByLabel("Analytics team").selectOption(team.id);
  await section.getByLabel("Analytics score").selectOption("mixed");
  await page.getByRole("button", { name: "Analyze", exact: true }).click();
  await expect(section.getByRole("status")).toContainText(
    "several data types (categorical, numeric)",
  );
  await expect(section.getByLabel("Score statistics")).toHaveCount(0);
});

test("a late comparison answer never replaces a newer one", async ({
  page,
}) => {
  await mock(page);
  // The unfiltered answer arrives after the filtered one asked later.
  await page.route("**/api/v1/admin/evals/compare*", async (route) => {
    if (new URL(route.request().url()).searchParams.get("filter") === "all")
      await new Promise((r) => setTimeout(r, 1500));
    await route.fallback();
  });
  await page.getByLabel("Select run fun-fact for comparison").check();
  await page.getByLabel("Select run city-only for comparison").check();
  await page.getByRole("button", { name: "Compare runs (2)" }).click();
  const panel = page.locator('[aria-label="Run comparison"]');
  await panel.getByLabel("Comparison filter").selectOption("regressed");
  await expect(panel.getByLabel("Compared item de")).toBeVisible();
  await page.waitForTimeout(2000);
  await expect(panel.getByLabel("Compared item de")).toBeVisible();
  await expect(panel.getByRole("button", { name: /Load more/ })).toHaveCount(0);
});
