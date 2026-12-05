import { test } from "node:test";
import assert from "node:assert/strict";
import {
  backfillBody,
  blankDraft,
  categoryTrend,
  costBasisLabel,
  defaultFilter,
  diffRows,
  diffSummary,
  draftOf,
  draftProblem,
  evaluatorHash,
  evaluatorPayload,
  evaluatorType,
  insertAt,
  jobCountRows,
  parseEvaluatorHash,
  pathVariablesFor,
  pendingLabel,
  percentText,
  queryScopeOf,
  routePriceText,
  sparklinePoints,
  targetOf,
  tracesHref,
  usdText,
  variableWarnings,
  weeklyCostText,
} from "../src/evaluators.ts";

// The pure side of the evaluator screens.

test("a pending run says how long it may still take", () => {
  const now = Date.parse("2026-11-25T12:00:00Z");
  assert.equal(
    pendingLabel("2026-11-25T12:04:10Z", now),
    "Pending · up to 5 min",
  );
  assert.equal(
    pendingLabel("2026-11-25T12:00:20Z", now),
    "Pending · up to 1 min",
  );
  // Past its latest start, or without a readable time: due now.
  assert.equal(pendingLabel("2026-11-25T11:59:00Z", now), "Pending · due now");
  assert.equal(pendingLabel("2026-11-25T12:00:00Z", now), "Pending · due now");
  assert.equal(pendingLabel("not a time", now), "Pending · due now");
});

test("the diff is laid side by side, a changed line facing its replacement", () => {
  const diff = [
    { op: "equal", text: "Name: helpful" },
    { op: "delete", text: "Sampling: 100%" },
    { op: "delete", text: "Filter: (everything)" },
    { op: "insert", text: "Sampling: 25%" },
    { op: "equal", text: "Scope: span" },
    { op: "insert", text: "Trace idle: 30s" },
  ];
  assert.deepEqual(diffRows(diff), [
    {
      left: { n: 1, text: "Name: helpful", op: "equal" },
      right: { n: 1, text: "Name: helpful", op: "equal" },
    },
    {
      left: { n: 2, text: "Sampling: 100%", op: "delete" },
      right: { n: 2, text: "Sampling: 25%", op: "insert" },
    },
    { left: { n: 3, text: "Filter: (everything)", op: "delete" }, right: null },
    {
      left: { n: 4, text: "Scope: span", op: "equal" },
      right: { n: 3, text: "Scope: span", op: "equal" },
    },
    { left: null, right: { n: 4, text: "Trace idle: 30s", op: "insert" } },
  ]);
  assert.deepEqual(diffSummary(diff), { added: 2, removed: 2 });
  assert.deepEqual(diffRows([]), []);
});

test("a cost names its basis", () => {
  assert.match(
    costBasisLabel({ basis: "measured", measured_runs: 12 }),
    /measured over 12 judge calls/,
  );
  assert.match(costBasisLabel({ basis: "measured" }), /^measured/);
  assert.match(costBasisLabel({ basis: "estimated" }), /^estimated/);
  assert.equal(costBasisLabel({ basis: "none" }), "a rule calls no model");
  assert.match(costBasisLabel({ basis: "unknown" }), /no price/);
  assert.equal(costBasisLabel(undefined), "");
  assert.equal(
    weeklyCostText({ basis: "estimated", weekly_usd: "1.234567" }),
    "US$1.23 per week",
  );
  assert.equal(
    weeklyCostText({ basis: "measured", weekly_usd: "0.004200" }),
    "US$0.0042 per week",
  );
  assert.match(weeklyCostText({ basis: "unknown" }), /^Unknown/);
  assert.match(weeklyCostText({ basis: "none" }), /^US\$0/);
  assert.equal(weeklyCostText(undefined), "not shown to this session");
  assert.equal(usdText(undefined), "—");
  assert.equal(usdText("0"), "US$0");
  assert.equal(percentText(0.8333), "83.3%");
  assert.equal(percentText(undefined), "—");
});

test("a new judge never starts on everything", () => {
  assert.equal(
    defaultFilter("span"),
    "span.kind:request origin:app capture:evaluation",
  );
  assert.equal(defaultFilter("trace"), "origin:app");
  assert.equal(defaultFilter("session"), "origin:app");
  // A rule reads no captured content.
  assert.equal(defaultFilter("span", "rule"), "span.kind:request origin:app");
  for (const scope of ["span", "trace", "session"])
    assert.notEqual(defaultFilter(scope), "");
  assert.equal(queryScopeOf("span"), "spans");
  assert.equal(queryScopeOf("trace"), "traces");
  assert.equal(queryScopeOf("session"), "traces");
  assert.equal(
    tracesHref("spans", "span.kind:request origin:app"),
    "#/traces?scope=spans&q=span.kind%3Arequest+origin%3Aapp&range=7d",
  );
  assert.equal(tracesHref("traces", ""), "#/traces?range=7d");
});

test("the payload of a new LLM judge carries scope, filter and sampling", () => {
  const draft = {
    ...blankDraft("judge"),
    team_id: "team_a",
    name: " helpful ",
    sample_percent: "25",
    temperature: "0.2",
    max_tokens: "300",
    max_daily_cost_usd: " 5 ",
    idle_seconds: "90",
  };
  assert.equal(draftProblem(draft), "");
  assert.deepEqual(evaluatorPayload(draft), {
    team_id: "team_a",
    name: "helpful",
    output: { data_type: "boolean", pass: { op: "eq", value: 1 } },
    scope: "span",
    filter: "span.kind:request origin:app capture:evaluation",
    sample_rate: 0.25,
    runs_on: "live",
    tracing: true,
    judge_model: "judge",
    prompt: draft.prompt,
    temperature: 0.2,
    max_tokens: 300,
    max_daily_cost_usd: "5",
  });
  // The idle window belongs to the scope that waits.
  const trace = evaluatorPayload({ ...draft, scope: "trace" });
  assert.equal(trace.trace_idle_seconds, 90);
  assert.equal(trace.session_idle_seconds, undefined);
  assert.equal(
    evaluatorPayload({ ...draft, scope: "session" }).session_idle_seconds,
    90,
  );
});

test("a rule carries no judge, and a decision model no temperature", () => {
  const rule = evaluatorPayload({
    ...blankDraft("judge"),
    team_id: "team_a",
    name: "no-apology",
    kind: "rule",
    scope: "trace",
    rule: { type: "not_contains", value: "As an AI" },
    temperature: "1",
    max_daily_cost_usd: "3",
  });
  assert.equal(rule.scope, "span");
  assert.deepEqual(rule.rule, { type: "not_contains", value: "As an AI" });
  for (const key of [
    "judge_model",
    "prompt",
    "temperature",
    "max_daily_cost_usd",
  ])
    assert.equal(key in rule, false, key);
  const decision = evaluatorPayload({
    ...blankDraft("decide"),
    team_id: "team_a",
    name: "safe",
    kind: "decision",
    temperature: "1",
    max_tokens: "64",
  });
  assert.equal(decision.judge_model, "decide");
  assert.equal("temperature" in decision, false);
  assert.equal("max_tokens" in decision, false);
});

test("outputs, pass criteria, variables and messages", () => {
  const base = { ...blankDraft("judge"), team_id: "t", name: "n" };
  assert.deepEqual(
    evaluatorPayload({
      ...base,
      data_type: "numeric",
      min: "1",
      max: "5",
      pass_op: "gte",
      pass_value: "4",
    }).output,
    { data_type: "numeric", min: 1, max: 5, pass: { op: "gte", value: 4 } },
  );
  assert.deepEqual(
    evaluatorPayload({
      ...base,
      data_type: "categorical",
      categories: "rude, neutral , kind",
      pass_op: "",
      pass_labels: "kind, neutral",
    }).output,
    {
      data_type: "categorical",
      categories: ["rude", "neutral", "kind"],
      pass: { labels: ["kind", "neutral"] },
    },
  );
  // No criteria: results carry no pass or fail.
  assert.deepEqual(
    evaluatorPayload({ ...base, pass_op: "", pass_value: "" }).output,
    { data_type: "boolean" },
  );
  const withVars = evaluatorPayload({
    ...base,
    prompt: "Tone {{tone}} of {{output}} by {{span.model}} for {{input}}",
    variables: { gone: { from: "metadata" } },
    system: "You are strict.",
    examples: [
      { user: "u", assistant: "a" },
      { user: " ", assistant: "skipped" },
    ],
    multimodal: true,
  });
  // A path is read by the server and takes no mapping; a stale name goes.
  assert.deepEqual(withVars.variables, {
    tone: { from: "metadata", path: "$.tone" },
  });
  assert.deepEqual(withVars.messages, [
    { role: "system", content: "You are strict." },
    { role: "user", content: "u" },
    { role: "assistant", content: "a" },
  ]);
  assert.equal(withVars.multimodal, true);
  assert.equal("include_reasoning" in withVars, false);
});

test("sampling is a rate between 0 and 1", () => {
  const base = { ...blankDraft("judge"), team_id: "t", name: "n" };
  assert.equal(
    evaluatorPayload({ ...base, sample_percent: "0.5" }).sample_rate,
    0.005,
  );
  assert.equal(
    evaluatorPayload({ ...base, sample_percent: "100" }).sample_rate,
    1,
  );
  assert.match(draftProblem({ ...base, sample_percent: "0" }), /Sampling/);
  assert.match(draftProblem({ ...base, sample_percent: "150" }), /Sampling/);
  assert.match(draftProblem({ ...base, team_id: "" }), /team/);
  assert.match(draftProblem({ ...base, name: " " }), /name/);
  assert.match(draftProblem({ ...base, filter: "  " }), /filter/);
  assert.match(draftProblem({ ...base, prompt: "short" }), /prompt/);
  // A rule may run on everything: it calls no model.
  assert.equal(draftProblem({ ...base, kind: "rule", filter: "" }), "");
});

test("a saved evaluator goes into the form and back unchanged", () => {
  const saved = {
    id: "ev_1",
    team_id: "team_a",
    name: "grounded",
    description: "Checks grounding",
    judge_model: "judge",
    prompt: "Is {{output}} grounded in {{trace.spans}}?",
    output: {
      data_type: "numeric",
      min: 1,
      max: 5,
      pass: { op: "gte", value: 4 },
    },
    messages: [
      { role: "system", content: "Be strict." },
      { role: "user", content: "u" },
      { role: "assistant", content: "a" },
    ],
    include_reasoning: true,
    version: 4,
    type: "llm_judge",
    scope: "trace",
    filter: "origin:app tag.env:prod",
    sample_rate: 0.125,
    runs_on: "both",
    tracing: false,
    temperature: 0,
    max_tokens: 512,
    max_daily_cost_usd: "2.5",
    trace_idle_seconds: 45,
    status: "active",
    published_version: 3,
  };
  const draft = draftOf(saved);
  assert.equal(draft.sample_percent, "12.5");
  assert.equal(draft.idle_seconds, "45");
  assert.equal(draft.temperature, "0");
  assert.deepEqual(evaluatorPayload(draft), {
    team_id: "team_a",
    name: "grounded",
    description: "Checks grounding",
    output: saved.output,
    scope: "trace",
    filter: "origin:app tag.env:prod",
    sample_rate: 0.125,
    runs_on: "both",
    tracing: false,
    judge_model: "judge",
    prompt: saved.prompt,
    messages: saved.messages,
    include_reasoning: true,
    temperature: 0,
    max_tokens: 512,
    max_daily_cost_usd: "2.5",
    trace_idle_seconds: 45,
  });
  assert.equal(evaluatorType(saved), "llm_judge");
  assert.equal(evaluatorType({ rule: { type: "contains" } }), "rule");
  assert.equal(evaluatorType({ type: "decision" }), "decision");
  assert.equal(evaluatorType({}), "llm_judge");
});

test("path variables follow the scope, and one is inserted at the cursor", () => {
  const paths = (scope) => pathVariablesFor(scope).map((p) => p.path);
  assert.ok(paths("span").includes("span.model"));
  assert.ok(paths("span").includes("metadata.<tag>"));
  assert.ok(!paths("span").some((p) => p.startsWith("session.")));
  assert.ok(!paths("span").some((p) => p.startsWith("spans[")));
  assert.ok(paths("trace").includes("trace.spans"));
  assert.ok(paths("trace").includes("spans[kind:tool].attributes.tool"));
  assert.ok(paths("session").includes("session.transcript"));
  assert.ok(
    paths("span").includes("tools") && paths("trace").includes("tools"),
  );
  assert.ok(!paths("session").includes("tools"));
  assert.ok(!paths("session").some((p) => p.startsWith("span.")));
  assert.ok(!paths("session").some((p) => p.startsWith("trace.")));
  assert.deepEqual(insertAt("Judge  now", 6, 6, "span.model"), {
    text: "Judge {{span.model}} now",
    caret: 20,
  });
  // A selection is replaced; a caret past the end appends.
  assert.equal(insertAt("abc", 1, 2, "trace.id").text, "a{{trace.id}}c");
  assert.equal(insertAt("abc", 99, 99, "trace.id").text, "abc{{trace.id}}");
});

test("a backfill is a window ending now, bounded", () => {
  const now = Date.parse("2026-11-25T12:00:00Z");
  assert.deepEqual(backfillBody(24, 200, true, now), {
    since: "2026-11-24T12:00:00.000Z",
    until: "2026-11-25T12:00:00.000Z",
    limit: 200,
    dry_run: true,
  });
  assert.equal(backfillBody(31 * 24, 5000, false, now).limit, 1000);
  assert.equal(backfillBody(24, 0, false, now).limit, 500);
  assert.equal(
    backfillBody(31 * 24, 1, false, now).since,
    "2026-10-25T12:00:00.000Z",
  );
});

test("a manual test names the target its scope takes", () => {
  const trace = "0af7651916cd43dd8448eb211c80319c";
  const span = "b7ad6b7169203331";
  const ids = {
    trace_id: ` ${trace.toUpperCase()} `,
    span_id: span,
    session_id: "s-1",
  };
  assert.deepEqual(targetOf("span", ids), {
    target: { trace_id: trace, span_id: span },
  });
  assert.deepEqual(targetOf("trace", ids), { target: { trace_id: trace } });
  assert.deepEqual(targetOf("session", ids), {
    target: { session_id: "s-1" },
  });
  assert.match(targetOf("span", { ...ids, span_id: "xyz" }).error, /span ID/);
  assert.match(targetOf("trace", { ...ids, trace_id: "12" }).error, /trace ID/);
  assert.match(
    targetOf("session", { ...ids, session_id: " " }).error,
    /session/,
  );
});

test("the evaluator screens have their own address", () => {
  assert.deepEqual(parseEvaluatorHash("#/evals/evaluators"), { view: "list" });
  assert.deepEqual(parseEvaluatorHash("#/evals/evaluators/new"), {
    view: "new",
  });
  assert.deepEqual(parseEvaluatorHash("#/evals/evaluators/ev_1"), {
    view: "page",
    id: "ev_1",
    tab: "results",
  });
  assert.deepEqual(parseEvaluatorHash("#/evals/evaluators/ev_1?tab=health"), {
    view: "page",
    id: "ev_1",
    tab: "health",
  });
  assert.deepEqual(parseEvaluatorHash("#/evals/evaluators/ev_1?tab=nope"), {
    view: "page",
    id: "ev_1",
    tab: "results",
  });
  assert.deepEqual(parseEvaluatorHash("#/evals/evaluators/ev_1/edit"), {
    view: "edit",
    id: "ev_1",
  });
  // Another screen's address, or one that only starts alike.
  assert.equal(parseEvaluatorHash("#/evals"), null);
  assert.equal(parseEvaluatorHash("#/evals/compare?runs=a,b"), null);
  assert.equal(parseEvaluatorHash("#/evals/evaluatorsx"), null);
  // An ID that is not one falls back to the list.
  assert.deepEqual(parseEvaluatorHash("#/evals/evaluators/a%20b"), {
    view: "list",
  });
  assert.deepEqual(parseEvaluatorHash("#/evals/evaluators/%E0%A4%A"), {
    view: "list",
  });
  for (const route of [
    { view: "list" },
    { view: "new" },
    { view: "page", id: "ev_1", tab: "results" },
    { view: "page", id: "ev_1", tab: "versions" },
    { view: "page", id: "ev_1", tab: "automations" },
    { view: "edit", id: "ev_1" },
  ])
    assert.deepEqual(parseEvaluatorHash(evaluatorHash(route)), route);
});

test("list figures: a sparkline and the health's run counts", () => {
  assert.equal(sparklinePoints([]), "");
  assert.equal(sparklinePoints([0, 0], 72, 20), "1,19 71,19");
  assert.equal(sparklinePoints([0, 5, 10], 22, 12), "1,11 11,6 21,1");
  assert.deepEqual(
    jobCountRows({
      "done:ok": 12,
      pending: 3,
      "failed:error": 1,
      "done:skipped": 2,
    }),
    [
      { status: "pending", outcome: "", count: 3 },
      { status: "done", outcome: "ok", count: 12 },
      { status: "done", outcome: "skipped", count: 2 },
      { status: "failed", outcome: "error", count: 1 },
    ],
  );
  assert.deepEqual(jobCountRows(undefined), []);
});

test("the judge route's price, or that it has none", () => {
  assert.equal(
    routePriceText({
      basis: "estimated",
      input_per_million_usd: 0.15,
      output_per_million_usd: 0.6,
    }),
    "US$0.15 in · US$0.60 out per million tokens",
  );
  assert.equal(
    routePriceText({
      basis: "estimated",
      input_per_million_usd: 3,
      output_per_million_usd: 0.0045,
    }),
    "US$3.00 in · US$0.0045 out per million tokens",
  );
  assert.match(
    routePriceText({ basis: "unknown" }),
    /no price.*daily cost ceiling cannot be enforced/,
  );
  // A measured cost, a rule or a session that sees no costs: nothing.
  assert.equal(routePriceText({ basis: "measured", weekly_usd: "1" }), "");
  assert.equal(routePriceText({ basis: "none" }), "");
  assert.equal(routePriceText(undefined), "");
});

test("the trend of each category, the rare ones folded", () => {
  const day = (n) => `2026-11-2${n}T00:00:00Z`;
  const series = [
    { bucket: day(2), label: "helpful", count: 8 },
    { bucket: day(1), label: "helpful", count: 5 },
    { bucket: day(1), label: "rude", count: 2 },
    { bucket: day(2), label: "off-topic", count: 1 },
  ];
  assert.deepEqual(categoryTrend(series), {
    labels: ["helpful", "rude", "off-topic"],
    buckets: [
      { at: day(1), value: 7, parts: [5, 2, 0], detail: "5 helpful, 2 rude" },
      {
        at: day(2),
        value: 9,
        parts: [8, 0, 1],
        detail: "8 helpful, 1 off-topic",
      },
    ],
  });
  // More labels than series: the most frequent keep theirs.
  const folded = categoryTrend(series, 2);
  assert.deepEqual(folded.labels, ["helpful", "Other"]);
  assert.deepEqual(
    folded.buckets.map((b) => b.parts),
    [
      [5, 2],
      [8, 1],
    ],
  );
  assert.deepEqual(categoryTrend([]), { labels: [], buckets: [] });
});

test("resolved variables: the empty ones and the ones that coincide", () => {
  assert.deepEqual(
    variableWarnings({
      output: "Create the next key.",
      answer: "Create the next key.",
      tone: "  ",
      input: "How?",
      expected: "",
    }),
    { empty: ["expected", "tone"], same: [["answer", "output"]] },
  );
  // Two empty values are each empty, not "the same".
  assert.deepEqual(variableWarnings({ a: "", b: "" }), {
    empty: ["a", "b"],
    same: [],
  });
  assert.deepEqual(variableWarnings({}), { empty: [], same: [] });
});

test("a declared evaluator in words", async () => {
  const { declaredEvaluatorLine } = await import("../src/evaluatorLibrary.ts");
  assert.equal(
    declaredEvaluatorLine({
      id: "a",
      team_id: "t",
      name: "n",
      code: "x",
      scope: "trace",
      sample_rate: 0.25,
      filter: "origin:app",
    }),
    "code · trace · runs on live · 25% sampled · filter origin:app · active",
  );
  assert.equal(
    declaredEvaluatorLine({
      id: "b",
      team_id: "t",
      name: "m",
      judge_model: "judge",
      runs_on: "both",
      status: "paused",
    }),
    "judge judge · span · runs on both · paused",
  );
});
