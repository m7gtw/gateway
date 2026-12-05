import test from "node:test";
import assert from "node:assert/strict";
import {
  readCatalogSnapshot,
  catalogResult,
  mergeCatalogResults,
  catalogSourceLink,
} from "../src/catalogSnapshot.ts";
import { priceLabel } from "../src/catalogPricing.ts";

const base = {
  source: "openrouter",
  source_url: "https://openrouter.ai/api/v1/models",
  fetched_at: "2026-01-02T03:04:05Z",
  models: [
    {
      id: "review/old",
      name: "Review",
      parameters: ["tools"],
      replaced_by: "review/new",
    },
  ],
};

test("independent catalog provenance refuses source confusion and malformed present freshness", () => {
  assert.equal(
    catalogResult(readCatalogSnapshot(base, "openrouter")).sources[0].state,
    "unknown",
  );
  for (const stale of [null, "false", 0, {}, []])
    assert.throws(() => readCatalogSnapshot({ ...base, stale }, "openrouter"));
  assert.throws(() =>
    readCatalogSnapshot({ ...base, source: "deepinfra" }, "openrouter"),
  );
  assert.throws(() =>
    readCatalogSnapshot(
      { ...base, models: [{ ...base.models[0], parameters: [{}] }] },
      "openrouter",
    ),
  );
  const parsed = readCatalogSnapshot({ ...base, stale: true }, "openrouter");
  assert.equal(catalogResult(parsed).sources[0].fetched_at, base.fetched_at);
  assert.equal(catalogResult(parsed).sources[0].state, "stale");
});

test("independent aggregate does not expose raw failure diagnostics or certify a failed source", () => {
  const merged = mergeCatalogResults(
    ["openrouter", "modelsdev"],
    [
      { status: "fulfilled", value: { ...base, stale: false } },
      {
        status: "rejected",
        reason: new Error("Authorization: synthetic-secret"),
      },
    ],
  );
  assert.deepEqual(
    merged.sources.map((s) => [s.source, s.state]),
    [
      ["openrouter", "fresh"],
      ["modelsdev", "unavailable"],
    ],
  );
  assert.equal(merged.models.length, 1);
  assert.equal(JSON.stringify(merged).includes("synthetic-secret"), false);
  assert.equal(
    catalogSourceLink("modelsdev", "https://models.dev@evil.invalid/api.json"),
    null,
  );
  assert.equal(
    catalogSourceLink(
      "modelsdev",
      "https://models.dev/api.json?credential=synthetic",
    ),
    null,
  );
});

test("independent modelsdev units do not scale a published million twice or turn unknown into zero", () => {
  assert.equal(
    priceLabel({ source: "modelsdev", pricing: { input: 2.5, output: 10 } }),
    "$2.50 input · $10.00 output / 1M tokens",
  );
  for (const value of [null, false, "", Infinity, -1])
    assert.equal(
      priceLabel({
        source: "modelsdev",
        pricing: { input: value, output: 10 },
      }),
      "See rate details",
    );
});
