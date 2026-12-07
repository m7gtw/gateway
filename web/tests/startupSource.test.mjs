import assert from "node:assert/strict";
import test from "node:test";
import { startupSource } from "../src/startupSource.ts";

test("a startup setting names its YAML or environment source and nothing else", () => {
  assert.equal(startupSource("yaml"), "YAML");
  assert.equal(startupSource("environment"), "Environment");
  for (const other of [undefined, null, "", "console", "PORT", 1, {}])
    assert.equal(startupSource(other), "Unavailable");
});
