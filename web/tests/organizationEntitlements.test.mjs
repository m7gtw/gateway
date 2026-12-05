import test from "node:test";
import assert from "node:assert/strict";
import {
  validEntitlementCatalog,
  validEntitlementOrganizations,
} from "../src/entitlementGuards.ts";
import { entitlementExampleFor } from "../src/entitlementExamples.ts";

const catalog = () => ({
  base_fingerprint: "a".repeat(64),
  rights: ["exact_cache"],
  plans: [],
  team_bindings: [],
});
const binding = () => ({
  organization_id: "org_default",
  plan_id: "base",
  disabled: false,
  version: 0,
  source: "yaml",
});

test("organization bindings are additive but malformed-present input fails closed", () => {
  assert.equal(validEntitlementCatalog(catalog()), true);
  assert.equal(
    validEntitlementCatalog({ ...catalog(), organization_bindings: [] }),
    true,
  );
  for (const value of [null, undefined, {}, "", [binding(), binding()]])
    assert.equal(
      validEntitlementCatalog({ ...catalog(), organization_bindings: value }),
      false,
    );
  for (const [key, value] of [
    ["organization_id", ""],
    ["organization_id", "org/foreign"],
    ["organization_id", "o".repeat(129)],
    ["plan_id", null],
    ["disabled", null],
    ["disabled", "false"],
    ["version", -1],
    ["version", Number.MAX_SAFE_INTEGER + 1],
    ["source", "untrusted"],
  ]) {
    assert.equal(
      validEntitlementCatalog({
        ...catalog(),
        organization_bindings: [{ ...binding(), [key]: value }],
      }),
      false,
      key + "=" + String(value),
    );
  }
  assert.equal(
    validEntitlementCatalog({
      ...catalog(),
      organization_bindings: [
        binding(),
        {
          ...binding(),
          organization_id: "other",
          plan_id: "",
          source: "none",
          disabled: true,
        },
      ],
    }),
    true,
    "versioned tombstones are not active grants",
  );
});

test("organization directory refuses malformed or duplicate identities", () => {
  const item = { id: "org_default", name: "Default" };
  assert.equal(validEntitlementOrganizations({ data: [item] }), true);
  for (const data of [
    null,
    {},
    [item, item],
    [{ id: "a/b", name: "Hidden" }],
    [{ id: "org_one", name: null }],
  ])
    assert.equal(validEntitlementOrganizations({ data }), false);
});

test("organization examples require current catalog version and active directory identity", () => {
  for (const method of ["PUT", "DELETE"]) {
    const example = entitlementExampleFor(
      { path: "/api/v1/admin/entitlements/organizations", method },
      "http://localhost:8080",
    );
    assert.match(
      example,
      /ORGANIZATION_ID:\?Select an explicit existing active organization ID/,
    );
    assert.match(example, /organization_bindings\[\]\?.*\.version/s);
    assert.match(example, /base_fingerprint/);
    assert.match(example, /X-CSRF-Token/);
    assert.doesNotMatch(example, /TEAM_ID|team_id/);
    if (method === "PUT") {
      assert.match(example, /admin\/organizations/);
      assert.match(example, /\.data\[\] \| select\(\.id==\$id\)/);
      assert.match(example, /binding:\{organization_id:\$entity/);
    } else assert.match(example, /\.source=="console"/);
  }
});
