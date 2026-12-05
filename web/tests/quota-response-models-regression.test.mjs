import { test } from "node:test";
import assert from "node:assert/strict";
import { parseQuotaRates } from "../src/QuotaHelpers.ts";
const rate = {
  provider_id: "openai",
  connection: "a".repeat(64),
  model: "gpt-4o-mini",
  revision: "review_response_r1",
  input_usd_per_million: "0.150001",
  output_usd_per_million: "0.600001",
};
test("independent response approval parser preserves exact case-sensitive IDs and decimal strings without auto-approval", () => {
  const ids = Array.from(
    { length: 8 },
    (_, i) => `Namespace/Model-${i}:revision+1`,
  );
  const parsed = parseQuotaRates(
    JSON.stringify([{ ...rate, response_models: ids }]),
  );
  assert.deepEqual(parsed[0].response_models, ids);
  assert.equal(parsed[0].input_usd_per_million, "0.150001");
  assert.equal(parsed[0].output_usd_per_million, "0.600001");
  assert.equal(
    Object.hasOwn(
      parseQuotaRates(JSON.stringify([rate]))[0],
      "response_models",
    ),
    false,
  );
  assert.deepEqual(
    parseQuotaRates(JSON.stringify([{ ...rate, response_models: [] }]))[0]
      .response_models,
    [],
  );
  const physical = {
    provider_id: rate.provider_id,
    connection: rate.connection,
    model: "dall-e-3",
    revision: rate.revision,
    unit: "image",
    variant: "image_standard",
    unit_usd: "0.040001",
    response_models: [],
  };
  assert.deepEqual(parseQuotaRates(JSON.stringify([physical])), [physical]);
  for (const value of [
    null,
    false,
    1,
    "model",
    {},
    [""],
    [null],
    [1],
    ["model", "model"],
    ["model "],
    ["model\n"],
    ["mødel"],
    ["*"],
    ["model*"],
    [...ids, "ninth"],
  ])
    assert.throws(() =>
      parseQuotaRates(JSON.stringify([{ ...rate, response_models: value }])),
    );
  assert.throws(() =>
    parseQuotaRates(
      JSON.stringify([{ ...physical, response_models: ["dall-e-3-2026"] }]),
    ),
  );
});
