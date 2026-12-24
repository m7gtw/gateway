import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  registryProviderRoute,
  registryProviderURL,
  registryProviderPath,
  registryProviderSearchURL,
  validPublishedEndpoint,
  readProviderIndex,
  readProviderDetail,
} from "../src/registryProviders.ts";
import { readRegistryDetail } from "../src/publicRegistry.ts";
import {
  providerID,
  provider,
  providerIndex,
  providerDetail,
} from "./registryProvidersFixtures.mjs";
import { detail, familyID } from "./registryFixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
test("provider URL keeps original identity, source endpoint and canonical pagination/sort", () => {
  const route = {
    kind: "index",
    q: "lab one",
    offset: 50,
    endpoint: "/v1/chat/completions",
    sort: "input_lowest",
    direction: "desc",
  };
  const url = registryProviderURL(route);
  assert.deepEqual(
    registryProviderRoute(
      "/registry/providers",
      new URL(url, "http://localhost").search,
    ),
    route,
  );
  assert.deepEqual(
    registryProviderRoute(
      registryProviderPath(providerID),
      "?q=source&endpoint=%2Fv1%2Fmessages",
    ),
    {
      kind: "provider",
      id: providerID,
      q: "source",
      offset: 0,
      endpoint: "/v1/messages",
    },
  );
  assert.match(registryProviderSearchURL("lab-one"), /q=lab-one/);
  assert.equal(
    registryProviderSearchURL("x".repeat(257)),
    "/registry/providers",
  );
  for (const query of [
    "q=a&q=b",
    "offset=01",
    "offset=10001",
    "limit=1",
    "sort=cheapest",
    "direction=up",
    "endpoint=/",
    "endpoint=%2Fv1%2F..%2Fmessages",
    "endpoint=%2Fv1%252Fmessages",
    "endpoint=%2Fv1%2F%2Fmessages",
  ]) {
    assert.equal(
      registryProviderRoute("/registry/providers", "?" + query).kind,
      "invalid",
      query,
    );
  }
  assert.equal(
    registryProviderRoute(registryProviderPath(providerID), "?sort=provider")
      .kind,
    "invalid",
  );
  assert.equal(
    validPublishedEndpoint("/v1beta/models/{model}:generateContent"),
    true,
  );
});
test("source provider decoder owns safe facts and reports denominators/ties without inventing a price", () => {
  const raw = structuredClone(providerIndex()),
    view = readProviderIndex(raw, { offset: 0, limit: 50 });
  assert.equal(view.providers[0].private_connection, undefined);
  assert.equal(view.providers[0].price_coverage.input_price.lowest_models, 2);
  assert.equal(view.providers[0].price_coverage.input_price.eligible_models, 3);
  assert.equal(
    view.providers[0].price_coverage.cache_read_price.eligible_models,
    0,
  );
  raw.providers[0].supported_endpoints.push("/new");
  raw.providers[0].price_coverage.input_price.lowest_models = 0;
  assert.equal(view.providers[0].supported_endpoints.length, 2);
  assert.equal(view.providers[0].price_coverage.input_price.lowest_models, 2);
});
test("provider identity, eligible counts, endpoint paths and metadata origins reject malformed projection", () => {
  for (const mutate of [
    (s) => (s.providers_enabled = false),
    (s) => (s.providers[0].id = "configured-openai"),
    (s) => (s.providers[0].model_count = 0),
    (s) => (s.providers[0].price_coverage.input_price.tied_models = 3),
    (s) => (s.providers[0].price_coverage.input_price.eligible_models = 5),
    (s) => (s.providers[0].price_coverage.input_price.lowest_models = 4),
    (s) => (s.providers[0].supported_endpoints = ["/v1/../private"]),
    (s) => (s.providers[0].metadata_source = "configured"),
    (s) => delete s.providers[0].metadata_source,
    (s) => (s.facets.supported_endpoints = ["https://private.example.com"]),
  ]) {
    const raw = structuredClone(providerIndex());
    mutate(raw);
    assert.throws(() => readProviderIndex(raw, { offset: 0, limit: 50 }));
  }
  assert.throws(() =>
    readProviderIndex(providerIndex(50), { offset: 0, limit: 50 }),
  );
});
test("provider details retain original rates/conditions and bind each family/offer to exact provider", () => {
  const raw = structuredClone(providerDetail()),
    view = readProviderDetail(raw, providerID, { offset: 0, limit: 50 });
  assert.equal(
    view.offers[0].offer.prices[0].amount,
    "0.000000123456789123456789",
  );
  assert.equal(view.offers[0].offer.prices.at(-1).currency, "DBU");
  assert.equal(view.offers[0].offer.private_credential, undefined);
  for (const mutate of [
    (s) => (s.provider.id = "p_" + "f".repeat(64)),
    (s) => (s.offers[0].offer.provider = "lab-two"),
    (s) => (s.offers[0].model_id = "different-model"),
    (s) => (s.offers[0].mode = "images"),
    (s) => (s.offers[0].model_group_id = "source/foo"),
  ]) {
    const candidate = structuredClone(providerDetail());
    mutate(candidate);
    assert.throws(() =>
      readProviderDetail(candidate, providerID, { offset: 0, limit: 50 }),
    );
  }
});
test("existing model response owns optional public availability and source endpoint metadata", () => {
  const raw = detail();
  raw.providers_enabled = true;
  raw.model.offers[0].supported_endpoints = ["/v1/messages"];
  const view = readRegistryDetail(raw, familyID);
  assert.equal(view.providers_enabled, true);
  assert.deepEqual(view.model.offers[0].supported_endpoints, ["/v1/messages"]);
  assert.deepEqual(view.model.offers[1].supported_endpoints, []);
  assert.throws(() =>
    readRegistryDetail({ ...raw, providers_enabled: "true" }, familyID),
  );
});
test("provider API examples are public flagged reads and require explicit opaque provider identity", () => {
  for (const path of [
    "/v1/registry/providers",
    "/v1/registry/providers/{id}",
  ]) {
    const endpoint = endpoints.find((item) => item.path === path);
    assert.equal(endpoint.publicAuth, true);
    assert.equal(endpoint.feature, "model_registry_providers");
    const example = exampleFor(endpoint, null, "http://localhost:8080");
    assert.doesNotMatch(example, /admin\/login|Bearer|PRIVATE/);
    execFileSync("bash", ["-n"], { input: example });
  }
});
