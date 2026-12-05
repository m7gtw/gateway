import { test } from "node:test";
import assert from "node:assert/strict";
import {
  durableUsageQuery,
  initialDurableFilters,
} from "../src/durableUsage.ts";
const now = new Date("2026-10-23T23:00:00Z");
test("durable query composes exact receipt/correlation filters and stable pagination window", () => {
  const f = {
    ...initialDurableFilters(null),
    state: "indeterminate",
    request_id: "request-1",
    internal_event_id: "a".repeat(32),
    key_id: "key with whitespace",
    provider: "provider-a",
    operation: "chat",
    team: "team-a",
  };
  const first = new URLSearchParams(durableUsageQuery(f, now));
  const next = new URLSearchParams(durableUsageQuery(f, now, 50));
  for (const key of [
    "state",
    "request_id",
    "internal_event_id",
    "key_id",
    "provider",
    "operation",
    "team",
  ])
    assert.equal(first.get(key), f[key]);
  assert.equal(first.get("from"), next.get("from"));
  assert.equal(first.get("to"), next.get("to"));
  assert.equal(next.get("offset"), "50");
});
test("durable query rejects malformed IDs, state, range and unbounded offsets", () => {
  for (const changes of [
    { request_id: " " },
    { internal_event_id: "a".repeat(31) },
    { internal_event_id: "A".repeat(32) },
    { state: "success" },
    { range: "custom", from: "bad", to: "bad" },
    { provider: "x".repeat(257) },
  ])
    assert.throws(() =>
      durableUsageQuery({ ...initialDurableFilters(null), ...changes }, now),
    );
  for (const offset of [-1, 10001, 0.5])
    assert.throws(() =>
      durableUsageQuery(initialDurableFilters(null), now, offset),
    );
  assert.equal(
    initialDurableFilters({
      admin_role: "team_viewer",
      viewer_team_ids: ["own"],
    }).team,
    "own",
  );
});
