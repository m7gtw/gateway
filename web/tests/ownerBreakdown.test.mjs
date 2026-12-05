import { test } from "node:test";
import assert from "node:assert/strict";
import { initialAnalyticsFilters } from "../src/analyticsQuery.ts";
import { ownerQuery, readOwnerTable } from "../src/ownerBreakdown.ts";

const window = {
  from: "2026-11-17T00:00:00.000Z",
  to: "2026-11-17T12:00:00.000Z",
};
const person = "user:usr_" + "b".repeat(32);

test("owner query carries the screen filters, kind and exact owner as usage query filters", () => {
  const filters = {
    ...initialAnalyticsFilters(null),
    team: "team-a",
    model: "m",
    key_id: "k1",
    tags: "env=prod",
  };
  const q = new URLSearchParams(
    ownerQuery(filters, window, "owner,model", "workload", ""),
  );
  assert.equal(q.get("group_by"), "owner,model");
  assert.equal(q.get("team"), "team-a");
  assert.equal(q.get("model"), "m");
  assert.equal(q.get("key_id"), "k1");
  assert.equal(q.get("owner_kind"), "workload");
  assert.equal(q.get("from"), window.from);
  // Tags use another syntax on the report; the breakdown says it ignores them.
  assert.equal(q.get("tags"), null);
  const none = new URLSearchParams(
    ownerQuery(filters, window, "owner", "none", person),
  );
  assert.deepEqual(none.getAll("owner_kind"), [""]);
  assert.equal(none.get("owner"), person);
  assert.throws(
    () => ownerQuery(filters, window, "owner", "", "user:alice"),
    /Owner must be/,
  );
});

test("owner table rejects a response for another grouping and splits kind and id", () => {
  const table = readOwnerTable(
    {
      columns: [
        "owner",
        "team",
        "requests",
        "errors",
        "input_tokens",
        "output_tokens",
      ],
      rows: [
        [person, "team-a", 3, 1, 10, 2],
        ["", "team-a", 1, 0, -5, "x"],
      ],
      total_groups: 2,
      truncated: true,
    },
    "owner,team",
  );
  assert.equal(table.rows[0].kind, "user");
  assert.equal(table.rows[0].id, "usr_" + "b".repeat(32));
  assert.equal(table.rows[0].second, "team-a");
  assert.equal(table.rows[1].kind, "");
  assert.equal(table.rows[1].input_tokens, 0);
  assert.equal(table.truncated, true);
  assert.throws(
    () => readOwnerTable({ columns: ["owner", "requests"], rows: [] }, "owner"),
    /Invalid/,
  );
});
