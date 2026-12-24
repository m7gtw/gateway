import assert from "node:assert/strict";
import test from "node:test";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState, exampleFor } from "../src/endpointReference.ts";

test("skills catalog separates read action, management action and both operational flags", () => {
  const skills = endpoints.filter((x) =>
    x.path.startsWith("/api/v1/admin/skills"),
  );
  assert.equal(skills.length, 8);
  for (const endpoint of skills) {
    const write = endpoint.method !== "GET";
    const config = {
      features: { skill_registry: true, skill_management: true },
      permissions: [write ? "skills:manage" : "skills:read"],
      models: [],
    };
    assert.equal(endpointState(endpoint, config), "Available");
    assert.equal(
      endpointState(endpoint, { ...config, permissions: [] }),
      "Unavailable for role",
    );
    assert.equal(
      endpointState(endpoint, {
        ...config,
        features: { ...config.features, skill_registry: false },
      }),
      "Disabled by flag",
    );
    assert.equal(
      endpointState(endpoint, {
        ...config,
        features: { ...config.features, skill_management: false },
      }),
      write ? "Disabled by flag" : "Available",
    );
    const example = exampleFor(endpoint, config, "http://localhost:8080");
    assert.ok(
      example.includes("trap 'rm -f"),
      "temporary cookies must be cleaned on error too",
    );
    if (write) {
      assert.ok(example.includes(".entry.version"));
      assert.ok(example.includes(".entry.current_base_fingerprint"));
      assert.ok(example.includes("X-CSRF-Token"));
      assert.ok(!example.includes("<team-id>"));
    } else {
      assert.ok(example.includes("GATEWAY_CONSOLE_TOKEN"));
      assert.ok(
        !example.includes('--data-binary @- "$BASE_URL/api/v1/admin/skills/'),
      );
    }
  }
});
