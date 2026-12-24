import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
import {
  passthroughDefinition,
  passthroughAccess,
  validPassthroughPath,
  validPassthroughQueryName,
  passthroughPolicyError,
  passthroughModelError,
  passthroughMutationError,
  newPassthroughPolicy,
} from "../src/modelPassthrough.ts";
import { providerNetworkDefinition } from "../src/providerNetwork.ts";
import { readProviderPoolDefinition } from "../src/providerCredentials.ts";
import { targetWhenDefinition } from "../src/targetWhen.ts";
import { systemPromptDefinition } from "../src/modelSystemPrompt.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor, endpointState } from "../src/endpointReference.ts";
import {
  keyRouteCatalogFrom,
  keyRouteScopes as scopesFromRoutes,
} from "../src/keyRouteScopes.ts";

const keyRoutes = keyRouteCatalogFrom(endpoints);
const keyRouteScopes = (config) => scopesFromRoutes(config, keyRoutes);
const metadata = () => trustedParameterCatalog(22),
  definition = () => passthroughDefinition(metadata()),
  policy = () => ({
    method: "POST",
    upstream_path: "/native/action",
    usage_profile: "none",
    allowed_query_params: [],
  });
const model = () => ({
  id: "native-action",
  capabilities: ["passthrough"],
  targets: [{ provider: "openai", model: "reported-model" }],
  passthrough: policy(),
});
test("V22 preserves V1–21 metadata and existing finite editors without broadening their profiles", () => {
  const c = metadata();
  assert.equal(c.parameters.length, 110);
  assert.deepEqual(
    c.parameters.slice(0, 109),
    trustedParameterCatalog(21).parameters,
  );
  assert.equal(trustedParameterCatalog().version, 12);
  assert.equal(matchingParameterCatalog(c), true);
  assert.ok(definition());
  for (const reader of [
    providerNetworkDefinition,
    readProviderPoolDefinition,
    targetWhenDefinition,
    systemPromptDefinition,
  ])
    assert.ok(reader(c));
  const bad = metadata();
  bad.parameters.at(-1).method.creation_preset = "GET";
  assert.equal(passthroughDefinition(bad), null);
  assert.equal(passthroughDefinition(trustedParameterCatalog(21)), null);
  assert.deepEqual(newPassthroughPolicy(definition()), {
    method: "POST",
    upstream_path: "",
    include_subpath: false,
    usage_profile: "none",
    allowed_query_params: [],
  });
});
test("typed raw action policy refuses ambiguous paths, controls and query authority", () => {
  for (const path of [
    "/",
    "/native/action",
    "/models/name:invoke",
    "/v1/fine-tuning/jobs/",
  ])
    assert.equal(validPassthroughPath(path), true, path);
  for (const path of [
    "",
    "native/action",
    "https://example.com/",
    "//host/path",
    "/a//b",
    "/a/../b",
    "/%2e",
    "/a%2Fb",
    "/%2541",
    "/a?x=1",
    "/a#fragment",
    "/a\\b",
    "/x\n",
    "/é",
  ])
    assert.equal(validPassthroughPath(path), false, path);
  for (const name of ["page", "max-results", "model_name", "XResult"])
    assert.equal(validPassthroughQueryName(name), true, name);
  for (const name of [
    "1page",
    "page\n",
    "my_api_key",
    "X-Forwarded-For",
    "x_auth",
    "token",
    "routeCredential",
    "signature",
    "content_length",
    "cookie",
    "proxy",
    "acceptEncoding",
    "x".repeat(65),
  ])
    assert.equal(validPassthroughQueryName(name), false, name);
  const d = definition();
  for (const value of [
    null,
    {},
    [],
    { ...policy(), other: true },
    { ...policy(), method: "post" },
    { ...policy(), include_subpath: null },
    { ...policy(), usage_profile: "" },
    { ...policy(), allowed_query_params: null },
    { ...policy(), allowed_query_params: ["page", "page"] },
    { ...policy(), allowed_query_params: ["my_api_key"] },
  ])
    assert.ok(passthroughPolicyError(value, d, "openai"));
  assert.equal(passthroughPolicyError(policy(), d, "openai"), "");
  assert.ok(
    passthroughPolicyError(
      { ...policy(), usage_profile: "anthropic_messages" },
      d,
      "openai",
    ),
  );
});
test("model and inherited policy guards remain parent-bounded through alias and wildcard transitions", () => {
  const m = model(),
    d = definition(),
    full = { write: true, usage_write: true };
  assert.equal(passthroughModelError(m, d, "openai"), "");
  for (const change of [
    { id: "bad/alias" },
    { capabilities: ["chat", "passthrough"] },
    { targets: [] },
    { cache: { enabled: false, ttl: "1m" } },
    { retry: { max_attempts: 1 } },
    { targets: [{ ...m.targets[0], api: "responses" }] },
  ])
    assert.ok(passthroughModelError({ ...m, ...change }, d, "openai"));
  for (const caps of [
    undefined,
    {},
    { write: true },
    { write: true, usage_write: false, extra: true },
    { write: false, usage_write: true },
  ])
    assert.deepEqual(passthroughAccess(caps), {
      write: false,
      usage_write: false,
    });
  const old = [m, { id: "alias", alias_of: m.id, targets: [] }],
    newAlias = { id: "alias", targets: [...m.targets], capabilities: ["chat"] };
  assert.ok(
    passthroughMutationError(
      newAlias,
      old,
      { write: false, usage_write: false },
      d,
    ),
  );
  assert.equal(passthroughMutationError(newAlias, old, full, d), "");
  const wildcard = { ...m, id: "native/*" };
  assert.ok(
    passthroughMutationError(
      { ...newAlias, id: "native/name" },
      [wildcard],
      { write: false, usage_write: false },
      d,
    ),
  );
  const metered = {
    ...m,
    passthrough: { ...policy(), usage_profile: "openai_chat" },
  };
  assert.ok(
    passthroughMutationError(
      m,
      [metered],
      { write: true, usage_write: false },
      d,
    ),
  );
  assert.equal(
    passthroughMutationError(m, [m], { write: true, usage_write: false }, d),
    "",
  );
});
test("API access declares all exact native methods and suffix operations, truthful state and runnable opaque-byte examples", () => {
  const found = endpoints.filter((e) => e.path.startsWith("/v1/passthrough/"));
  assert.equal(found.length, 12);
  assert.deepEqual(
    [...new Set(found.map((e) => e.method))],
    ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"],
  );
  const c = {
    models: [model()],
    providers: [{ id: "openai", protocol: "openai" }],
    features: { provider_passthrough: true, provider_passthrough_usage: false },
    infrastructure: { parameter_catalog: metadata() },
    inference_capability_flags: { passthrough: "provider_passthrough" },
  };
  for (const e of found) {
    assert.equal(e.scope, "route:passthrough");
    const example = exampleFor(e, c, "http://localhost:8080");
    const shell = spawnSync("sh", ["-n"], { input: example, encoding: "utf8" });
    assert.equal(shell.status, 0, shell.stderr);
    assert.match(example, /GATEWAY_API_KEY/);
    assert.doesNotMatch(example, /sk-|Bearer [a-zA-Z0-9]{16}|--retry/);
    if (e.method === "HEAD") assert.match(example, /--head/);
    if (e.method === "POST" && !e.path.endsWith("{suffix}")) {
      assert.equal(endpointState(e, c), "Available");
      assert.match(example, /PASSTHROUGH_ALIAS='native-action'/);
      assert.match(example, /--data-binary/);
    } else
      assert.equal(endpointState(e, c), "No configured alias for this method");
  }
  assert.ok(keyRouteScopes(c).some((s) => s.scope === "route:passthrough"));
  const post = found.find(
    (e) => e.method === "POST" && !e.path.endsWith("{suffix}"),
  );
  assert.equal(endpointState(post, { ...c, features: {} }), "Disabled by flag");
  assert.equal(
    endpointState(post, { ...c, inference_capability_flags: {} }),
    "Disabled by flag",
  );
  c.models[0].passthrough.usage_profile = "openai_chat";
  assert.equal(endpointState(post, c), "Usage profile disabled by flag");
});
