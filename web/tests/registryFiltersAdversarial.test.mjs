import { test } from "node:test";
import assert from "node:assert/strict";
import {
  readRegistryFilterQuery,
  appendRegistryFilters,
  readRegistryResearch,
} from "../src/registryFilters.ts";

test("independent research query keeps explicit false, zero and AND inputs without accepting ambiguous aliases", () => {
  const raw =
    "provider=alpha&input_modalities=text,image&min_input_tokens=0&tools=false&zero_listed_price=false&sort=input_price&direction=desc";
  const filters = readRegistryFilterQuery(new URLSearchParams(raw));
  assert.deepEqual(filters, {
    provider: "alpha",
    input_modalities: ["text", "image"],
    min_input_tokens: "0",
    tools: false,
    zero_listed_price: false,
    sort: "input_price",
    direction: "desc",
  });
  assert.deepEqual(
    readRegistryFilterQuery(
      appendRegistryFilters(new URLSearchParams(), filters),
    ),
    filters,
  );
  for (const bad of [
    "provider=%20alpha",
    "mode=chat%20",
    "input_modalities=text,text",
    "input_modalities=text,",
    "min_input_tokens=01",
    "min_input_tokens=9007199254740992",
    "tools=1",
    "tools=true&tools=false",
    "direction=ASC",
  ]) {
    assert.equal(readRegistryFilterQuery(new URLSearchParams(bad)), null, bad);
  }
});

const offer = {
  id: "alpha/Mixed",
  provider: "alpha",
  model_id: "Mixed",
  limits: { max_input_tokens: 0, max_tokens: 1000000 },
  features: {},
  input_modalities: [],
  output_modalities: [],
  prices: [
    {
      parameter: "input_cost_per_token",
      amount: "0.000000000000000001",
      currency: "USD",
      unit: "per_token",
    },
    {
      parameter: "input_dbu_cost_per_token",
      amount: "0",
      currency: "DBU",
      unit: "per_token",
    },
  ],
};
const model = {
  id: "m_" + "a".repeat(64),
  model_id: "Mixed",
  name: "Mixed",
  providers: ["alpha", "beta"],
  offer_count: 2,
  offers: [offer, { ...offer, id: "beta/Mixed", provider: "beta", prices: [] }],
};
const metric = {
  value: "0.000000000000000001",
  offer_id: "alpha/Mixed",
  provider: "alpha",
  parameter: "input_cost_per_token",
  unit: "per_token",
  source: "cost_map",
  currency: "USD",
};
const research = {
  matching_offer_ids: ["alpha/Mixed"],
  columns: {
    input_price: metric,
    input_limit: {
      value: "0",
      offer_id: "alpha/Mixed",
      provider: "alpha",
      parameter: "max_input_tokens",
      unit: "tokens",
      source: "cost_map",
    },
  },
};
test("independent research columns require exact original matching offer, unit and amount proof", () => {
  const actual = readRegistryResearch(research, model);
  assert.equal(actual.columns.input_price.value, "0.000000000000000001");
  assert.equal(actual.columns.input_limit.value, "0");
  for (const patch of [
    { value: "0.000000000000000002" },
    { provider: "beta" },
    { offer_id: "beta/Mixed" },
    { currency: "DBU" },
    { unit: "per_audio_token" },
    { parameter: "input_cost_per_token_above_200k_tokens" },
    { source: "modelsdev" },
  ]) {
    assert.throws(() =>
      readRegistryResearch(
        { ...research, columns: { input_price: { ...metric, ...patch } } },
        model,
      ),
    );
  }
  assert.throws(() =>
    readRegistryResearch(
      {
        ...research,
        columns: {
          input_limit: {
            ...research.columns.input_limit,
            value: "1000000",
            parameter: "max_tokens",
          },
        },
      },
      model,
    ),
  );
  assert.throws(() =>
    readRegistryResearch({ ...research, matching_offer_ids: [] }, model),
  );
  assert.throws(() =>
    readRegistryResearch(
      { ...research, matching_offer_ids: ["unknown/Mixed"] },
      model,
    ),
  );
});
