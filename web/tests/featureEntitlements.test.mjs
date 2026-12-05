import test from "node:test";
import assert from "node:assert/strict";
import { validEntitlementCatalog } from "../src/entitlementGuards.ts";
const feature = (id, scope = "tenant") => ({
  id,
  group: "Inference",
  description: "Synthetic feature",
  scope,
  enforcement: "route",
  enterprise: false,
  license_available: false,
});
const catalog = () => ({
  base_fingerprint: "a".repeat(64),
  rights: ["chat_completions", "semantic_cache"],
  plans: [
    {
      id: "team",
      name: "Team",
      rights: ["semantic_cache"],
      disabled: false,
      version: 0,
      source: "yaml",
    },
  ],
  team_bindings: [],
  feature_catalog: [
    feature("chat_completions"),
    feature("semantic_cache"),
    feature("guardrails", "operator"),
  ],
});
test("feature applicability metadata is optional but complete and canonical when present", () => {
  assert.equal(validEntitlementCatalog(catalog()), true);
  const legacy = catalog();
  delete legacy.feature_catalog;
  assert.equal(validEntitlementCatalog(legacy), true);
  for (const value of [
    null,
    undefined,
    {},
    [],
    [feature("chat_completions"), feature("chat_completions")],
  ])
    assert.equal(
      validEntitlementCatalog({ ...catalog(), feature_catalog: value }),
      false,
    );
  for (const [key, value] of [
    ["id", "../chat"],
    ["group", null],
    ["description", null],
    ["scope", "Tenant"],
    ["scope", null],
    ["enforcement", null],
    ["enforcement", " "],
    ["enterprise", "false"],
    ["enterprise", null],
    ["license_available", null],
  ]) {
    const bad = catalog();
    bad.feature_catalog[0][key] = value;
    assert.equal(validEntitlementCatalog(bad), false, key);
  }
});
test("operator control cannot become an assignable plan right through catalog drift", () => {
  const extra = catalog();
  extra.rights.push("guardrails");
  assert.equal(validEntitlementCatalog(extra), false);
  const missing = catalog();
  missing.feature_catalog = missing.feature_catalog.filter(
    (f) => f.id !== "semantic_cache",
  );
  assert.equal(validEntitlementCatalog(missing), false);
  const unlisted = catalog();
  unlisted.feature_catalog.push(feature("auto_routing"));
  assert.equal(validEntitlementCatalog(unlisted), false);
  const right = catalog();
  right.plans[0].rights.push("guardrails");
  assert.equal(validEntitlementCatalog(right), false);
});
