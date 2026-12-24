import { test } from "node:test";
import assert from "node:assert/strict";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor, endpointState } from "../src/endpointReference.ts";

test("entitlement mutations read per-entity versions and require reviewed explicit inputs", () => {
  for (const endpoint of endpoints.filter((e) =>
    e.path.startsWith("/api/v1/admin/entitlements"),
  )) {
    const example = exampleFor(endpoint, null, "http://localhost:8080");
    assert.match(example, /global administrator/);
    if (endpoint.method === "GET") continue;
    assert.match(example, /BASE_FINGERPRINT=.*base_fingerprint/s);
    assert.match(example, /ENTITY_VERSION=.*\.version/s);
    assert.match(example, /X-CSRF-Token/);
    assert.doesNotMatch(example, /CONTROL_VERSION|<team-id>|route:\*/);
    if (endpoint.path.endsWith("/plans") && endpoint.method === "PUT") {
      assert.match(example, /PLAN_FILE:\?Set a reviewed JSON file/);
      assert.match(example, /--slurpfile plan/);
      assert.doesNotMatch(example, /rights:\[/);
    }
    if (endpoint.path.endsWith("/teams") && endpoint.method === "PUT") {
      assert.match(
        example,
        /TEAM_ID:\?Select an explicit existing active team ID/,
      );
      assert.match(example, /\.plans\[\].*\.disabled==false/);
    }
  }
});
test("entitlement explorer does not present plan rights as operational flags or role grants", () => {
  const endpoint = endpoints.find(
    (e) => e.path === "/api/v1/admin/entitlements",
  );
  const config = {
    models: [],
    admin_role: "admin",
    permissions: ["entitlements:manage"],
    features: { plan_entitlements: true, entitlement_management: true },
  };
  assert.equal(endpointState(endpoint, config), "Available");
  assert.equal(
    endpointState(endpoint, { ...config, admin_role: "team_admin" }),
    "Unavailable for role",
  );
  assert.equal(
    endpointState(endpoint, { ...config, permissions: [] }),
    "Unavailable for role",
  );
  assert.equal(
    endpointState(endpoint, {
      ...config,
      features: { entitlement_management: true },
    }),
    "Disabled by flag",
  );
});
