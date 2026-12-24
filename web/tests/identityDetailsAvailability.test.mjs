import assert from "node:assert/strict";
import test from "node:test";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState, exampleFor } from "../src/endpointReference.ts";

test("detail availability requires its own flag, inventory, resource and action", () => {
  for (const [resource, feature, action] of [
    ["keys", "identity_management", "keys:read"],
    ["teams", "team_management", "teams:read"],
    ["users", "console_users", "users:manage"],
  ]) {
    const endpoint = endpoints.find(
      (item) => item.path === `/api/v1/admin/${resource}/{id}/detail`,
    );
    assert.ok(endpoint);
    const config = {
      features: {
        identity_details: true,
        identity_inventory: true,
        [feature]: true,
      },
      permissions: [action],
      models: [],
    };
    assert.equal(endpointState(endpoint, config), "Available");
    for (const dependency of [
      "identity_details",
      "identity_inventory",
      feature,
    ]) {
      assert.equal(
        endpointState(endpoint, {
          ...config,
          features: { ...config.features, [dependency]: false },
        }),
        "Disabled by flag",
      );
    }
    assert.equal(
      endpointState(endpoint, { ...config, permissions: [] }),
      "Unavailable for role",
    );
    const curl = exampleFor(endpoint, config, "http://localhost:8080");
    assert.ok(curl.includes(`/${resource}/page?limit=25&sort=name&order=asc`));
    assert.ok(curl.includes("${IDENTITY_ID:?"));
    assert.ok(curl.includes(`/${resource}/$IDENTITY_ID/detail`));
    assert.ok(!curl.includes("<team-id>"));
    assert.ok(!curl.includes("<managed-key-id>"));
    assert.ok(!curl.includes("<user-id>"));
  }
});
