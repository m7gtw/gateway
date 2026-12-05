import { test } from "node:test";
import assert from "node:assert/strict";
import {
  readProviderIndex,
  readProviderDetail,
  registryProviderRoute,
  registryProviderURL,
  validPublishedEndpoint,
} from "../src/registryProviders.ts";
import { source } from "./registryFixtures.mjs";

const blank = {
  priced_models: 0,
  eligible_models: 0,
  lowest_models: 0,
  tied_models: 0,
};
const provider = {
  id: "p_" + "a".repeat(64),
  provider_id: "alpha",
  name: "alpha",
  model_count: 7,
  offer_count: 9,
  modes: ["chat"],
  supported_endpoints: ["/v1/chat/completions"],
  price_coverage: {
    input_price: {
      priced_models: 5,
      eligible_models: 2,
      lowest_models: 1,
      tied_models: 1,
    },
    output_price: blank,
    cache_read_price: blank,
    cache_write_price: blank,
  },
};
const page = {
  sources: [source],
  method: "Exact original source labels; per-column eligible denominators",
  warnings: [],
  providers_enabled: true,
  total: 1,
  limit: 50,
  offset: 0,
  providers: [provider],
  facets: { supported_endpoints: ["/v1/chat/completions"] },
};

test("independent provider consumer preserves unknown coverage and owns sanitized count facts", () => {
  const raw = structuredClone(page);
  raw.providers[0].private_key = "PRIVATE_CANARY";
  raw.providers[0].api_url = "https://user:PRIVATE_CANARY@public.example/v1";
  raw.providers[0].metadata_source = "modelsdev";
  assert.throws(
    () => readProviderIndex(raw, { offset: 0, limit: 50 }),
    /metadata source snapshot/,
  );
  raw.sources.push({
    ...source,
    source: "modelsdev",
    source_url: "https://models.dev/api.json",
    license_url: "https://github.com/anomalyco/models.dev/blob/dev/LICENSE",
  });
  const out = readProviderIndex(raw, { offset: 0, limit: 50 });
  assert.equal(JSON.stringify(out).includes("PRIVATE_CANARY"), false);
  assert.deepEqual(out.providers[0].price_coverage.cache_write_price, blank);
  raw.providers[0].price_coverage.input_price.lowest_models = 2;
  raw.facets.supported_endpoints.push("/v1/messages");
  assert.equal(out.providers[0].price_coverage.input_price.lowest_models, 1);
  assert.equal(out.facets.supported_endpoints.length, 1);
  for (const patch of [
    { priced_models: 8 },
    { eligible_models: 6 },
    { lowest_models: 3 },
    { tied_models: 2 },
    { eligible_models: -1 },
    { priced_models: 1.5 },
  ]) {
    const bad = structuredClone(page);
    Object.assign(bad.providers[0].price_coverage.input_price, patch);
    assert.throws(() => readProviderIndex(bad, { offset: 0, limit: 50 }));
  }
  const duplicate = structuredClone(page);
  duplicate.total = 2;
  duplicate.providers.push(structuredClone(provider));
  assert.throws(() => readProviderIndex(duplicate, { offset: 0, limit: 50 }));
});

test("independent provider paths and offer links retain exact identities without URL or endpoint confusion", () => {
  const route = {
    kind: "provider",
    id: provider.id,
    q: "alpha/region & key=value",
    offset: 50,
    endpoint: "/v1/chat/completions",
  };
  const encoded = registryProviderURL(route);
  const url = new URL(encoded, "https://gateway.example");
  assert.deepEqual(registryProviderRoute(url.pathname, url.search), route);
  for (const endpoint of [
    "https://evil.example/path",
    "//evil.example/path",
    "/v1/../secret",
    "/v1/%2e%2e/secret",
    "/v1/chat?key=x",
    "/v1/chat#secret",
    "/v1//chat",
  ]) {
    assert.equal(validPublishedEndpoint(endpoint), false, endpoint);
    assert.deepEqual(
      registryProviderRoute(
        "/registry/providers",
        "?endpoint=" + encodeURIComponent(endpoint),
      ),
      { kind: "invalid" },
    );
  }
  const offer = {
    id: "alpha/Foo",
    provider: "alpha",
    model_id: "Foo",
    mode: "chat",
    limits: {},
    features: {},
    prices: [],
    input_modalities: [],
    output_modalities: [],
    supported_endpoints: ["/v1/chat/completions"],
  };
  const detail = {
    ...page,
    provider,
    offers: [
      {
        model_group_id: "m_" + "b".repeat(64),
        model_id: "Foo",
        mode: "chat",
        offer,
      },
    ],
  };
  assert.equal(
    readProviderDetail(detail, provider.id, { offset: 0, limit: 50 }).offers[0]
      .offer.id,
    "alpha/Foo",
  );
  for (const patch of [
    { provider: "Alpha" },
    { model_id: "Foo-q4" },
    { mode: "embedding" },
  ]) {
    const bad = structuredClone(detail);
    Object.assign(bad.offers[0].offer, patch);
    assert.throws(() =>
      readProviderDetail(bad, provider.id, { offset: 0, limit: 50 }),
    );
  }
});
