import test from "node:test";
import assert from "node:assert/strict";
import { readLoginProviders } from "../src/loginProviders.ts";
import {
  readOIDCProviders,
  oidcPolicyError,
  cloneOIDCPolicy,
  oidcManagementAuthority,
} from "../src/oidcProviders.ts";
import {
  oidcCatalog,
  oidcPolicy,
  oidcLimits,
} from "./oidcProvidersFixtures.mjs";
import { fixtures } from "./browser/fixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor, endpointState } from "../src/endpointReference.ts";
test("public named login tuples preserve valid legacy entries while rejecting hostile paths and private fields", () => {
  const good = {
      id: "work",
      label: "Work <script>literal</script>",
      login_url: "/api/v1/admin/auth/oidc/work/start",
    },
    legacy = {
      id: "oidc",
      label: "Legacy",
      login_url: "/api/v1/admin/auth/oidc/start",
    };
  assert.deepEqual(
    readLoginProviders([
      legacy,
      { ...legacy, login_url: "https://evil.example" },
      good,
    ]),
    [legacy, good],
  );
  for (const p of [
    { ...good, id: "saml" },
    { ...good, login_url: "/api/v1/admin/auth/oidc/other/start" },
    { ...good, id: "../x" },
    { ...good, login_url: "//evil.example" },
    { ...good, issuer_url: "private" },
    { ...good, label: "bad\nlabel" },
  ])
    assert.deepEqual(readLoginProviders([p]), []);
  assert.equal(readLoginProviders({}), null);
  assert.deepEqual(readLoginProviders([good, good]), [good]);
});
test("producer-shaped named OIDC catalog preserves staging and rejects impossible policy/trust/CAS views", () => {
  assert.ok(readOIDCProviders(oidcCatalog()));
  for (const change of [
    (v) => (v.items[0].effective.disabled = "false"),
    (v) => (v.items[0].effective.subject_users = {}),
    (v) =>
      (v.items[0].effective.group_policy = {
        claim: "sub",
        match: "any",
        required_groups: ["x"],
      }),
    (v) => (v.items[0].trust.restart_required = false),
    (v) =>
      (v.items[0].trust.redirect_url =
        "https://gateway.example/api/v1/admin/auth/oidc/foreign/callback"),
    (v) => (v.items[0].trust.client_secret_env = "OTHER/FILE"),
    (v) => (v.items[0].source = "console"),
    (v) => (v.items[0].generation = 0),
    (v) => (v.limits.max_subject_users = 1001),
    (v) => (v.enabled.management = false),
    (v) => (v.access.extra = true),
    (v) => (v.base_mismatch = true),
    (v) => v.items.push(structuredClone(v.items[0])),
  ]) {
    const v = oidcCatalog();
    change(v);
    assert.equal(readOIDCProviders(v), null);
  }
  const disabled = oidcCatalog();
  for (const kind of ["declared", "effective"]) {
    disabled.items[0][kind].disabled = true;
    disabled.items[0][kind].subject_users = {};
  }
  assert.ok(readOIDCProviders(disabled));
});
test("policy drafts clone nested authority and validate exact UTF8/group/subject boundaries", () => {
  const p = oidcPolicy();
  p.group_policy = {
    claim: "groups",
    match: "all",
    required_groups: ["engineering"],
  };
  const clone = cloneOIDCPolicy(p);
  clone.subject_users["immutable-sub"] = "usr_" + "c".repeat(32);
  clone.group_policy.required_groups.push("other");
  assert.equal(p.group_policy.required_groups.length, 1);
  assert.equal(p.subject_users["immutable-sub"], "usr_" + "b".repeat(32));
  assert.equal(oidcPolicyError(p, oidcLimits), "");
  // A scope list is optional; one that names openid once is accepted, and
  // a clone keeps it apart from the original.
  const scoped = { ...p, scopes: ["openid", "profile", "email", "groups"] };
  assert.equal(oidcPolicyError(scoped, oidcLimits), "");
  assert.equal(oidcPolicyError({ ...p, scopes: [] }, oidcLimits), "");
  const scopedClone = cloneOIDCPolicy(scoped);
  scopedClone.scopes.push("offline_access");
  assert.equal(scoped.scopes.length, 4);
  assert.equal("scopes" in cloneOIDCPolicy(p), false);
  for (const change of [
    (v) => (v.label = "é".repeat(41)),
    (v) => (v.session_epoch = ""),
    (v) => v.group_policy.required_groups.push("engineering"),
    (v) => (v.subject_users = { "bad\nsubject": "usr_" + "b".repeat(32) }),
    (v) => (v.extra = true),
    (v) => (v.scopes = ["profile", "groups"]),
    (v) => (v.scopes = ["openid", "openid"]),
    (v) => (v.scopes = ["openid", "two words"]),
    (v) => (v.scopes = ["openid", 'quo"te']),
    (v) => (v.scopes = ["openid", "x".repeat(65)]),
    (v) =>
      (v.scopes = ["openid", ...Array.from({ length: 16 }, (_, i) => "s" + i)]),
    (v) => (v.scopes = null),
  ]) {
    const q = structuredClone(p);
    change(q);
    assert.notEqual(oidcPolicyError(q, oidcLimits), "");
  }
  const c = structuredClone(fixtures.config),
    before = oidcManagementAuthority(c, "csrf");
  c.features.oidc_provider_management = true;
  assert.notEqual(oidcManagementAuthority(c, "csrf"), before);
  assert.notEqual(
    oidcManagementAuthority(c, "other"),
    oidcManagementAuthority(c, "csrf"),
  );
});
test("all eight new API access examples select actual declared IDs and reviewed CAS without host-secret writers", () => {
  const selected = endpoints.filter(
    (e) =>
      e.path.startsWith("/api/v1/admin/oidc-providers") ||
      e.path.includes("/auth/oidc/{id}/"),
  );
  assert.equal(selected.length, 8);
  const c = structuredClone(fixtures.config);
  c.permissions.push("oidc_providers:manage");
  c.features.oidc_provider_management = true;
  c.features.oidc_providers = true;
  for (const e of selected) {
    const example = exampleFor(e, c, "http://localhost:8080");
    assert.doesNotMatch(example, /<id>|fake-team|client_secret:/);
    if (e.path.includes("/oidc-providers")) {
      assert.equal(endpointState(e, c), "Available");
      if (e.method !== "GET")
        assert.match(example, /expected_base_fingerprint/);
    } else assert.match(example, /auth\/providers/);
  }
  c.admin_role = "operator";
  assert.equal(
    endpointState(
      selected.find((e) => e.path === "/api/v1/admin/oidc-providers"),
      c,
    ),
    "Unavailable for role",
  );
});
