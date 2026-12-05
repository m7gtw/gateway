import { test } from "node:test";
import assert from "node:assert/strict";
import {
  buildGraph,
  buildTree,
  chartLayout,
  chartTerm,
  conversationOf,
  detailHref,
  formatMicros,
  hasTerm,
  namesOrigin,
  parseDetailHash,
  presetRange,
  removeTerm,
  rulerTicks,
  splitTerms,
  termValue,
  toggleTerm,
  usageTraceQuery,
  visibleNodes,
} from "../src/traceModel.ts";

// The trace explorer's model, without a browser.

const at = (ms) =>
  new Date(Date.parse("2026-11-24T12:00:00Z") + ms).toISOString();
const span = (id, parent, kind, offset, us, extra = {}) => ({
  span_id: id,
  parent_span_id: parent || undefined,
  kind,
  name: `${kind} ${id}`,
  started_at: at(offset),
  duration_us: us,
  status: "ok",
  ...extra,
});
const spans = [
  span("r1", "", "request", 0, 1000000, {
    attributes: { agent: "planner" },
    session_id: "s1",
  }),
  span("t1", "r1", "tool", 100, 300000),
  span("t2", "r1", "tool", 120, 300000),
  span("r2", "r1", "request", 500, 400000, { attributes: { agent: "writer" } }),
  span("p1", "r2", "provider_attempt", 510, 100000, { status: "error" }),
  span("r3", "", "request", 950, 20000, {
    attributes: { agent: "planner", parent_session_id: "s1" },
  }),
  span("x1", "missing-parent", "routing", 1, 10),
];

test("the tree orders children by start and carries errors to ancestors", () => {
  const { nodes, total } = buildTree(spans);
  assert.deepEqual(
    nodes.map((n) => `${n.depth}:${n.span.span_id}`),
    ["0:r1", "1:t1", "1:t2", "1:r2", "2:p1", "0:x1", "0:r3"],
  );
  assert.equal(total, 1000000);
  const by = Object.fromEntries(nodes.map((n) => [n.span.span_id, n]));
  assert.equal(by.p1.error, true);
  assert.equal(by.r2.descendantError, true);
  assert.equal(by.r1.descendantError, true);
  assert.equal(by.t1.descendantError, false);
  assert.equal(by.r3.descendantError, false);
  assert.equal(by.t2.start, 120000);
  // A cycle never loses a span.
  const cyc = buildTree([
    span("a", "b", "tool", 0, 1),
    span("b", "a", "tool", 1, 1),
  ]);
  assert.equal(cyc.nodes.length, 2);
  assert.equal(buildTree([]).nodes.length, 0);
});

test("collapsing hides descendants; a filter keeps matches and their ancestors", () => {
  const { nodes } = buildTree(spans);
  assert.deepEqual(
    visibleNodes(nodes, new Set(["r1"])).map((n) => n.span.span_id),
    ["r1", "x1", "r3"],
  );
  assert.deepEqual(
    visibleNodes(nodes, new Set(), (s) => s.kind === "provider_attempt").map(
      (n) => n.span.span_id,
    ),
    ["r1", "r2", "p1"],
  );
});

test("ruler ticks are round, adaptive down to microseconds and never past the end", () => {
  for (const total of [37, 912, 4200, 1800000, 73000000, 6e9]) {
    const ticks = rulerTicks(0, total, 8);
    assert.ok(
      ticks.length >= 2 && ticks.length <= 12,
      `${total}: ${ticks.length} ticks`,
    );
    assert.equal(ticks[0].label, "0");
    assert.ok(ticks.at(-1).at <= total, `${total}: a tick past the end`);
    assert.equal(
      new Set(ticks.map((t) => t.label)).size,
      ticks.length,
      `${total}: repeated labels`,
    );
  }
  assert.deepEqual(
    rulerTicks(0, 40, 4).map((t) => t.label),
    ["0", "10 µs", "20 µs", "30 µs", "40 µs"],
  );
  assert.equal(rulerTicks(0, 1800000, 6).at(1).label, "500 ms");
  assert.equal(formatMicros(84), "84 µs");
  assert.equal(formatMicros(301000), "301.0 ms");
  assert.equal(formatMicros(1800000), "1.80 s");
});

test("the graph marks what the gateway observed and what the client asserted", () => {
  const g = buildGraph(spans);
  assert.deepEqual(
    g.nodes.map((n) => n.id),
    ["r1", "t1", "t2", "r2", "r3"],
  );
  const edge = (from, to) =>
    g.edges.find((e) => e.from === from && e.to === to);
  assert.equal(edge("r1", "t1").basis, "observed");
  assert.equal(edge("r1", "r2").basis, "observed");
  // Same agent, next call: only the client's agent header connects them.
  assert.equal(edge("r1", "r3").basis, "asserted");
  assert.equal(edge("r1", "r3").relation, "same agent, next call");
  assert.equal(g.meaningful, true);
  assert.deepEqual(g.agents.map((a) => `${a.id}:${a.basis}`).sort(), [
    "planner:asserted",
    "writer:asserted",
  ]);
  assert.equal(g.nodes.find((n) => n.id === "r2").error, true);
  assert.equal(g.nodes.find((n) => n.id === "t1").agent, "planner");
  // Each agent is a box with its steps inside, in order of its first step.
  assert.deepEqual(
    g.lanes.map((l) => l.agent + ":" + l.steps),
    ["planner:4", "writer:1"],
  );
  assert.equal(g.nodes.find((n) => n.id === "r2").lane, 1);
  assert.equal(g.nodes.find((n) => n.id === "r3").lane, 0);
  const noAgent = buildGraph([
    span("a", "", "request", 0, 5),
    span("b", "a", "tool", 1, 2),
  ]);
  assert.deepEqual(noAgent.lanes, [{ agent: "", rows: 1, steps: 2 }]);
  assert.equal(
    buildGraph([span("only", "", "request", 0, 5)]).meaningful,
    false,
  );
  // A parent session alone is an asserted link.
  const s = buildGraph([
    span("a", "", "request", 0, 5, { session_id: "parent" }),
    span("b", "", "request", 9, 5, {
      attributes: { parent_session_id: "parent" },
    }),
  ]);
  assert.deepEqual(s.edges, [
    { from: "a", to: "b", basis: "asserted", relation: "parent session" },
  ]);
});

test("query terms are added, replaced and removed as the server reads them", () => {
  assert.deepEqual(
    splitTerms('status:error AND name:"POST /v1/chat"  -cache:hit'),
    ["status:error", 'name:"POST /v1/chat"', "-cache:hit"],
  );
  assert.equal(toggleTerm("", "status", "error"), "status:error");
  assert.equal(
    toggleTerm("status:ok model:a", "status", "error"),
    "model:a status:error",
  );
  assert.equal(
    toggleTerm("status:error model:a", "status", "error"),
    "model:a",
  );
  assert.equal(
    toggleTerm("-status:error", "status", "ok"),
    "-status:error status:ok",
  );
  assert.equal(toggleTerm("", "name", "POST /v1/chat"), 'name:"POST /v1/chat"');
  assert.equal(hasTerm('name:"POST /v1/chat"', "name", "POST /v1/chat"), true);
  assert.equal(removeTerm("a:1 b:2", "a:1"), "b:2");
});

test("the detail has one address per selection", () => {
  const id = "ab".repeat(16);
  const a = {
    traceID: id,
    span: "0123456789abcdef",
    view: "waterfall",
    tab: "logs",
  };
  assert.equal(
    detailHref(a),
    `#/traces/${id}?span=0123456789abcdef&view=waterfall&tab=logs`,
  );
  assert.deepEqual(parseDetailHash(detailHref(a)), a);
  assert.equal(
    detailHref({ traceID: id, view: "tree", tab: "span" }),
    `#/traces/${id}`,
  );
  assert.equal(parseDetailHash("#/traces?q=x"), null);
  assert.equal(parseDetailHash("#/traces/nope"), null);
  assert.deepEqual(
    parseDetailHash(`#/traces/${id}?span=<script>&view=x&tab=y`),
    { traceID: id, span: undefined, view: undefined, tab: undefined },
  );
  const r = presetRange("1h", Date.parse("2026-11-24T12:00:00Z"));
  assert.equal(r.from, "2026-11-24T11:00:00.000Z");
});

test("a revealed conversation becomes roles, text, tools, media and withheld marks", () => {
  const media = "cm_" + "a".repeat(32);
  const chat = conversationOf([
    { role: "system", content: "Be brief" },
    {
      role: "user",
      content: [
        { type: "text", text: "What is this?" },
        { type: "image_url", image_url: { url: `gateway-media:${media}` } },
        { type: "withheld", kind: "media" },
      ],
    },
    {
      role: "assistant",
      content: null,
      tool_calls: [
        {
          id: "c1",
          type: "function",
          function: { name: "zoom", arguments: '{"x":2}' },
        },
      ],
      audio: { data: `gateway-media:${media}` },
    },
    { type: "withheld", kind: "reasoning" },
    "not a message",
  ]);
  assert.deepEqual(chat[0], {
    role: "system",
    parts: [{ type: "text", text: "Be brief" }],
  });
  assert.deepEqual(
    chat[1].parts.map((p) => p.type),
    ["text", "media", "withheld"],
  );
  assert.equal(chat[1].parts[1].id, media);
  assert.deepEqual(
    chat[2].parts.map((p) => p.type),
    ["tool", "media"],
  );
  assert.equal(chat[2].parts[0].name, "zoom");
  assert.deepEqual(chat[3], {
    role: "other",
    parts: [{ type: "withheld", kind: "reasoning" }],
  });
  assert.equal(chat.length, 4);
  assert.deepEqual(conversationOf("x"), []);
});

test("the chart keeps the top series and folds the rest", () => {
  const series = ["a", "b", "c", "d"].map((key, i) => ({
    key,
    total: 40 - i * 10,
    points: [
      { at: "2026-11-24T10:00:00Z", value: 20 - i * 5 },
      { at: "2026-11-24T11:00:00Z", value: 20 - i * 5 },
    ],
  }));
  const l = chartLayout(series, 2);
  assert.deepEqual(
    l.series.map((s) => [s.key, s.total, s.color]),
    [
      ["a", 40, 0],
      ["b", 30, 1],
      ["other", 30, 5],
    ],
  );
  assert.equal(l.series[2].label, "other (2)");
  assert.equal(l.buckets.length, 2);
  assert.equal(l.buckets[0].at, "2026-11-24T10:00:00.000Z");
  assert.deepEqual(l.buckets[0].parts, [
    { series: 0, value: 20 },
    { series: 1, value: 15 },
    { series: 2, value: 15 },
  ]);
  assert.equal(l.peak, 50);
  // A mean is not stacked: one bar per interval, the largest series.
  const mean = chartLayout(series, 2, true);
  assert.equal(mean.peak, 20);
  assert.equal(mean.series[2].total, 15);
  assert.deepEqual(mean.buckets[0].parts, [{ series: 0, value: 20 }]);
  // The rows without a value keep a neutral color and a readable label.
  const none = chartLayout([{ key: "", total: 3, points: [] }], 5);
  assert.deepEqual(none.series, [
    { key: "", label: "(none)", total: 3, color: 5 },
  ]);
  assert.equal(none.peak, 1);
  // With the axis, every interval of the range has its place.
  const axis = chartLayout(series, 2, false, {
    from: "2026-11-24T08:10:00Z",
    to: "2026-11-24T12:00:00Z",
    stepSeconds: 3600,
  });
  assert.deepEqual(
    axis.buckets.map((b) => [b.at.slice(11, 16), b.parts.length]),
    [
      ["08:00", 0],
      ["09:00", 0],
      ["10:00", 3],
      ["11:00", 3],
    ],
  );
  assert.equal(chartTerm("model"), "model");
  assert.equal(chartTerm("none"), "");
});

test("a Usage slice becomes the explorer's question", () => {
  assert.deepEqual(usageTraceQuery({ model: "chat default", team: "t1" }), {
    scope: "traces",
    q: 'model:"chat default" team:t1',
  });
  assert.deepEqual(
    usageTraceQuery({ model: "m", status: "error", range: "24h" }),
    { scope: "traces", q: "model:m status:error" },
  );
  // A field only spans have moves the question to request spans.
  assert.deepEqual(usageTraceQuery({ provider: "primary", key_id: "k1" }), {
    scope: "spans",
    q: "span.kind:request provider:primary key:k1",
  });
  assert.deepEqual(usageTraceQuery({}), { scope: "traces", q: "" });
});

// The explorer's team selector reads its value from the query and writes it
// back as a term.
test("the positive term of a field is read back from the query", () => {
  assert.equal(termValue("", "team"), "");
  assert.equal(termValue("status:ok team:team_a", "team"), "team_a");
  assert.equal(termValue('team:"team a" status:ok', "team"), "team a");
  // A negated term, a group or another field is not a chosen value.
  assert.equal(termValue("-team:team_a", "team"), "");
  assert.equal(termValue("(team:a OR team:b)", "team"), "");
  assert.equal(termValue("team.name:x", "team"), "");
  // Choosing another value replaces the term; choosing it again removes it.
  const next = toggleTerm("status:ok team:team_a", "team", "team_b");
  assert.equal(next, "status:ok team:team_b");
  assert.equal(toggleTerm(next, "team", termValue(next, "team")), "status:ok");
});

// Closing pass: a query that names origin decides on its own whether
// the gateway's own calls are listed (the list's Internal calls box).
test("namesOrigin finds origin terms, not quoted text", () => {
  for (const q of [
    "origin:evaluation",
    "-origin:app",
    "(origin:helper OR status:error)",
    "NOT origin:app",
    "child.origin:evaluation",
    "status:ok parent.origin:app",
  ])
    assert.equal(namesOrigin(q), true, q);
  for (const q of [
    "",
    "status:error",
    'name:"sync origin:primary"',
    '"origin: unknown"',
    "tag.origin:web",
  ])
    assert.equal(namesOrigin(q), false, q);
});
