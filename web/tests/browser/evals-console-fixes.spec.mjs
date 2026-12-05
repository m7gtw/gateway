import { test, expect } from "./audited.mjs";
import fs from "node:fs";
import { fixtures } from "./fixtures.mjs";

// Evals console fixes: score labels, the comparison, list columns and
// empty states. Each check measures geometry, computed style, the
// address or the requests the page sends, at 1440 and 390 px.

const team = fixtures.teams[0];
// Screenshots for review go to an ignored folder only when asked.
const SHOTS = process.env.CONSOLE_SHOTS || "";
async function shot(page, name) {
  if (!SHOTS) return;
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({ path: `${SHOTS}/${name}.png`, fullPage: true });
}
const pad = (i) => String(i).padStart(2, "0");
const cost = (state, known_usd, requests, unvalued_requests) => ({
  state,
  known_usd,
  requests,
  unvalued_requests,
});
// Thirty runs of one dataset, newest first like the API.
const runs = Array.from({ length: 30 }, (_, i) => ({
  id: `run_${pad(i)}`,
  team_id: team.id,
  name: `exp-${pad(i)}`,
  dataset_id: "ds_1",
  model: "chat-default",
  status: "completed",
  total: 60,
  done: 60,
  failed: 0,
  created_at: new Date(
    Date.parse("2026-11-01T00:00:00Z") + i * 3600000,
  ).toISOString(),
  input_tokens: 1000 + i,
  output_tokens: 500,
  average_latency_ms: 150,
  score_aggregates: {
    correct: { avg: 0.77, count: 60 },
    topic: {
      avg: null,
      count: 60,
      labels: { support: 20, billing: 10, other: 30 },
    },
  },
  cost: cost("known", "0.000012000000000000", 120, 0),
})).reverse();
const byID = Object.fromEntries(runs.map((r) => [r.id, r]));
const rid = (run, item) => `eval.${run}_554f262a5dd52c8ce24752be.${item}`;

function comparison(q) {
  const ids = q.get("runs").split(",");
  const baseline = q.get("baseline") || ids[0];
  let items = ["i1", "i2", "i3"];
  if (q.get("filter") === "regressed") items = ["i2", "i3"];
  if (q.get("score") === "correct" && q.get("score_value") === "false")
    items = items.filter((i) => i === "i2");
  return {
    baseline,
    same_items: true,
    total_items: items.length,
    runs: ids.map((id, n) => ({
      ...byID[id],
      completed: 60,
      p50_latency_ms: 140,
      p95_latency_ms: 230,
      cost:
        n === 1
          ? cost("partial", "0.000004000000", 3, 1)
          : cost("known", "0.000006000000", 3, 0),
      scores: {
        correct: {
          data_type: "boolean",
          count: 60,
          avg: id === baseline ? 0.8 : 0.77,
        },
        helpfulness: {
          data_type: "numeric",
          count: 60,
          avg: id === baseline ? 4.3 : 4.43,
        },
        topic: {
          data_type: "categorical",
          count: 60,
          distribution: { billing: 10, other: 30, support: 20 },
        },
      },
      ...(id === baseline
        ? {}
        : {
            avg_delta: { correct: -0.03, helpfulness: 0.13 },
            vs_baseline: {
              correct: { improved: 1, regressed: 3, unchanged: 56, changed: 0 },
            },
          }),
    })),
    items: items.map((item, k) => ({
      item_id: item,
      input: `Question ${item}`,
      expected_output: "Answer",
      item_differs: false,
      regressed: item !== "i1",
      changed: item !== "i1",
      runs: Object.fromEntries(
        ids.map((id) => [
          id,
          {
            status: "completed",
            output: `Answer of ${id} to ${item}`,
            latency_ms: 120 + k,
            request_id: rid(id, item),
            input_tokens: 12,
            output_tokens: 5,
            cost: cost("known", "0.000002000000", 2, 0),
            scores: {
              correct: { data_type: "boolean", value: item === "i2" ? 0 : 1 },
            },
          },
        ]),
      ),
    })),
  };
}

const scoreRows = (n) =>
  Array.from({ length: n }, (_, i) => ({
    id: `score_${String(i).padStart(3, "0")}`,
    team_id: team.id,
    name: ["helpfulness", "correct", "tone"][i % 3],
    data_type: "numeric",
    value: (i % 5) + 1,
    source: ["eval", "api", "annotation"][i % 3],
    target_type: "request",
    target_id: `req-${i}`,
    created_at: "2026-11-22T16:14:00Z",
  }));

async function mock(
  page,
  { width = 1440, empty = false, scores = 260, valuation = true } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const calls = [];
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    evals: true,
    eval_capture: true,
    usage_valuation: valuation,
    request_journey: true,
  });
  config.permissions = [
    ...config.permissions,
    "evals:read",
    "evals:manage",
    "review_queues:manage",
    "reviews:annotate",
  ];
  config.docs_site_url = "/docs/";
  const allScores = empty ? [] : scoreRows(scores);
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname.replace("/api/v1/admin", "");
    calls.push({ path: p, query: Object.fromEntries(url.searchParams) });
    if (req.method() !== "GET") return route.fulfill({ json: {} });
    let data = { data: [], items: [] };
    if (p === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (p === "/config") data = config;
    else if (p === "/teams") data = { data: fixtures.teams };
    else if (p === "/evals/runs") data = { data: empty ? [] : runs };
    else if (p === "/evals/compare") data = comparison(url.searchParams);
    else if (p === "/evals/mentions") data = { data: [], unread: 0 };
    else if (p === "/evals/datasets" && !empty)
      data = {
        data: [
          {
            id: "ds_1",
            team_id: team.id,
            name: "capitals",
            item_count: 60,
            created_at: "2026-11-01T00:00:00Z",
          },
        ],
      };
    else if (p === "/evals/scores") {
      const source = url.searchParams.get("source") || "";
      const matching = allScores.filter((s) => !source || s.source === source);
      const limit = Number(url.searchParams.get("limit") || 100);
      const offset = Number(url.searchParams.get("offset") || 0);
      data = {
        data: matching.slice(offset, offset + limit),
        total: matching.length,
        offset,
        limit,
        has_more: offset + limit < matching.length,
      };
    } else if (/^\/requests\/[^/]+\/journey$/.test(p))
      data = { request: { request_id: p.split("/")[2] }, stages: [] };
    else if (p === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  return { calls, config };
}

async function openEvals(page, hash = "") {
  await page.goto("/ui/" + hash);
  await page.locator(".app-shell").waitFor();
  if (!hash) {
    const nav = page.getByRole("button", {
      name: "Open navigation",
      exact: true,
    });
    if (await nav.isVisible()) await nav.click();
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Evals", exact: true })
      .click();
  }
  await expect(page.locator(".content h1")).toHaveText("Evals");
}

const pageOverflow = (page) =>
  page.evaluate(
    () =>
      document.documentElement.scrollWidth -
      document.documentElement.clientWidth,
  );

// Header label and first-row cell edges of a DataList.
async function columnDrift(list) {
  return list.evaluate((el) => {
    const head = [...el.querySelector(".identity-list-head").children];
    const row = [...el.querySelector(".identity-row").children];
    return head.map((h, i) => ({
      label: h.textContent,
      left: Math.abs(
        h.getBoundingClientRect().left - row[i].getBoundingClientRect().left,
      ),
    }));
  });
}

for (const width of [1440, 390]) {
  test(`a categorical score lists every label with its count at ${width}px`, async ({
    page,
  }) => {
    await mock(page, { width });
    await openEvals(page);
    const list = page.getByLabel("Experiment results", { exact: true });
    const dist = list.getByLabel("topic labels of exp-29");
    await expect(dist).toHaveText("topic billing 10 · other 30 · support 20");
    await expect(list.getByText("correct 0.77 (60)").first()).toBeVisible();
    // The cell stays inside its row and its column: nothing overlaps the
    // next cell or leaves the row.
    const geometry = await dist.evaluate((el) => {
      const cell = el.closest(".identity-scopes");
      const row = el.closest(".identity-row");
      const next = cell.nextElementSibling;
      const c = cell.getBoundingClientRect();
      const r = row.getBoundingClientRect();
      const d = el.getBoundingClientRect();
      const n = next.getBoundingClientRect();
      // The label cell and the next cell share no area (rows on a phone
      // stack the cells; wide screens put them side by side).
      const overlap = !(
        n.left >= c.right - 1 ||
        n.right <= c.left + 1 ||
        n.top >= c.bottom - 1 ||
        n.bottom <= c.top + 1
      );
      return {
        insideRow: d.left >= r.left - 1 && d.right <= r.right + 1,
        insideCell: d.right <= c.right + 1 && d.bottom <= c.bottom + 1,
        clearOfNext: !overlap,
      };
    });
    expect(geometry).toEqual({
      insideRow: true,
      insideCell: true,
      clearOfNext: true,
    });
    await shot(page, `experiments-${width}`);
    expect(await pageOverflow(page)).toBeLessThanOrEqual(0);
  });
}

test("the comparison has chips, a score filter, deltas, request links, tokens and cost, and its address restores it", async ({
  page,
}) => {
  const { calls } = await mock(page);
  await openEvals(page);
  // Candidate runs: latest on the newest run of the dataset; baseline on
  // the oldest picked run (the default baseline).
  const list = page.getByLabel("Experiment results", { exact: true });
  const row = (name) => list.locator(".identity-row", { hasText: name });
  await expect(row("exp-29").locator(".evals-chip.latest")).toHaveText(
    "latest",
  );
  await expect(row("exp-28").locator(".evals-chip")).toHaveCount(0);
  // Picks survive paging: the oldest runs are on the second page.
  await page.getByLabel("Select run exp-29 for comparison").check();
  await page
    .getByLabel("Experiment list pages")
    .getByRole("button", { name: "Next" })
    .click();
  for (const name of ["exp-01", "exp-00"])
    await page.getByLabel(`Select run ${name} for comparison`).check();
  await expect(row("exp-00").locator(".evals-chip.baseline")).toHaveText(
    "baseline",
  );
  await page.getByRole("button", { name: "Compare runs (3)" }).click();
  const panel = page.getByLabel("Run comparison");
  await expect(page).toHaveURL(
    /#\/evals\/compare\?runs=run_00,run_01,run_29&baseline=run_00$/,
  );
  const compared = panel.getByLabel("Compared runs");
  await expect(
    compared.locator("li", { hasText: "exp-00" }).locator(".evals-chip"),
  ).toHaveText(["baseline"]);
  await expect(
    compared.locator("li", { hasText: "exp-29" }).locator(".evals-chip"),
  ).toHaveText(["latest"]);
  // Each run's average against the baseline, with its sign.
  await expect(
    panel.getByLabel("exp-01 correct against the baseline"),
  ).toHaveText("−0.03 vs baseline");
  await expect(
    panel.getByLabel("exp-01 helpfulness against the baseline"),
  ).toHaveText("+0.13 vs baseline");
  await expect(
    panel.getByLabel("exp-00 correct against the baseline"),
  ).toHaveCount(0);
  await expect(
    panel.getByLabel("exp-01 correct", { exact: true }),
  ).toContainText("0.77 (60)");
  // Tokens and cost per run in the summary and per item.
  await expect(panel.getByLabel("Cost of exp-01", { exact: true })).toHaveText(
    "US$0.000004 (partial)",
  );
  await expect(panel.getByLabel("Tokens of exp-01")).toContainText(
    "1,001 in · 500 out",
  );
  await expect(panel.getByLabel("Usage of exp-29 on i1")).toContainText(
    "12 in · 5 out",
  );
  await expect(panel.getByLabel("Cost of exp-29 on i1")).toHaveText(
    "US$0.000002",
  );
  // Every run's answer links to its request.
  const item = panel.getByLabel("Compared item i1");
  for (const id of ["run_00", "run_01", "run_29"])
    await expect(
      item.getByRole("link", { name: `Open request ${rid(id, "i1")}` }),
    ).toHaveAttribute(
      "href",
      `#/logs/request/${encodeURIComponent(rid(id, "i1"))}`,
    );
  // Summary headers align like their cells (numbers right).
  const pairs = await panel
    .getByRole("table", { name: "Run summary" })
    .evaluate((t) => {
      const heads = [...t.querySelectorAll("th")];
      const cells = [...t.querySelector("tbody tr").children];
      return heads.map((h, i) => [
        h.textContent,
        getComputedStyle(h).textAlign,
        getComputedStyle(cells[i]).textAlign,
      ]);
    });
  for (const [name, h, c] of pairs) expect(h, name).toBe(c);
  expect(pairs.map((p) => p[0])).toContain("Cost");

  // Baseline, item filter and score filter, all in the address.
  await panel.getByLabel("Comparison baseline").selectOption("run_01");
  await panel.getByLabel("Comparison filter").selectOption("regressed");
  await panel.getByLabel("Filter score").selectOption("correct");
  // A boolean offers every operator and true/false.
  await expect(
    panel.getByLabel("Filter operator").locator("option"),
  ).toHaveCount(6);
  await panel.getByLabel("Filter value").selectOption("false");
  await panel.getByLabel("Filter run").selectOption("run_29");
  await panel.getByRole("button", { name: "Apply" }).click();
  await expect(panel.getByLabel("Compared item i2")).toBeVisible();
  await expect(panel.getByLabel("Compared item i3")).toHaveCount(0);
  const last = () => calls.filter((c) => c.path === "/evals/compare").at(-1);
  expect(last().query).toMatchObject({
    runs: "run_00,run_01,run_29",
    baseline: "run_01",
    filter: "regressed",
    score: "correct",
    score_op: "eq",
    score_value: "false",
    score_run: "run_29",
    offset: "0",
  });
  const hash =
    "#/evals/compare?runs=run_00,run_01,run_29&baseline=run_01&items=regressed&score=correct&op=eq&value=false&score_run=run_29";
  await expect(page).toHaveURL(new RegExp(hash.replace(/[?.]/g, "\\$&") + "$"));
  await shot(page, "compare-filtered-1440");
  // A label only takes = and ≠.
  await panel.getByLabel("Filter score").selectOption("topic");
  await expect(
    panel.getByLabel("Filter operator").locator("option"),
  ).toHaveText(["=", "≠"]);

  // Reload: the same comparison comes back, and asks the same question.
  const before = calls.length;
  await page.reload();
  await expect(page.locator(".content h1")).toHaveText("Evals");
  const again = page.getByLabel("Run comparison");
  await expect(again.getByLabel("Comparison baseline")).toHaveValue("run_01");
  await expect(again.getByLabel("Comparison filter")).toHaveValue("regressed");
  await expect(again.getByLabel("Filter score")).toHaveValue("correct");
  await expect(again.getByLabel("Filter value")).toHaveValue("false");
  await expect(again.getByLabel("Filter run")).toHaveValue("run_29");
  await expect(again.getByLabel("Compared item i2")).toBeVisible();
  const reloaded = calls
    .slice(before)
    .filter((c) => c.path === "/evals/compare")
    .at(-1);
  expect(reloaded.query).toMatchObject(last().query);
  await expect(page).toHaveURL(new RegExp(hash.replace(/[?.]/g, "\\$&") + "$"));
  // The compared runs show as picked (exp-29 is on the first page).
  await expect(
    page.getByLabel("Select run exp-29 for comparison"),
  ).toBeChecked();
  await expect(
    page.getByLabel("Select run exp-28 for comparison"),
  ).not.toBeChecked();

  // Clearing the score filter and closing go back to #/evals.
  await again.getByRole("button", { name: "Clear", exact: true }).click();
  await expect(page).toHaveURL(/baseline=run_01&items=regressed$/);
  await again.getByRole("button", { name: "Close comparison" }).click();
  await expect(page).toHaveURL(/#\/evals$/);
  await expect(page.getByLabel("Run comparison")).toHaveCount(0);
});

test("a pasted comparison link opens the comparison directly", async ({
  page,
}) => {
  const { calls } = await mock(page);
  await openEvals(
    page,
    "#/evals/compare?runs=run_03,run_04&baseline=run_04&items=changed",
  );
  const panel = page.getByLabel("Run comparison");
  await expect(panel.getByLabel("Comparison baseline")).toHaveValue("run_04");
  await expect(panel.getByLabel("Comparison filter")).toHaveValue("changed");
  const call = calls.filter((c) => c.path === "/evals/compare").at(-1);
  expect(call.query).toMatchObject({
    runs: "run_03,run_04",
    baseline: "run_04",
    filter: "changed",
  });
  await expect(page.getByRole("tab", { name: /^Experiments/ })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  // Back returns to where the reader came from; the page does not rewrite
  // the link to #/evals on load.
  await expect(page).toHaveURL(/#\/evals\/compare\?runs=run_03,run_04/);
});

test("the comparison is cards on a phone with every run's tokens, cost and request", async ({
  page,
}) => {
  await mock(page, { width: 390 });
  await openEvals(page, "#/evals/compare?runs=run_00,run_01");
  const panel = page.getByLabel("Run comparison");
  const items = page.getByRole("region", { name: "Items side by side" });
  const card = items.locator('td[data-label="exp-01"]').first();
  await expect(card).toContainText("12 in · 5 out");
  await expect(card).toContainText("US$0.000002");
  await expect(card.getByRole("link")).toHaveCount(1);
  await expect(
    page
      .getByRole("region", { name: "Runs side by side" })
      .locator('td[data-label="Cost"]'),
  ).toHaveCount(2);
  for (const name of ["Runs side by side", "Items side by side"]) {
    const out = await page.getByRole("region", { name }).evaluate((el) => {
      const box = el.getBoundingClientRect();
      return [...el.querySelectorAll("td, td *")].filter(
        (e) => e.getBoundingClientRect().right > box.right + 1,
      ).length;
    });
    expect(out, name).toBe(0);
  }
  const filter = panel.getByLabel("Score filter");
  const box = await filter.boundingBox();
  const panelBox = await panel.boundingBox();
  expect(box.x + box.width).toBeLessThanOrEqual(
    panelBox.x + panelBox.width + 1,
  );
  await shot(page, "compare-390");
  expect(await pageOverflow(page)).toBeLessThanOrEqual(0);
});

test("without valuation rights the comparison shows no cost column", async ({
  page,
}) => {
  await mock(page, { valuation: false });
  await openEvals(page, "#/evals/compare?runs=run_00,run_01");
  const panel = page.getByLabel("Run comparison");
  await expect(panel.getByLabel("Usage of exp-01 on i1")).toContainText(
    "12 in · 5 out",
  );
  await expect(panel.getByLabel("Cost of exp-01", { exact: true })).toHaveCount(
    0,
  );
  await expect(panel.getByLabel("Cost of exp-01 on i1")).toHaveCount(0);
});

for (const width of [1440, 390]) {
  test(`lists have columns, saved views, paging and a CSV of every matching row at ${width}px`, async ({
    page,
  }) => {
    await mock(page, { width });
    await openEvals(page);
    const list = page.getByLabel("Experiment results", { exact: true });
    const tools = page.getByLabel("Experiment list tools");
    // Paging: 25 rows, then the rest.
    await expect(list.locator(".identity-row")).toHaveCount(25);
    const pager = page.getByLabel("Experiment list pages");
    await expect(pager.getByRole("status")).toHaveText("1–25 of 30");
    await pager.getByRole("button", { name: "Next" }).click();
    await expect(pager.getByRole("status")).toHaveText("26–30 of 30");
    await expect(list.locator(".identity-row")).toHaveCount(5);
    await pager.getByLabel("Rows per page").selectOption("50");
    await expect(pager.getByRole("status")).toHaveText("1–30 of 30");

    // Export: every matching row (not the page), the visible columns, exact
    // amounts.
    await pager.getByLabel("Rows per page").selectOption("25");
    const download = page.waitForEvent("download");
    await tools.getByRole("button", { name: "Export CSV" }).click();
    const file = await download;
    expect(file.suggestedFilename()).toBe("m7gtw-experiments.csv");
    const csv = fs.readFileSync(await file.path(), "utf8").split("\r\n");
    expect(csv).toHaveLength(31);
    expect(csv[0]).toBe("RUN,STATUS,SCORES,USAGE,COST");
    expect(csv[1]).toBe(
      "exp-29,completed,correct 0.77 (60); topic: billing 10 · other 30 · support 20,1529,0.000012",
    );

    // Columns: hiding one changes header and rows together, and survives a
    // reload (kept per viewer in browser storage).
    await tools.getByText(/^Columns/).click();
    await page.getByLabel("Show usage column").uncheck();
    await expect(page.getByLabel("Show run column")).toBeDisabled();
    const heads = list.locator(".identity-list-head span");
    await expect(heads).toHaveText([
      "RUN",
      "STATUS",
      "SCORES",
      "COST",
      "ACTIONS",
    ]);
    if (width === 1440)
      for (const c of await columnDrift(list))
        expect(c.left, c.label).toBeLessThanOrEqual(1);
    await page.getByLabel("Show dataset column").check();
    await expect(heads).toHaveText([
      "RUN",
      "DATASET",
      "STATUS",
      "SCORES",
      "COST",
      "ACTIONS",
    ]);
    const stored = await page.evaluate(() =>
      Object.keys(localStorage).filter((k) => k.startsWith("m7gtw.list.v1.")),
    );
    expect(stored).toEqual([
      "m7gtw.list.v1.user_synthetic_admin.evals.experiments",
    ]);

    // A saved view keeps the columns and the filter.
    await tools.getByLabel("Search experiments").fill("exp-0");
    await expect(tools.getByRole("status")).toHaveText("10 rows");
    await tools.getByRole("button", { name: "Save view" }).click();
    await tools.getByLabel("View name").fill("first ten");
    await tools.getByRole("button", { name: "Save", exact: true }).click();
    await tools.getByLabel("Search experiments").fill("");
    await expect(tools.getByRole("status")).toHaveText("30 rows");
    await page.reload();
    await expect(page.locator(".content h1")).toHaveText("Evals");
    await expect(heads).toHaveText([
      "RUN",
      "DATASET",
      "STATUS",
      "SCORES",
      "COST",
      "ACTIONS",
    ]);
    await page
      .getByLabel("Experiment list tools")
      .getByLabel("Saved view")
      .selectOption("first ten");
    await expect(
      page.getByLabel("Experiment list tools").getByLabel("Search experiments"),
    ).toHaveValue("exp-0");
    await expect(list.locator(".identity-row")).toHaveCount(10);
    await shot(page, `list-tools-${width}`);

    // Nothing in the toolbar or pager lays out past the page.
    for (const box of [
      await page.getByLabel("Experiment list tools").boundingBox(),
      await pager.boundingBox(),
    ])
      expect(box.x + box.width).toBeLessThanOrEqual(width);
    expect(await pageOverflow(page)).toBeLessThanOrEqual(0);
  });
}

test("the score list pages through the server and the tab counts them all", async ({
  page,
}) => {
  const { calls } = await mock(page, { scores: 260 });
  await openEvals(page);
  const tab = page.getByRole("tab", { name: /^Scores/ });
  await expect(tab).toContainText("260");
  await tab.click();
  const list = page.getByLabel("Score results", { exact: true });
  await expect(list.locator(".identity-row")).toHaveCount(25);
  const pager = page.getByLabel("Score list pages");
  await expect(pager.getByRole("status")).toHaveText("1–25 of 260");
  await pager.getByRole("button", { name: "Next" }).click();
  await expect(pager.getByRole("status")).toHaveText("26–50 of 260");
  expect(
    calls.filter((c) => c.path === "/evals/scores").at(-1).query,
  ).toMatchObject({
    limit: "25",
    offset: "25",
  });
  // Export reads every page of 500 from the server.
  const download = page.waitForEvent("download");
  await page
    .getByLabel("Score list tools")
    .getByRole("button", { name: "Export CSV" })
    .click();
  const csv = fs
    .readFileSync(await (await download).path(), "utf8")
    .split("\r\n");
  expect(csv).toHaveLength(261);
  expect(csv[0]).toBe("SCORE,VALUE,TARGET,SOURCE");
  expect(
    calls.some((c) => c.path === "/evals/scores" && c.query.limit === "500"),
  ).toBe(true);
  // A filter goes to the server and pages from the start.
  await page
    .getByLabel("Score list tools")
    .getByLabel("Source", { exact: true })
    .selectOption("annotation");
  await expect(pager.getByRole("status")).toHaveText("1–25 of 86");
  expect(
    calls.filter((c) => c.path === "/evals/scores").at(-1).query,
  ).toMatchObject({
    source: "annotation",
    offset: "0",
  });
  await shot(page, "scores-1440");
  // The tab keeps the unfiltered total.
  await expect(tab).toContainText("260");
});

test("lists work when browser storage refuses", async ({ page }) => {
  await page.addInitScript(() => {
    for (const m of ["getItem", "setItem"])
      Storage.prototype[m] = () => {
        throw new Error("blocked");
      };
  });
  await mock(page);
  await openEvals(page);
  const list = page.getByLabel("Experiment results", { exact: true });
  await expect(list.locator(".identity-row")).toHaveCount(25);
  await page
    .getByLabel("Experiment list tools")
    .getByText(/^Columns/)
    .click();
  await page.getByLabel("Show cost column").uncheck();
  await expect(list.locator(".identity-list-head span")).toHaveText([
    "RUN",
    "STATUS",
    "SCORES",
    "USAGE",
    "ACTIONS",
  ]);
});

for (const width of [1440, 390]) {
  test(`empty Evals screens explain the object and link the guide at ${width}px`, async ({
    page,
  }) => {
    await mock(page, { width, empty: true });
    await openEvals(page);
    const notes = [
      ["Experiments", "No experiments yet", "#how-an-experiment-runs"],
      ["Datasets", "No datasets yet", "#concepts"],
      // With evaluators off (the mock) the tab says so.
      ["Evaluators", "Evaluators are off", "#concepts"],
      // The Live tab is Captures, and its rules are evaluators.
      ["Captures", "No captures yet", "#evaluating-real-traffic-eval_capture"],
      [
        "Annotation",
        "No annotation queues",
        "#evaluating-real-traffic-eval_capture",
      ],
      [
        "Analytics",
        "Choose a team and a score, then Analyze",
        "#score-analytics",
      ],
      ["Scores", "No scores yet", "#feedback-from-applications"],
      ["Score configs", "No score configs yet", "#concepts"],
      [
        "Mentions",
        "No unread mentions.",
        "#evaluating-real-traffic-eval_capture",
      ],
    ];
    const select = async (name) => {
      const t = page.getByRole("tab", { name: new RegExp("^" + name) });
      if (await t.isVisible()) return t.click();
      await page.getByRole("button", { name: /^More/ }).click();
      await page
        .getByRole("menuitem", { name: new RegExp("^" + name) })
        .click();
    };
    for (const [tab, title, anchor] of notes) {
      await select(tab);
      const note = page.getByRole("note", { name: title });
      await expect(note).toBeVisible();
      await expect(
        note.getByRole("link", { name: "Read the guide" }),
      ).toHaveAttribute("href", "/docs/features/evals/" + anchor);
      // Body text, not a faint 11 px caption; inside the page.
      const style = await note.evaluate((e) => {
        const p = e.querySelectorAll("p")[1];
        const r = e.getBoundingClientRect();
        return {
          size: parseFloat(getComputedStyle(p).fontSize),
          words: p.textContent.split(" ").length,
          right: r.right,
        };
      });
      expect(style.size, title).toBeGreaterThanOrEqual(12);
      expect(style.words, title).toBeGreaterThanOrEqual(15);
      expect(style.right, title).toBeLessThanOrEqual(width);
      await shot(page, `empty-${tab.replace(" ", "-").toLowerCase()}-${width}`);
    }
    expect(await pageOverflow(page)).toBeLessThanOrEqual(0);
  });
}
