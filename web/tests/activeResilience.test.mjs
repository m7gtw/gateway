import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
import {
  activeResilienceDefinitions,
  targetHealthError,
  activeSettingsError,
  retentionError,
  stateTimeoutError,
  readResiliencePolicyV2,
  resilienceAccess,
  targetHealthAccess,
  healthAuthority,
} from "../src/activeResilience.ts";
import { readActiveResilienceStatus } from "../src/activeResilienceStatus.ts";
import {
  activeCatalog,
  healthDefaults,
  policyV2,
  statusV2,
  activeFlags,
} from "./activeResilienceFixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
import { providerNetworkDefinition } from "../src/providerNetwork.ts";
import { passthroughDefinition } from "../src/modelPassthrough.ts";
test("V23 appends only two copied finite descriptors and preserves prior editors/default selection", () => {
  const c = activeCatalog();
  assert.equal(c.parameters.length, 112);
  assert.deepEqual(
    c.parameters.slice(0, 110),
    trustedParameterCatalog(22).parameters,
  );
  assert.equal(trustedParameterCatalog().version, 12);
  assert.equal(matchingParameterCatalog(c), true);
  assert.ok(providerNetworkDefinition(c));
  assert.ok(passthroughDefinition(c));
  assert.ok(activeResilienceDefinitions(c));
  const poison = activeCatalog();
  poison.parameters.at(-1).fields[0].default = "20s";
  assert.equal(activeResilienceDefinitions(poison), null);
  assert.ok(activeResilienceDefinitions(activeCatalog()));
});
test("target health is a bounded endpoint policy and explicit empty statuses never become default", () => {
  const d = activeResilienceDefinitions(activeCatalog()).target;
  assert.equal(targetHealthError({ path: "/health" }, d), "");
  assert.equal(
    targetHealthError(
      { path: "/health", method: "HEAD", success_statuses: [200, 204] },
      d,
    ),
    "",
  );
  for (const p of [
    null,
    {},
    { path: "/health", method: "" },
    { path: "https://example.invalid" },
    { path: "/health", success_statuses: [] },
    { path: "/health", success_statuses: [200, 200] },
    { path: "/health", success_statuses: [301] },
    { path: "/health", success_statuses: null },
    { path: "/health", private: "x" },
  ])
    assert.ok(targetHealthError(p, d));
});
test("policy V2 validates raw/effective/default/source consistency, counters, bounds and independent state scalars", () => {
  const c = activeCatalog(),
    d = activeResilienceDefinitions(c).global;
  assert.ok(readResiliencePolicyV2(policyV2(), c));
  for (const change of [
    (p) => (p.effective.health_checks.interval = "40s"),
    (p) => (p.defaults.health_checks.max_concurrent = 5),
    (p) => (p.sources.health_checks.interval = "console"),
    (p) => (p.access.health_write = "true"),
    (p) => (p.flags.active_health_checks = 1),
    (p) => (p.effective.state_retention = "1s"),
    (p) => (p.defaults.state_timeout = "3s"),
    (p) => (p.resiliency.health_checks = { max_concurrent: 0 }),
    (p) => (p.effective.circuit_breaker.failure_threshold = 4),
    (p) => (p.resiliency.shared_circuit = []),
    (p) => (p.resiliency.circuit_breaker.failure_threshold = null),
    (p) => (p.settings = [{ private: "unexpected" }]),
  ]) {
    const p = policyV2();
    change(p);
    assert.equal(readResiliencePolicyV2(p, c), null);
  }
  const explicit = policyV2();
  explicit.resiliency.health_checks = {};
  explicit.resiliency.shared_circuit = {};
  assert.ok(readResiliencePolicyV2(explicit, c));
  const precise = policyV2();
  precise.resiliency.circuit_breaker.open_duration = "30.000000001s";
  assert.ok(readResiliencePolicyV2(precise, c));
  assert.ok(
    activeSettingsError(
      { ...healthDefaults(), interval: "1s", timeout: "2s", stale_after: "2s" },
      "health_checks",
      d,
    ),
  );
  assert.ok(
    activeSettingsError(
      { ...healthDefaults(), timeout: "100.1ms" },
      "health_checks",
      d,
    ),
  );
  assert.equal(stateTimeoutError("100ms", d), "");
  assert.ok(stateTimeoutError("99ms", d));
  assert.ok(
    retentionError(
      "10m",
      { ...healthDefaults(), stale_after: "1h" },
      { half_open_lease: "30s" },
      30000,
      d,
    ),
  );
  for (const raw of [
    undefined,
    {},
    { health_write: true },
    { health_write: true, shared_write: true, extra: false },
  ])
    assert.deepEqual(resilienceAccess(raw), {
      health_write: false,
      shared_write: false,
    });
  assert.equal(targetHealthAccess({ write: true, extra: true }), false);
});
test("status never turns malformed, stale-version, missing or mismatched observations into healthy admission", () => {
  const flags = activeFlags();
  assert.ok(readActiveResilienceStatus(statusV2(), 4, flags));
  for (const change of [
    (p) => (p.configuration_version = 5),
    (p) => (p.health.items[0].checked_at = null),
    (p) => (p.health.items[0].state = "degraded"),
    (p) => (p.health.items[0].probe_in_flight = "false"),
    (p) => (p.health.items[0].last_status = 0),
    (p) => (p.circuit.scope = "redis"),
    (p) => {
      p.health.enabled = false;
      p.health.routing_enabled = true;
    },
    (p) => (p.observed_at = "invalid"),
  ]) {
    const s = statusV2();
    change(s);
    assert.equal(readActiveResilienceStatus(s, 4, flags), null);
  }
  assert.equal(
    readActiveResilienceStatus(statusV2(), 4, {
      ...flags,
      shared_circuit_breaker: false,
    }),
    null,
  );
  const upgrade = statusV2();
  upgrade.health.items[0] = {
    ...upgrade.health.items[0],
    state: "unhealthy",
    last_status: 101,
    consecutive_failures: 2,
    consecutive_successes: 0,
  };
  assert.ok(readActiveResilienceStatus(upgrade, 4, flags));
  const unknown = statusV2();
  unknown.health.items[0] = {
    ...unknown.health.items[0],
    state: "unknown",
    checked_at: null,
    next_probe_at: null,
    last_status: null,
    probe_in_flight: true,
  };
  assert.ok(readActiveResilienceStatus(unknown, 4, flags));
  const stale = statusV2();
  stale.health.items[0].state = "stale";
  assert.ok(readActiveResilienceStatus(stale, 4, flags));
  const config = {
    admin_user_id: "operator",
    admin_role: "operator",
    permissions: ["resilience:manage"],
    features: flags,
    resilience_access: { health_write: true, shared_write: true },
    target_health_access: { write: true },
    infrastructure: { parameter_catalog: activeCatalog() },
  };
  assert.notEqual(
    healthAuthority(config, "a"),
    healthAuthority(
      { ...config, features: { ...flags, health_based_routing: false } },
      "a",
    ),
  );
  assert.notEqual(healthAuthority(config, "a"), healthAuthority(config, "b"));
});
test("resilience API access examples negotiate V2 and fetch a reviewed version without fake policy IDs", () => {
  const ops = endpoints.filter((e) =>
    ["/api/v1/admin/resiliency", "/api/v1/admin/resilience"].includes(e.path),
  );
  assert.equal(ops.length, 4);
  for (const e of ops) {
    const example = exampleFor(e, null, "http://localhost:8080");
    assert.equal(
      spawnSync("sh", ["-n"], { input: example, encoding: "utf8" }).status,
      0,
    );
    assert.match(example, /version=2/);
    assert.match(example, /GATEWAY_ADMIN_TOKEN/);
    if (e.method !== "GET") assert.match(example, /VERSION=\$\(curl/);
    if (e.method === "PUT") {
      assert.match(example, /RESILIENCY_FILE/);
      assert.match(example, /Omitted new blocks/);
    }
  }
});
