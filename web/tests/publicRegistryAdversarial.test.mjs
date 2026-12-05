import { test } from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { spawnSync } from "node:child_process";
import {
  readRegistryList,
  readRegistryDetail,
  registryRoute,
  registryChatExample,
} from "../src/publicRegistry.ts";

const id = "m_" + createHash("sha256").update("chat\0Foo").digest("hex");
const source = {
  source: "cost_map",
  source_url:
    "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json",
  data_sha256: "a".repeat(64),
  fetched_at: "2026-11-06T15:00:00Z",
  stale: false,
  entry_count: 2,
  included_offer_count: 2,
  excluded_entry_count: 0,
  license: "MIT",
  license_url: "https://github.com/BerriAI/litellm/blob/main/LICENSE",
  attribution: "Synthetic public fixture",
  notice_url: "/docs/security/third-party/",
  license_notice: "Synthetic test-only license metadata",
};
const offer = {
  id: "alpha/Foo",
  provider: "alpha",
  model_id: "Foo",
  mode: "chat",
  limits: { max_input_tokens: 8192 },
  input_modalities: ["text"],
  output_modalities: ["text"],
  features: { supports_function_calling: false },
  prices: [
    {
      parameter: "input_cost_per_token",
      amount: "0.000000000000000001",
      currency: "USD",
      unit: "per_token",
    },
  ],
};
const model = {
  id,
  model_id: "Foo",
  name: "Foo",
  mode: "chat",
  providers: ["alpha"],
  offer_count: 1,
  offers: [offer],
};
const page = {
  sources: [source],
  method: "Literal published labels; not identity of weights or authorization",
  warnings: ["unpublished_fields_are_unknown"],
  total: 1,
  offset: 0,
  limit: 50,
  models: [model],
  filters_enabled: false,
  facets: {
    providers: [],
    modes: [],
    input_modalities: [],
    output_modalities: [],
  },
};

test("independent public registry decoder owns safe facts, preserves unknown/false and exact native prices", () => {
  const input = structuredClone(page);
  input.private_key = "PRIVATE_CANARY";
  input.models[0].offers[0].private_route = "PRIVATE_CANARY";
  const out = readRegistryList(input, { offset: 0, limit: 50 });
  assert.equal(JSON.stringify(out).includes("PRIVATE_CANARY"), false);
  assert.equal(
    out.models[0].offers[0].features.supports_function_calling,
    false,
  );
  assert.equal(
    Object.hasOwn(out.models[0].offers[0].features, "supports_reasoning"),
    false,
  );
  assert.equal(
    out.models[0].offers[0].prices[0].amount,
    "0.000000000000000001",
  );
  input.models[0].offers[0].features.supports_function_calling = true;
  input.sources[0].stale = true;
  assert.equal(
    out.models[0].offers[0].features.supports_function_calling,
    false,
  );
  assert.equal(out.sources[0].stale, false);
  assert.equal(
    readRegistryDetail(
      { sources: [source], method: page.method, warnings: [], model },
      id,
    ).model.id,
    id,
  );
  assert.throws(() =>
    readRegistryDetail(
      { sources: [source], method: page.method, warnings: [], model },
      "m_" + "b".repeat(64),
    ),
  );
  for (const changed of [
    { source_url: "https://attacker.invalid/public.json" },
    { stale: null },
    { notice_url: "/api/v1/admin/config" },
    { entry_count: -1 },
  ])
    assert.throws(() =>
      readRegistryList(
        { ...page, sources: [{ ...source, ...changed }] },
        { offset: 0, limit: 50 },
      ),
    );
  assert.throws(() => readRegistryList(page, { offset: 50, limit: 50 }));
});

test("independent public group response cannot substitute another exact label, mode or provider set", () => {
  for (const changed of [
    { offers: [{ ...offer, model_id: "Foo-2026-09-01" }] },
    { offers: [{ ...offer, mode: "responses" }] },
    { providers: ["alpha", "invented-provider"] },
    { offers: [{ ...offer, features: { supports_function_calling: null } }] },
    {
      offers: [{ ...offer, prices: [{ ...offer.prices[0], amount: "1e-18" }] }],
    },
  ])
    assert.throws(
      () =>
        readRegistryList(
          { ...page, models: [{ ...model, ...changed }] },
          { offset: 0, limit: 50 },
        ),
      JSON.stringify(changed),
    );
});

test("independent public navigation and integration guidance never turns a source label into executable setup", () => {
  for (const [path, query] of [
    ["/registry", "?offset=01"],
    ["/registry", "?q=one&q=two"],
    ["/registry", "?offset=10001"],
    ["/registry/models/not-a-source-id", ""],
    ["/registry", "?q=" + encodeURIComponent("é".repeat(129))],
  ])
    assert.equal(registryRoute(path, query).kind, "invalid");
  assert.equal(registryRoute("/registry/models/" + id, "").kind, "model");
  assert.ok(registryChatExample.includes("$GATEWAY_MODEL_ALIAS"));
  assert.ok(registryChatExample.includes("jq -n --arg model"));
  assert.equal(registryChatExample.includes("alpha/Foo"), false);
  const syntax = spawnSync("bash", ["-n"], {
    input: registryChatExample,
    encoding: "utf8",
  });
  assert.equal(syntax.status, 0, syntax.stderr);
});
