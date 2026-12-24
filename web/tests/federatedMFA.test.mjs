import test from "node:test";
import assert from "node:assert/strict";
import {
  readMFACatalog,
  mfaRequirementError,
  mfaPoliciesError,
  cloneMFAPolicies,
  mfaAuthority,
  proofLines,
} from "../src/federatedMFA.ts";
import {
  mfaCatalog,
  mfaLimits,
  oidcRequirement,
  samlRequirement,
} from "./federatedMFAFixtures.mjs";
import { fixtures } from "./browser/fixtures.mjs";
import { readOIDCProviders } from "../src/oidcProviders.ts";
import { oidcCatalog } from "./oidcProvidersFixtures.mjs";
test("actual-shaped MFA catalog preserves typed proof, configured-but-off staging and separate legacy DTO", () => {
  const c = mfaCatalog();
  assert.deepEqual(readMFACatalog(c), c);
  assert.ok(readOIDCProviders(oidcCatalog()));
  const empty = mfaCatalog();
  empty.declared = [];
  empty.effective = [];
  empty.source = "default";
  assert.ok(readMFACatalog(empty));
  const explicitClear = mfaCatalog();
  explicitClear.override = [];
  explicitClear.effective = [];
  explicitClear.source = "console";
  assert.ok(readMFACatalog(explicitClear));
  const drift = mfaCatalog();
  drift.base_mismatch = true;
  drift.stored_base_fingerprint = "b".repeat(64);
  drift.effective = [{ ...oidcRequirement(), provider_id: "retired" }];
  assert.ok(readMFACatalog(drift));
});
test("finite OIDC/SAML policies reject type confusion and freshness-only bypass; null and zero differ", () => {
  const c = oidcRequirement();
  for (const age of [null, 0, 86400]) {
    c.oidc.max_auth_age_seconds = age;
    assert.equal(mfaRequirementError(c, mfaLimits), "");
  }
  for (const change of [
    (p) => (p.oidc.context_claim = ["acr"]),
    (p) => (p.oidc.required_amr = null),
    (p) => p.oidc.allowed_acr.push("urn:gateway:loa:2"),
    (p) => (p.oidc.max_auth_age_seconds = false),
    (p) => (p.oidc.max_auth_age_seconds = "0"),
    (p) => (p.oidc.max_auth_age_seconds = -1),
    (p) => (p.oidc.max_auth_age_seconds = 0.5),
    (p) => (p.oidc.max_auth_age_seconds = 86401),
    (p) => (p.oidc.allowed_acr = ["é".repeat(129)]),
    (p) => (p.oidc.required_amr = ["otp\n"]),
    (p) => (p.oidc.required_amr = ["otp hwk"]),
    (p) => (p.oidc.allowed_acr = ["urn:exact\u00a0context"]),
    (p) => (p.oidc.required_amr = [""]),
    (p) => (p.oidc.claim_path = "realm.mfa"),
    (p) => (p.saml = samlRequirement().saml),
    (p) => (p.provider_id = "work\n"),
    (p) => {
      p.oidc.allowed_acr = [];
      p.oidc.required_amr = [];
      p.oidc.max_auth_age_seconds = 0;
    },
  ]) {
    const p = oidcRequirement();
    change(p);
    assert.notEqual(mfaRequirementError(p, mfaLimits), "");
  }
  const s = samlRequirement();
  s.saml.allowed_authn_contexts = [];
  assert.notEqual(mfaRequirementError(s, mfaLimits), "");
  assert.notEqual(
    mfaPoliciesError([oidcRequirement(), oidcRequirement()], mfaLimits),
    "",
  );
  const mismatch = mfaCatalog();
  assert.notEqual(
    mfaPoliciesError(
      [{ ...oidcRequirement(), provider_id: "saml" }],
      mfaLimits,
      mismatch.providers,
    ),
    "",
  );
});
test("catalog rejects impossible authority/source/defaults/refs and clone/draft lines preserve exact values", () => {
  for (const change of [
    (c) => (c.access.write = "true"),
    (c) => (c.access.extra = true),
    (c) => (c.source = ["yaml"]),
    (c) => (c.providers[0].protocol = ["oidc"]),
    (c) => (c.epochs.work = "2"),
    (c) => (c.epochs["work\n"] = 1),
    (c) => (c.defaults.max_auth_age_seconds = 0),
    (c) => (c.defaults.clock_skew_seconds = 0),
    (c) => (c.limits.max_value_bytes = 1024),
    (c) => (c.base_mismatch = true),
    (c) => (c.source = "console"),
    (c) => (c.effective[0].provider_id = "unknown"),
    (c) => {
      c.override = [];
      c.source = "console";
    },
    (c) => (c.effective[0].oidc.context_claim = ["acr"]),
  ]) {
    const c = mfaCatalog();
    change(c);
    assert.equal(readMFACatalog(c), null);
  }
  const a = mfaCatalog().effective,
    b = cloneMFAPolicies(a);
  b[0].oidc.required_amr.push("hwk");
  assert.deepEqual(a[0].oidc.required_amr, ["otp"]);
  assert.deepEqual(proofLines(""), []);
  assert.deepEqual(proofLines("otp\n"), ["otp", ""]);
  assert.deepEqual(proofLines("urn:exact\nurn:EXACT"), [
    "urn:exact",
    "urn:EXACT",
  ]);
  const c = structuredClone(fixtures.config),
    before = mfaAuthority(c, "csrf");
  c.features.federated_mfa = true;
  assert.notEqual(mfaAuthority(c, "csrf"), before);
  assert.notEqual(mfaAuthority(c, "newcsrf"), mfaAuthority(c, "csrf"));
  c.permissions = [];
  assert.notEqual(mfaAuthority(c, "csrf"), before);
});
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState, exampleFor } from "../src/endpointReference.ts";
test("four MFA API examples preserve current CAS and management staging without fake provider identifiers", () => {
  const routes = endpoints.filter((e) =>
    e.path.startsWith("/api/v1/admin/security/federated-mfa"),
  );
  assert.equal(routes.length, 4);
  const c = structuredClone(fixtures.config);
  c.features.federated_mfa = false;
  c.features.ui = true;
  c.admin_role = "admin";
  if (!c.permissions.includes("federated_mfa:manage"))
    c.permissions.push("federated_mfa:manage");
  for (const e of routes) {
    assert.equal(endpointState(e, c), "Available");
    const sample = exampleFor(e, c, "https://gateway.example");
    assert.match(sample, /CURRENT=/);
    assert.doesNotMatch(sample, /fake|<id>|token=secret/);
    if (e.method !== "GET") {
      assert.match(sample, /expected_base_fingerprint/);
      assert.match(sample, /X-CSRF-Token/);
      assert.match(sample, /\.access.write==true/);
    }
    if (e.method === "PUT") assert.match(sample, /FEDERATED_MFA_POLICY_FILE/);
  }
  c.admin_role = "operator";
  for (const e of routes)
    assert.equal(endpointState(e, c), "Unavailable for role");
});
