import test from "node:test";
import assert from "node:assert/strict";
import { entityEnum } from "../src/entityConstraints.ts";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
import { createHash } from "node:crypto";
test("V11 keeps four required-null entity schemas and immutable legacy bytes", () => {
  const old = trustedParameterCatalog(10),
    c = trustedParameterCatalog(11);
  assert.equal(c.parameters.length, 100);
  assert.deepEqual(c.parameters.slice(0, 96), old.parameters);
  assert.equal(
    createHash("sha256").update(JSON.stringify(old)).digest("hex"),
    "84df9651d8dc7e1dcf79bebe7cffa13b9dd249e50539bf16322e89e14b9a6f08",
  );
  for (const [key, values] of [
    ["keys[].kind", ["virtual", "service_account"]],
    ["keys[].owner.kind", ["user", "workload"]],
    ["mcp_servers[].transport", ["streamable_http"]],
    ["prompts[].schema_profile", ["flat_strings_v1"]],
  ]) {
    const d = c.parameters.find((d) => d.key === key);
    assert.equal(d.default, null);
    assert.equal(d.presence, "required");
    assert.deepEqual(d.values, values);
    assert.deepEqual(d.sources, ["yaml", "console"]);
    const current = entityEnum(key);
    assert.throws(() => current.values.push("private"));
    assert.throws(() => (current.sources[0] = "default"));
  }
  for (let v = 1; v <= 11; v++)
    assert.equal(matchingParameterCatalog(trustedParameterCatalog(v)), true);
  for (const change of [
    (c) => (c.parameters[96].default = "virtual"),
    (c) => c.parameters[97].values.push("team"),
    (c) => delete c.parameters[98].values[0],
    (c) => c.parameters[99].sources.push("default"),
    (c) => (c.version = 13),
  ]) {
    const c = trustedParameterCatalog();
    change(c);
    assert.equal(matchingParameterCatalog(c), false);
  }
  assert.throws(() => entityEnum("private"));
});

test("V12 widens only the typed prompt profile and preserves exact historical catalogs", () => {
  const v11 = trustedParameterCatalog(11),
    current = trustedParameterCatalog();
  assert.equal(current.version, 12);
  assert.equal(current.parameters.length, 100);
  assert.deepEqual(
    current.parameters.slice(0, 99),
    v11.parameters.slice(0, 99),
  );
  assert.deepEqual(current.parameters[99], {
    ...v11.parameters[99],
    values: ["flat_strings_v1", "json_schema_v1"],
  });
  assert.deepEqual(entityEnum("prompts[].schema_profile").values, [
    "flat_strings_v1",
    "json_schema_v1",
  ]);
  const hashes = [
    "3b6dbf9c9200324e95e40ce64c74a848554dc20afb66378eff2393a6d86b8fde",
    "327a3f088c6688097cf87cc8f19d1063516a7423444a80c3eb5d0788e9e72c99",
    "92d13a746f2b3cba7777288765427296e7e8350c866a4421c9e08ddc8eeb4b4d",
    "edba13f9ed35214413b796e2c20ee47011b17af37fc0b65196bc87619d3ebe7f",
    "d116e4e241921e49861c41aca4a81dfa88582f56383228f004032106e3fd0e98",
    "6b87ec87c56f19bbbed656b37fb553d80673fdb63813409672290a61dff9b9a2",
    "f722e79bae29a8cf1dc39daf2376efa98e897b9432063d88b0feae650684a490",
    "5bd7754d35168abd62b24a414ff2e968c8613f388045c65a0ca76a31c5f42d51",
    "59bf70b0aff718c31d8907f11791657efbb6e1d94099d38936930f512835afc0",
    "84df9651d8dc7e1dcf79bebe7cffa13b9dd249e50539bf16322e89e14b9a6f08",
    "6ee626a61640d072db96bca40717eab4c152399814bf47058d34dce6a236af7a",
  ];
  for (let version = 1; version <= 11; version++) {
    const old = trustedParameterCatalog(version);
    assert.equal(
      createHash("sha256").update(JSON.stringify(old)).digest("hex"),
      hashes[version - 1],
    );
    assert.equal(matchingParameterCatalog(old), true);
  }
  assert.equal(matchingParameterCatalog(current), true);
  const widened = trustedParameterCatalog(11);
  widened.parameters[99].values.push("json_schema_v1");
  assert.equal(matchingParameterCatalog(widened), false);
  for (const mutate of [
    (c) => c.parameters[99].values.pop(),
    (c) => c.parameters[99].values.push("future_v2"),
    (c) => c.parameters[99].values.reverse(),
    (c) => (c.parameters[99].default = "flat_strings_v1"),
  ]) {
    const bad = trustedParameterCatalog();
    mutate(bad);
    assert.equal(matchingParameterCatalog(bad), false);
  }
});
