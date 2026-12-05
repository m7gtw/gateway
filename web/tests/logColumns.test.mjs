import assert from "node:assert/strict";
import test from "node:test";
import {
  defaultLogColumns,
  selectedLogColumns,
  validRequestLogPage,
} from "../src/logColumns.ts";
import { buildLogQuery, defaultLogFilters } from "../src/logQuery.ts";
test("request ID cannot be hidden and unknown or disabled-tag columns are ignored", () => {
  assert.deepEqual(selectedLogColumns([], false), ["request_id"]);
  assert.deepEqual(
    selectedLogColumns(["foreign", "tags", "status", "status"], false),
    ["status", "request_id"],
  );
  assert.deepEqual(selectedLogColumns(["tags"], true), ["request_id", "tags"]);
  assert.equal(new Set(defaultLogColumns).size, defaultLogColumns.length);
});
test("log ordering is emitted only behind the operational feature, with strict enum checks", () => {
  const filters = { ...defaultLogFilters, sort: "duration_ms", order: "asc" };
  const now = new Date("2026-10-24T12:00:00Z");
  assert.equal(
    new URLSearchParams(buildLogQuery(filters, 50, now)).has("sort"),
    false,
  );
  const query = new URLSearchParams(buildLogQuery(filters, 50, now, true));
  assert.equal(query.get("sort"), "duration_ms");
  assert.equal(query.get("order"), "asc");
  assert.equal(query.get("offset"), "50");
  for (const bad of [{ sort: "unknown" }, { order: "sideways" }])
    assert.throws(() => buildLogQuery({ ...filters, ...bad }, 0, now, true));
});
test("request log DTO rejects malformed rows before rendering children", () => {
  const value = {
    items: [
      {
        at: "2026-10-24T12:00:00Z",
        request_id: "req",
        trace_id: "",
        principal: "principal",
        key_id: "key",
        team: "team",
        operation: "chat",
        model: "model",
        provider: "provider",
        status: 200,
        duration_ms: 5,
      },
    ],
    has_more: false,
    next_offset: 0,
  };
  assert.equal(validRequestLogPage(value), true);
  for (const kind of [
    "first_byte",
    "idle",
    "max_duration",
    "client_stall",
    "request",
  ]) {
    const row = structuredClone(value);
    row.items[0].timeout_kind = kind;
    assert.equal(validRequestLogPage(row), true);
  }
  for (const mutate of [
    (v) => (v.items[0].principal = {}),
    (v) => (v.items[0].duration_ms = -1),
    (v) => (v.items[0].tags = { owner: {} }),
    (v) => (v.items[0].input_tokens = -1),
    (v) => (v.next_offset = -1),
    (v) => (v.items = [null]),
    (v) => (v.items[0].timeout_kind = {}),
    (v) => (v.items[0].timeout_kind = "future"),
    (v) => (v.items[0].timeout_kind = null),
  ]) {
    const bad = structuredClone(value);
    mutate(bad);
    assert.equal(validRequestLogPage(bad), false);
  }
});
