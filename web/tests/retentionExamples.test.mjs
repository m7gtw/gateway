import { test } from "node:test";
import assert from "node:assert/strict";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor, endpointState } from "../src/endpointReference.ts";

test("retention examples require reviewed policy, explicit confirmation and current entity/base versions", () => {
  for (const endpoint of endpoints.filter((e) =>
    e.path.startsWith("/api/v1/admin/retention"),
  )) {
    const example = exampleFor(endpoint, null, "http://localhost:8080");
    assert.match(example, /global administrator/);
    if (endpoint.method === "GET") {
      assert.match(example, /never executes a purge/);
      assert.doesNotMatch(
        example.split("\n").at(-1),
        /--data|-X (PUT|DELETE|POST)/,
      );
      continue;
    }
    assert.match(example, /POLICY_VERSION=.*\.version/s);
    assert.match(example, /BASE_FINGERPRINT=.*base_fingerprint/s);
    assert.match(
      example,
      /CONFIRM_DELETE_EXPIRED_METADATA:\?Set explicit JSON true/,
    );
    assert.doesNotMatch(example, /CONTROL_VERSION|retain_days:[1-9]/);
    assert.match(example, /X-CSRF-Token/);
    if (endpoint.method === "PUT")
      assert.match(example, /RETENTION_POLICY_FILE:\?Set a reviewed JSON file/);
    if (endpoint.method === "DELETE")
      assert.match(example, /reactivate a destructive YAML policy/);
  }
});
test("retention flag does not grant global administrative access", () => {
  const endpoint = endpoints.find((e) => e.path === "/api/v1/admin/retention");
  const config = {
    models: [],
    admin_role: "admin",
    permissions: ["retention:manage"],
    features: { metadata_retention: true },
  };
  assert.equal(endpointState(endpoint, config), "Available");
  for (const role of [
    "viewer",
    "operator",
    "team_admin",
    "team_viewer",
    "user",
  ])
    assert.equal(
      endpointState(endpoint, { ...config, admin_role: role }),
      "Unavailable for role",
    );
  assert.equal(
    endpointState(endpoint, { ...config, features: {} }),
    "Disabled by flag",
  );
});
