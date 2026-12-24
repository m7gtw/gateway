import { test } from "node:test";
import assert from "node:assert/strict";
import {
  managedKeyCacheDraft,
  parseManagedKeyCacheDraft,
  readManagedKeyCachePolicy,
  readManagedKeyCacheState,
} from "../src/managedKeyCachePolicy.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState, exampleFor } from "../src/endpointReference.ts";
const policy = {
  ttl: "0s",
  stale_on_database_error: "0s",
  max_entries: 4096,
  max_bytes_mib: 8,
};
const state = () => ({
  version: 4,
  base_fingerprint: "a".repeat(64),
  stored_base_fingerprint: "",
  base_mismatch: false,
  source: "yaml",
  override: null,
  effective: { ...policy },
  enabled: false,
  active: false,
  bypass_reasons: ["feature_disabled", "zero_windows"],
  restart_required: false,
  applies_to: "new_managed_bearer_lookups",
  cache: {
    entries: 0,
    bytes: 0,
    hits: 0,
    misses: 0,
    stale_hits: 0,
    evictions: 0,
  },
});
test("managed credential policy retains zero sentinels and whole-millisecond boundaries", () => {
  assert.deepEqual(readManagedKeyCachePolicy(policy), policy);
  const raw = {
    ttl: "",
    stale_on_database_error: "",
    max_entries: 0,
    max_bytes_mib: 0,
  };
  assert.deepEqual(readManagedKeyCachePolicy(raw, true), raw);
  assert.equal(readManagedKeyCachePolicy(raw), null);
  assert.ok(
    readManagedKeyCachePolicy({
      ...policy,
      ttl: "60s",
      stale_on_database_error: "5m",
      max_entries: 65536,
      max_bytes_mib: 64,
    }),
  );
  for (const patch of [
    { ttl: "60.001s" },
    { ttl: "1us" },
    { ttl: "-1ms" },
    { stale_on_database_error: "300.001s" },
    { max_entries: 65537 },
    { max_entries: 1.5 },
    { max_bytes_mib: 65 },
    { ttl: null },
    { max_entries: "4" },
    { private_endpoint: "PRIVATE" },
  ])
    assert.equal(
      readManagedKeyCachePolicy({ ...policy, ...patch }, true),
      null,
    );
});
test("draft parsing refuses exponent/coercion and does not mutate effective snapshots", () => {
  const draft = managedKeyCacheDraft(policy);
  draft.ttl = "1ms";
  assert.equal(policy.ttl, "0s");
  assert.equal(parseManagedKeyCacheDraft(draft).ttl, "1ms");
  for (const value of [
    "1e2",
    "1.0",
    "-0",
    " 1",
    "01",
    "",
    "Infinity",
    "9007199254740993",
  ])
    assert.equal(
      parseManagedKeyCacheDraft({ ...draft, max_entries: value }),
      null,
    );
});
test("policy state reader keeps source/guard/counters coherent and refuses untrusted diagnostics", () => {
  const input = state(),
    parsed = readManagedKeyCacheState(input);
  assert.ok(parsed);
  parsed.cache.hits = 9;
  parsed.effective.ttl = "4s";
  parsed.bypass_reasons.push("base_mismatch");
  assert.equal(input.cache.hits, 0);
  assert.equal(input.effective.ttl, "0s");
  assert.equal(input.bypass_reasons.length, 2);
  for (const patch of [
    { active: true },
    { source: "console" },
    { base_mismatch: true },
    { restart_required: true },
    { cache: { ...input.cache, hits: -1 } },
    { bypass_reasons: ["PRIVATE_DIAGNOSTIC"] },
    { source: "environment" },
    { private_endpoint: "PRIVATE" },
  ])
    assert.equal(readManagedKeyCacheState({ ...state(), ...patch }), null);
  const overridden = {
    ...state(),
    source: "console",
    stored_base_fingerprint: "b".repeat(64),
    base_mismatch: true,
    override: { ...policy },
    bypass_reasons: ["base_mismatch", "zero_windows", "feature_disabled"],
  };
  assert.ok(readManagedKeyCacheState(overridden));
  const mcp = {
    ...state(),
    enabled: true,
    effective: { ...policy, ttl: "1s" },
    bypass_reasons: ["mcp_user_oauth"],
  };
  assert.ok(readManagedKeyCacheState(mcp));
  const source = { ...mcp, bypass_reasons: ["source_ip_controls"] };
  assert.ok(readManagedKeyCacheState(source));
  assert.equal(readManagedKeyCacheState({ ...source, active: true }), null);
  assert.equal(readManagedKeyCacheState({ ...mcp, active: true }), null);
  assert.equal(
    readManagedKeyCacheState({
      ...state(),
      enabled: true,
      active: true,
      bypass_reasons: [],
    }),
    null,
  );
  assert.equal(
    readManagedKeyCacheState({
      ...overridden,
      enabled: true,
      active: true,
      effective: { ...policy, ttl: "1s" },
      bypass_reasons: [],
    }),
    null,
  );
  assert.ok(
    readManagedKeyCacheState({
      ...state(),
      enabled: true,
      active: true,
      effective: { ...policy, ttl: "1s" },
      bypass_reasons: [],
    }),
  );
});
test("API access supports staged policy without conferring write access or inventing a guard", () => {
  const routes = endpoints.filter(
    (e) => e.path === "/api/v1/admin/security/managed-key-cache",
  );
  assert.equal(routes.length, 3);
  for (const role of ["admin", "viewer", "operator", "team_admin"]) {
    const config = {
      admin_role: role,
      features: { ui: true, managed_key_cache: false },
      permissions:
        role === "admin"
          ? ["features:read", "features:manage"]
          : ["features:read"],
    };
    for (const route of routes) {
      assert.equal(
        endpointState(route, config),
        role === "admin" ||
          (route.method === "GET" && ["viewer", "operator"].includes(role))
          ? "Available"
          : "Unavailable for role",
      );
      const example = exampleFor(route, config, "http://localhost:8080");
      assert.match(example, /\/api\/v1\/admin\/security\/managed-key-cache/);
      assert.match(example, /--data-binary @-/);
      assert.doesNotMatch(
        example,
        /--arg token|version:0|expected_base_fingerprint:""/,
      );
      if (route.method !== "GET") {
        assert.match(example, /POLICY_VERSION=\$\(/);
        assert.match(example, /BASE_FINGERPRINT=\$\(/);
        assert.match(example, /expected_base_fingerprint:\$base/);
        assert.match(example, /X-CSRF-Token/);
      }
    }
  }
});
