import assert from "node:assert/strict";
import test from "node:test";
import { ceilingPayload, ceilingSummary } from "../src/requestCeilings.ts";

// The editor sends only what is set, refuses what the server would,
// and says where the effective ceiling comes from.
test("request ceiling payload", () => {
  assert.deepEqual(ceilingPayload("800", "low", ""), {
    max_output_tokens: 800,
    reasoning_effort: "low",
  });
  assert.deepEqual(ceilingPayload("", "", "small"), { default_model: "small" });
  assert.equal(ceilingPayload("", "", ""), null);
  assert.equal(ceilingPayload("0", "", ""), null);
  assert.equal(ceilingPayload("12.5", "", ""), null);
  assert.equal(ceilingPayload("20000000", "", ""), null);
  assert.equal(ceilingPayload("", "extreme", ""), null);
});

test("request ceiling summary", () => {
  assert.equal(ceilingSummary(undefined), "none.");
  assert.equal(ceilingSummary({ levels: [] }), "none.");
  assert.equal(
    ceilingSummary({
      max_output_tokens: 500,
      reasoning_effort: "low",
      levels: ["organization:stored", "team:yaml"],
    }),
    "500 output tokens, reasoning up to low (from organization, team).",
  );
});
