import { test } from "node:test";
import assert from "node:assert/strict";
import { readPublicHub } from "../src/publicModelHub.ts";

const publicRow = {
  id: "literal*model",
  title: "Explicit public title",
  description: "Approved public description",
  tags: ["research"],
  capabilities: ["chat"],
};

test("independent public DTO accepts literal aliases without copying private fields", () => {
  const payload = {
    data: [
      {
        ...publicRow,
        targets: [{ provider: "private", model: "secret" }],
        api_key: "not-public",
      },
    ],
  };
  const [row] = readPublicHub(payload);
  assert.deepEqual(row, publicRow);
  assert.deepEqual(Object.keys(row).sort(), [
    "capabilities",
    "description",
    "id",
    "tags",
    "title",
  ]);
  row.tags.push("consumer-only");
  row.capabilities.push("embeddings");
  assert.deepEqual(payload.data[0].tags, ["research"]);
  assert.deepEqual(payload.data[0].capabilities, ["chat"]);
});

test("independent public DTO rejects true wildcards and malformed field data", () => {
  for (const patch of [
    { id: "provider/*" },
    { title: "x".repeat(129) },
    { title: null },
    { description: "hidden\u0000text" },
    { tags: ["research", "research"] },
    { capabilities: ["chat", "chat"] },
    { capabilities: [] },
  ]) {
    assert.throws(() => readPublicHub({ data: [{ ...publicRow, ...patch }] }));
  }
});
