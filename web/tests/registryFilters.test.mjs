import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  readRegistryFilterQuery,
  appendRegistryFilters,
  readRegistryResearch,
  readRegistryFacets,
} from "../src/registryFilters.ts";
import {
  registryRoute,
  registryListURL,
  readRegistryList,
} from "../src/publicRegistry.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
import { list } from "./registryFixtures.mjs";
import { facets, model, page } from "./registryFiltersFixtures.mjs";
test("typed advanced URL roundtrips exact booleans and canonical same-offer filters", () => {
  const filters = {
    provider: "lab-one",
    mode: "chat",
    input_modalities: ["text", "image"],
    output_modality: "text",
    min_input_tokens: "9007199254740991",
    min_output_tokens: "0",
    tools: true,
    json: false,
    reasoning: false,
    cache: true,
    zero_listed_price: false,
    deprecation: "published",
    sort: "cache_read_price",
    direction: "desc",
  };
  const url = registryListURL("original offer", 50, filters),
    search = new URL(url, "http://localhost").search;
  assert.deepEqual(registryRoute("/registry", search), {
    kind: "list",
    q: "original offer",
    offset: 50,
    filters,
  });
  assert.deepEqual(
    readRegistryFilterQuery(
      appendRegistryFilters(new URLSearchParams(), filters),
    ),
    filters,
  );
  assert.equal(
    readRegistryFilterQuery(new URLSearchParams("output_modality=text%2Cimage"))
      .output_modality,
    "text,image",
  );
});
test("noncanonical, duplicate and out-of-bound advanced query fields are refused", () => {
  for (const query of [
    "provider=%20lab",
    "mode=chat%20",
    "tools=1",
    "json=True",
    "reasoning=unknown",
    "cache=",
    "tools=true&tools=false",
    "input_modalities=text,text",
    "input_modalities=text,%20image",
    "input_modalities=",
    "input_modalities=" +
      Array.from({ length: 9 }, (_, i) => "m" + i).join(","),
    "output_modality=" + "a".repeat(65),
    "min_input_tokens=01",
    "min_output_tokens=-1",
    "min_input_tokens=9007199254740992",
    "min_input_tokens=1e4",
    "sort=cheapest",
    "direction=up",
    "deprecation=deprecated",
  ]) {
    assert.equal(
      registryRoute("/registry", "?" + query).kind,
      "invalid",
      query,
    );
  }
});
test("research metrics bind exact original published fields, units and matching offer IDs", () => {
  const raw = model(),
    view = readRegistryResearch(raw, raw);
  assert.equal(view.columns.input_price.value, "0.000000123456789123456789");
  raw.matching_offer_ids.push("new");
  assert.equal(view.matching_offer_ids.length, 1);
  for (const mutate of [
    (m) => (m.matching_offer_ids = ["invented"]),
    (m) => (m.columns.input_price.offer_id = m.offers[1].id),
    (m) => (m.columns.input_price.currency = "DBU"),
    (m) => (m.columns.input_price.value = "0"),
    (m) => (m.columns.input_price.unit = "per_image"),
    (m) => (m.columns.input_price.parameter = "cache_read_input_token_cost"),
    (m) => (m.columns.input_limit.value = "9007199254740992"),
    (m) => (m.columns.input_limit.parameter = "max_tokens"),
    (m) => (m.columns.input_price.provider = "lab-two"),
    (m) =>
      (m.columns.release = {
        value: "2026-01-01",
        offer_id: m.offers[0].id,
        provider: "lab-one",
        parameter: "release_date",
        unit: "date",
        source: "modelsdev",
      }),
  ]) {
    const candidate = model();
    mutate(candidate);
    assert.throws(() => readRegistryResearch(candidate, candidate));
  }
});
test("public facets and enabled column projection remain isolated from legacy disabled cards", () => {
  const raw = page(),
    view = readRegistryList(raw, { offset: 0, limit: 50 });
  assert.equal(view.filters_enabled, true);
  assert.equal(view.models[0].columns.input_price.currency, "USD");
  raw.facets.providers.push("new");
  assert.equal(view.facets.providers.length, 2);
  assert.throws(() => readRegistryFacets(facets, false));
  const legacy = readRegistryList(list(), { offset: 0, limit: 50 });
  assert.equal(legacy.filters_enabled, false);
  assert.equal(legacy.models[0].columns, undefined);
  assert.throws(() =>
    readRegistryList(
      { ...page(), filters_enabled: false },
      { offset: 0, limit: 50 },
    ),
  );
});
test("public advanced example is flag gated and carries no administrative authentication", () => {
  const endpoint = endpoints.find((e) => e.path === "/v1/registry/models");
  const config = { features: { model_registry_filters: true } };
  const example = exampleFor(endpoint, config, "http://localhost:8080");
  assert.match(
    example,
    /input_modalities=text&tools=true&sort=input_price&direction=asc/,
  );
  assert.doesNotMatch(example, /admin|Authorization|Bearer/);
  execFileSync("bash", ["-n"], { input: example });
});
