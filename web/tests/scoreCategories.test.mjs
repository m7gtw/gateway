import assert from "node:assert/strict";
import test from "node:test";
import { formatCategories, parseCategories } from "../src/scoreCategories.ts";

test("labels alone or labels with numbers", () => {
  assert.deepEqual(parseCategories(" kind, rude ,"), {
    categories: ["kind", "rude"],
  });
  assert.deepEqual(parseCategories("kind=1, curt = 0.5, rude=-1"), {
    categories: ["kind", "curt", "rude"],
    category_values: [1, 0.5, -1],
  });
  // The last = splits, so a label may contain one.
  assert.deepEqual(parseCategories("a=b=2, c=3").categories, ["a=b", "c"]);
});

test("mixed or broken numbers are refused", () => {
  for (const bad of [
    "kind=1, rude",
    "kind=, rude=0",
    "=1, rude=0",
    "kind=x, rude=0",
    "kind=Infinity, rude=0",
  ])
    assert.throws(() => parseCategories(bad), undefined, bad);
});

test("formatting shows the numbers only when every label has one", () => {
  assert.equal(formatCategories(["kind", "rude"], [1, 0]), "kind=1, rude=0");
  assert.equal(formatCategories(["kind", "rude"]), "kind, rude");
  assert.equal(formatCategories(["kind", "rude"], [1]), "kind, rude");
});
