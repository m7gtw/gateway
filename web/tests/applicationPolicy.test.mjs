import test from "node:test";
import assert from "node:assert/strict";
import {
  applicationDefinitions,
  applicationPolicy,
  applicationEnumPolicy,
  realtimeMapPolicy,
  validApplicationInteger,
  validApplicationDuration,
  validRetentionPolicy,
} from "../src/applicationPolicy.ts";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
test("V8 application domain is fixed, owned and compatible with all exact old catalogs", () => {
  assert.equal(applicationDefinitions.length, 17);
  assert.equal(trustedParameterCatalog(8).parameters.length, 82);
  for (let v = 1; v <= 8; v++)
    assert.equal(matchingParameterCatalog(trustedParameterCatalog(v)), true);
  assert.equal(matchingParameterCatalog(undefined), true);
  assert.deepEqual(applicationEnumPolicy("logging.level").values, [
    "info",
    "warn",
    "error",
  ]);
  assert.throws(() =>
    applicationEnumPolicy("logging.level").values.push("debug"),
  );
  const m = realtimeMapPolicy();
  assert.deepEqual(
    [
      m.default,
      m.maximum_entries,
      m.maximum_key_bytes,
      m.minimum_value,
      m.maximum_value,
    ],
    [null, 1024, 256, "1", "100000"],
  );
  assert.deepEqual(
    [
      applicationPolicy("vector_stores.chunk_overlap").maximum_from,
      applicationPolicy("vector_stores.chunk_overlap").maximum_divisor,
      applicationPolicy("vector_stores.chunk_overlap").maximum_exclusive,
    ],
    ["vector_stores.chunk_chars", 2, true],
  );
  for (const mutate of [
    (c) => c.parameters[65].values.push("debug"),
    (c) => delete c.parameters[65].values[0],
    (c) => delete c.parameters[65].sources[0],
    (c) => (c.parameters[72].default = "0"),
    (c) => (c.parameters[72].maximum_entries = 1025),
    (c) => (c.parameters[78].maximum_divisor = 2.1),
    (c) => delete c.parameters[79].validation_feature,
    (c) => (c.parameters[66].zero_is_preserve = false),
  ]) {
    const c = trustedParameterCatalog(8);
    mutate(c);
    assert.equal(matchingParameterCatalog(c), false);
  }
});
test("retention raw default selectors differ from applied policy, and durations preserve Go syntax without text caps", () => {
  const base = { retain_days: 0, batch_size: 250, interval: "10m" };
  assert.equal(validRetentionPolicy(base), true);
  const raw = { retain_days: 0, batch_size: 0, interval: "" };
  assert.equal(validRetentionPolicy(raw, true), true);
  assert.equal(validRetentionPolicy(raw), false);
  for (const n of [0, 7, 3650])
    assert.equal(validRetentionPolicy({ ...base, retain_days: n }), true);
  for (const n of [-1, 1, 6, 3651, 1.5, NaN])
    assert.equal(
      validRetentionPolicy({ ...base, retain_days: n }, true),
      false,
    );
  assert.equal(validRetentionPolicy({ ...base, private: "canary" }), false);
  for (const s of ["0".repeat(100) + "1m", "+1m", "60000000000ns", "24h"])
    assert.equal(
      validApplicationDuration("metadata_retention.interval", s),
      true,
    );
  for (const s of [
    "0.999999999999999999m",
    "59.999999999s",
    "24h1ns",
    "1e2m",
    "-1m",
    "0",
  ])
    assert.equal(
      validApplicationDuration("metadata_retention.interval", s),
      false,
    );
  for (const [key, lo, hi] of [
    ["metadata_retention.batch_size", 1, 1000],
    ["realtime.max_sessions_per_key", 1, 100000],
    ["secret_manager.refresh_seconds", 10, 86400],
    ["log_destinations[].max_batch", 1, 5000],
  ]) {
    assert.equal(validApplicationInteger(key, 0, true), true);
    assert.equal(validApplicationInteger(key, 0), false);
    for (const v of [lo, hi])
      assert.equal(validApplicationInteger(key, v), true);
    for (const v of [lo - 1, hi + 1, 1.5, Infinity])
      assert.equal(validApplicationInteger(key, v), false);
  }
});
