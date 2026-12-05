import { test } from "node:test";
import assert from "node:assert/strict";
import { wordDiff } from "../src/textDiff.ts";

test("a word diff keeps what stayed and marks what changed", () => {
  assert.deepEqual(
    wordDiff("The capital is Tokyo.", "The capital is Tokyo, Japan."),
    [
      { kind: "same", text: "The capital is " },
      { kind: "removed", text: "Tokyo." },
      { kind: "added", text: "Tokyo, Japan." },
    ],
  );
  assert.deepEqual(wordDiff("same text", "same text"), [
    { kind: "same", text: "same text" },
  ]);
  assert.deepEqual(wordDiff("", "new"), [{ kind: "added", text: "new" }]);
  assert.deepEqual(wordDiff("old", ""), [{ kind: "removed", text: "old" }]);
});

test("very long texts are not diffed", () => {
  const long = "word ".repeat(1000);
  assert.equal(wordDiff(long, long + "x"), null);
});
