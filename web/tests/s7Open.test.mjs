import assert from "node:assert/strict";
import test from "node:test";
import { changeText, kpiTone, kpisOf } from "../src/kpiCards.ts";
import {
  latencyText,
  percentText,
  toolBuckets,
  toolLabel,
} from "../src/toolCalls.ts";
import {
  monitorPayload,
  monitorProblem,
  monitorSentence,
  monitorValueText,
  newMonitorDraft,
  withMonitorType,
} from "../src/monitors.ts";

// The KPI cards read both periods of one answer.
test("KPI cards compare the selection with the previous period", () => {
  const k = kpisOf({
    columns: ["requests", "avg_latency_ms", "error_rate", "cost_usd"],
    rows: [[150, 1200, 0.02, "0.25"]],
    previous: {
      from: "a",
      to: "b",
      columns: ["requests", "avg_latency_ms", "error_rate", "cost_usd"],
      rows: [[100, 1500, 0.04, "0.25"]],
    },
  });
  assert.deepEqual(
    k.map((x) => [x.key, x.current, x.previous]),
    [
      ["requests", 150, 100],
      ["avg_latency_ms", 1200, 1500],
      ["error_rate", 0.02, 0.04],
      ["cost_usd", 0.25, 0.25],
    ],
  );
  assert.equal(changeText(k[0].change), "+50.0%");
  assert.equal(changeText(k[1].change), "−20.0%");
  assert.equal(changeText(k[3].change), "no change");
  assert.equal(kpiTone(k[0]), "neutral");
  assert.equal(kpiTone(k[1]), "better");
  assert.equal(kpiTone(k[2]), "better");
});

test("KPI cards leave out what a period cannot say", () => {
  // No request before: nothing to compare; cost left out of the answer.
  const k = kpisOf({
    columns: ["requests", "avg_latency_ms", "error_rate"],
    rows: [[3, 900, 0]],
    previous: {
      from: "a",
      to: "b",
      columns: ["requests", "avg_latency_ms", "error_rate"],
      rows: [[0, 0, 0]],
    },
  });
  assert.equal(k.length, 3);
  assert.equal(k[0].previous, 0);
  assert.equal(k[0].change, null);
  assert.equal(k[1].previous, null);
  assert.equal(changeText(k[1].change), "");
  // Without previous at all.
  const alone = kpisOf({ columns: ["requests"], rows: [[1]] });
  assert.equal(alone[0].previous, null);
});

test("a cost with unpriced requests is a lower bound with no change", () => {
  const k = kpisOf({
    columns: ["requests", "cost_usd", "priced_requests", "unpriced_requests"],
    rows: [[10, "0.5", 8, 2]],
    previous: {
      from: "a",
      to: "b",
      columns: ["requests", "cost_usd", "priced_requests", "unpriced_requests"],
      rows: [[10, "0.25", 10, 0]],
    },
  });
  const cost = k.find((x) => x.key === "cost_usd");
  assert.equal(cost.unpriced, 2);
  assert.equal(cost.previousUnpriced, 0);
  assert.equal(cost.change, null);
  assert.equal(kpiTone(cost), "neutral");
});

test("tool calls view helpers", () => {
  assert.equal(percentText(0.8), "80.0%");
  assert.equal(percentText(null), "—");
  assert.equal(latencyText(153.2), "153.2 ms");
  assert.equal(latencyText(12_340), "12.3 s");
  assert.equal(latencyText(null), "—");
  assert.equal(toolLabel({ tool: "search", server: "web" }), "web · search");
  assert.equal(toolLabel({ tool: "client tool" }), "client tool");
  const b = toolBuckets(
    [
      {
        key: "a",
        points: [
          { at: "2026-11-25T10:05:00Z", calls: 2, errors: 1 },
          { at: "2026-11-25T10:50:00Z", calls: 1, errors: 0 },
        ],
      },
      {
        key: "other",
        folded: true,
        points: [{ at: "2026-11-25T12:00:00Z", calls: 4, errors: 0 }],
      },
    ],
    "hour",
  );
  assert.deepEqual(
    b.map((x) => [x.at, x.value, x.parts]),
    [
      ["2026-11-25T10:00:00.000Z", 3, [2, 1]],
      ["2026-11-25T12:00:00.000Z", 4, [4, 0]],
    ],
  );
});

test("trace latency monitor drafts", () => {
  const d = newMonitorDraft("trace_latency", { team_id: "acme" });
  assert.equal(d.threshold, "2000");
  assert.equal(monitorProblem({ ...d, name: "Slow" }), "");
  const p = monitorPayload({ ...d, name: "Slow", query: "model:chat" });
  assert.equal(p.type, "trace_latency");
  assert.equal(p.threshold, 2000);
  assert.equal(p.min_count, 5);
  assert.equal(p.query, "model:chat");
  assert.equal(p.evaluation, undefined);
  // Switching from an evaluation monitor drops the evaluation.
  const from = {
    ...newMonitorDraft("evaluation_pass_rate", { evaluation: "helpful" }),
  };
  assert.equal(withMonitorType(from, "trace_latency").evaluation, "");
  assert.equal(monitorValueText("trace_latency", 683.3), "683.3 ms");
  const sentence = monitorSentence({
    id: "m",
    name: "Slow",
    team_id: "acme",
    type: "trace_latency",
    threshold: 2000,
    applied: {
      comparison: "gt",
      threshold: 2000,
      window: "15m",
      window_seconds: 900,
      every: "5m",
      every_seconds: 300,
      min_count: 5,
      no_data: "keep",
      severity: "warning",
    },
    state: { state: "ok", no_data: false, count: 0, notifications: 0 },
    can_manage: true,
    can_mute: true,
  });
  assert.match(sentence, /average trace latency/);
  assert.match(sentence, /2000 ms/);
});
