import assert from "node:assert/strict";
import { test } from "node:test";
import { toolArguments, toolFields } from "../src/playgroundToolForm.ts";

test("tool schemas retain required names, typed enums and nested JSON", () => {
  const fields = toolFields({
    type: "object",
    required: ["query", "filters", "enabled", "choice"],
    properties: {
      query: { type: "string" },
      filters: { type: "object" },
      enabled: { type: "boolean" },
      choice: { enum: ["short", 7, null] },
      count: { type: "integer" },
      scales: { type: "array" },
      ratio: { type: "number" },
      optional: { type: "string" },
    },
  });
  assert.throws(() => toolArguments(fields, {}, "{}"), /Enter query/);
  assert.deepEqual(
    toolArguments(
      fields,
      {
        query: "find it",
        filters: '{"nested":{"categories":["a"]}}',
        enabled: "false",
        choice: "1",
        count: "0",
        scales: "[1,2]",
        ratio: "0.25",
      },
      "",
    ),
    {
      query: "find it",
      filters: { nested: { categories: ["a"] } },
      enabled: false,
      choice: 7,
      count: 0,
      scales: [1, 2],
      ratio: 0.25,
    },
  );
  const numeric = toolFields({ properties: { count: { type: "integer" } } });
  assert.throws(
    () => toolArguments(numeric, { count: "1.5" }, ""),
    /valid value/,
  );
  const objects = toolFields({ properties: { filters: { type: "object" } } });
  assert.throws(
    () => toolArguments(objects, { filters: "[1]" }, ""),
    /valid value/,
  );
  assert.throws(
    () => toolArguments(objects, { filters: "null" }, ""),
    /valid value/,
  );
});

test("free-form JSON and unusual schema keys retain data without prototype lookups", () => {
  assert.deepEqual(toolArguments([], {}, '{"extra":[true,null]}'), {
    extra: [true, null],
  });
  assert.throws(() => toolArguments([], {}, "[]"), /JSON object/);
  const fields = toolFields(
    JSON.parse('{"properties":{"__proto__":{"type":"object"}}}'),
  );
  assert.deepEqual(toolArguments(fields, {}, ""), {});
  const args = toolArguments(fields, JSON.parse('{"__proto__":"{}"}'), "");
  assert.deepEqual(Object.keys(args), ["__proto__"]);
  assert.equal(Object.getPrototypeOf(args), Object.prototype);
});
