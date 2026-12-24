import test from "node:test";
import assert from "node:assert/strict";
import { featureAvailable, featureAccessKey } from "../src/featureAccess.ts";
const context = () => ({
  admin_role: "team_viewer",
  admin_user_id: "reader",
  viewer_team_ids: ["one"],
  permissions: ["logs:read"],
  features: {
    feature_plan_entitlements: true,
    request_logs: true,
    guardrails: true,
  },
  feature_access: { request_logs: true, guardrails: true },
});
test("scoped availability intersects operational and explicit typed metadata without changing flags", () => {
  const value = context(),
    before = JSON.stringify(value.features);
  assert.equal(featureAvailable(value, "request_logs"), true);
  value.feature_access.request_logs = false;
  assert.equal(featureAvailable(value, "request_logs"), false);
  assert.equal(featureAvailable(value, "guardrails"), true);
  assert.equal(JSON.stringify(value.features), before);
  value.feature_access.request_logs = true;
  value.features.request_logs = false;
  assert.equal(featureAvailable(value, "request_logs"), false);
  assert.equal(featureAvailable(value, "unknown"), false);
});
test("missing or malformed scoped projection denies without affecting legacy and global roles", () => {
  for (const projection of [
    undefined,
    null,
    [],
    {},
    true,
    { request_logs: "true" },
    { request_logs: true, unknown: null },
    JSON.parse('{"request_logs":true,"__proto__":true}'),
  ]) {
    const scoped = { ...context(), feature_access: projection };
    assert.equal(featureAvailable(scoped, "request_logs"), false);
    for (const role of ["admin", "viewer", "operator"])
      assert.equal(
        featureAvailable({ ...scoped, admin_role: role }, "request_logs"),
        true,
      );
    assert.equal(
      featureAvailable(
        {
          ...scoped,
          features: { ...scoped.features, feature_plan_entitlements: false },
        },
        "request_logs",
      ),
      true,
    );
  }
  const inherited = {
    ...context(),
    feature_access: Object.create({ request_logs: true }),
  };
  assert.equal(featureAvailable(inherited, "request_logs"), false);
});
test("availability context changes invalidate a held response or export", () => {
  const original = context(),
    key = featureAccessKey(original);
  for (const mutate of [
    (c) => (c.feature_access.request_logs = false),
    (c) => (c.admin_user_id = "other"),
    (c) => (c.admin_organization_id = "other"),
    (c) => (c.admin_team_ids = ["two"]),
    (c) => (c.viewer_team_ids = ["two"]),
    (c) => (c.features.feature_plan_entitlements = false),
  ]) {
    const changed = context();
    mutate(changed);
    assert.notEqual(featureAccessKey(changed), key);
  }
  assert.equal(featureAccessKey(context()), key);
});
