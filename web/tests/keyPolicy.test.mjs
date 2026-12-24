import test from "node:test";
import assert from "node:assert/strict";
import {
  absoluteKeyDate,
  keyExpiryInput,
  neverKeyExpiry,
} from "../src/keyExpiry.ts";
test("expiry Never is default and relative issuance never borrows the browser clock", () => {
  assert.deepEqual(keyExpiryInput(neverKeyExpiry()), { expires_at: null });
  for (const value of ["1s", "30m", "24h", "90d", "2w"])
    assert.deepEqual(
      keyExpiryInput({ mode: "duration", duration: value, date: "" }),
      { expires_in: value },
    );
  for (const value of [
    "0s",
    "01d",
    "1.5h",
    "-1d",
    "1d2h",
    " 1d",
    "1D",
    "999999999999999999999999999w",
  ])
    assert.equal(
      keyExpiryInput({ mode: "duration", duration: value, date: "" }),
      null,
    );
});
test("absolute dates require a real calendar and explicit timezone, preserving submillisecond precision", () => {
  for (const value of [
    "2032-02-29T12:00:00.123456789Z",
    "2030-01-01T01:00:00+01:00",
  ]) {
    assert.equal(absoluteKeyDate(value), true);
    assert.deepEqual(
      keyExpiryInput({ mode: "date", duration: "", date: value }),
      { expires_at: value },
    );
  }
  for (const value of [
    "2030-02-29T00:00:00Z",
    "2030-01-01T00:00:00",
    "0000-01-01T00:00:00Z",
    "2030-01-01T24:00:00Z",
    "2030-01-01T00:00:00+24:00",
    "2030-01-01T00:00:00Z\n",
  ])
    assert.equal(absoluteKeyDate(value), false);
});
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
import {
  keyPolicyDefinitions,
  readApplicableKeyPolicy,
  keyPolicyViewAvailable,
  keySecurityError,
  readKeyPolicyState,
} from "../src/keyPolicyState.ts";
import { parseKeyTagsDraft, readKeyTags } from "../src/keyMetadata.ts";
import { readKeySchedule, readKeyScheduleState } from "../src/keySchedule.ts";
import { readProviderPoolDefinition } from "../src/providerCredentials.ts";
import { providerNetworkDefinition } from "../src/providerNetwork.ts";
import { rateDefinition } from "../src/ratePolicyState.ts";
import {
  calendarDefinition,
  lifetimeDefinition,
} from "../src/QuotaCalendar.ts";
import { temporaryDefinition } from "../src/QuotaTemporary.ts";
import { moneySubjectDefinition } from "../src/QuotaScopes.ts";
import { targetWhenDefinition } from "../src/targetWhen.ts";
import { systemPromptDefinition } from "../src/modelSystemPrompt.ts";
import { passthroughDefinition } from "../src/modelPassthrough.ts";
import { activeResilienceDefinitions } from "../src/activeResilience.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
import {
  keyCatalog,
  keySettings,
  keyPolicyFixture,
  scheduleFixture,
} from "./keyPolicyFixtures.mjs";
test("V24 appends exactly three finite owned profiles and preserves old active editors", () => {
  const c = keyCatalog();
  assert.equal(c.parameters.length, 115);
  assert.deepEqual(
    c.parameters.slice(0, 112),
    trustedParameterCatalog(23).parameters,
  );
  assert.equal(matchingParameterCatalog(c), true);
  assert.ok(keyPolicyDefinitions(c));
  assert.ok(activeResilienceDefinitions(c));
  for (const reader of [
    readProviderPoolDefinition,
    providerNetworkDefinition,
    rateDefinition,
    calendarDefinition,
    lifetimeDefinition,
    temporaryDefinition,
    moneySubjectDefinition,
    targetWhenDefinition,
    systemPromptDefinition,
    passthroughDefinition,
  ])
    assert.ok(reader(c), reader.name);
  const bad = keyCatalog();
  bad.parameters.at(-1).secret_retrieval = true;
  assert.equal(keyPolicyDefinitions(bad), null);
  assert.equal(keyPolicyDefinitions(trustedParameterCatalog(23)), null);
  assert.equal(trustedParameterCatalog().version, 12);
});
test("typed policies never impose default expiry and reject malformed bounds/provenance", () => {
  const d = keyPolicyDefinitions(keyCatalog());
  assert.equal(keySecurityError(keySettings(), d), "");
  assert.ok(readKeyPolicyState(keyPolicyFixture(), keyCatalog()));
  for (const change of [
    (v) => (v.effective.key_policy.require_owner = "false"),
    (v) => (v.effective.key_policy.required_tags = ["owner", "owner"]),
    (v) => (v.effective.key_policy.max_expiring_lifetime = "0.5d"),
    (v) => (v.effective.key_lifecycle.state_timeout = "1ns"),
    (v) => (v.effective.key_lifecycle.warning_before = ["24h", "1d"]),
    (v) => (v.defaults.key_lifecycle.batch_size = 101),
    (v) => (v.access.write = "true"),
    (v) => (v.base_mismatch = true),
    (v) => (v.secret = "forbidden"),
  ]) {
    const raw = keyPolicyFixture();
    change(raw);
    assert.equal(readKeyPolicyState(raw, keyCatalog()), null);
  }
});
test("static tags are bounded metadata with exact independent version/access shape", () => {
  assert.deepEqual(parseKeyTagsDraft("cost-center=research\nenv=test"), {
    "cost-center": "research",
    env: "test",
  });
  assert.deepEqual(parseKeyTagsDraft(""), {});
  for (const raw of [
    "env=one\nenv=two",
    "x=a=b",
    "=x",
    "x=bad value",
    Array.from({ length: 17 }, (_, i) => `tag${i}=v`).join("\n"),
  ])
    assert.equal(parseKeyTagsDraft(raw), null);
  const raw = {
    key_id: "vk_sample",
    version: 0,
    tags: { env: "test" },
    access: { write: false },
  };
  assert.ok(readKeyTags(raw, "vk_sample"));
  for (const patch of [
    { tags: null },
    { version: -1 },
    { access: { write: "false" } },
    { secret: "forbidden" },
  ])
    assert.equal(readKeyTags({ ...raw, ...patch }, "vk_sample"), null);
});
test("scheduled relative validity is distinct from Never and no DTO can recover its secret or nonce", () => {
  const schedule = scheduleFixture();
  assert.ok(readKeySchedule(schedule, "vk_sample"));
  const raw = {
    key_id: "vk_sample",
    version: 1,
    credential_version: 0,
    schedule,
    access: { prepare: true, confirm: true, cancel: true },
  };
  assert.ok(readKeyScheduleState(raw, "vk_sample"));
  for (const change of [
    (v) => (v.secret = "forbidden"),
    (v) => (v.confirmation_nonce = "forbidden"),
    (v) => (v.status = "unknown"),
    (v) => (v.status = "activated"),
    (v) => (v.expires_at = "1970-01-01"),
    (v) => (v.overlap_seconds = 86401),
  ]) {
    const next = scheduleFixture();
    change(next);
    assert.equal(readKeySchedule(next, "vk_sample"), null);
  }
  assert.ok(
    readKeyScheduleState(
      { ...raw, access: { prepare: false, confirm: false, cancel: true } },
      "vk_sample",
    ),
  );
});
test("API examples fetch real IDs and current independent versions, with Never and explicit arming", () => {
  const selected = endpoints.filter(
    (e) =>
      e.path === "/api/v1/admin/security/key-policy" ||
      e.path === "/api/v1/admin/keys/{id}/tags" ||
      e.path.includes("/rotation-schedule"),
  );
  assert.equal(selected.length, 9);
  for (const e of selected) {
    const ex = exampleFor(e, null, "http://localhost:8080");
    assert.match(ex, /\/api\/v1\/admin/);
    assert.doesNotMatch(ex, /example-team|vk_fake|--arg nonce/);
    if (e.method !== "GET") assert.match(ex, /version/);
  }
  const immediate = exampleFor(
    endpoints.find((e) => e.path === "/api/v1/admin/keys/{id}/rotate"),
    null,
    "http://localhost:8080",
  );
  assert.match(immediate, /expires_at:null/);
  assert.doesNotMatch(immediate, /KEY_EXPIRES_AT/);
});
test("raw empty defaults and required-tag order normalize before effective comparison without erasing raw inspection", () => {
  const value = keyPolicyFixture();
  value.source = "console";
  value.stored_base_fingerprint = value.base_fingerprint;
  value.override = keySettings();
  value.override.key_policy.max_expiring_lifetime = "";
  value.override.key_policy.required_tags = ["zone", "env"];
  value.effective.key_policy.required_tags = ["env", "zone"];
  value.override.key_lifecycle.interval = "";
  value.override.key_lifecycle.state_timeout = "";
  const parsed = readKeyPolicyState(value, keyCatalog());
  assert.ok(parsed);
  assert.equal(parsed.override.key_policy.max_expiring_lifetime, "");
  assert.deepEqual(parsed.override.key_policy.required_tags, ["zone", "env"]);
});

test("applicable scoped policy is finite metadata, never a write grant, while absent legacy metadata remains usable", () => {
  const raw = { policy: keySettings().key_policy, enabled: false };
  assert.ok(readApplicableKeyPolicy(raw));
  assert.equal(keyPolicyViewAvailable(undefined), true);
  assert.equal(keyPolicyViewAvailable(null), false);
  for (const patch of [
    { write: true },
    { enabled: "false" },
    { policy: null },
    { policy: { ...raw.policy, required_tags: null } },
    { policy: { ...raw.policy, max_expiring_lifetime: "-1d" } },
    { policy: { ...raw.policy, require_owner: null } },
    { policy: { ...raw.policy, required_tags: ["env", "env"] } },
  ])
    assert.equal(readApplicableKeyPolicy({ ...raw, ...patch }), null);
});
