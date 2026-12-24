import { test } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor, endpointState } from "../src/endpointReference.ts";
import {
  keyRouteCatalogFrom,
  keyRouteScopes as scopesFromRoutes,
} from "../src/keyRouteScopes.ts";

const keyRoutes = keyRouteCatalogFrom(endpoints);
const keyRouteScopes = (config) => scopesFromRoutes(config, keyRoutes);

test("published prompt key scopes follow each default-off feature", () => {
  const config = {
    features: { prompt_api: true, prompt_api_render: false },
    models: [],
    providers: [],
  };
  const read = endpoints.find((e) => e.path === "/v1/prompts/{id}");
  const render = endpoints.find((e) => e.path === "/v1/prompts/{id}/render");
  assert.equal(endpointState(read, config), "Available");
  assert.equal(endpointState(render, config), "Disabled by flag");
  assert.ok(keyRouteScopes(config).some((s) => s.scope === "prompts:read"));
  assert.ok(!keyRouteScopes(config).some((s) => s.scope === "prompts:render"));
  config.features.prompt_api_render = true;
  assert.ok(keyRouteScopes(config).some((s) => s.scope === "prompts:render"));
  config.features = {};
  assert.ok(
    !keyRouteScopes(config).some((s) => s.scope.startsWith("prompts:")),
  );
});

test("prompt API examples use scoped bearer keys, reviewed IDs and no console handoff", () => {
  for (const endpoint of endpoints.filter((e) =>
    e.path.startsWith("/v1/prompts/"),
  )) {
    const example = exampleFor(endpoint, null, "http://localhost:8080");
    assert.match(example, /GATEWAY_API_KEY/);
    assert.match(example, /PROMPT_ID/);
    assert.doesNotMatch(
      example,
      /ADMIN_TOKEN|CONSOLE_TOKEN|admin\/login|COOKIE_FILE/,
    );
    assert.equal(
      spawnSync("bash", ["-n"], { input: example, encoding: "utf8" }).status,
      0,
    );
    if (endpoint.method === "POST") {
      assert.match(example, /PROMPT_REVISION/);
      assert.match(example, /PROMPT_VARIABLES_FILE/);
      assert.match(example, /--data-binary @-/);
    }
  }
});
