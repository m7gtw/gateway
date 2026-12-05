import { test } from "node:test";
import assert from "node:assert/strict";
import { realtimeSnippet } from "../src/playgroundRealtimeCode.ts";
import { defaultItemID } from "../src/playgroundSaveBodies.ts";
import { bearerJSON } from "../src/playgroundBearer.ts";

// Regressions.
test("realtime Python code is Python, and curl keeps quotes in one word", () => {
  const py = realtimeSnippet("python", "http://gw", "voice", "");
  assert.doesNotMatch(py, /\bnull\b/);
  assert.match(py, /None/);
  const curl = realtimeSnippet("curl", "http://gw", "x'$(id)'", "");
  assert.match(curl, /x'\\''\$\(id\)'\\''/);
});

test("default eval item IDs carry a random suffix", () => {
  const at = new Date("2026-11-16T12:30:00Z");
  assert.notEqual(defaultItemID(at), defaultItemID(at));
  assert.match(defaultItemID(at), /^playground-20261116123000-[0-9a-f]{8}$/);
});

test("bearer paths refuse encoded dots", async () => {
  await assert.rejects(
    bearerJSON("/v1/prompts/%2e%2e/render", {
      key: "synthetic-gateway-key-for-unit-test",
      signal: new AbortController().signal,
    }),
  );
});
