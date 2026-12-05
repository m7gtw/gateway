import assert from "node:assert/strict";
import test from "node:test";
import {
  readCircuitPolicy,
  readStreamSettings,
} from "../src/resilienceSettings.ts";
const policy = () => ({
  version: 0,
  source: "yaml",
  resiliency: { circuit_breaker: { open_duration: "" } },
  effective: { failure_threshold: 3, open_duration_ms: 30000 },
});
const rows = (source = "default") => [
  {
    key: "resiliency.circuit_breaker.failure_threshold",
    group: "resilience",
    value: "3",
    default: "3",
    source,
    restart_required: source !== "console",
  },
  {
    key: "resiliency.circuit_breaker.open_duration",
    group: "resilience",
    value: "30s",
    default: "30s",
    source,
    restart_required: source !== "console",
  },
];
const stream = () => ({
  version: 0,
  override: { idle: "0s" },
  effective: {
    first_byte: "1m0s",
    idle: "0s",
    max_duration: "30m0s",
    write_stall: "1m0s",
  },
  sources: {
    first_byte: "default",
    idle: "console",
    max_duration: "default",
    write_stall: "yaml",
  },
});
test("legacy policy version zero is valid; unknown unsafe or raw snapshots fail closed", () => {
  assert.equal(readCircuitPolicy(policy()).version, 0);
  for (const change of [
    { version: -1 },
    { version: 1.5 },
    { version: Number.MAX_SAFE_INTEGER + 1 },
    { source: "PRIVATE_SOURCE" },
    { effective: { failure_threshold: 101, open_duration_ms: 30000 } },
    { effective: { failure_threshold: 3, open_duration_ms: 999 } },
    { resiliency: { circuit_breaker: { open_duration: "PRIVATE_DURATION" } } },
    { endpoint: "PRIVATE_URL" },
  ])
    assert.equal(readCircuitPolicy({ ...policy(), ...change }), null);
});
test("two exact metadata rows preserve explicit default origin and rollout/runtime semantics", () => {
  for (const source of ["default", "yaml", "console"]) {
    const x = {
        ...policy(),
        source: source === "console" ? "console" : "yaml",
        settings: rows(source).reverse(),
      },
      got = readCircuitPolicy(x);
    assert.deepEqual(
      got.settings.map((r) => r.source),
      [source, source],
    );
    assert.equal(got.settings[0].restart_required, source !== "console");
    x.settings[0].value = "PRIVATE_DTO";
    assert.equal(got.settings[1].value, "30s");
  }
  const x = {
    ...policy(),
    settings: rows().map((r) => ({ ...r, value: null, source: null })),
  };
  assert.equal(readCircuitPolicy(x).settings[0].value, null);
});
test("malformed metadata does not echo canaries or invent source/defaults", () => {
  for (const change of [
    { key: "PRIVATE_KEY" },
    { value: "0" },
    { source: "environment" },
    { value: null },
    { default: "2" },
    { restart_required: false },
    { url: "PRIVATE_URL" },
  ]) {
    const x = { ...policy(), settings: rows() };
    Object.assign(x.settings[0], change);
    assert.equal(readCircuitPolicy(x), null);
  }
  for (const settings of [[], [...rows(), rows()[0]], [rows()[0], rows()[0]]])
    assert.equal(readCircuitPolicy({ ...policy(), settings }), null);
  const x = { ...policy(), settings: rows("yaml") };
  x.settings[1].default = "30s0ms";
  x.settings[1].value = "1s1ns";
  assert.equal(readCircuitPolicy(x).settings[1].value, "1s1ns");
});
test("stream defaults are optional, known and duration semantic; operation values stay separate", () => {
  const input = stream();
  assert.equal(readStreamSettings(input).effective.idle, "0s");
  input.defaults = {
    first_byte: "60s",
    idle: "120s",
    max_duration: "30m0s",
    write_stall: "1m",
  };
  const got = readStreamSettings(input);
  assert.equal(got.defaults.idle, "120s");
  input.defaults.idle = "1s";
  assert.equal(got.defaults.idle, "120s");
  assert.equal(readStreamSettings(input), null);
});
test("stream unsafe versions, unknown fields, bounds and empty override are rejected", () => {
  for (const change of [
    { version: 1.1 },
    { version: Number.MAX_SAFE_INTEGER + 1 },
    { override: {} },
    { override: { idle: "PRIVATE" } },
    { url: "PRIVATE_URL" },
    {
      defaults: {
        first_byte: "1m",
        idle: "2m",
        max_duration: "30m",
        write_stall: "1m",
        env: "PRIVATE_ENV",
      },
    },
  ])
    assert.equal(readStreamSettings({ ...stream(), ...change }), null);
  for (const [clock, value] of [
    ["first_byte", "99ms"],
    ["idle", "-1ns"],
    ["max_duration", "24h1ns"],
    ["write_stall", "PRIVATE_VALUE"],
  ]) {
    const x = stream();
    x.effective[clock] = value;
    assert.equal(readStreamSettings(x), null);
  }
  const x = stream();
  x.sources.idle = "PRIVATE_SOURCE";
  assert.equal(readStreamSettings(x), null);
  assert.ok(readStreamSettings(stream()));
});

test("managed readers gate catalog without inventing length caps or fallback", () => {
  const c = policy();
  c.resiliency.circuit_breaker.open_duration = "0".repeat(100) + "1s";
  c.effective.open_duration_ms = 1000;
  assert.notEqual(readCircuitPolicy(c), null);
  c.resiliency.circuit_breaker.open_duration = "0.999999999999999999s";
  assert.notEqual(readCircuitPolicy(c), null);
  assert.equal(readCircuitPolicy(c, { version: 6, parameters: [] }), null);
  assert.equal(
    readStreamSettings(stream(), { version: 6, parameters: [] }),
    null,
  );
  const s = stream();
  s.override = { idle: "00000000000001µs" };
  assert.equal(readStreamSettings(s), null);
  s.override = { idle: "0000000000001µs" };
  assert.notEqual(readStreamSettings(s), null);
});
