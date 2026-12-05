import { test } from "node:test";
import assert from "node:assert/strict";
import {
  readCatalogSnapshot,
  catalogResult,
  mergeCatalogResults,
  catalogSourceLink,
} from "../src/catalogSnapshot.ts";
const snapshot = (source = "openrouter", extra = {}) => ({
  source,
  source_url: `https://openrouter.ai/api/v1/models`,
  fetched_at: "2026-11-06T09:00:00Z",
  models: [
    {
      id: "lab/model",
      name: "Model",
      source,
      parameters: ["tools"],
      deprecated: false,
    },
  ],
  ...extra,
});

test("fresh, stale and older unknown snapshots keep their original source/timestamp", () => {
  for (const [extra, state] of [
    [{}, "unknown"],
    [{ stale: true }, "stale"],
    [{ stale: false }, "fresh"],
  ]) {
    const result = catalogResult(
      readCatalogSnapshot(snapshot("openrouter", extra), "openrouter"),
    );
    assert.equal(result.sources[0].state, state);
    assert.equal(result.sources[0].fetched_at, "2026-11-06T09:00:00Z");
  }
  assert.equal(
    readCatalogSnapshot(
      snapshot("connection", {
        models: [{ id: "live", name: "Live", source: "openai" }],
      }),
      "connection",
    ).models[0].source,
    "openai",
  );
});

test("present malformed data cannot fabricate freshness, safe arrays or source identity", () => {
  for (const extra of [
    { stale: null },
    { stale: "false" },
    { stale: undefined },
    { models: [null] },
    { models: [{ id: "bad", name: "Bad", parameters: "tools" }] },
    { models: [{ id: "bad", name: "Bad", source: "other" }] },
    { fetched_at: "nonsense" },
  ])
    assert.throws(() =>
      readCatalogSnapshot(snapshot("openrouter", extra), "openrouter"),
    );
  assert.throws(() => readCatalogSnapshot(snapshot("deepinfra"), "openrouter"));
  const nullDetails = readCatalogSnapshot(
    snapshot("openrouter", {
      models: [{ id: "a", name: "A", pricing: null, metadata: null }],
    }),
    "openrouter",
  );
  assert.equal(nullDetails.models[0].pricing, undefined);
});

test("merged public results retain partial failures without exposing raw reasons or corrupting successful feeds", () => {
  const result = mergeCatalogResults(
    ["openrouter", "deepinfra", "cost_map", "modelsdev"],
    [
      { status: "fulfilled", value: snapshot("openrouter", { stale: true }) },
      {
        status: "rejected",
        reason: Error("private credential must not escape"),
      },
      { status: "fulfilled", value: snapshot("cost_map") },
      { status: "fulfilled", value: snapshot("modelsdev", { stale: "false" }) },
    ],
  );
  assert.deepEqual(
    result.sources.map((s) => s.state),
    ["stale", "unavailable", "unknown", "unavailable"],
  );
  assert.deepEqual(
    result.models.map((m) => m.source),
    ["openrouter", "cost_map"],
  );
  assert.equal(JSON.stringify(result).includes("credential"), false);
  assert.equal(
    mergeCatalogResults(["openrouter"], []).sources[0].state,
    "unavailable",
  );
});

test("only exact public feed hosts without private URL components become links", () => {
  assert.equal(
    catalogSourceLink("modelsdev", "https://models.dev/api.json"),
    "https://models.dev/api.json",
  );
  for (const value of [
    "javascript:alert(1)",
    "https://models.dev.evil.test/api.json",
    "https://user:password@models.dev/api.json",
    "https://models.dev/api.json?key=private",
    "https://models.dev/api.json#private",
  ])
    assert.equal(catalogSourceLink("modelsdev", value), null);
  assert.equal(
    catalogSourceLink("connection", "https://models.dev/api.json"),
    null,
  );
});
