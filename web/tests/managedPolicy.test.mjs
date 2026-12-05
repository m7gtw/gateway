import test from "node:test";
import assert from "node:assert/strict";
import {
  managedDefinitions,
  managedPolicy,
  managedPreset,
  validManagedDuration,
  validManagedInteger,
  managedDurationNanoseconds,
} from "../src/managedPolicy.ts";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";

test("V6 managed policies separate required/inherited/default and draft presets", () => {
  assert.equal(managedDefinitions.length, 20);
  // V27: optional, so empty is accepted and nothing is inherited.
  const attempt = managedPolicy("models[].attempt_timeout");
  assert.equal(attempt.presence, "optional");
  assert.equal(attempt.default, null);
  assert.equal(attempt.inherit_from, null);
  const inherited = managedPolicy("models[].request_timeout");
  assert.equal(inherited.default, null);
  assert.equal(inherited.inherit_from, "network.request_timeout");
  for (const [key, preset] of [
    ["models[].retry.max_attempts", "2"],
    ["models[].retry.initial_backoff", "100ms"],
    ["models[].retry.max_backoff", "2s"],
    ["models[].latency_routing.max_age", "1m"],
    ["models[].latency_routing.probe_every", "10"],
    ["models[].targets[].admission.max_concurrency", "1"],
  ]) {
    assert.equal(managedPolicy(key).default, null);
    assert.equal(managedPolicy(key).presence, "required");
    assert.equal(managedPreset(key), preset);
  }
  assert.equal(
    managedPolicy("models[].targets[].admission.queue_capacity").default,
    "0",
  );
  assert.equal(
    managedPolicy("resiliency.circuit_breaker.failure_threshold").default,
    "3",
  );
  assert.equal(
    managedDefinitions.filter((d) => d.maximum_text_length === 16).length,
    8,
  );
  for (const d of managedDefinitions) {
    assert.equal(d.restart_required, false);
    assert.equal(d.yaml_requires_restart, true);
    assert.throws(() => d.sources.push("environment"));
  }
});
test("raw duration mirrors Go rounding, zero grammar, int64 and UTF8 bounds without boot cap", () => {
  for (const raw of ["0", "+0", "-0", "0s", "+0ns"])
    assert.equal(
      validManagedDuration("models[].stream_timeouts.idle", raw),
      true,
    );
  assert.equal(
    validManagedDuration("models[].stream_timeouts.idle", "0000000000001µs"),
    true,
  );
  assert.equal(
    validManagedDuration("models[].stream_timeouts.idle", "00000000000001µs"),
    false,
  );
  assert.equal(
    validManagedDuration(
      "resiliency.circuit_breaker.open_duration",
      "0".repeat(100) + "1s",
    ),
    true,
  );
  assert.equal(
    validManagedDuration(
      "models[].stream_timeouts.first_byte",
      "0".repeat(100) + "1s",
    ),
    false,
  );
  assert.equal(
    managedDurationNanoseconds("0.999999999999999999s"),
    1000000000n,
  );
  assert.equal(
    validManagedDuration(
      "resiliency.circuit_breaker.open_duration",
      "0.999999999999999999s",
    ),
    true,
  );
  assert.equal(
    validManagedDuration(
      "resiliency.circuit_breaker.open_duration",
      "0.999999999s",
    ),
    false,
  );
  assert.equal(
    managedDurationNanoseconds("-9223372036854775808ns"),
    -9223372036854775808n,
  );
  for (const raw of [
    "9223372036854775808ns",
    "-9223372036854775809ns",
    "9223372036854775807ns1ns",
    "1e3s",
    " 1s",
    ".s",
    "1d",
    "NaNs",
    "1s+1s",
  ])
    assert.equal(managedDurationNanoseconds(raw), null, raw);
  assert.equal(managedDurationNanoseconds("1.5µs"), 1500n);
  assert.equal(managedDurationNanoseconds("1μs"), 1000n);
});
test("managed constraints remain local authority across old/absent and poisoned catalog", () => {
  for (const v of [1, 2, 3, 4, 5, 6])
    assert.equal(matchingParameterCatalog(trustedParameterCatalog(v)), true);
  assert.equal(trustedParameterCatalog(6).parameters.length, 54);
  assert.equal(
    validManagedInteger("models[].targets[].admission.queue_capacity", 0),
    true,
  );
  assert.equal(
    validManagedInteger("models[].targets[].admission.max_concurrency", 0),
    false,
  );
  assert.equal(validManagedInteger("models[].retry.max_attempts", 4), false);
  for (const mutate of [
    (c) => (c.parameters[35].default = "120s"),
    (c) => (c.parameters[39].default = "2m"),
    (c) => (c.parameters[44].creation_preset = "4"),
    (c) => (c.parameters[35].maximum_text_length = 17),
    (c) => c.parameters[35].sources.push("environment"),
    (c) => delete c.parameters[35].sources[1],
    (c) => delete c.parameters[35],
    (c) => (c.parameters[35].yaml_requires_restart = false),
  ]) {
    const c = trustedParameterCatalog(6);
    mutate(c);
    assert.equal(matchingParameterCatalog(c), false);
  }
  assert.equal(managedPreset("models[].retry.max_attempts"), "2");
});

test("raw duration lexer consumes only the next component without a length cap", () => {
  assert.equal(managedDurationNanoseconds("1".repeat(100000)), null);
  assert.equal(managedDurationNanoseconds("1s" + "0".repeat(100000)), null);
  assert.equal(managedDurationNanoseconds("x".repeat(100000) + "1s"), null);
  assert.equal(
    managedDurationNanoseconds("0".repeat(100000) + "1s"),
    1000000000n,
  );
  assert.equal(managedDurationNanoseconds("0.009999999999999999s"), 10000000n);
  assert.equal(managedDurationNanoseconds("1m0.5s"), 60500000000n);
});
