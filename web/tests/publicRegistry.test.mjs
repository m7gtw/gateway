import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  readRegistryList,
  readRegistryDetail,
  readRegistrySettings,
  registryRoute,
  registryListURL,
  registryModelURL,
  publicRegistryLink,
  registryRate,
  registryChatExample,
  registryPythonExample,
  registryYAMLExample,
} from "../src/publicRegistry.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
import {
  familyID,
  source,
  offer,
  family,
  list,
  detail,
  settings,
} from "./registryFixtures.mjs";
test("public projection preserves native exact amounts, explicit false and unknown without copying private fields", () => {
  const raw = structuredClone(detail());
  const view = readRegistryDetail(raw, familyID);
  assert.equal(view.model.private_origin, undefined);
  assert.equal(view.model.offers[0].private_credential, undefined);
  assert.equal(
    view.model.offers[0].prices[0].amount,
    "0.000000123456789123456789",
  );
  assert.equal(view.model.offers[0].features.supports_reasoning, false);
  assert.equal(view.model.offers[1].features.supports_reasoning, undefined);
  assert.equal(view.model.offers[1].source_url, undefined);
  assert.equal(
    registryRate(view.model.offers[1].prices[0]),
    "DBU 0.00003 / token",
  );
  raw.model.offers[0].features.supports_reasoning = true;
  raw.sources[0].stale = false;
  assert.equal(view.model.offers[0].features.supports_reasoning, false);
  assert.equal(view.sources[0].stale, true);
});
test("family, page, rate, source and typed metadata boundaries reject ambiguous responses", () => {
  for (const mutate of [
    (s) => (s.model.id = "guessed-alias"),
    (s) => (s.model.offer_count = 3),
    (s) => (s.model.offers[0].model_id = "different-variant"),
    (s) => (s.model.offers[0].mode = "images"),
    (s) => s.model.providers.push("invented-provider"),
    (s) => (s.model.offers[0].features.supports_private_secret = true),
    (s) => (s.model.offers[0].limits.max_tokens = 9007199254740992),
    (s) => (s.model.offers[0].prices[0].amount = 0.1),
    (s) => (s.model.offers[0].prices[0].amount = "1e-9"),
    (s) => (s.model.offers[0].prices[0].unit = "per_unknown"),
    (s) => (s.model.offers[0].prices[0].currency = "EUR"),
    (s) => (s.model.offers[0].features.supports_reasoning = null),
    (s) => (s.model.offers[0].name = "unattributed"),
    (s) => (s.sources[0].source_url = "https://fake.example.com"),
    (s) => (s.sources[0].license_url = "https://fake.example.com"),
    (s) => (s.sources[0].license = "unknown"),
    (s) => (s.sources[0].stale = null),
    (s) => (s.sources[0].fetched_at = "yesterday"),
  ]) {
    const raw = structuredClone(detail());
    mutate(raw);
    assert.throws(() => readRegistryDetail(raw, familyID));
  }
  assert.throws(() => readRegistryDetail(detail(), "m_" + "f".repeat(64)));
  assert.throws(() => readRegistryList(list(50), { offset: 0, limit: 50 }));
  const duplicated = structuredClone(list());
  duplicated.models.push(duplicated.models[0]);
  assert.throws(() => readRegistryList(duplicated, { offset: 0, limit: 50 }));
  assert.equal(
    readRegistryList(list(100, [], 51), { offset: 100, limit: 50 }).models
      .length,
    0,
  );
});
test("registry navigation is finite, shareable and bounds UTF8 queries without interpreting model labels", () => {
  assert.deepEqual(registryRoute("/registry", "?q=orion&offset=50"), {
    kind: "list",
    q: "orion",
    offset: 50,
  });
  assert.deepEqual(registryRoute(registryModelURL(familyID), ""), {
    kind: "model",
    id: familyID,
  });
  for (const [path, query] of [
    ["/registry/unknown", ""],
    ["/registry/models/../../ui", ""],
    ["/registry", "?offset=10001"],
    ["/registry", "?unknown=1"],
    [registryModelURL(familyID), "?q=ignored"],
    ["/registry", "?offset=01"],
    ["/registry", "?q=a&q=b"],
    ["/registry", "?q=" + "😀".repeat(65)],
  ])
    assert.equal(registryRoute(path, query).kind, "invalid");
  assert.equal(
    registryRoute("/registry", "?q=" + "😀".repeat(64)).kind,
    "list",
  );
  assert.equal(registryListURL("a&b", 50), "/registry?q=a%26b&offset=50");
  assert.equal(registryModelURL("source/unsafe"), "/registry");
});
test("source hyperlinks and integration guidance never execute or interpolate published identifiers", () => {
  for (const url of [
    "javascript:alert(1)",
    "http://provider.example.com",
    "https://user:secret@provider.example.com",
    "https://provider.example.com/?key=private",
    "https://provider.example.com/#private",
  ])
    assert.equal(publicRegistryLink(url), null);
  assert.equal(
    publicRegistryLink("https://provider.example.com/docs"),
    "https://provider.example.com/docs",
  );
  assert.match(registryChatExample, /GATEWAY_MODEL_ALIAS:\?Set an alias/);
  assert.match(
    registryChatExample,
    /jq -n --arg model "\$GATEWAY_MODEL_ALIAS"/,
  );
  assert.doesNotMatch(registryChatExample, /orion|PRIVATE_SENTINEL/);
  execFileSync("bash", ["-n"], { input: registryChatExample });
});
test("source policy owns complete typed baseline/override and preserves published source choices", () => {
  const raw = settings(),
    view = readRegistrySettings(raw);
  raw.effective.sources.modelsdev = true;
  assert.equal(view.effective.sources.modelsdev, false);
  for (const mutate of [
    (s) => (s.effective.sources.cost_map = false),
    (s) => (s.effective.sources.modelsdev = null),
    (s) => (s.version = 1.5),
    (s) => (s.sources.sources = "unknown"),
    (s) => (s.restart_required = true),
  ]) {
    const bad = settings();
    mutate(bad);
    assert.throws(() => readRegistrySettings(bad));
  }
});
test("public examples need no login and management examples read current CAS version", () => {
  for (const path of ["/v1/registry/models", "/v1/registry/models/{id}"]) {
    const endpoint = endpoints.find((e) => e.path === path);
    assert.equal(endpoint.publicAuth, true);
    const example = exampleFor(endpoint, null, "http://localhost:8080");
    assert.doesNotMatch(example, /admin\/login/);
    execFileSync("bash", ["-n"], { input: example });
  }
  for (const method of ["PUT", "DELETE"]) {
    const endpoint = endpoints.find(
      (e) =>
        e.path === "/api/v1/admin/model-registry/settings" &&
        e.method === method,
    );
    const example = exampleFor(endpoint, null, "http://localhost:8080");
    assert.match(example, /VERSION=\$\(curl/);
    assert.match(example, /--argjson version "\$VERSION"/);
    execFileSync("bash", ["-n"], { input: example });
  }
});

test("typed setup and SDK examples never substitute a source identifier for gateway authority", () => {
  for (const code of [
    registryChatExample,
    registryPythonExample,
    registryYAMLExample,
  ]) {
    assert.doesNotMatch(code, /orion|PRIVATE_SENTINEL|lab-one/);
  }
  assert.match(
    registryPythonExample,
    /model=os.environ\["GATEWAY_MODEL_ALIAS"\]/,
  );
  assert.match(registryYAMLExample, /protocol: openai/);
  assert.match(registryYAMLExample, /capabilities: \[chat\]/);
  assert.match(registryYAMLExample, /<operator-upstream-model-id>/);
  execFileSync(
    "python3",
    ["-c", "import ast,sys; ast.parse(sys.stdin.read())"],
    { input: registryPythonExample },
  );
});
