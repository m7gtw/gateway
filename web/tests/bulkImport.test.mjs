import assert from "node:assert/strict";
import test from "node:test";
import { parseBulkCSV, newIdempotencyKey } from "../src/bulkImport.ts";

test("bulk CSV skips the header, splits teams and rejects ambiguous lines", () => {
  const { rows, errors } = parseBulkCSV(
    "name,role,teams\nAlice,team_viewer,team_a; team_b\nBob,viewer\n\n",
  );
  assert.deepEqual(rows, [
    { name: "Alice", role: "team_viewer", team_ids: ["team_a", "team_b"] },
    { name: "Bob", role: "viewer", team_ids: [] },
  ]);
  assert.deepEqual(errors, []);
  assert.equal(parseBulkCSV('"Smith, J",viewer').errors.length, 1);
  assert.equal(parseBulkCSV("Only name").errors.length, 1);
  assert.equal(
    parseBulkCSV(Array(201).fill("A,viewer").join("\n")).errors.at(-1),
    "At most 200 rows per import",
  );
  assert.match(newIdempotencyKey(), /^import-[a-f0-9]{24}$/);
  assert.notEqual(newIdempotencyKey(), newIdempotencyKey());
});
