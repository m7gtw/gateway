import { test } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  validSAMLPolicy,
  readSAMLSettings,
  blankSAMLPolicy,
} from "../src/samlSettingsClient.ts";
import { samlExampleFor } from "../src/samlExamples.ts";
const defaults = {
  label: "Corporate SAML",
  request_ttl: "5m",
  assertion_max_age: "5m",
  clock_skew: "30s",
  max_response_bytes: 262144,
  max_xml_tokens: 20000,
  max_concurrent_callbacks: 4,
};
const policy = () => ({
  ...defaults,
  entity_id: "urn:example:gateway",
  acs_url: "https://gateway.example.test/api/v1/admin/saml/callback",
  idp_entity_id: "https://identity.example.test/realms/company",
  idp_sso_url: "https://identity.example.test/realms/company/protocol/saml",
  idp_signing_certificates_pem: ["synthetic public certificate"],
  subject_users: { "opaque-persistent-subject": "usr_" + "a".repeat(32) },
  session_epoch: "trust-revision-1",
});
const view = () => ({
  version: 7,
  source: "yaml",
  enabled: true,
  saml: policy(),
  defaults: { ...defaults },
  metadata_url: "https://gateway.example.test/api/v1/admin/saml/metadata",
});
test("SAML typed view keeps exact trust/mapping and exposes an unconfigured default", () => {
  const got = view();
  assert.deepEqual(readSAMLSettings(got), got);
  assert.equal(validSAMLPolicy(got.saml), true);
  assert.deepEqual(
    readSAMLSettings({
      ...got,
      source: "default",
      enabled: false,
      saml: null,
      metadata_url: null,
    }).saml,
    null,
  );
  const blank = blankSAMLPolicy(defaults);
  assert.equal(blank.max_concurrent_callbacks, 4);
  assert.equal(validSAMLPolicy(blank), false);
  assert.deepEqual(blank.subject_users, {});
  // A console served over HTTPS prefills the gateway's own addresses; over
  // plain HTTP, or with a path, it prefills nothing (the ACS must be HTTPS).
  const own = blankSAMLPolicy(defaults, "https://gateway.example.test");
  assert.equal(own.entity_id, "https://gateway.example.test/saml");
  assert.equal(
    own.acs_url,
    "https://gateway.example.test/api/v1/admin/saml/callback",
  );
  for (const origin of [
    "http://127.0.0.1:8080",
    "",
    "https://gateway.example.test/console",
    "https://user@gateway.example.test",
  ]) {
    const none = blankSAMLPolicy(defaults, origin);
    assert.equal(none.entity_id, "", origin);
    assert.equal(none.acs_url, "", origin);
  }
});
test("SAML viewer rejects unsafe metadata URLs and malformed envelopes", () => {
  for (const url of [
    "javascript:alert(1)",
    "http://gateway.example.test/api/v1/admin/saml/metadata",
    "https://user:secret@gateway.example.test/api/v1/admin/saml/metadata",
    "https://gateway.example.test/api/v1/admin/saml/metadata?token=x",
    "https://gateway.example.test/api/v1/admin/saml/metadata#x",
    "https://gateway.example.test/wrong",
  ]) {
    assert.throws(() => readSAMLSettings({ ...view(), metadata_url: url }));
  }
  for (const patch of [
    { version: -1 },
    { version: 1.5 },
    { source: "future" },
    { enabled: "true" },
    { defaults: null },
    { saml: {} },
    { saml: [] },
  ])
    assert.throws(() => readSAMLSettings({ ...view(), ...patch }));
});
test("new SAML controls have finite exact bounds and refuse unknown bypass fields", () => {
  for (const [key, value] of [
    ["max_response_bytes", 16383],
    ["max_response_bytes", 1048577],
    ["max_xml_tokens", 999],
    ["max_xml_tokens", 50001],
    ["max_concurrent_callbacks", 0],
    ["max_concurrent_callbacks", 65],
    ["max_concurrent_callbacks", 1.2],
    ["session_epoch", "x".repeat(65)],
    ["entity_id", "x".repeat(2049)],
    ["label", "x".repeat(81)],
  ])
    assert.equal(validSAMLPolicy({ ...policy(), [key]: value }), false, key);
  assert.equal(
    validSAMLPolicy({ ...policy(), skip_signature_validation: true }),
    false,
  );
  const missing = policy();
  delete missing.session_epoch;
  assert.equal(validSAMLPolicy(missing), false);
  assert.equal(
    validSAMLPolicy({
      ...policy(),
      subject_users: { ["x".repeat(256)]: "usr_" + "a".repeat(32) },
    }),
    false,
  );
  assert.equal(
    validSAMLPolicy({ ...policy(), subject_users: { subject: "admin" } }),
    false,
  );
  assert.equal(validSAMLPolicy({ ...policy(), subject_users: [] }), false);
  assert.equal(
    validSAMLPolicy({
      ...policy(),
      idp_signing_certificates_pem: Array(9).fill("cert"),
    }),
    false,
  );
});
test("SAML mutation examples fetch current CAS and stream a complete policy file", () => {
  for (const method of ["GET", "PUT", "DELETE"]) {
    const code = samlExampleFor(
      { path: "/api/v1/admin/saml/settings", method },
      "https://gateway.example.test",
    );
    assert.equal(spawnSync("sh", ["-n"], { input: code }).status, 0);
    if (method !== "GET") {
      assert.match(code, /VERSION=\$\(curl/);
      assert.match(code, /--argjson version/);
      assert.match(code, /X-CSRF-Token/);
    }
    if (method === "PUT") {
      assert.match(code, /--slurpfile saml/);
      assert.match(code, /SAML_POLICY_FILE/);
      assert.doesNotMatch(code, /usr_0{32}|skip_signature/);
    }
  }
  const callback = samlExampleFor(
    { path: "/api/v1/admin/saml/callback", method: "POST" },
    "https://gateway.example.test",
  );
  assert.equal(spawnSync("sh", ["-n"], { input: callback }).status, 0);
  assert.match(callback, /SAMLResponse@\$SAML_RESPONSE_FILE/);
  assert.match(callback, /COOKIE_FILE/);
});
