import { test } from "node:test";
import assert from "node:assert/strict";
import {
  metricsStateLabel,
  metricsStateTitle,
} from "../src/agentScorecardModel.ts";

// The Agent evaluation scorecard's Metrics column, without a browser. The
// states are the API's (metrics_state of AgentTargetScore).

const target = (metrics_state, extra = {}) => ({
  metrics_state,
  pending_calls: 0,
  missing: 0,
  ...extra,
});

test("each metrics state reads as itself, never as one catch-all", () => {
  const labels = [
    metricsStateLabel(target("complete")),
    metricsStateLabel(target("pending", { pending_calls: 2 })),
    metricsStateLabel(target("incomplete")),
    metricsStateLabel(target("unverified")),
  ];
  assert.deepEqual(labels, [
    "Complete",
    "Pending: 2 calls not in the ledger yet",
    "Incomplete",
    "Unverified: durable usage is off",
  ]);
  assert.equal(new Set(labels).size, 4);
});

test("pending names the count of calls, in the singular for one", () => {
  assert.equal(
    metricsStateLabel(target("pending", { pending_calls: 1 })),
    "Pending: 1 call not in the ledger yet",
  );
});

test("incomplete names the missing trials when there are any", () => {
  assert.equal(
    metricsStateLabel(target("incomplete", { missing: 3 })),
    "Incomplete: 3 trials missing",
  );
  assert.equal(
    metricsStateLabel(target("incomplete", { missing: 1 })),
    "Incomplete: 1 trial missing",
  );
});

test("a state the console does not know is never shown as complete", () => {
  assert.equal(metricsStateLabel(target("settling")), "Incomplete");
  assert.equal(metricsStateLabel(target("")), "Incomplete");
});

test("the tooltip says why: unverified names durable_usage, pending says the figures grow", () => {
  assert.match(metricsStateTitle(target("unverified")), /durable_usage off/);
  assert.match(metricsStateTitle(target("pending")), /will grow/);
  assert.match(metricsStateTitle(target("complete")), /every call/);
  assert.match(metricsStateTitle(target("incomplete")), /unknown or partial/);
});
