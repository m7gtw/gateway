import { entityEnum } from "../src/entityConstraints.ts";
import assert from "node:assert/strict";
import test from "node:test";
import { buildLogQuery, defaultLogFilters } from "../src/logQuery.ts";
import { selectedLogColumns, validRequestLogPage } from "../src/logColumns.ts";
import { endpoints as endpointCatalog } from "../src/endpointCatalog.ts";

const now = new Date("2026-10-25T12:00:00Z");
const user = "user:usr_" + "a".repeat(32);

test("owner log filter is exact, typed and omitted when empty", () => {
  const q = new URLSearchParams(
    buildLogQuery({ ...defaultLogFilters, owner: ` ${user} ` }, 0, now),
  );
  assert.equal(q.get("owner"), user);
  assert.equal(
    new URLSearchParams(buildLogQuery(defaultLogFilters, 0, now)).has("owner"),
    false,
  );
  for (const owner of [
    "team:x",
    "user:alice",
    "workload:",
    "workload:Bad",
    "user:usr_" + "a".repeat(31),
  ])
    assert.throws(
      () => buildLogQuery({ ...defaultLogFilters, owner }, 0, now),
      /Owner must be/,
    );
  assert.equal(
    new URLSearchParams(
      buildLogQuery(
        { ...defaultLogFilters, owner: "workload:wl_" + "f".repeat(24) },
        0,
        now,
      ),
    ).get("owner"),
    "workload:wl_" + "f".repeat(24),
  );
});

test("owner column is opt-in and malformed owner fields reject the page", () => {
  // Identity columns keep the fixed order: the chain before the request ID.
  assert.deepEqual(selectedLogColumns(["owner"], false), [
    "owner",
    "request_id",
  ]);
  const row = {
    at: now.toISOString(),
    request_id: "r",
    trace_id: "",
    principal: "p",
    key_id: "k",
    team: "t",
    operation: "chat",
    model: "m",
    provider: "a",
    status: 200,
    duration_ms: 1,
  };
  const page = (item) => ({ items: [item], has_more: false, next_offset: 0 });
  assert.equal(validRequestLogPage(page(row)), true);
  assert.equal(
    validRequestLogPage(
      page({ ...row, owner_kind: "user", owner_id: "usr_x" }),
    ),
    true,
  );
  assert.equal(validRequestLogPage(page({ ...row, owner_id: 42 })), false);
});

test("every ownership endpoint is gated by identity_ownership in API access", () => {
  const owned = endpointCatalog.filter(
    (e) => e.path.includes("/workloads") || e.path.endsWith("/owner"),
  );
  assert.deepEqual(owned.map((e) => `${e.method} ${e.path}`).sort(), [
    "DELETE /api/v1/admin/workloads/{id}",
    "GET /api/v1/admin/workloads",
    "GET /api/v1/admin/workloads/{id}",
    "POST /api/v1/admin/workloads",
    "POST /api/v1/admin/workloads/{id}/revoke-keys",
    "PUT /api/v1/admin/keys/{id}/owner",
    "PUT /api/v1/admin/workloads/{id}",
  ]);
  assert.ok(owned.every((e) => e.feature === "identity_ownership"));
  // Mutation examples never embed a fictitious team ID.
  const create = owned.find(
    (e) => e.method === "POST" && e.path === "/api/v1/admin/workloads",
  );
  assert.equal(create.body.team, "$TEAM_ID");
});

test("owner UI choices preserve optional absence without an invented default", () => {
  assert.equal(entityEnum("keys[].owner.kind").default, null);
  assert.deepEqual(entityEnum("keys[].owner.kind").values, [
    "user",
    "workload",
  ]);
});
