import test from "node:test";
import assert from "node:assert/strict";
import { buildLogQuery, defaultLogFilters } from "../src/logQuery.ts";

test("serializes exact filters and a bounded relative range", () => {
  const now = new Date("2026-10-22T12:00:00Z");
  const q = new URLSearchParams(
    buildLogQuery(
      {
        ...defaultLogFilters,
        range: "1h",
        team: " platform ",
        request_id: "req-1",
        status: "error",
        status_code: "429",
      },
      50,
      now,
    ),
  );
  assert.equal(q.get("from"), "2026-10-22T11:00:00.000Z");
  assert.equal(q.get("to"), "2026-10-22T12:00:00.000Z");
  assert.equal(q.get("team"), " platform ");
  assert.equal(q.get("request_id"), "req-1");
  assert.equal(q.get("status"), "error");
  assert.equal(q.get("status_code"), "429");
  assert.equal(q.get("offset"), "50");
  assert.equal(q.has("trace_id"), false);
});

test("rejects invalid custom time and pagination without sending a request", () => {
  const now = new Date("2026-10-22T12:00:00Z");
  for (const filters of [
    { ...defaultLogFilters, range: "custom", from: "", to: "" },
    {
      ...defaultLogFilters,
      range: "custom",
      from: "2026-10-22T13:00",
      to: "2026-10-22T12:00",
    },
    {
      ...defaultLogFilters,
      range: "custom",
      from: "2026-01-01T00:00",
      to: "2026-10-22T12:00",
    },
  ])
    assert.throws(() => buildLogQuery(filters, 0, now));
  assert.throws(() => buildLogQuery(defaultLogFilters, -1, now));
  assert.throws(() => buildLogQuery(defaultLogFilters, 10_001, now));
  for (const status_code of ["99", "600", "abc", "429.1"])
    assert.throws(() =>
      buildLogQuery({ ...defaultLogFilters, status_code }, 0, now),
    );
});
