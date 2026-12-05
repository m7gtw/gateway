import { test } from "node:test";
import assert from "node:assert/strict";
import { buildAuditQuery, defaultAuditFilters } from "../src/auditQuery.ts";

test("audit explorer sends exact bounded filters and a stable page window", () => {
  const now = new Date("2026-10-22T22:00:00Z");
  const query = new URLSearchParams(
    buildAuditQuery(
      {
        ...defaultAuditFilters,
        range: "1h",
        request_id: "  req-1 ",
        actor: "admin",
        action: "key.create",
      },
      50,
      now,
    ),
  );
  assert.equal(query.get("from"), "2026-10-22T21:00:00.000Z");
  assert.equal(query.get("to"), now.toISOString());
  assert.equal(query.get("request_id"), "req-1");
  assert.equal(query.get("action"), "key.create");
  assert.equal(query.get("offset"), "50");
  assert.equal(query.get("limit"), "50");
});

test("audit explorer rejects invalid custom ranges and offsets before fetch", () => {
  const now = new Date("2026-10-22T22:00:00Z");
  for (const filters of [
    {
      ...defaultAuditFilters,
      range: "custom",
      from: "bad",
      to: "2026-10-22T22:00",
    },
    {
      ...defaultAuditFilters,
      range: "custom",
      from: "2026-10-22T23:00",
      to: "2026-10-22T22:00",
    },
    { ...defaultAuditFilters, actor: "x".repeat(129) },
  ]) {
    assert.throws(() => buildAuditQuery(filters, 0, now));
  }
  assert.throws(() => buildAuditQuery(defaultAuditFilters, 10_001, now));
});
