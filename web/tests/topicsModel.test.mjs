import { test } from "node:test";
import assert from "node:assert/strict";
import {
  approxUSD,
  changeText,
  columnValue,
  divideDecimal,
  embeddingChanged,
  embeddingLockText,
  errorRate,
  estimateRows,
  mapActions,
  mapStatus,
  parseTopicsHash,
  percent,
  runFacetNotes,
  runFacets,
  scatterDots,
  settingFields,
  settingsBlock,
  settingsDraft,
  sortTopics,
  summaryText,
  topicCells,
  topicChange,
  topicColors,
  topicColumns,
  topicNeutral,
  topicTerm,
  topicsHash,
  topicsHref,
  topicsPermissionLabels,
  treemap,
  treemapItems,
  unassignedShare,
  validateSettings,
} from "../src/topicsModel.ts";

// The Topics screen's model, without a browser.

const metric = (units, extra = {}) => ({
  topic_id: "",
  units,
  traces: units,
  cost_usd: undefined,
  duration_p50_us: 0,
  duration_p95_us: 0,
  errors: 0,
  input_tokens: 0,
  output_tokens: 0,
  eval_passed: 0,
  eval_failed: 0,
  ...extra,
});
const topic = (id, name, units, extra = {}) => ({
  id,
  map_id: "map-1",
  facet: "intent",
  kind: "cluster",
  name,
  description: "",
  name_pinned: false,
  named: true,
  member_count: units ?? 0,
  findings_muted: false,
  first_seen_at: "2026-11-20T00:00:00Z",
  updated_at: "2026-11-25T00:00:00Z",
  metrics: units === null ? undefined : metric(units, { topic_id: id }),
  share: 0,
  new: false,
  ...extra,
});

test("the address keeps the tab, the map, the facet, the view and a topic", () => {
  assert.deepEqual(parseTopicsHash("#/topics"), {
    tab: "explore",
    map: "",
    facet: "",
    view: "table",
    topic: "",
  });
  const a = parseTopicsHash(
    "#/topics/tp_1?map=map-1&facet=intent&view=scatter",
  );
  assert.equal(a.topic, "tp_1");
  assert.equal(a.view, "scatter");
  assert.equal(
    topicsHref(a),
    "#/topics/tp_1?map=map-1&facet=intent&view=scatter",
  );
  assert.equal(topicsHref({ tab: "settings" }), "#/topics?tab=settings");
  assert.equal(topicsHref({ tab: "explore", view: "table" }), "#/topics");
  // An unknown tab or view falls back instead of drawing nothing.
  assert.equal(parseTopicsHash("#/topics?tab=nope&view=pie").tab, "explore");
  assert.equal(parseTopicsHash("#/topics?tab=nope&view=pie").view, "table");
  // A malformed escape is not an exception.
  assert.equal(parseTopicsHash("#/topics/%E0%A4%A").topic, "");
  for (const hash of ["#/topics", "#/topics?map=a", "#/topics/tp_1"])
    assert.ok(topicsHash.test(hash), hash);
  for (const hash of ["#/topicsx", "#/evals", "#/traces?q=topic.intent:x"])
    assert.ok(!topicsHash.test(hash), hash);
});

test("the topic term is written as the query language reads it", () => {
  assert.equal(
    topicTerm("intent", "name", "Refund requests"),
    'topic.intent:"Refund requests"',
  );
  assert.equal(
    topicTerm("intent", "name", 'say "hi" \\ bye'),
    'topic.intent:"say \\"hi\\" \\\\ bye"',
  );
  assert.equal(topicTerm("issues", "outlier"), "topic.issues:outlier");
  assert.equal(topicTerm("issues", "none"), "topic.issues:none");
  assert.equal(topicTerm("issues", "any"), "topic.issues:*");
});

test("a map's state is worded with the reason the server kept", () => {
  assert.deepEqual(mapStatus({ status: "active" }), {
    label: "Active",
    tone: "ok",
    detail: "",
  });
  const provider = mapStatus({
    status: "paused_provider",
    status_reason: "provider_refused: the naming model call was refused (401)",
  });
  assert.equal(provider.tone, "danger");
  assert.match(provider.detail, /401/);
  assert.equal(mapStatus({ status: "paused_budget" }).tone, "warning");
  assert.match(mapStatus({ status: "paused_budget" }).detail, /budget/);
  assert.equal(mapStatus({ status: "complete" }).label, "Complete");
  assert.equal(mapStatus({ status: "failed" }).tone, "danger");
  // A state this console does not know is shown as it is, never hidden.
  assert.equal(mapStatus({ status: "draining" }).label, "draining");
});

test("only a live map is refreshed, paused or resumed", () => {
  const live = { kind: "live", status: "active" };
  assert.deepEqual(mapActions(live), {
    refresh: true,
    pause: true,
    resume: false,
  });
  for (const status of ["paused", "paused_budget", "paused_provider"])
    assert.deepEqual(mapActions({ kind: "live", status }), {
      refresh: false,
      pause: false,
      resume: true,
    });
  assert.deepEqual(mapActions({ kind: "snapshot", status: "complete" }), {
    refresh: false,
    pause: false,
    resume: false,
  });
});

test("shares and rates are percentages, never an empty cell", () => {
  assert.equal(percent(0.1234), "12.3%");
  assert.equal(percent(0), "0.0%");
  assert.equal(percent(1), "100.0%");
  assert.equal(percent(0.0004), "<0.1%");
  assert.equal(percent(null), "—");
  assert.equal(percent(undefined), "—");
  assert.equal(percent(Number.NaN), "—");
  assert.equal(percent(0.5, 0), "50%");
  assert.equal(errorRate(metric(200, { errors: 5 })), 0.025);
  // No trace read: no rate, not a zero rate.
  assert.equal(errorRate(metric(0)), null);
  assert.equal(errorRate(undefined), null);
});

test("an average cost divides the exact decimal without a float", () => {
  assert.equal(divideDecimal("1.000000000000", 3), "0.33333333");
  assert.equal(divideDecimal("0.000001860000", 2), "0.00000093");
  assert.equal(divideDecimal("12", 4), "3.00000000");
  // Larger than a float keeps exactly.
  assert.equal(divideDecimal("90071992547409.93", 1, 2), "90071992547409.93");
  assert.equal(divideDecimal("0.02", 3, 4), "0.0067");
  assert.equal(divideDecimal(undefined, 3), null);
  assert.equal(divideDecimal("abc", 3), null);
  assert.equal(divideDecimal("1", 0), null);
  assert.equal(divideDecimal("1", 1.5), null);
});

test("a row's cells: unknown cost is Unknown, missing figures are dashes", () => {
  const known = topicCells(
    topic("a", "Refunds", 40, {
      share: 0.4,
      pass_rate: 0.9,
      metrics: metric(40, {
        cost_usd: "0.120000000000",
        duration_p50_us: 800_000,
        duration_p95_us: 2_500_000,
        errors: 2,
        input_tokens: 1200,
        output_tokens: 300,
      }),
      previous: metric(20),
    }),
  );
  assert.equal(known.units, "40");
  assert.equal(known.share, "40.0%");
  assert.equal(known.spend, "US$0.12");
  assert.equal(known.avg_cost, "US$0.003");
  assert.equal(known.p50, "800.0 ms");
  assert.equal(known.p95, "2.50 s");
  assert.equal(known.error_rate, "5.0%");
  assert.equal(known.pass_rate, "90.0%");
  assert.equal(known.tokens, "1,500");
  assert.equal(known.change, "+100%");

  const unknown = topicCells(topic("b", "Billing", 10));
  assert.equal(unknown.spend, "Unknown");
  assert.equal(unknown.avg_cost, "Unknown");
  assert.equal(unknown.p95, "—");
  assert.equal(unknown.pass_rate, "—");

  const empty = topicCells(topic("c", "Quiet", null));
  for (const column of ["units", "share", "spend", "avg_cost", "tokens"])
    assert.equal(empty[column], "—", column);
});

test("the change is against the previous window", () => {
  assert.deepEqual(
    topicChange({ metrics: metric(30), previous: metric(20), new: false }),
    { kind: "delta", ratio: 0.5 },
  );
  assert.equal(
    changeText(
      topicChange({ metrics: metric(15), previous: metric(20), new: false }),
    ),
    "−25%",
  );
  assert.equal(
    changeText(
      topicChange({ metrics: metric(20), previous: metric(20), new: false }),
    ),
    "0%",
  );
  // First seen in the window: new, whatever the figures say.
  assert.equal(
    changeText(topicChange({ metrics: metric(9), new: true })),
    "new",
  );
  // No previous window (a snapshot) or none with units: nothing to compare.
  assert.equal(
    changeText(topicChange({ metrics: metric(9), new: false })),
    "—",
  );
  assert.equal(
    changeText(
      topicChange({ metrics: metric(9), previous: metric(0), new: false }),
    ),
    "—",
  );
  // The topic went quiet: all of it is gone, not "no change".
  assert.equal(
    changeText(topicChange({ previous: metric(8), new: false })),
    "−100%",
  );
  assert.equal(
    changeText(
      topicChange({ metrics: metric(2600), previous: metric(100), new: false }),
    ),
    "+2,500%",
  );
});

test("cost columns exist only when the server shows costs", () => {
  assert.ok(topicColumns(true).includes("spend"));
  assert.ok(topicColumns(true).includes("avg_cost"));
  assert.deepEqual(topicColumns(false), [
    "name",
    "units",
    "share",
    "p50",
    "p95",
    "error_rate",
    "pass_rate",
    "tokens",
    "change",
  ]);
});

test("sorting works on every column, with unknown values last", () => {
  const rows = [
    topic("a", "Alpha", 10, {
      share: 0.1,
      metrics: metric(10, { cost_usd: "5", duration_p95_us: 100 }),
    }),
    topic("b", "Beta", 50, {
      share: 0.5,
      pass_rate: 0.4,
      metrics: metric(50, { cost_usd: "1", duration_p95_us: 900, errors: 5 }),
    }),
    topic("c", "Gamma", 30, { share: 0.3, pass_rate: 0.8 }),
    topic("d", "Delta", null),
  ];
  const ids = (column, dir) =>
    sortTopics(rows, column, dir).map((r) => r.row.id);
  assert.deepEqual(ids("units", "desc"), ["b", "c", "a", "d"]);
  assert.deepEqual(ids("units", "asc"), ["a", "c", "b", "d"]);
  assert.deepEqual(ids("name", "asc"), ["a", "b", "d", "c"]);
  assert.deepEqual(ids("name", "desc"), ["c", "d", "b", "a"]);
  assert.deepEqual(ids("share", "desc"), ["b", "c", "a", "d"]);
  // Unknown spend sorts last in both directions, never as zero.
  assert.deepEqual(ids("spend", "desc"), ["a", "b", "d", "c"]);
  assert.deepEqual(ids("spend", "asc"), ["b", "a", "d", "c"]);
  assert.deepEqual(ids("avg_cost", "desc"), ["a", "b", "d", "c"]);
  assert.deepEqual(ids("p95", "desc"), ["b", "a", "d", "c"]);
  assert.deepEqual(ids("pass_rate", "asc"), ["b", "c", "a", "d"]);
  assert.deepEqual(ids("error_rate", "desc"), ["b", "a", "c", "d"]);
  for (const column of topicColumns(true))
    assert.equal(sortTopics(rows, column, "desc").length, rows.length, column);
  assert.equal(columnValue(rows[3], "units"), null);
  assert.equal(columnValue(rows[2], "spend"), null);
});

test("a new topic sorts above any growth, and a child stays under its parent", () => {
  const rows = [
    topic("g", "Group", 60, { kind: "group" }),
    topic("g1", "Child small", 10, { parent_id: "g" }),
    topic("g2", "Child large", 50, { parent_id: "g" }),
    topic("x", "Other", 80, { previous: metric(40) }),
    topic("n", "Newcomer", 5, { new: true }),
    topic("o", "Orphan", 7, { parent_id: "retired-parent" }),
  ];
  const byUnits = sortTopics(rows, "units", "desc");
  assert.deepEqual(
    byUnits.map((r) => [r.row.id, r.depth]),
    [
      ["x", 0],
      ["g", 0],
      ["g2", 1],
      ["g1", 1],
      ["o", 0],
      ["n", 0],
    ],
  );
  assert.equal(sortTopics(rows, "change", "desc")[0].row.id, "n");
  // A cycle in the data is drawn once, not forever.
  const loop = [
    topic("p", "P", 1, { parent_id: "q" }),
    topic("q", "Q", 1, { parent_id: "p" }),
    topic("s", "Self", 1, { parent_id: "s" }),
  ];
  assert.deepEqual(
    sortTopics(loop, "units", "desc").map((r) => r.row.id),
    ["s"],
  );
});

test("the units outside every topic have their own share", () => {
  const list = {
    topics: [topic("a", "A", 60), topic("b", "B", 20)],
    unassigned: metric(20),
  };
  assert.equal(unassignedShare(list), 0.2);
  assert.equal(unassignedShare({ topics: list.topics, unassigned: null }), 0);
  assert.equal(unassignedShare({ topics: [], unassigned: null }), null);
});

test("colors: the five largest topics take the palette in order", () => {
  const rows = [
    topic("g", "Group", 500, { kind: "group" }),
    ...[70, 10, 50, 30, 90, 20, 40].map((n) => topic(`t${n}`, `T${n}`, n)),
  ];
  const colors = topicColors(rows);
  assert.equal(colors.get("t90"), 0);
  assert.equal(colors.get("t70"), 1);
  assert.equal(colors.get("t50"), 2);
  assert.equal(colors.get("t40"), 3);
  assert.equal(colors.get("t30"), 4);
  assert.equal(colors.get("t20"), topicNeutral);
  assert.equal(colors.get("t10"), topicNeutral);
  // A group is drawn through its children: it takes no color.
  assert.equal(colors.has("g"), false);
  // The same input in another order gives the same colors.
  assert.deepEqual(
    [...topicColors([...rows].reverse())].sort(),
    [...colors].sort(),
  );
});

test("the treemap tiles the box exactly, areas in proportion", () => {
  const items = [
    { id: "a", value: 6 },
    { id: "b", value: 6 },
    { id: "c", value: 4 },
    { id: "d", value: 3 },
    { id: "e", value: 2 },
    { id: "f", value: 2 },
    { id: "g", value: 1 },
    { id: "zero", value: 0 },
    { id: "neg", value: -4 },
  ];
  const W = 600;
  const H = 400;
  const rects = treemap(items, W, H);
  assert.deepEqual(rects.map((r) => r.id).sort(), [
    "a",
    "b",
    "c",
    "d",
    "e",
    "f",
    "g",
  ]);
  const total = 24;
  let area = 0;
  for (const r of rects) {
    assert.ok(r.x >= -1e-6 && r.y >= -1e-6, r.id);
    assert.ok(r.x + r.w <= W + 1e-6 && r.y + r.h <= H + 1e-6, r.id);
    assert.ok(r.w > 0 && r.h > 0, r.id);
    assert.ok(
      Math.abs(r.w * r.h - (r.value / total) * W * H) < 1e-6,
      `area of ${r.id}`,
    );
    area += r.w * r.h;
  }
  assert.ok(Math.abs(area - W * H) < 1e-6);
  // No two tiles overlap.
  for (let i = 0; i < rects.length; i++)
    for (let j = i + 1; j < rects.length; j++) {
      const a = rects[i];
      const b = rects[j];
      const overlapW = Math.min(a.x + a.w, b.x + b.w) - Math.max(a.x, b.x);
      const overlapH = Math.min(a.y + a.h, b.y + b.h) - Math.max(a.y, b.y);
      assert.ok(overlapW < 1e-6 || overlapH < 1e-6, `${a.id} over ${b.id}`);
    }
  // Squarified: no tile of this set is a sliver.
  for (const r of rects)
    assert.ok(Math.max(r.w / r.h, r.h / r.w) < 4, `aspect of ${r.id}`);
  assert.deepEqual(treemap([], W, H), []);
  assert.deepEqual(treemap([{ id: "a", value: 0 }], W, H), []);
  assert.deepEqual(treemap(items, 0, H), []);
  const one = treemap([{ id: "only", value: 3 }], W, H);
  assert.deepEqual(one, [{ id: "only", value: 3, x: 0, y: 0, w: W, h: H }]);
});

test("the treemap weighs by units or by known spend, leaves only", () => {
  const rows = [
    topic("g", "Group", 90, { kind: "group" }),
    topic("a", "A", 60, { metrics: metric(60, { cost_usd: "0.5" }) }),
    topic("b", "B", 30),
    topic("c", "C", null),
  ];
  assert.deepEqual(treemapItems(rows, "units"), [
    { id: "a", value: 60 },
    { id: "b", value: 30 },
  ]);
  // Unknown spend has no area: it is not drawn as zero-cost.
  assert.deepEqual(treemapItems(rows, "spend"), [{ id: "a", value: 0.5 }]);
});

test("the scatter maps [-1, 1] to the plot, y up, outliers neutral", () => {
  const colors = new Map([["t1", 0]]);
  const dots = scatterDots(
    [
      { team_id: "team", unit_id: "u1", topic_id: "t1", x: -1, y: -1 },
      { team_id: "team", unit_id: "u2", topic_id: "t1", x: 1, y: 1 },
      { team_id: "team", unit_id: "u3", topic_id: "", x: 0, y: 0 },
      { team_id: "team", unit_id: "u4", topic_id: "t9", x: 5, y: -5 },
    ],
    colors,
    400,
    10,
  );
  assert.deepEqual(
    dots.map((d) => [d.cx, d.cy]),
    [
      [10, 390],
      [390, 10],
      [200, 200],
      // Out of range: clamped to the edge, not drawn off the plot.
      [390, 390],
    ],
  );
  assert.equal(dots[0].color, 0);
  assert.equal(dots[2].outlier, true);
  assert.equal(dots[2].color, topicNeutral);
  // A topic past the palette (or retired since the fit) is neutral.
  assert.equal(dots[3].color, topicNeutral);
  assert.equal(dots[3].outlier, false);
  assert.equal(new Set(dots.map((d) => d.key)).size, 4);
});

test("hidden content is said, never an empty cell", () => {
  const base = {
    team_id: "team",
    unit_id: "u",
    unit_type: "trace",
    facet: "intent",
    state: "applicable",
    assigned: true,
    unit_start: "2026-11-25T10:00:00Z",
  };
  assert.deepEqual(summaryText({ ...base, summary: "Asks for a refund" }), {
    text: "Asks for a refund",
    hidden: false,
    content: true,
  });
  const hidden = summaryText({ ...base, content_hidden: true });
  assert.equal(hidden.hidden, true);
  assert.equal(hidden.content, false);
  assert.match(hidden.text, /Content hidden.*content_sent:read/);
  // Hidden wins even if text were sent by mistake: it is not drawn.
  assert.equal(
    summaryText({
      ...base,
      content_hidden: true,
      summary: "leak",
    }).text.includes("leak"),
    false,
  );
  for (const [state, wording] of [
    ["not_applicable", /Not applicable/],
    ["insufficient_input", /Too little input/],
    ["input_too_large", /too large/],
    ["content_not_captured", /not captured/],
    ["failed", /failed/],
    ["applicable", /No summary text/],
    ["some_new_state", /some new state/],
  ]) {
    const t = summaryText({ ...base, state });
    assert.match(t.text, wording, state);
    assert.equal(t.content, false);
    assert.notEqual(t.text.trim(), "");
  }
});

test("a run's detail lists each facet with what the fit did", () => {
  const run = {
    id: "run-1",
    map_id: "map-1",
    kind: "refit",
    status: "succeeded",
    started_at: "2026-11-25T04:00:00Z",
    detail: {
      facets: {
        sentiment: {
          cohort: 12,
          topics: 3,
          new_topics: 0,
          retired: 0,
          outliers: 0,
          small_sample: true,
          fit_ms: 4,
        },
        intent: {
          cohort: 20000,
          topics: 14,
          new_topics: 2,
          retired: 1,
          outliers: 300,
          truncated: true,
          fit_ms: 900,
        },
        issues: {
          cohort: 4,
          topics: 0,
          new_topics: 0,
          retired: 0,
          outliers: 0,
          skipped: "too_few_summaries",
          fit_ms: 0,
        },
      },
    },
  };
  const facets = runFacets(run);
  assert.deepEqual(
    facets.map((f) => f.facet),
    ["intent", "issues", "sentiment"],
  );
  assert.deepEqual(runFacetNotes(facets[0]), [
    "truncated to the newest summaries",
  ]);
  assert.deepEqual(runFacetNotes(facets[1]), ["skipped: too few summaries"]);
  assert.deepEqual(runFacetNotes(facets[2]), ["small sample"]);
  assert.deepEqual(runFacets({ ...run, detail: null }), []);
  assert.deepEqual(runFacets({ ...run, detail: {} }), []);
});

test("an estimate shows units, tokens and cost only when one is returned", () => {
  const estimate = {
    window_from: "2026-11-18T00:00:00Z",
    window_to: "2026-11-25T00:00:00Z",
    matching_units: 12000,
    sampled_units: 6000,
    sample_size: 50,
    per_unit: {
      transcript_tokens: 1800,
      instruction_tokens: 420,
      output_tokens: 120,
      embedding_tokens: 120,
    },
    model_free: false,
    cost: {
      per_unit_usd: 0.000402,
      per_unit_with_cache_reads_usd: 0.00034,
      total_usd: 2.412,
      total_with_cache_reads_usd: 2.04,
      budget_usd_per_day: 1,
      basis: "the manual price of the summary model",
    },
    note: "no model is called",
  };
  const rows = Object.fromEntries(estimateRows(estimate));
  assert.equal(rows["Matching units"], "12,000");
  assert.equal(rows["Units to summarise"], "6,000");
  assert.match(rows["Tokens per unit"], /1,800 transcript \+ 420 instructions/);
  assert.equal(rows["Cost per unit"], "~US$0.000402");
  assert.equal(
    rows["Estimated total"],
    "~US$2.412 (~US$2.04 with prompt-cache reads)",
  );
  assert.equal(rows["Gateway budget per day"], "~US$1");
  const hidden = Object.fromEntries(estimateRows({ ...estimate, cost: null }));
  assert.match(hidden.Cost, /Not shown/);
  assert.equal(hidden["Estimated total"], undefined);
  const free = Object.fromEntries(
    estimateRows({ ...estimate, cost: null, model_free: true }),
  );
  assert.match(free["Tokens per unit"], /no model is called/);
  assert.equal(free.Cost, undefined);
  assert.equal(approxUSD(Number.NaN), "Unknown");
});

const effective = {
  summary_model: "chat-default",
  embedding_model: "embed-default",
  embedding_dimensions: 0,
  naming_model: "chat-default",
  readiness_idle: "5m0s",
  refit: { schedule: "0 4 * * *", window_days: 30, min_summaries: 100 },
  budget_usd_per_day: 1,
  max_input_chars: 200000,
  max_maps_per_team: 5,
  max_topics_per_facet: 50,
  min_topic_members: 15,
  retention_days: 30,
  fit_max_summaries: 20000,
  setup_backfill: 500,
  snapshot_max_new_summaries: 1000,
  refresh_cooldown: "15m0s",
  label_split_min: 200,
  metric_topic_labels: 0,
  worker: { interval: "15s", batch_size: 20, concurrency: 4 },
  findings: {
    interval: "15m0s",
    window: "24h0m0s",
    min_units: 20,
    spike_ratio: 2,
    negative_share: 0.3,
    pass_rate_drop: 0.2,
    cache_prefix_tokens: 1024,
    large_tool_result_tokens: 4000,
    verbose_ratio: 4,
    tool_error_min: 5,
    retry_loop_min: 3,
    min_impact_usd: 0.01,
    severity: "warning",
    channels: ["ops", "oncall"],
  },
};

test("every key of the topics block has one control, by its own name", () => {
  const names = settingFields.map((f) => f.name);
  assert.equal(new Set(names).size, names.length);
  const paths = [];
  for (const [key, value] of Object.entries(effective)) {
    if (value && typeof value === "object" && !Array.isArray(value))
      for (const sub of Object.keys(value)) paths.push(`${key}.${sub}`);
    else paths.push(key);
  }
  assert.deepEqual([...names].sort(), paths.sort());
  const draft = settingsDraft(effective);
  assert.deepEqual(Object.keys(draft).sort(), [...names].sort());
  for (const f of settingFields) {
    assert.ok(f.note && f.bounds && f.fallback, f.name);
  }
});

test("the settings form round-trips the block and keeps naming_model unset", () => {
  const draft = settingsDraft(effective);
  // The server filled naming_model from summary_model: the form keeps it
  // empty, so a save does not pin today's alias.
  assert.equal(draft.naming_model, "");
  assert.equal(draft["refit.schedule"], "0 4 * * *");
  assert.equal(draft["findings.channels"], "ops, oncall");
  assert.deepEqual(validateSettings(draft), {});
  assert.deepEqual(settingsBlock(draft), { ...effective, naming_model: "" });
  const other = settingsDraft({ ...effective, naming_model: "namer" });
  assert.equal(other.naming_model, "namer");
  assert.equal(settingsBlock(other).naming_model, "namer");
  assert.deepEqual(
    settingsBlock({ ...draft, "findings.channels": " a ,, b " }).findings
      .channels,
    ["a", "b"],
  );
});

test("the form names the field that is out of bounds", () => {
  const draft = settingsDraft(effective);
  const bad = validateSettings({
    ...draft,
    summary_model: "two words",
    embedding_dimensions: "32",
    readiness_idle: "five minutes",
    "refit.schedule": "0 4 * *",
    "refit.window_days": "31",
    max_maps_per_team: "2.5",
    "worker.concurrency": "",
    "findings.spike_ratio": "1",
    "findings.severity": "loud",
    "findings.channels": Array.from({ length: 17 }, (_, i) => `c${i}`).join(
      ",",
    ),
  });
  assert.deepEqual(Object.keys(bad).sort(), [
    "embedding_dimensions",
    "findings.channels",
    "findings.severity",
    "findings.spike_ratio",
    "max_maps_per_team",
    "readiness_idle",
    "refit.schedule",
    "refit.window_days",
    "summary_model",
    "worker.concurrency",
  ]);
  assert.match(bad["refit.window_days"], /1 to 30/);
  assert.equal(bad.max_maps_per_team, "A whole number");
  // 0 means the model's own size; 64 is the smallest explicit one.
  assert.equal(
    validateSettings({ ...draft, embedding_dimensions: "64" })
      .embedding_dimensions,
    undefined,
  );
  assert.match(
    validateSettings({
      ...draft,
      min_topic_members: "500",
      fit_max_summaries: "100",
    }).min_topic_members,
    /fit_max_summaries/,
  );
  for (const d of ["90s", "1h30m", "250ms", "24h0m0s"])
    assert.equal(
      validateSettings({ ...draft, refresh_cooldown: d }).refresh_cooldown,
      undefined,
      d,
    );
});

test("the embedding lock is said before the server refuses", () => {
  const lock = {
    locked: true,
    model: "embed-default",
    dimensions: 1536,
    summaries: 4200,
  };
  const draft = settingsDraft(effective);
  assert.match(
    embeddingLockText(lock),
    /4,200 summaries are embedded with embed-default at 1,536 dimensions/,
  );
  assert.match(embeddingLockText(lock), /locked until Topics is reset/);
  assert.equal(embeddingLockText({ ...lock, locked: false }), "");
  assert.equal(embeddingChanged(draft, lock), false);
  assert.equal(
    embeddingChanged({ ...draft, embedding_model: "other" }, lock),
    true,
  );
  assert.equal(
    embeddingChanged({ ...draft, embedding_dimensions: "256" }, lock),
    true,
  );
  assert.equal(
    embeddingChanged({ ...draft, embedding_dimensions: "1536" }, lock),
    false,
  );
  // Without embedded summaries nothing is locked.
  assert.equal(
    embeddingChanged(
      { ...draft, embedding_model: "other" },
      { ...lock, locked: false },
    ),
    false,
  );
});

test("the roles screen describes each Topics permission", () => {
  assert.deepEqual(Object.keys(topicsPermissionLabels), [
    "topics:read",
    "topics:manage",
    "topics:configure",
  ]);
  for (const text of Object.values(topicsPermissionLabels)) {
    assert.match(text, /^Topics: /);
    assert.ok(!text.includes("\n"));
  }
});
