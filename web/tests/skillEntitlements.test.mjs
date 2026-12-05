import test from "node:test";
import assert from "node:assert/strict";
import { skillAccessSignature } from "../src/skillAccess.ts";
import {
  validEntitlementCatalog,
  validEntitlementTeams,
} from "../src/entitlementGuards.ts";
const context = () => ({
  admin_role: "user",
  admin_user_id: "usr_reader",
  viewer_team_ids: ["team_reader"],
  permissions: ["skills:read"],
  features: {
    skill_registry: true,
    skill_management: true,
    skill_entitlements: false,
    plan_entitlements: false,
  },
});
const catalog = () => ({
  base_fingerprint: "a".repeat(64),
  rights: ["exact_cache", "skill_registry"],
  plans: [
    {
      id: "starter",
      name: "Starter",
      rights: ["skill_registry"],
      disabled: false,
      source: "yaml",
      version: 0,
    },
  ],
  team_bindings: [
    {
      team_id: "team_reader",
      plan_id: "starter",
      disabled: false,
      source: "yaml",
      version: 0,
    },
  ],
});
test("skill reader context invalidates on each entitlement flag, membership and actor change", () => {
  const value = context(),
    signature = skillAccessSignature(value);
  for (const mutate of [
    (c) => (c.features.skill_entitlements = true),
    (c) => (c.features.plan_entitlements = true),
    (c) => (c.features.organization_plan_entitlements = true),
    (c) => (c.features.feature_plan_entitlements = true),
    (c) => (c.viewer_team_ids = ["team_other"]),
    (c) => (c.admin_user_id = "usr_other"),
    (c) => (c.permissions = []),
  ]) {
    const changed = context();
    mutate(changed);
    assert.notEqual(skillAccessSignature(changed), signature);
  }
  assert.equal(skillAccessSignature(context()), signature);
});
test("commercial skill right comes from server catalog with explicit plan subsets, independently of operational flags", () => {
  assert.equal(validEntitlementCatalog(catalog()), true);
  const future = catalog();
  future.rights.push("future_test_right");
  future.plans[0].rights.push("future_test_right");
  assert.equal(validEntitlementCatalog(future), true);
  for (const mutate of [
    (c) => (c.rights = [{}]),
    (c) => c.rights.push("skill_registry"),
    (c) => (c.plans[0].rights = ["not_in_catalog"]),
    (c) => c.plans[0].rights.push("skill_registry"),
    (c) => (c.plans[0].version = -1),
    (c) => (c.team_bindings[0].team_id = {}),
    (c) => (c.base_fingerprint = ""),
    (c) => (c.plans = [null]),
  ]) {
    const bad = catalog();
    mutate(bad);
    assert.equal(validEntitlementCatalog(bad), false);
  }
  assert.equal(
    validEntitlementTeams({ data: [{ id: "team_reader", name: "Reader" }] }),
    true,
  );
  assert.equal(
    validEntitlementTeams({ data: [{ id: "team_reader", name: {} }] }),
    false,
  );
});
