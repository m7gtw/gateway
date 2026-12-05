import { test } from "node:test";
import assert from "node:assert/strict";
import { deprecationLabel, priceLabel } from "../src/catalogPricing.ts";

test("provider price units convert to USD per million tokens", () => {
  assert.equal(
    priceLabel({
      source: "openrouter",
      pricing: { prompt: "0.00000015", completion: "0.0000006" },
    }),
    "$0.15 input · $0.60 output / 1M tokens",
  );
  assert.equal(
    priceLabel({
      source: "deepinfra",
      pricing: {
        type: "tokens",
        cents_per_input_token: 2.4e-5,
        cents_per_output_token: 0,
      },
    }),
    "$0.24 input · $0.00 output / 1M tokens",
  );
  assert.equal(
    priceLabel({
      source: "openrouter",
      pricing: { prompt: "-1", completion: "-1" },
    }),
    "Variable pricing",
  );
  assert.equal(
    priceLabel({
      source: "cost_map",
      pricing: { input_cost_per_token: 2.5e-6, output_cost_per_token: 1e-5 },
    }),
    "$2.50 input · $10.00 output / 1M tokens",
  );
  assert.equal(
    priceLabel({ source: "cost_map", pricing: { input_cost_per_image: 0.04 } }),
    "See rate details",
  );
  assert.equal(
    priceLabel({
      source: "xai",
      pricing: {
        prompt_text_token_price: 12500,
        completion_text_token_price: 25000,
      },
    }),
    "$1.25 input · $2.50 output / 1M tokens",
  );
});

test("future deprecation is announced without marking the model inactive", () => {
  const now = Date.parse("2026-10-22T00:00:00Z");
  assert.equal(deprecationLabel("2026-12-01", now), "Deprecates 2026-12-01");
  assert.equal(deprecationLabel("2026-01-01", now), "Deprecated");
  assert.equal(deprecationLabel(null, now), "Listed");
});

import { resolvedPriceLabel } from "../src/catalogPricing.ts";
test("resolved prices preserve exact decimals and unknown is not free", () => {
  assert.equal(
    resolvedPriceLabel({
      status: "available",
      input_per_million: "0",
      output_per_million: "0.00000001",
    }),
    "$0 input · $0.00000001 output / 1M text tokens",
  );
  assert.match(
    resolvedPriceLabel({ status: "unknown", reason: "catalog_unavailable" }),
    /Price unknown.*catalog unavailable/,
  );
  assert.match(
    resolvedPriceLabel({ status: "available", input_per_million: "0" }),
    /Price unknown/,
  );
});

test("media aliases show their unit price", () => {
  assert.equal(
    resolvedPriceLabel({
      status: "available",
      unit: "per_image",
      unit_price: "0.04",
    }),
    "$0.04 per image",
  );
  assert.equal(
    resolvedPriceLabel({
      status: "available",
      unit: "per_character",
      unit_price: "0.00008",
    }),
    "$0.00008 per character",
  );
  assert.equal(
    resolvedPriceLabel({
      status: "available",
      unit: "per_audio_second",
      unit_price: "0.00007167",
    }),
    "$0.00007167 per second of audio",
  );
  // An unknown media price is never shown as free.
  assert.equal(
    resolvedPriceLabel({
      status: "unknown",
      unit: "per_image",
      reason: "media_unit_unpublished",
    }),
    "Price unknown · media unit unpublished",
  );
});

test("GPT Image aliases show their token prices by category", () => {
  const image_tokens = {
    text_input_per_million: "5",
    image_input_per_million: "10",
    image_output_per_million: "40",
  };
  assert.equal(
    resolvedPriceLabel({
      status: "available",
      unit: "per_million_image_tokens",
      image_tokens,
    }),
    "$5 text input · $10 image input · $40 image output / 1M tokens",
  );
  assert.equal(
    resolvedPriceLabel({
      status: "available",
      unit: "per_million_image_tokens",
      image_tokens: { ...image_tokens, text_output_per_million: "10" },
    }),
    "$5 text input · $10 image input · $40 image output · $10 text output / 1M tokens",
  );
  // Without the prices the alias is never shown as free or as a text rate.
  assert.match(
    resolvedPriceLabel({
      status: "available",
      unit: "per_million_image_tokens",
    }),
    /Price unknown/,
  );
});

test("modelsdev rates are already USD per million tokens and missing rates never mean free", () => {
  assert.equal(
    priceLabel({ source: "modelsdev", pricing: { input: 1.25, output: 0 } }),
    "$1.25 input · $0.00 output / 1M tokens",
  );
  for (const input of [null, undefined, -1, true, {}, "", " ", "invalid"])
    assert.equal(
      priceLabel({ source: "modelsdev", pricing: { input, output: 1 } }),
      "See rate details",
    );
  assert.equal(deprecationLabel(true), "Deprecated");
  assert.equal(deprecationLabel(false), "Listed");
});
