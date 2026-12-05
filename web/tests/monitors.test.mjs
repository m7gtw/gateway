import assert from "node:assert/strict";
import test from "node:test";
import {
  consoleHash,
  draftOfMonitor,
  draftSentence,
  evaluationOfQuery,
  evaluationQueryOf,
  monitorCounts,
  monitorPayload,
  monitorProblem,
  monitorSentence,
  monitorStatusText,
  monitorValueText,
  monitorsOfEvaluator,
  newMonitorDraft,
  withMonitorType,
  worstState,
} from "../src/monitors.ts";
import {
  addDecimal,
  qualityBucket,
  qualityRows,
  qualitySeries,
  qualityTotals,
  rateText,
} from "../src/quality.ts";

const applied = {
  comparison: "lt",
  threshold: 0.8,
  window: "1h",
  window_seconds: 3600,
  every: "5m",
  every_seconds: 300,
  min_count: 20,
  no_data: "keep",
  severity: "warning",
};
const stored = {
  id: "mon_1",
  name: "Helpfulness pass rate",
  team_id: "payments",
  type: "evaluation_pass_rate",
  evaluation: "helpfulness",
  evaluator_id: "ev_1",
  threshold: 0.8,
  warning_threshold: 0.9,
  window: "1h",
  every: "5m",
  min_count: 20,
  channels: ["oncall"],
  version: 3,
  applied: { ...applied, warning_threshold: 0.9 },
  state: {
    state: "alert",
    no_data: false,
    value: 0.615,
    count: 40,
    notifications: 1,
    evaluated_at: "2026-11-25T10:00:00Z",
  },
  can_manage: true,
  can_mute: true,
};

test("a draft started from an evaluator is prefilled and sends fractions for a pass rate", () => {
  const d = newMonitorDraft("evaluation_pass_rate", {
    team_id: "payments",
    evaluation: "helpfulness",
    evaluator_id: "ev_1",
  });
  assert.equal(d.name, "helpfulness pass rate");
  assert.equal(d.team_id, "payments");
  assert.equal(monitorProblem(d), "");
  assert.deepEqual(monitorPayload(d), {
    name: "helpfulness pass rate",
    team_id: "payments",
    type: "evaluation_pass_rate",
    evaluator_id: "ev_1",
    evaluation: "helpfulness",
    comparison: "lt",
    threshold: 0.8,
    window: "1h",
    no_data: "keep",
    every: "5m",
    min_count: 20,
    severity: "warning",
    channels: [],
  });
  assert.equal(
    draftSentence(d),
    "Alert when the pass rate of helpfulness is below 80% over 1h, checked every 5m, with at least 20 results.",
  );
});

test("a stored monitor opens in the form and round-trips", () => {
  const d = draftOfMonitor(stored);
  assert.equal(d.threshold, "80");
  assert.equal(d.warning, "90");
  const p = monitorPayload(d);
  assert.equal(p.threshold, 0.8);
  assert.equal(p.warning_threshold, 0.9);
  assert.equal(p.version, 3);
  assert.equal(p.id, "mon_1");
});

test("each type sends only its own fields", () => {
  const health = monitorPayload({
    ...newMonitorDraft("evaluator_health", {
      team_id: "t",
      evaluation: "h",
      evaluator_id: "ev",
    }),
  });
  assert.deepEqual(Object.keys(health).sort(), [
    "channels",
    "evaluator_id",
    "every",
    "name",
    "severity",
    "team_id",
    "type",
    "value",
  ]);
  const span = monitorPayload({
    ...newMonitorDraft("span_query", { team_id: "t", query: "status:error" }),
    name: "Errors",
  });
  assert.equal(span.query, "status:error");
  assert.equal(span.evaluation, undefined);
  assert.equal(span.min_count, undefined);
  const count = monitorPayload(
    newMonitorDraft("evaluation_count", { team_id: "t", evaluation: "tone" }),
  );
  assert.equal(count.assessment, "fail");
  assert.equal(count.threshold, 10);
});

test("the form says what stops a draft", () => {
  const base = newMonitorDraft("evaluation_pass_rate", {
    team_id: "t",
    evaluation: "h",
  });
  assert.match(monitorProblem({ ...base, name: "" }), /name/);
  assert.match(monitorProblem({ ...base, team_id: "" }), /team/);
  assert.match(monitorProblem({ ...base, evaluation: "" }), /evaluation/);
  assert.match(monitorProblem({ ...base, threshold: "120" }), /percentage/);
  assert.match(
    monitorProblem({ ...base, warning: "70" }),
    /above the alert threshold/,
  );
  assert.match(
    monitorProblem({ ...base, window: "15m", every: "1h" }),
    /whole number of checks/,
  );
  assert.match(
    monitorProblem({
      ...newMonitorDraft("span_query", { team_id: "t" }),
      name: "x",
    }),
    /query/,
  );
  assert.match(
    monitorProblem({
      ...newMonitorDraft("evaluator_health", { team_id: "t" }),
      name: "x",
    }),
    /evaluator/,
  );
});

test("switching type keeps the name, team and channels", () => {
  const d = {
    ...newMonitorDraft("evaluation_pass_rate", {
      team_id: "t",
      evaluation: "h",
      evaluator_id: "ev",
    }),
    channels: ["a"],
    name: "Mine",
  };
  const next = withMonitorType(d, "evaluation_count");
  assert.equal(next.name, "Mine");
  assert.equal(next.evaluator_id, "ev");
  assert.deepEqual(next.channels, ["a"]);
  assert.equal(next.comparison, "gt");
  assert.equal(withMonitorType(d, "span_query").evaluation, "");
});

test("the sentence builder and the query write each other", () => {
  assert.equal(
    evaluationQueryOf("sentiment", "fail", ""),
    "evaluation.sentiment.assessment:fail",
  );
  assert.equal(
    evaluationQueryOf("sentiment", "any", "negative"),
    "evaluation.sentiment.value:negative",
  );
  assert.equal(
    evaluationQueryOf("sentiment", "any", ""),
    "evaluation.sentiment:*",
  );
  assert.equal(evaluationQueryOf("my eval", "fail", ""), "");
  assert.deepEqual(evaluationOfQuery("evaluation.sentiment.assessment:fail"), {
    evaluation: "sentiment",
    assessment: "fail",
    value: "",
  });
  assert.deepEqual(evaluationOfQuery(" evaluation.sentiment.value:negative "), {
    evaluation: "sentiment",
    assessment: "any",
    value: "negative",
  });
  assert.equal(evaluationOfQuery("fell_back:true model:chat"), null);
});

test("values, sentences and status read in the unit of the type", () => {
  assert.equal(monitorValueText("evaluation_pass_rate", 0.615), "61.5%");
  assert.equal(monitorValueText("evaluation_judge_cost", 1.25), "$1.25");
  assert.equal(monitorValueText("evaluator_health", 2), "blocked");
  assert.equal(monitorValueText("span_query", null), "no data");
  assert.equal(
    monitorSentence(stored),
    "Alerts when the pass rate of helpfulness is below 80% over 1h, checked every 5m, with at least 20 results; warns at 90%.",
  );
  assert.equal(
    monitorStatusText(stored),
    "61.5% over the last 1h (40 counted).",
  );
  assert.match(
    monitorStatusText({
      ...stored,
      state: { ...stored.state, no_data: true, count: 3 },
    }),
    /Not enough results .* \(3 counted\): the state is kept/,
  );
  assert.match(
    monitorStatusText({
      ...stored,
      state: { ...stored.state, error_class: "query_truncated" },
    }),
    /too many traces/,
  );
  assert.equal(
    monitorStatusText({ ...stored, disabled: true }),
    "Paused: not checked.",
  );
});

test("monitors are counted by state and found for their evaluator", () => {
  const list = [
    stored,
    {
      ...stored,
      id: "mon_2",
      evaluator_id: "",
      state: { ...stored.state, state: "ok" },
    },
    { ...stored, id: "mon_3", team_id: "other", evaluator_id: "ev_9" },
    { ...stored, id: "mon_4", disabled: true },
  ];
  assert.deepEqual(monitorCounts(list), {
    ok: 1,
    warn: 0,
    alert: 2,
    paused: 1,
  });
  assert.equal(worstState(list), "alert");
  assert.equal(worstState([list[1]]), "ok");
  const own = monitorsOfEvaluator(list, {
    id: "ev_1",
    team_id: "payments",
    name: "helpfulness",
  });
  assert.deepEqual(
    own.map((m) => m.id),
    ["mon_1", "mon_2", "mon_4"],
  );
  assert.equal(
    consoleHash("https://gw.example/ui/#/traces?q=a"),
    "#/traces?q=a",
  );
  assert.equal(consoleHash(undefined), "");
});

const answer = {
  columns: [
    "evaluator_id",
    "evaluation",
    "evaluations",
    "evaluation_pass",
    "evaluation_fail",
    "pass_rate",
    "mean_score",
    "feedback_count",
    "judge_cost_usd",
    "evaluation_errors",
  ],
  rows: [
    ["ev_1", "helpfulness", 6, 3, 1, 0.75, null, 0, "0.012", 1],
    ["ev_1", "helpful", 4, 1, 3, 0.25, null, 0, "0.008", 0],
    ["", "quality", 3, 0, 0, null, 6.333333, 0, "0", 0],
    ["", "thumbs", 7, 7, 0, 1, null, 7, "0", 0],
  ],
  total_groups: 4,
  truncated: false,
};

test("quality rows fold a renamed evaluator and never invent a rate", () => {
  const rows = qualityRows(answer, { ev_1: "Helpfulness v2" });
  assert.deepEqual(
    rows.map((r) => r.name),
    ["Helpfulness v2", "thumbs", "quality"],
  );
  const h = rows[0];
  assert.equal(h.evaluations, 10);
  assert.equal(h.pass_rate, 0.5);
  assert.equal(h.judge_cost_usd, "0.02");
  assert.deepEqual(h.names, ["helpfulness", "helpful"]);
  assert.equal(rows[2].pass_rate, null);
  assert.equal(rateText(rows[2].pass_rate), "—");
  assert.equal(rateText(0.75), "75%");
  const totals = qualityTotals(rows);
  assert.equal(totals.evaluations, 20);
  assert.equal(totals.feedback, 7);
  assert.equal(totals.cost, "0.02");
  assert.equal(totals.pass_rate, 11 / 15);
  // Without the current names, the name most results carry stands.
  assert.equal(qualityRows(answer)[0].name, "helpfulness");
});

test("money adds exactly and a series keeps its gaps", () => {
  assert.equal(addDecimal("0.1", "0.2"), "0.3");
  assert.equal(addDecimal("1", "0.000000000001"), "1.000000000001");
  assert.equal(addDecimal("0", "0"), "0");
  assert.equal(
    qualityBucket("2026-11-24T00:00:00Z", "2026-11-25T00:00:00Z"),
    "hour",
  );
  assert.equal(
    qualityBucket("2026-11-01T00:00:00Z", "2026-11-25T00:00:00Z"),
    "day",
  );
  const series = qualitySeries({
    columns: ["bucket", "pass_rate", "evaluations"],
    rows: [
      ["2026-11-25T16:30+05:30", null, 0],
      ["2026-11-25T17:30+05:30", 0.75, 4],
    ],
    total_groups: 2,
    truncated: false,
  });
  assert.deepEqual(series, [
    { at: "2026-11-25T12:00:00.000Z", value: 75, detail: "75% pass (n=4)" },
  ]);
});

test("durations written by the API are read, not only the picker's", async () => {
  const { durationSeconds } = await import("../src/monitors.ts");
  assert.equal(durationSeconds("5m"), 300);
  assert.equal(durationSeconds("1h30m"), 5400);
  assert.equal(durationSeconds("3600s"), 3600);
  assert.equal(durationSeconds("soon"), 0);
});
