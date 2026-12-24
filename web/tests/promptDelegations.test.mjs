import test from "node:test";
import assert from "node:assert/strict";
import {
  readPromptActions,
  readPromptDelegations,
  readPromptDelegationCatalog,
  promptAuthorTeams,
  promptAuthority,
  promptPublisherTeams,
  promptDelegationActions,
} from "../src/promptDelegations.ts";
import { readCustomRoles } from "../src/customRoles.ts";
import { roleCatalog } from "./customRolesFixtures.mjs";
import { fixtures } from "./browser/fixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor, endpointState } from "../src/endpointReference.ts";
const catalog = () => ({
  version: 7,
  base_fingerprint: "a".repeat(64),
  stored_base_fingerprint: "a".repeat(64),
  base_mismatch: false,
  source: "console",
  declared: [],
  effective: [
    { team: "platform", actions: ["prompts:write", "prompts:publish"] },
  ],
  override: [
    { team: "platform", actions: ["prompts:write", "prompts:publish"] },
  ],
  actions: [...promptDelegationActions],
  limits: { max_teams: 500, max_actions: 3 },
  enabled: { write: false, publish: false, management: true },
  access: { write: true, publish: false, adopt: true },
});
test("typed prompt policy preserves independent staged capabilities and rejects malformed wire/base state", () => {
  assert.ok(readPromptDelegationCatalog(catalog()));
  for (const change of [
    (v) => (v.access.publish = "false"),
    (v) => (v.access.extra = true),
    (v) => delete v.access.adopt,
    (v) => {
      v.access.write = false;
      v.access.adopt = true;
    },
    (v) => (v.enabled.management = false),
    (v) => v.actions.push("prompts:manage"),
    (v) => (v.source = "yaml"),
    (v) => (v.base_mismatch = true),
    (v) => (v.override = null),
    (v) => (v.effective = [{ team: "platform", actions: ["prompts:manage"] }]),
    (v) => (v.effective = [{ team: "Platform", actions: [] }]),
    (v) => (v.declared = null),
  ]) {
    const v = catalog();
    change(v);
    assert.equal(readPromptDelegationCatalog(v), null);
  }
  assert.deepEqual(promptPublisherTeams(catalog().effective), ["platform"]);
  const value = [{ team: "platform", actions: [] }];
  assert.deepEqual(readPromptDelegations(value, 500, 3), value);
  const clone = readPromptDelegations(value, 500, 3);
  clone[0].actions.push("prompts:write");
  assert.deepEqual(value[0].actions, []);
  for (const v of [
    null,
    {},
    [{ team: "platform", actions: null }],
    [{ team: "platform", actions: ["prompts:write", "prompts:write"] }],
    [
      { team: "platform", actions: [] },
      { team: "platform", actions: [] },
    ],
    [{ team: "platform", actions: [], owner: "other" }],
  ])
    assert.equal(readPromptDelegations(v, 500, 3), null);
});
test("resource actions and admitted author team IDs are metadata ceilings, never builtin defaults", () => {
  assert.deepEqual(
    readPromptActions({ write: false, publish: true, delete: false }),
    { write: false, publish: true, delete: false },
  );
  for (const v of [
    undefined,
    null,
    {},
    { write: 1, publish: false, delete: false },
    { write: true, publish: false, delete: false, manage: true },
  ])
    assert.equal(readPromptActions(v), null);
  const c = structuredClone(fixtures.config);
  assert.deepEqual(promptAuthorTeams(c), []);
  c.prompt_author_teams = ["platform"];
  assert.deepEqual(promptAuthorTeams(c), ["platform"]);
  for (const v of [
    null,
    ["Platform"],
    ["platform", "platform"],
    ["foreign\n"],
  ]) {
    c.prompt_author_teams = v;
    assert.deepEqual(promptAuthorTeams(c), []);
  }
  const a = structuredClone(fixtures.config),
    b = structuredClone(a);
  b.features.prompt_scoped_publish = true;
  assert.notEqual(promptAuthority(a, "csrf"), promptAuthority(b, "csrf"));
  assert.notEqual(promptAuthority(a, "csrf"), promptAuthority(a, "newcsrf"));
});
test("prompt_action extends only the finite role metadata reader and cannot supply arbitrary manage rights", () => {
  const c = roleCatalog();
  c.permission_catalog.push({
    id: "prompts:write",
    kind: "prompt_action",
    base_roles: ["user", "team_admin"],
    requires_delegation: true,
  });
  c.roles.push({
    id: "prompt_author",
    name: "Prompt author",
    base_role: "user",
    permissions: ["prompts:write"],
    disabled: false,
    source: "console",
    declared: false,
  });
  assert.ok(readCustomRoles(c));
  c.permission_catalog.at(-1).kind = "arbitrary_action";
  assert.equal(readCustomRoles(c), null);
});
test("all four policy examples use real current policy/version and explicit global administrator authority", () => {
  const selected = endpoints.filter((e) =>
    e.path.startsWith("/api/v1/admin/prompt-delegations"),
  );
  assert.equal(selected.length, 4);
  const c = structuredClone(fixtures.config);
  c.features.prompt_delegation_management = true;
  c.permissions.push("prompts:manage");
  for (const e of selected) {
    const code = exampleFor(e, c, "http://localhost:8080");
    assert.match(code, /GATEWAY_ADMIN_TOKEN/);
    assert.match(code, /base_fingerprint/);
    if (e.method !== "GET") assert.match(code, /expected_base_fingerprint/);
    assert.equal(endpointState(e, c), "Available");
  }
  c.admin_role = "team_admin";
  assert.equal(endpointState(selected[0], c), "Unavailable for role");
  c.admin_role = "admin";
  c.features.prompt_delegation_management = false;
  assert.equal(endpointState(selected[0], c), "Available");
  assert.equal(
    endpointState(
      selected.find((e) => e.method === "PUT"),
      c,
    ),
    "Disabled by flag",
  );
});
