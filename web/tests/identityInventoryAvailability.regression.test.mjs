import assert from "node:assert/strict";
import test from "node:test";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState } from "../src/endpointReference.ts";

test("independent inventory availability composes page flag, resource feature and permission", () => {
  for (const [resource, feature, permission] of [
    ["keys", "identity_management", "keys:read"],
    ["teams", "team_management", "teams:read"],
    ["users", "console_users", "users:manage"],
  ]) {
    const endpoint = endpoints.find(
      (entry) =>
        entry.method === "GET" &&
        entry.path === `/api/v1/admin/${resource}/page`,
    );
    assert.ok(endpoint, `missing ${resource} page endpoint`);
    const config = {
      features: { identity_inventory: true, [feature]: true },
      permissions: [permission],
      models: [],
    };
    assert.equal(endpointState(endpoint, config), "Available");
    for (const value of [false, undefined]) {
      assert.equal(
        endpointState(endpoint, {
          ...config,
          features: { ...config.features, [feature]: value },
        }),
        "Disabled by flag",
        `${resource}: resource feature off must match backend 404`,
      );
    }
    assert.equal(
      endpointState(endpoint, {
        ...config,
        features: { ...config.features, identity_inventory: false },
      }),
      "Disabled by flag",
    );
    assert.equal(
      endpointState(endpoint, { ...config, permissions: [] }),
      "Unavailable for role",
    );
  }
});
