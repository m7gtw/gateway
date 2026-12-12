import { test } from "node:test";
import assert from "node:assert/strict";
import { initialAnalyticsFilters } from "../src/analyticsQuery.ts";
import {
  cacheSavingsQuery,
  readCacheSavings,
  savedTime,
} from "../src/cacheSavings.ts";

const window = {
  from: "2026-12-01T00:00:00.000Z",
  to: "2026-12-02T00:00:00.000Z",
};
const columns = (group) => [
  group,
  "cache_hits",
  "saved_cost_usd",
  "saved_cost_hits",
  "saved_input_tokens",
  "saved_output_tokens",
  "saved_latency_ms",
  "saved_latency_hits",
];

test("cache savings query asks the usage query for the saving metrics with the screen filters", () => {
  const filters = {
    ...initialAnalyticsFilters(null),
    team: "team-a",
    model: "m",
    tags: "env=prod",
  };
  const q = new URLSearchParams(cacheSavingsQuery(filters, window, "key_id"));
  assert.equal(q.get("group_by"), "key_id");
  assert.equal(
    q.get("metrics"),
    "cache_hits,saved_cost_usd,saved_cost_hits,saved_input_tokens,saved_output_tokens,saved_latency_ms,saved_latency_hits",
  );
  assert.equal(q.get("order_by"), "cache_hits");
  assert.equal(q.get("team"), "team-a");
  assert.equal(q.get("model"), "m");
  assert.equal(q.get("from"), window.from);
  assert.equal(q.get("to"), window.to);
  assert.equal(q.get("tags"), null);
  // Embeddings and moderations hits record no saving: chat only, whatever
  // operation the screen filters by.
  const other = new URLSearchParams(
    cacheSavingsQuery({ ...filters, operation: "embeddings" }, window, "model"),
  );
  assert.deepEqual(other.getAll("operation"), ["chat"]);
});

test("cache savings keep the exact cost, count unknown savings apart and drop groups without a hit", () => {
  const rows = readCacheSavings(
    {
      columns: columns("model"),
      rows: [
        ["alpha-chat", 5, "0.012345678901", 3, 1200, 300, 8400, 3],
        ["beta-chat", 2, null, 0, null, null, null, 0],
        ["gamma-chat", 0, null, 0, 0, 0, 0, 0],
      ],
    },
    "model",
  );
  assert.deepEqual(rows, [
    {
      group: "alpha-chat",
      hits: 5,
      cost: "0.012345678901",
      costHits: 3,
      tokens: 1500,
      latencyMs: 8400,
      latencyHits: 3,
    },
    {
      group: "beta-chat",
      hits: 2,
      cost: null,
      costHits: 0,
      tokens: null,
      latencyMs: null,
      latencyHits: 0,
    },
  ]);
});

test("cache savings refuse an answer that is not the one asked for", () => {
  for (const value of [
    null,
    {},
    { columns: columns("team"), rows: [] },
    { columns: columns("model").slice(0, 4), rows: [] },
    { columns: columns("model"), rows: [["alpha-chat", 1]] },
    { columns: columns("model"), rows: "none" },
  ])
    assert.throws(
      () => readCacheSavings(value, "model"),
      /Invalid cache savings response/,
    );
});

test("saved time is printed in the largest readable unit", () => {
  assert.equal(savedTime(0), "0 ms");
  assert.equal(savedTime(840), "840 ms");
  assert.equal(savedTime(12_400), "12.4 s");
  assert.equal(savedTime(192_000), "3.2 min");
  assert.equal(savedTime(5_400_000), "1.5 h");
});
