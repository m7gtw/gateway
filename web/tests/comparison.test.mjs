import { test } from "node:test";
import assert from "node:assert/strict";
import { periodChange, successRateChange } from "../src/comparison.ts";

test("comparison describes empty baseline without dividing by zero", () => {
  assert.equal(periodChange(0, 0), "No value in either period");
  assert.equal(periodChange(4, 0), "No baseline in previous period");
  assert.equal(periodChange(5, 10), "-50% vs previous period");
  assert.equal(periodChange(12, 10), "+20% vs previous period");
  assert.equal(successRateChange(0, 0, 0, 0), "No requests in previous period");
  assert.equal(successRateChange(9, 10, 4, 5), "+10 pp vs previous period");
});
