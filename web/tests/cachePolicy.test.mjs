import test from "node:test";
import assert from "node:assert/strict";
import {
  cacheDefinitions,
  cachePolicy,
  cacheDurationPolicy,
  cacheIntegerPolicy,
  cacheEnumPolicy,
  validCacheInteger,
  validCacheThreshold,
  validCacheDuration,
} from "../src/cachePolicy.ts";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
test("V7 cache policies have fixed defaults, conditional threshold and independent enum ownership", () => {
  assert.equal(cacheDefinitions.length, 11);
  assert.equal(trustedParameterCatalog(7).parameters.length, 65);
  for (const [key, fallback, lo, hi] of [
    ["cache_backend.max_entries", "256", "1", "256"],
    ["cache_backend.max_bytes", "33554432", "2048", "33554432"],
    ["cache_backend.max_response_bytes", "65536", "256", "65536"],
    ["cache_backend.max_concurrency", "16", "1", "64"],
    ["models[].semantic_cache.max_input_chars", "2000", "1", "8000"],
  ]) {
    const d = cacheIntegerPolicy(key);
    assert.deepEqual(
      [d.default, d.minimum, d.maximum, d.zero_is_default],
      [fallback, lo, hi, true],
    );
    assert.equal(validCacheInteger(key, 0, true), true);
    assert.equal(validCacheInteger(key, 0), false);
    assert.equal(validCacheInteger(key, Number(hi) + 1, true), false);
    assert.equal(validCacheInteger(key, 1.5, true), false);
  }
  assert.equal(cacheDurationPolicy("models[].cache.ttl").default, null);
  assert.equal(
    cacheDurationPolicy("models[].cache.ttl").creation_preset,
    "30s",
  );
  assert.equal(
    cacheDurationPolicy("models[].semantic_cache.ttl").creation_preset,
    "1h",
  );
  assert.equal(cachePolicy("models[].semantic_cache.threshold").default, null);
  assert.deepEqual(cacheEnumPolicy("cache_backend.backend").values, [
    "memory",
    "redis",
    "memcached",
  ]);
  assert.deepEqual(cacheEnumPolicy("models[].semantic_cache.scope").values, [
    "key",
    "team",
  ]);
  assert.throws(() =>
    cacheEnumPolicy("cache_backend.backend").values.push("invented"),
  );
  const own = trustedParameterCatalog(7);
  own.parameters[59].values[0] = "invented";
  assert.equal(matchingParameterCatalog(own), false);
  assert.equal(cacheEnumPolicy("cache_backend.backend").values[0], "memory");
  for (const mutation of [
    (c) => delete c.parameters[59].values[0],
    (c) => c.parameters[59].values.reverse(),
    (c) => c.parameters[59].values.push("invented"),
    (c) => (c.parameters[63].default = "0.95"),
    (c) => (c.parameters[60].default = "30s"),
    (c) => (c.parameters[55].minimum = "0"),
    (c) => delete c.parameters[54].sources[0],
  ]) {
    const c = trustedParameterCatalog(7);
    mutation(c);
    assert.equal(matchingParameterCatalog(c), false);
  }
  for (const v of [1, 2, 3, 4, 5, 6, 7])
    assert.equal(matchingParameterCatalog(trustedParameterCatalog(v)), true);
});
test("cache durations retain uncapped Go grammar and threshold is finite continuous conditional", () => {
  assert.equal(validCacheDuration("models[].cache.ttl", ""), false);
  assert.equal(validCacheDuration("cache_backend.timeout", "", true), true);
  assert.equal(
    validCacheDuration("models[].cache.ttl", "0".repeat(100) + "1s"),
    true,
  );
  assert.equal(
    validCacheDuration("models[].cache.ttl", "0.999999999999999999s"),
    true,
  );
  assert.equal(validCacheDuration("models[].cache.ttl", "0.999999999s"), false);
  for (const x of [0.5, 0.955, 0.5000000000000001, 1])
    assert.equal(validCacheThreshold(x, true), true);
  for (const x of [NaN, Infinity, -Infinity, 0.4999, 1.0001, 0, undefined])
    assert.equal(validCacheThreshold(x, true), false);
  assert.equal(validCacheThreshold(0, false), true);
  assert.equal(validCacheThreshold(undefined, false), true);
  for (const x of [NaN, Infinity, 0.5])
    assert.equal(validCacheThreshold(x, false), false);
});
