import { test } from "node:test";
import assert from "node:assert/strict";
import {
  isPromptDetail,
  isPromptInventory,
  isPromptHistory,
  isPromptVersion,
} from "../src/promptReadGuards.ts";
const entry = {
  id: "own",
  team: "own-team",
  name: "Own",
  description: "",
  version: 1,
  current_revision: 1,
  owner_active: true,
  disabled: false,
  deleted: false,
  base_changed: false,
  base_fingerprint: "",
  source: "console",
};
const prompt = {
  id: "own",
  team: "own-team",
  name: "Own",
  disabled: false,
  schema_profile: "flat_strings_v1",
  messages: [{ role: "user", content: "literal" }],
  variables: null,
};
const revision = {
  revision: 1,
  content_hash: "a".repeat(64),
  base_fingerprint: "",
  source: "console",
  created_at: "2026-10-23T22:00:00Z",
};
test("scoped prompt DTO guards accept native omitted description, null variables and redacted administrative metadata", () => {
  assert.equal(isPromptDetail({ entry, prompt }, "own"), true);
  assert.equal(
    isPromptInventory({ items: [entry], has_more: false, next_offset: 0 }),
    true,
  );
  assert.equal(
    isPromptHistory({ entry, items: [revision] }, "own", "own-team"),
    true,
  );
  assert.equal(
    isPromptVersion({ ...revision, prompt }, "own", "own-team", 1),
    true,
  );
});
test("malformed and foreign prompt responses cannot become scoped content", () => {
  for (const broken of [
    null,
    {},
    { ...prompt, messages: null },
    { ...prompt, messages: [null] },
    { ...prompt, messages: [{ role: "user", content: {} }] },
    { ...prompt, variables: { a: null } },
    { ...prompt, team: "foreign" },
  ])
    assert.equal(isPromptDetail({ entry, prompt: broken }, "own"), false);
  assert.equal(
    isPromptHistory(
      { entry: { ...entry, team: "foreign" }, items: [revision] },
      "own",
      "own-team",
    ),
    false,
  );
  assert.equal(
    isPromptVersion({ ...revision, prompt }, "own", "own-team", 2),
    false,
  );
  assert.equal(
    isPromptInventory({ items: [{}], has_more: false, next_offset: 0 }),
    false,
  );
});

test("typed detail and published version guards accept bounded schema but reject mixed profiles", () => {
  const typed = {
    ...prompt,
    schema_profile: "json_schema_v1",
    variables: undefined,
    input_schema: {
      type: "object",
      properties: { n: { type: "integer" } },
      additionalProperties: false,
    },
  };
  assert.equal(isPromptDetail({ entry, prompt: typed }, "own"), true);
  assert.equal(
    isPromptVersion({ ...revision, prompt: typed }, "own", "own-team", 1),
    true,
  );
  for (const invalid of [
    { ...typed, input_schema: null },
    { ...typed, variables: { n: { required: true, max_length: 1 } } },
    { ...typed, schema_profile: "future_v2" },
    { ...prompt, input_schema: {} },
  ])
    assert.equal(isPromptDetail({ entry, prompt: invalid }, "own"), false);
});
