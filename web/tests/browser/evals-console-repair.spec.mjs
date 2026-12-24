import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import fs from "node:fs";
import path from "node:path";
import { fixtures } from "./fixtures.mjs";

// The Evals console repair (19 layout defects and a capture policy
// defect). Every check measures geometry or computed style in Chromium at
// 1440 and 390 px; a screenshot alone proved nothing (the page never
// scrolled sideways while 19 containers were broken). The data reproduces
// the defects' seed: long
// evaluation request IDs, a fallback item with a partial cost, histograms
// with many bins, 30 captures, a one-day score trend.

const team = fixtures.teams[0];
const SHOTS = process.env.CONSOLE_SHOTS || "";
async function shot(page, name) {
  if (!SHOTS) return;
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({
    path: path.join(SHOTS, `${name}.png`),
    fullPage: true,
  });
}

const runIds = ["run_default", "run_alt", "run_c", "run_d", "run_e"];
const runNames = {
  run_default: "exp-chat-default",
  run_alt: "exp-chat-alt",
  run_c: "exp-chat-third-long-name",
  run_d: "exp-chat-fourth",
  run_e: "exp-chat-fifth",
};
const rid = (run, item) => `eval.${run}_554f262a5dd52c8ce24752be.${item}`;
const cost = (state, known_usd, requests, unvalued_requests) => ({
  state,
  known_usd,
  requests,
  unvalued_requests,
});
const runs = runIds.map((id, i) => ({
  id,
  team_id: team.id,
  name: runNames[id],
  dataset_id: "ds_1",
  model: i % 2 ? "chat-alt" : "chat-default",
  status: "completed",
  total: 4,
  done: 4,
  failed: 0,
  created_at: `2026-11-22T1${i}:00:00Z`,
  input_tokens: 40,
  output_tokens: 19,
  average_latency_ms: 167,
  score_aggregates: { correct: { avg: 1, count: 4 } },
  cost: cost("partial", "0.000006220000000000000000", 5, 3),
}));
const runDetail = {
  run: { ...runs[0], run_scores: [] },
  items: ["br", "de", "fr", "jp"].map((item, i) => ({
    item_id: item,
    status: "completed",
    input: { country: item },
    expected_output: "City",
    output: "City.",
    latency_ms: 140 + i,
    request_id: rid("run_default", item),
    cost:
      item === "de"
        ? cost("partial", "0.000001860000000000000000", 2, 2)
        : cost("known", "0.000004360000000000000000", 2, 0),
    scores: [
      {
        id: `s_${item}`,
        name: "correct",
        data_type: "boolean",
        value: 1,
        source: "eval",
        target_type: "run_item",
        target_id: `run_default/${item}`,
      },
    ],
  })),
};
const bins = (n, lower, step) =>
  Array.from({ length: n }, (_, i) => ({
    lower: lower + i * step,
    upper: lower + (i + 1) * step,
    counts: Object.fromEntries(runIds.map((r, j) => [r, (i + j) % 3])),
  }));
function comparison(ids) {
  return {
    baseline: ids[0],
    same_items: true,
    total_items: 4,
    runs: ids.map((id) => ({
      ...runs.find((r) => r.id === id),
      completed: 4,
      p50_latency_ms: 150,
      p95_latency_ms: 233,
      scores: {
        correct: { data_type: "boolean", count: 4, avg: 0.75 },
        helpfulness: { data_type: "numeric", count: 4, avg: 4.5 },
      },
      vs_baseline: {
        correct: { improved: 0, regressed: 1, unchanged: 3, changed: 0 },
      },
    })),
    items: ["br", "de", "fr", "jp"].map((item) => ({
      item_id: item,
      input: `Capital of ${item}?`,
      expected_output: "City",
      item_differs: false,
      regressed: item === "br",
      changed: item === "br",
      runs: Object.fromEntries(
        ids.map((id) => [
          id,
          {
            status: "completed",
            output: "Brasília.",
            latency_ms: 146,
            scores: { correct: { data_type: "boolean", value: 1 } },
          },
        ]),
      ),
    })),
    charts: {
      scores: {
        correct: {
          data_type: "boolean",
          bins: [
            {
              label: "false",
              counts: Object.fromEntries(ids.map((r) => [r, 1])),
            },
            {
              label: "true",
              counts: Object.fromEntries(ids.map((r) => [r, 3])),
            },
          ],
        },
        helpfulness: { data_type: "numeric", bins: bins(9, 3, 0.2) },
      },
      latency: { data_type: "numeric", bins: bins(10, 122, 13) },
    },
  };
}
const longJudge = "evalrule.rule_be8ea1f12124ac0669c1c759.otlp-live-1.0";
const scores = Array.from({ length: 6 }, (_, i) => ({
  id: `score_${i}`,
  team_id: team.id,
  name: ["helpfulness", "correct", "tone"][i % 3],
  data_type: "numeric",
  value: 4,
  source: ["eval", "api", "annotation"][i % 3],
  target_type: i % 2 ? "session" : "request",
  target_id: i % 2 ? "sess-bob" : `otlp-live-${i}`,
  created_at: "2026-11-22T16:14:00Z",
}));
const captures = Array.from({ length: 30 }, (_, i) => ({
  request_id: `otlp-capture-request-${String(i).padStart(2, "0")}`,
  team_id: team.id,
  model: "chat-default",
  created_at: "2026-11-22T16:00:00Z",
  expires_at: "2026-11-29T16:00:00Z",
}));

async function mockEvals(
  page,
  { width = 1440, oneTeam = false, slowPolicies = 0 } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const writes = [];
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    evals: true,
    eval_capture: true,
    usage_valuation: true,
    request_journey: true,
  });
  config.permissions = [
    ...config.permissions,
    "evals:read",
    "evals:manage",
    "review_queues:manage",
    "reviews:annotate",
  ];
  const items = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      const body = req.postData() ? req.postDataJSON() : null;
      writes.push({ method: req.method(), path: p, body });
      if (p === "/evals/queues/q_1/next")
        return route.fulfill({
          json: {
            item: { target_type: "request", target_id: "otlp-live-1" },
            score_configs: [
              {
                id: "sc_1",
                team_id: team.id,
                name: "helpfulness",
                data_type: "numeric",
                min: 0,
                max: 5,
              },
            ],
            content: {
              input: [
                { role: "system", content: "You are a support agent." },
                { role: "user", content: "Where is my order?" },
              ],
              output: "It ships tomorrow.",
            },
          },
        });
      const item = /^\/evals\/datasets\/ds_1\/items\/([^/]+)$/.exec(p);
      if (item) {
        items.push({
          id: item[1],
          ...body,
          valid_from: "2026-11-22T16:00:00Z",
        });
        return route.fulfill({ json: items.at(-1) });
      }
      return route.fulfill({ json: {} });
    }
    let data = { data: [], items: [] };
    if (p === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (p === "/config") data = config;
    else if (p === "/teams")
      data = { data: oneTeam ? fixtures.teams.slice(0, 1) : fixtures.teams };
    else if (p === "/evals/runs") data = { data: runs };
    else if (p === "/evals/runs/run_default") data = runDetail;
    else if (p === "/evals/compare")
      data = comparison(url.searchParams.get("runs").split(","));
    else if (p === "/evals/datasets")
      data = {
        data: [
          {
            id: "ds_1",
            team_id: team.id,
            name: "capitals",
            item_count: 4,
            created_at: "2026-11-22T16:00:00Z",
          },
          {
            id: "ds_2",
            team_id: team.id,
            name: "support",
            item_count: 12,
            created_at: "2026-11-22T16:00:00Z",
          },
        ],
      };
    else if (p === "/evals/datasets/ds_1")
      data = {
        dataset: {
          id: "ds_1",
          team_id: team.id,
          name: "capitals",
          item_count: items.length,
          created_at: "2026-11-22T16:00:00Z",
        },
        items,
      };
    else if (p === "/evals/evaluators")
      data = {
        data: ["correct", "helpfulness", "tone"].map((name, i) => ({
          id: `ev_${i}`,
          team_id: team.id,
          name,
          judge_model: "chat-default",
          prompt: "Judge {{output}}",
          output: { data_type: "boolean" },
          version: 1,
        })),
      };
    else if (p === "/evals/scores") data = { data: scores };
    else if (p === "/evals/capture-policies") {
      if (slowPolicies) await new Promise((r) => setTimeout(r, slowPolicies));
      data = {
        data: [
          {
            team_id: team.id,
            enabled: false,
            sample_rate: 0.5,
            models: ["chat-default"],
            retention_days: 30,
          },
        ],
      };
    } else if (p === "/evals/captures") data = { data: captures };
    else if (p === "/evals/rules")
      data = {
        data: [
          {
            id: "rule_be8ea1f12124ac0669c1c759",
            team_id: team.id,
            name: "prod-sample",
            evaluator_id: "ev_1",
            sample_rate: 1,
            status: "active",
            pending_jobs: 0,
            done_jobs: 3,
            failed_jobs: 0,
          },
        ],
      };
    else if (p === "/evals/rules/rule_be8ea1f12124ac0669c1c759/jobs")
      data = {
        data: [
          {
            id: 1,
            request_id: "otlp-live-1",
            status: "done",
            attempts: 1,
            created_at: "2026-11-22T16:14:00Z",
            next_at: "2026-11-22T16:14:00Z",
            value: 4,
          },
        ],
      };
    else if (p === "/evals/queues")
      data = {
        data: [
          {
            id: "q_1",
            team_id: team.id,
            name: "support review",
            description: "Check that the answer is polite and correct.",
            score_names: ["helpfulness"],
            assignees: [],
            pending: 2,
            completed: 1,
            can_annotate: true,
          },
        ],
      };
    else if (p === "/evals/score-analytics")
      data = {
        data_type: "numeric",
        data_types: { numeric: 6 },
        from: "2026-10-23T16:00:00Z",
        to: "2026-11-22T16:00:00Z",
        interval: "day",
        count: 6,
        mean: 4,
        std: 0,
        min: 4,
        max: 4,
        histogram: [{ lower: 3.5, upper: 4.5, count: 6 }],
        by_source: { eval: 3, api: 3 },
        trend: Array.from({ length: 30 }, (_, i) => ({
          at: new Date(
            Date.parse("2026-10-23T00:00:00Z") + i * 86400000,
          ).toISOString(),
          count: i === 29 ? 6 : 0,
          avg: i === 29 ? 4 : null,
        })),
      };
    else if (/^\/requests\/[^/]+\/journey$/.test(p))
      data = journey(decodeURIComponent(p.split("/")[2]));
    else if (p === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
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
  return writes;
}

// left/right edges of a list's header labels and of the first row's cells.
async function columnDrift(list) {
  return list.evaluate((el) => {
    const head = [...el.querySelector(".identity-list-head").children];
    const row = [...el.querySelector(".identity-row").children];
    return head.map((h, i) => {
      const a = h.getBoundingClientRect();
      const b = row[i].getBoundingClientRect();
      return {
        label: h.textContent,
        left: Math.abs(a.left - b.left),
        right: Math.abs(a.right - b.right),
      };
    });
  });
}

test("list headers sit on their data and numbers align right at 1440px", async ({
  page,
}) => {
  await mockEvals(page);
  const lists = [
    [
      "Experiments",
      "Experiment results",
      ["RUN", "STATUS", "SCORES", "USAGE", "COST", "ACTIONS"],
    ],
    ["Datasets", "Dataset results", ["DATASET", "TEAM", "ITEMS", "ACTIONS"]],
    ["Scores", "Score results", ["SCORE", "VALUE", "TARGET", "SOURCE"]],
  ];
  for (const [tab, label, heads] of lists) {
    await page.getByRole("tab", { name: new RegExp("^" + tab) }).click();
    const list = page.getByLabel(label, { exact: true });
    await expect(list.locator(".identity-list-head span")).toHaveText(heads);
    for (const c of await columnDrift(list))
      expect(c.left, `${label} ${c.label}`).toBeLessThanOrEqual(1);
    await shot(page, `${tab.toLowerCase()}-1440`);
  }
  // Numbers: header and cell both right-aligned, tabular figures.
  await page.getByRole("tab", { name: /^Experiments/ }).click();
  const costCell = page.getByLabel("Cost of exp-chat-default");
  await expect(costCell).toHaveText("US$0.00000622 (partial)");
  expect(await costCell.evaluate((e) => getComputedStyle(e).textAlign)).toBe(
    "right",
  );
  const costHead = page
    .getByLabel("Experiment results", { exact: true })
    .locator(".identity-list-head span", { hasText: "COST" });
  expect(await costHead.evaluate((e) => getComputedStyle(e).textAlign)).toBe(
    "right",
  );
  const drift = await columnDrift(
    page.getByLabel("Experiment results", { exact: true }),
  );
  expect(drift.find((c) => c.label === "COST").right).toBeLessThanOrEqual(1);
});

test("the Evals tabs stay on one row on a phone and every tab is reachable", async ({
  page,
}) => {
  await mockEvals(page, { width: 390 });
  const strip = page.getByRole("tablist", { name: "Evals sections" });
  const box = await strip.boundingBox();
  // One row of 44 px tabs; a second row would make it about twice that.
  expect(box.height).toBeLessThanOrEqual(48);
  const tops = await page
    .getByRole("tab")
    .evaluateAll((els) =>
      els.map((e) => Math.round(e.getBoundingClientRect().top)),
    );
  expect(new Set(tops).size).toBe(1);
  await page.getByRole("button", { name: /^More/ }).click();
  await page.getByRole("menuitem", { name: /^Mentions/ }).click();
  await expect(page.getByRole("tab", { name: /^Mentions/ })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(390);
  await shot(page, "tabs-390");
});

test("the run detail has body-size text, each item's request and its cost", async ({
  page,
}) => {
  await mockEvals(page);
  await page
    .getByRole("button", { name: "Manage exp-chat-default", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Open run exp-chat-default", exact: true })
    .click();
  const detail = page.getByLabel("Run detail");
  const empty = detail.getByText("No score on the run itself yet.");
  const item = detail.getByLabel("Run item br");
  const size = (l) =>
    l.evaluate((e) => parseFloat(getComputedStyle(e).fontSize));
  expect(await size(empty)).toBe(await size(item));
  expect(await size(empty)).toBeLessThanOrEqual(13);
  await expect(detail.getByLabel("Run cost")).toContainText(
    "US$0.00000622 (partial)",
  );
  await expect(detail.getByLabel("Cost of item de")).toHaveText(
    "US$0.00000186 (partial)",
  );
  await expect(detail.getByLabel("Cost of item br")).toHaveText(
    "US$0.00000436",
  );
  const link = detail.getByRole("link", {
    name: `Open request ${rid("run_default", "de")}`,
  });
  await expect(link).toHaveAttribute(
    "href",
    `#/logs/request/${encodeURIComponent(rid("run_default", "de"))}`,
  );
  // The ID stays on one line.
  const h = await link.evaluate((e) => [
    e.getBoundingClientRect().height,
    parseFloat(getComputedStyle(e).lineHeight) || 16,
  ]);
  expect(h[0]).toBeLessThanOrEqual(h[1] * 1.3);
  await shot(page, "run-detail-1440");
  // The link opens the request log entry and its journey.
  await link.click();
  await expect(page).toHaveURL(/#\/logs\/request\//);
  await expect(
    page.getByRole("region", { name: "Request journey" }),
  ).toBeVisible();
});

async function compare(page, n) {
  for (const id of runIds.slice(0, n))
    await page.getByLabel(`Select run ${runNames[id]} for comparison`).check();
  await page.getByRole("button", { name: `Compare runs (${n})` }).click();
  await expect(page.getByLabel("Comparison charts")).toBeVisible();
}

test("compare charts and tables work on a phone", async ({ page }) => {
  await mockEvals(page, { width: 390 });
  await compare(page, 2);
  const charts = page.getByLabel("Comparison charts");
  // A bar per run has room (its track is never a sliver) and the run
  // name is whole.
  for (const fig of await charts
    .locator("figure")
    .filter({ hasText: /average|p95|Tokens/ })
    .all()) {
    const rows = await fig.locator(".evals-chart-row").evaluateAll((els) =>
      els.map((r) => ({
        track: r.querySelector("i").getBoundingClientRect().width,
        fill: r.querySelector("b")?.getBoundingClientRect().width ?? 0,
        clipped:
          r.firstElementChild.scrollWidth > r.firstElementChild.clientWidth + 1,
      })),
    );
    for (const r of rows) {
      expect(r.track).toBeGreaterThanOrEqual(150);
      expect(r.clipped).toBe(false);
    }
    expect(Math.max(...rows.map((r) => r.fill))).toBeGreaterThanOrEqual(24);
  }
  // Histograms are drawn sideways, every bin label whole.
  const hist = charts.getByLabel("helpfulness · distribution");
  const labels = await hist
    .locator(".evals-hist-bin > small")
    .evaluateAll((els) =>
      els.map((e) => ({
        text: e.textContent,
        clipped: e.scrollWidth > e.clientWidth + 1,
      })),
    );
  expect(labels).toHaveLength(9);
  for (const l of labels) {
    expect(l.clipped).toBe(false);
    expect(l.text).not.toContain("…");
  }
  // The summary and the items are cards inside their box, each value
  // labelled with its run.
  for (const name of ["Runs side by side", "Items side by side"]) {
    const region = page.getByRole("region", { name });
    const out = await region.evaluate((el) => {
      const box = el.getBoundingClientRect();
      return [...el.querySelectorAll("td")].filter(
        (td) => td.getBoundingClientRect().right > box.right + 1,
      ).length;
    });
    expect(out, name).toBe(0);
    expect(
      await region.evaluate((el) => el.scrollWidth <= el.clientWidth + 1),
    ).toBe(true);
  }
  await expect(
    page
      .getByRole("region", { name: "Items side by side" })
      .locator('td[data-label="exp-chat-alt"]'),
  ).toHaveCount(4);
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(390);
  await shot(page, "compare-390");
});

test("compare charts and tables at 1440px", async ({ page }) => {
  await mockEvals(page);
  await compare(page, 2);
  const charts = page.getByLabel("Comparison charts");
  // A card is as tall as its content.
  const slack = await charts
    .locator("figure")
    .evaluateAll((figs) =>
      figs.map(
        (f) =>
          f.getBoundingClientRect().bottom -
          f.querySelector("details").getBoundingClientRect().bottom,
      ),
    );
  for (const s of slack) expect(s).toBeLessThanOrEqual(16);
  // Vertical histogram labels never overlap and are never cut.
  const axis = await charts
    .getByLabel("Latency · distribution")
    .locator(".evals-chart-axis span")
    .evaluateAll((els) =>
      els
        .filter((e) => e.textContent)
        .map((e) => {
          const r = document.createRange();
          r.selectNodeContents(e);
          const b = r.getBoundingClientRect();
          return {
            left: b.left,
            right: b.right,
            overflow: getComputedStyle(e).textOverflow,
          };
        }),
    );
  expect(axis.length).toBeGreaterThanOrEqual(2);
  for (let i = 1; i < axis.length; i++)
    expect(axis[i].left).toBeGreaterThan(axis[i - 1].right);
  for (const a of axis) expect(a.overflow).not.toBe("ellipsis");
  // Text reads left, numbers right; a header aligns like its cells.
  const items = page.getByRole("table", { name: "Item comparison" });
  const aligns = await items
    .locator("td")
    .evaluateAll((els) => [
      ...new Set(els.map((e) => getComputedStyle(e).textAlign)),
    ]);
  expect(aligns).toEqual(["left"]);
  const summary = page.getByRole("table", { name: "Run summary" });
  const pairs = await summary.evaluate((t) => {
    const heads = [...t.querySelectorAll("th")];
    const cells = [...t.querySelector("tbody tr").children];
    return heads.map((h, i) => [
      getComputedStyle(h).textAlign,
      getComputedStyle(cells[i]).textAlign,
    ]);
  });
  for (const [h, c] of pairs) expect(h).toBe(c);
  await shot(page, "compare-1440");
});

test("a wide comparison scrolls with its first column pinned and says so", async ({
  page,
}) => {
  await mockEvals(page, { width: 1100 });
  await compare(page, 5);
  const region = page.getByRole("region", { name: "Items side by side" });
  expect(await region.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(
    true,
  );
  const wrapper = region.locator("xpath=..");
  await expect(wrapper.locator(".scroll-table-hint")).toBeVisible();
  await expect(wrapper).toHaveClass(/fade-end/);
  const first = region.locator("tbody tr").first().locator("td").first();
  expect(await first.evaluate((e) => getComputedStyle(e).position)).toBe(
    "sticky",
  );
  const before = await first.boundingBox();
  await region.evaluate((el) => (el.scrollLeft = 300));
  await expect(wrapper).toHaveClass(/fade-start/);
  const after = await first.boundingBox();
  expect(Math.abs(after.x - before.x)).toBeLessThanOrEqual(1);
});

test("the dataset item form has full-width fields, a compact button and metadata", async ({
  page,
}) => {
  const writes = await mockEvals(page);
  await page.getByRole("tab", { name: /^Datasets/ }).click();
  await page
    .getByRole("button", { name: "Manage capitals", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Open dataset capitals", exact: true })
    .click();
  await page.getByRole("button", { name: "New item", exact: true }).click();
  const form = formDialog(page, "New dataset item");
  const id = await form.getByLabel("Item ID").boundingBox();
  const input = await form.getByLabel(/^Input/).boundingBox();
  expect(Math.abs(id.width - input.width)).toBeLessThanOrEqual(1);
  await form.getByLabel("Item ID").fill("br");
  await form.getByLabel(/^Input/).fill('{"country":"Brazil"}');
  await form.getByLabel(/^Metadata/).fill('{"difficulty":"hard"}');
  const save = form.getByRole("button", { name: "Save item" });
  const button = await save.boundingBox();
  expect(button.width).toBeLessThan(160);
  await save.click();
  await expect
    .poll(() => writes.find((w) => w.method === "PUT")?.body)
    .toEqual({
      input: { country: "Brazil" },
      metadata: { difficulty: "hard" },
    });
  const card = page.locator(".evals-item").first();
  await expect(card).toContainText('Metadata {"difficulty":"hard"}');
  await expect(form).toHaveCount(0);
  await shot(page, "dataset-detail-1440");
});

test("the queue form's fields share one style", async ({ page }) => {
  await mockEvals(page);
  const style = (l) =>
    l.evaluate((e) => {
      const s = getComputedStyle(e);
      return { weight: s.fontWeight, size: s.fontSize, family: s.fontFamily };
    });
  await page.getByRole("tab", { name: /^Annotation/ }).click();
  await page.getByRole("button", { name: "New queue", exact: true }).click();
  const queue = formDialog(page, /^(New queue|Edit .+)$/);
  const description = queue.getByPlaceholder("What reviewers should look for");
  expect((await style(description)).family).toBe(
    (await style(queue.getByLabel("Queue name"))).family,
  );
  await shot(page, "annotation-1440");
});

test("review shows the input as a chat, the target links to its request", async ({
  page,
}) => {
  await mockEvals(page);
  await page.getByRole("tab", { name: /^Annotation/ }).click();
  await page
    .getByRole("button", { name: "Manage support review", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Review support review", exact: true })
    .click();
  const panel = formDialog(page, "Annotate");
  const description = panel.locator(".evals-queue-description");
  expect(
    await description.evaluate((e) => parseFloat(getComputedStyle(e).fontSize)),
  ).toBeLessThanOrEqual(13);
  await expect(panel.locator(".chat-turn")).toHaveCount(2);
  await expect(panel.locator(".chat-turn-user")).toContainText(
    "Where is my order?",
  );
  await expect(panel).not.toContainText('[{"role"');
  await panel.getByRole("button", { name: "Raw JSON" }).click();
  await expect(panel.locator(".chat-messages-raw")).toContainText(
    '"role": "user"',
  );
  await expect(
    panel.getByRole("link", { name: "Open request otlp-live-1" }),
  ).toHaveAttribute("href", "#/logs/request/otlp-live-1");
  await shot(page, "review-1440");
});

test("the score trend has axes, a tooltip, and one day as a labelled point", async ({
  page,
}) => {
  for (const width of [1440, 390]) {
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await mockEvals(page, { width });
    await page.getByRole("tab", { name: /^Analytics/ }).click();
    const section = page.locator('[aria-label="Score analytics"]');
    await section.getByLabel("Analytics team").selectOption(team.id);
    await section.getByLabel("Analytics score").selectOption("helpfulness");
    await page.getByRole("button", { name: "Analyze", exact: true }).click();
    const chart = section.getByRole("img", { name: "Scores per day" });
    await expect(chart).toBeVisible();
    expect(
      await chart.locator(".ts-axis-x text").count(),
    ).toBeGreaterThanOrEqual(2);
    expect(
      await chart.locator(".ts-axis-y text").count(),
    ).toBeGreaterThanOrEqual(2);
    await expect(chart.locator(".ts-point circle")).toHaveCount(1);
    await expect(chart.locator(".ts-point text")).toHaveText("6 scores");
    // The point and its label stay inside the chart.
    const svg = await chart.boundingBox();
    const label = await chart.locator(".ts-point text").boundingBox();
    expect(label.x).toBeGreaterThanOrEqual(svg.x - 1);
    expect(label.x + label.width).toBeLessThanOrEqual(svg.x + svg.width + 1);
    // The chart fits its box: the page never scrolls sideways.
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
    expect(svg.width).toBeLessThanOrEqual(width - 16);
    await chart.locator(".ts-hit").last().hover();
    await expect(section.getByRole("tooltip")).toContainText("6 scores");
    await shot(page, `analytics-${width}`);
  }
});

test("captures come 25 at a time in compact rows that link to their request", async ({
  page,
}) => {
  for (const width of [1440, 390]) {
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await mockEvals(page, { width });
    await page.getByRole("tab", { name: /^Captures/ }).click();
    const list = page.locator('[aria-label="Captures"]');
    await expect(list.locator(".capture-row")).toHaveCount(25);
    await expect(list.getByLabel("Capture pages")).toContainText("1–25 of 30");
    const heights = await list
      .locator(".capture-row")
      .evaluateAll((els) => els.map((e) => e.getBoundingClientRect().height));
    expect(Math.max(...heights)).toBeLessThanOrEqual(width < 768 ? 110 : 70);
    const first = list.locator(".capture-row").first();
    const box = await first.locator('input[type="checkbox"]').boundingBox();
    const idBox = await first.locator(".identifier").boundingBox();
    expect(
      Math.abs(box.y + box.height / 2 - (idBox.y + idBox.height / 2)),
    ).toBeLessThanOrEqual(12);
    await expect(
      first.getByRole("link", { name: "Open request otlp-capture-request-00" }),
    ).toHaveAttribute("href", "#/logs/request/otlp-capture-request-00");
    await shot(page, `live-${width}`);
    await list.getByRole("button", { name: "Next" }).click();
    await expect(list.locator(".capture-row")).toHaveCount(5);
  }
});

// Regression: with a single team the Live tab chose it before the
// saved policies arrived and showed the defaults (10 %, 14 days, on), so
// saving replaced the saved policy. The policies answer late here on
// purpose. Fails on the code before this change.
test("a single team's saved capture policy is shown, and saving waits for it", async ({
  page,
}) => {
  const writes = await mockEvals(page, { oneTeam: true, slowPolicies: 600 });
  await page.getByRole("tab", { name: /^Captures/ }).click();
  await page.getByText("Capture policies", { exact: true }).click();
  await page.getByRole("button", { name: "Edit capture policy" }).click();
  const form = formDialog(page, "Capture policy");
  await expect(form.getByLabel("Team")).toHaveValue(team.id);
  const save = form.getByRole("button", { name: "Save policy" });
  await expect(form.getByLabel(/^Sample rate/)).toHaveValue("0.5");
  await expect(form.getByLabel(/^Retention/)).toHaveValue("30");
  await expect(form.getByLabel("Capture enabled")).not.toBeChecked();
  await expect(form.getByLabel(/^Models/)).toHaveValue("chat-default");
  await save.click();
  await expect
    .poll(() => writes.find((w) => w.method === "PUT")?.body)
    .toEqual({
      enabled: false,
      sample_rate: 0.5,
      retention_days: 30,
      models: ["chat-default"],
    });
});

test("saving is disabled until the saved policy has loaded", async ({
  page,
}) => {
  await mockEvals(page, { oneTeam: true, slowPolicies: 3000 });
  await page.getByRole("tab", { name: /^Captures/ }).click();
  await page.getByText("Capture policies", { exact: true }).click();
  await page.getByRole("button", { name: "Edit capture policy" }).click();
  const form = formDialog(page, "Capture policy");
  await expect(form.getByLabel("Team")).toHaveValue(team.id);
  await expect(
    form.getByRole("button", { name: "Save policy" }),
  ).toBeDisabled();
  await expect(form.getByLabel(/^Sample rate/)).toHaveValue("0.5", {
    timeout: 6000,
  });
  await expect(form.getByRole("button", { name: "Save policy" })).toBeEnabled();
});

// ---- Logs: request list, journey drawer, session card and the usage
// breakdown. ----

const longPrincipal = "eval:rule:rule_be8ea1f12124ac0669c1c759";
const events = [
  {
    ...fixtures.event,
    request_id: longJudge,
    principal: longPrincipal,
    session_id: "run-42",
  },
  {
    ...fixtures.event,
    request_id:
      rid("run_default", "fr") + ".judge.ev_5530692c94b092897136d286.0",
    principal: "eval:run_554f262a5dd52c8ce24752be",
    session_id: "run-42",
  },
  { ...fixtures.event, request_id: "otlp-agent-1", session_id: "run-42" },
];
function journey(id) {
  const event = events.find((e) => e.request_id === id) || {
    ...fixtures.event,
    request_id: id,
  };
  return {
    request_id: id,
    permalink: `/#/logs/request/${id}`,
    event,
    events: [event],
    events_truncated: false,
    stages: [
      {
        id: "received",
        state: "recorded",
        facts: [
          { name: "at", value: "2026-11-22T19:13:50.095477Z" },
          { name: "principal", value: longPrincipal },
          { name: "key_id", value: "key_be8ea1f12124ac0669c1c759aa" },
          { name: "team", value: "platform" },
          { name: "end_user", value: "alice" },
          { name: "session_id", value: "run-42" },
        ],
      },
      {
        id: "routing",
        state: "recorded",
        facts: [{ name: "model", value: "chat-flaky" }],
      },
      {
        id: "upstream",
        state: "recorded",
        facts: [
          { name: "provider", value: "openai" },
          { name: "attempts", value: "2" },
        ],
      },
      {
        id: "accounting",
        state: "partial",
        facts: [
          { name: "valuation_reason", value: "earlier_send_unpriced" },
          { name: "amount_usd", value: "0.000001860000000000000000" },
        ],
      },
    ],
    upstream_sends: [
      {
        attempt: 1,
        provider: "openai",
        model: "flaky-500",
        outcome: "provider_error",
        status: 500,
        final: false,
        valuation_state: "unknown",
      },
      {
        attempt: 2,
        provider: "openai",
        model: "gpt-4o-mini",
        outcome: "answered",
        status: 200,
        final: true,
        valuation_state: "known",
        amount_usd: "0.000001860000000000000000",
        input_tokens: 15,
        output_tokens: 16,
      },
    ],
    trace: { trace_id: event.trace_id, related: [], truncated: false },
    gaps: [],
    valuation_shown: true,
  };
}
const graph = {
  session_id: "run-42",
  observed_at: fixtures.event.at,
  from: fixtures.event.at,
  to: fixtures.event.at,
  parent_sessions: [],
  child_sessions: [],
  agents: [{ id: "planner", basis: "asserted", steps: [0, 1, 2] }],
  turns: [
    { id: "turn-1", basis: "asserted", steps: [0, 1] },
    { id: "turn-2", basis: "asserted", steps: [2] },
  ],
  traces: [],
  steps: [0, 1, 2].map((i) => ({
    index: i,
    kind: "model_call",
    at: fixtures.event.at,
    offset_ms: [0, 336, 1411][i],
    request_id: `otlp-agent-${i + 1}`,
    operation: "chat",
    model: "chat-default",
    status: 200,
    duration_ms: [333, 323, 281][i],
    input_tokens: 20,
    output_tokens: 16,
    finish_reasons: ["stop"],
    tool_requested: false,
    agent_id: "planner",
    turn_id: i < 2 ? "turn-1" : "turn-2",
    agent_context_recorded: true,
  })),
  edges: [],
  totals: {
    steps: 3,
    model_calls: 3,
    tool_calls: 0,
    errors: 0,
    duration_ms: 1692,
    input_tokens: 53,
    output_tokens: 48,
    input_reported_steps: 3,
    output_reported_steps: 3,
    child_sessions: 0,
    truncated: false,
  },
  gaps: [],
};

async function mockLogs(page, width) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    request_journey: true,
    session_tracking: true,
    agent_sessions: true,
    request_log_columns: true,
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname.replace("/api/v1/admin", "");
    let json = { data: [], items: [] };
    if (p === "/session") json = { csrf_token: "synthetic-csrf" };
    else if (p === "/config") json = config;
    else if (p === "/analytics") json = fixtures.report;
    else if (p === "/logs")
      json = { items: events, has_more: false, next_offset: 0 };
    else if (/^\/requests\/[^/]+\/journey$/.test(p))
      json = journey(decodeURIComponent(p.split("/")[2]));
    else if (p === "/sessions/run-42/graph") json = graph;
    else if (p === "/sessions/run-42")
      json = {
        session_id: "run-42",
        requests: 3,
        errors: 0,
        duration_ms: 1692,
        input_tokens: 53,
        output_tokens: 48,
        models: ["chat-default", "chat-flaky"],
        keys: 1,
        end_users: ["alice"],
      };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Logs", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Matching requests", exact: true }),
  ).toBeVisible();
}

test("the default request columns fit at 1440px with IDs on one line", async ({
  page,
}) => {
  await mockLogs(page, 1440);
  const box = page.getByRole("region", { name: "Request rows" });
  await expect(
    box.getByRole("columnheader", { name: "Organization", exact: true }),
  ).toBeVisible();
  const requestID = box.locator(`.identifier-text[title="${longJudge}"]`);
  await expect(requestID).toHaveText(/…/);
  const fit = await box.evaluate((el) => [el.scrollWidth, el.clientWidth]);
  expect(fit[0]).toBeLessThanOrEqual(fit[1] + 1);
  const ids = await box
    .locator(".identifier-text")
    .evaluateAll((els) =>
      els.map(
        (e) =>
          e.getBoundingClientRect().height /
          (parseFloat(getComputedStyle(e).fontSize) || 10),
      ),
    );
  for (const h of ids) expect(h).toBeLessThan(2.2);
  await shot(page, "logs-1440");
});

test("on a phone requests are cards and the filters fold after Apply", async ({
  page,
}) => {
  await mockLogs(page, 390);
  const filters = page.locator("form.filter-panel").first();
  await expect(filters.locator(".filter-body")).toBeVisible();
  await page.getByRole("button", { name: /Apply/ }).first().click();
  await expect(filters.locator(".filter-body")).toBeHidden();
  const box = page.getByRole("region", { name: "Request rows" });
  expect(
    await box.evaluate(
      (el) => getComputedStyle(el.querySelector("tr")).display,
    ),
  ).toBe("block");
  const out = await box.evaluate((el) => {
    const b = el.getBoundingClientRect();
    return [...el.querySelectorAll("td")].filter(
      (td) => td.getBoundingClientRect().right > b.right + 1,
    ).length;
  });
  expect(out).toBe(0);
  const first = await box.locator("tbody tr").first().boundingBox();
  expect(first.y).toBeLessThan(900);
  // Each card cell prints its column before the value.
  const status = box.locator('td[data-label="HTTP status"]').first();
  await expect(status).toBeVisible();
  expect(
    await status.evaluate((e) => getComputedStyle(e, "::before").content),
  ).toContain("HTTP status");
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(390);
  await shot(page, "logs-390");
});

for (const width of [1440, 390])
  test(`the journey drawer formats money, time and IDs at ${width}px`, async ({
    page,
  }) => {
    await mockLogs(page, width);
    await page
      .getByRole("button", { name: `Open request ${longJudge}`, exact: true })
      .click();
    const journeyBox = page.getByRole("region", { name: "Request journey" });
    await expect(journeyBox).toBeVisible();
    await expect(journeyBox).not.toContainText("USD 0.0000018600");
    await expect(journeyBox.locator('[title="US$0.00000186"]')).toHaveText(
      "US$0.0000019",
    );
    const at = journeyBox.locator("dd time").first();
    await expect(at).not.toHaveText(/T19:13|Z$/);
    await expect(at).toHaveAttribute(
      "title",
      /2026-11-22T19:13:50\.095Z \(UTC\)/,
    );
    // Send lines sit in the stage text column, like the facts.
    const facts = await journeyBox
      .locator(".journey-facts")
      .nth(2)
      .boundingBox();
    const attempts = journeyBox.getByRole("region", {
      name: "Upstream attempts",
    });
    const sends = await attempts.getByRole("list").boundingBox();
    const attemptBounds = await attempts.boundingBox();
    expect(sends.x).toBeGreaterThanOrEqual(attemptBounds.x - 1);
    expect(sends.x + sends.width).toBeLessThanOrEqual(
      attemptBounds.x + attemptBounds.width + 1,
    );
    expect(facts.width).toBeGreaterThan(0);
    // Labels wrap only between words; the principal stays on one line.
    const label = journeyBox.locator("dt", {
      hasText: "End user (client-declared)",
    });
    const lines = await label.evaluate((e) => {
      const r = document.createRange();
      r.selectNodeContents(e);
      return [...r.getClientRects()].map((x) => x.width);
    });
    expect(lines.length).toBeLessThanOrEqual(2);
    expect(await label.evaluate((e) => getComputedStyle(e).wordBreak)).toBe(
      "keep-all",
    );
    const principal = journeyBox.locator(".identifier-text", {
      hasText: "eval:rule",
    });
    const ph = await principal.evaluate(
      (e) =>
        e.getBoundingClientRect().height /
        parseFloat(getComputedStyle(e).fontSize),
    );
    expect(ph).toBeLessThan(2.2);
    await expect(principal).toHaveAttribute("title", longPrincipal);
    await shot(page, `journey-${width}`);
  });

for (const width of [1440, 390])
  test(`the session card and agent graph are inset and the graph has a time ruler at ${width}px`, async ({
    page,
  }) => {
    await mockLogs(page, width);
    const field = page.getByLabel("Session", { exact: true });
    await field.fill("run-42");
    await field.press("Enter");
    const card = page.getByLabel("Session summary");
    await expect(card).toBeVisible();
    const columns = await page.locator(".request-log-columns").boundingBox();
    const cardBox = await card.boundingBox();
    expect(Math.abs(cardBox.x - columns.x)).toBeLessThanOrEqual(1);
    await page.getByRole("button", { name: "Show agent graph" }).click();
    const graphBox = page.getByLabel("Agent session graph");
    expect(
      Math.abs((await graphBox.boundingBox()).x - columns.x),
    ).toBeLessThanOrEqual(1);
    const ruler = graphBox.getByLabel("Session time ruler");
    await expect(ruler.locator("span")).toHaveCount(5);
    await expect(ruler.locator("span").last()).toHaveText("1.7 s");
    const track = await graphBox
      .locator(".agent-step-track")
      .first()
      .boundingBox();
    for (const d of await graphBox.locator(".agent-step-duration").all()) {
      const b = await d.boundingBox();
      expect(b.x).toBeGreaterThanOrEqual(track.x - 1);
      expect(b.x + b.width).toBeLessThanOrEqual(track.x + track.width + 1);
    }
    await expect(graphBox.locator(".agent-step-duration").first()).toHaveText(
      "333 ms",
    );
    await shot(page, `session-graph-${width}`);
  });

for (const width of [390, 700])
  test(`the usage breakdown is readable at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    const config = structuredClone(fixtures.config);
    await page.route("**/api/v1/admin/**", (route) => {
      const p = new URL(route.request().url()).pathname.replace(
        "/api/v1/admin",
        "",
      );
      return route.fulfill({
        json:
          p === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : p === "/config"
              ? config
              : p === "/analytics"
                ? fixtures.report
                : { data: [], items: [] },
      });
    });
    await page.goto("/ui/#/analytics");
    const region = page.getByRole("region", { name: "Groups" });
    await expect(region).toBeVisible();
    if (width < 600) {
      const out = await region.evaluate((el) => {
        const b = el.getBoundingClientRect();
        return [...el.querySelectorAll("td")].filter(
          (td) => td.getBoundingClientRect().right > b.right + 1,
        ).length;
      });
      expect(out).toBe(0);
      await expect(
        region.locator('td[data-label="Error rate"]').first(),
      ).toBeVisible();
    } else {
      const table = region.getByRole("table");
      const parent = region.locator("xpath=..");
      const hint = parent.locator(".scroll-table-hint");
      const overflows = () =>
        region.evaluate((el) => el.scrollWidth > el.clientWidth);
      expect(await overflows()).toBe(false);
      await expect(hint).toHaveCount(0);
      await expect(
        table.getByRole("columnheader", { name: "Error rate" }),
      ).toBeVisible();

      // Exercise the wide-table path separately from the fitted Groups view.
      await table.evaluate((el) => el.style.setProperty("min-width", "60rem"));
      expect(await overflows()).toBe(true);
      await expect(hint).toBeVisible();
      expect(
        await table
          .getByRole("cell")
          .first()
          .evaluate((cell) => getComputedStyle(cell).position),
      ).toBe("sticky");
      await table.evaluate((el) => el.style.removeProperty("min-width"));
      await expect(hint).toHaveCount(0);
    }
    await region.scrollIntoViewIfNeeded();
    await shot(page, `usage-${width}`);
  });
