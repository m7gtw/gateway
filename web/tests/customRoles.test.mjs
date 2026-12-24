import test from "node:test";
import assert from "node:assert/strict";
import {
  readCustomRoles,
  customRoleError,
  customRoleAuthority,
  editableCustomRole,
} from "../src/customRoles.ts";
import { roleCatalog, customUser } from "./customRolesFixtures.mjs";
import { fixtures } from "./browser/fixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor, endpointState } from "../src/endpointReference.ts";
const change = (fn) => {
  const c = roleCatalog();
  fn(c);
  return c;
};
test("role catalog is finite and never promotes unknown bases, permissions or malformed capabilities", () => {
  assert.ok(readCustomRoles(roleCatalog()));
  const b = {
    user_id: customUser.id,
    role_id: null,
    source: "console",
    declared: true,
    user_version: 7,
  };
  assert.ok(readCustomRoles(change((c) => (c.bindings = [b]))));
  const oldWire = { ...b };
  delete oldWire.role_id;
  oldWire.custom_role_id = null;
  assert.equal(readCustomRoles(change((c) => (c.bindings = [oldWire]))), null);
  assert.ok(
    readCustomRoles(
      change((c) => (c.bindings = [{ ...b, role_id: "limited_analyst" }])),
    ),
  );
  for (const fn of [
    (c) => (c.extra = true),
    (c) => (c.access.extra = true),
    (c) => (c.access.write = "true"),
    (c) => (c.management_enabled = false),
    (c) => (c.limits.name_max_bytes = 0),
    (c) => (c.roles[0].base_role = "admin"),
    (c) => (c.roles[0].disabled = null),
    (c) => (c.roles[0].permissions = ["keys:manage"]),
    (c) => (c.roles[0].name = "é".repeat(65)),
    (c) => (c.roles[0].name = "bad\u0085name"),
    (c) => (c.permission_catalog[2].requires_delegation = false),
    (c) => (c.bindings = [{ ...b, user_version: 1.1 }]),
    (c) => (c.base_mismatch = true),
  ])
    assert.equal(readCustomRoles(change(fn)), null);
  assert.ok(
    readCustomRoles(
      change((c) => {
        c.roles[0].permissions = [];
        c.roles[0].disabled = true;
      }),
    ),
  );
});
test("definition options are compiled catalog ceilings, never suffix inference", () => {
  const c = roleCatalog(),
    r = {
      id: "limited_analyst",
      name: "Analyst",
      base_role: "team_viewer",
      permissions: ["keys:rotate"],
      disabled: false,
    };
  assert.equal(customRoleError(r, c), "");
  assert.notEqual(
    customRoleError({ ...r, permissions: ["users:manage"] }, c),
    "",
  );
  assert.notEqual(customRoleError({ ...r, base_role: "viewer" }, c), "");
  assert.notEqual(customRoleError({ ...r, id: "admin" }, c), "");
  const a = structuredClone(fixtures.config),
    b = structuredClone(a);
  b.permissions = ["keys:read"];
  assert.notEqual(
    customRoleAuthority(a, "csrf"),
    customRoleAuthority(b, "csrf"),
  );
  assert.notEqual(
    customRoleAuthority(a, "csrf"),
    customRoleAuthority(a, "changed"),
  );
});
test("API access covers six role operations with reviewed versions and explicit clearing", () => {
  const selected = endpoints.filter(
    (e) => e.path.includes("/custom-roles") || e.path.endsWith("/custom-role"),
  );
  assert.equal(selected.length, 6);
  const c = structuredClone(fixtures.config);
  c.permissions.push("roles:manage");
  c.features.custom_roles_management = true;
  for (const e of selected) {
    const code = exampleFor(e, c, "http://localhost:8080");
    assert.match(code, /GATEWAY_ADMIN_TOKEN/);
    assert.match(code, /base_fingerprint/);
    if (e.method !== "GET") {
      assert.match(code, /expected_base_fingerprint/);
      assert.match(code, /version/);
    }
    assert.equal(endpointState(e, c), "Available");
  }
  const bind = selected.find(
    (e) => e.method === "PUT" && e.path.endsWith("/custom-role"),
  );
  const code = exampleFor(bind, c, "http://localhost:8080");
  assert.match(code, /role_id:null/);
  assert.match(code, /user_version/);
  assert.doesNotMatch(code, /users\/\$USER_ID"/);
  c.features.custom_roles_management = false;
  assert.equal(endpointState(bind, c), "Disabled by flag");
  assert.equal(endpointState(selected[0], c), "Available");
  c.admin_role = "viewer";
  assert.equal(endpointState(selected[0], c), "Unavailable for role");
});
import {
  configParameterCatalog,
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
import { policyWritable } from "../src/ratePolicyState.ts";
test("compiled metadata remains usable without disclosing applied infrastructure; explicit poison never falls back", () => {
  const c = structuredClone(fixtures.config),
    schema = trustedParameterCatalog(25);
  c.infrastructure = { parameter_catalog: schema };
  assert.equal(configParameterCatalog(c), schema);
  assert.equal(configParameterCatalog(undefined), undefined);
  c.parameter_catalog = schema;
  delete c.infrastructure;
  assert.equal(configParameterCatalog(c), schema);
  assert.ok(matchingParameterCatalog(configParameterCatalog(c)));
  c.rate_policy_access = {
    model_write: true,
    keymodel_write: true,
    window_write: true,
  };
  assert.equal(policyWritable({ subject: "model", window: "1h" }, c), true);
  c.infrastructure = { parameter_catalog: schema };
  for (const poisoned of [null, {}, { ...schema, version: 999 }]) {
    c.parameter_catalog = poisoned;
    assert.equal(matchingParameterCatalog(configParameterCatalog(c)), false);
    assert.equal(policyWritable({ subject: "model", window: "1h" }, c), false);
  }
  delete c.parameter_catalog;
  assert.equal(policyWritable({ subject: "model", window: "1h" }, c), true);
});

test("producer role rows seed and submit exactly five editable fields without retaining metadata or permission aliases", () => {
  const row = roleCatalog().roles[0];
  const editable = editableCustomRole(row);
  assert.deepEqual(
    Object.keys(editable).sort(),
    ["id", "name", "base_role", "permissions", "disabled"].sort(),
  );
  assert.deepEqual(editable, {
    id: row.id,
    name: row.name,
    base_role: row.base_role,
    permissions: row.permissions,
    disabled: row.disabled,
  });
  editable.permissions.push("session:read");
  assert.deepEqual(row.permissions, ["keys:read"]);
  const payload = JSON.parse(
    JSON.stringify(
      editableCustomRole({ ...editable, source: "console", declared: true }),
    ),
  );
  assert.deepEqual(
    Object.keys(payload).sort(),
    ["id", "name", "base_role", "permissions", "disabled"].sort(),
  );
  assert.equal(payload.source, undefined);
  assert.equal(payload.declared, undefined);
});
