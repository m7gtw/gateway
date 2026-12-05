import assert from "node:assert/strict";
import test from "node:test";
import { readAdmissionSettings } from "../src/admissionSettings.ts";
import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
const snapshot = () => ({
  max_inflight_requests: 512,
  max_buffered_request_mib: 128,
  max_relay_streams: 0,
  max_relay_buffer_mib: 128,
  admission_memory_percent: 50,
  stream_reservation_kib: 80,
  admission_sources: {
    max_buffered_request_mib: "derived",
    max_relay_streams: "derived",
    max_relay_buffer_mib: "derived",
    admission_memory_percent: "default",
    stream_reservation_kib: "yaml",
  },
  stream_admission_enabled: true,
  stream_idle_timeout: "2m",
  proxy_configured: true,
});
test("applied admission bounds preserve derived zero separately from raw zero policy", () => {
  for (const catalog of [
    undefined,
    ...[1, 2, 3, 4, 5].map(trustedParameterCatalog),
  ]) {
    const out = readAdmissionSettings(snapshot(), catalog);
    assert.equal(out.max_relay_streams, 0);
    assert.equal(out.sources.max_relay_streams, "derived");
    assert.equal(out.max_buffered_request_mib, 128);
  }
  for (const [key, valid, invalid] of [
    ["max_inflight_requests", [1, 100000], [0, 100001]],
    ["max_buffered_request_mib", [8, 65536], [0, 7, 65537]],
    ["max_relay_streams", [0, 100000], [-1, 100001]],
    ["max_relay_buffer_mib", [16, 65536], [0, 15, 65537]],
    ["admission_memory_percent", [1, 100], [0, 101]],
    ["stream_reservation_kib", [80, 65536], [0, 79, 65537]],
  ]) {
    for (const value of valid) {
      const x = snapshot();
      x[key] = value;
      assert.equal(readAdmissionSettings(x)[key], value);
    }
    for (const value of [...invalid, NaN, Infinity, "PRIVATE_CANARY", 1.5]) {
      const x = snapshot();
      x[key] = value;
      const out = readAdmissionSettings(x);
      assert.equal(out[key], null);
      assert.equal(out.sources[key], undefined);
    }
  }
});
test("legacy admission summary remains readable without optional catalog and never mutates unrelated fields", () => {
  const input = snapshot();
  Object.assign(input, {
    stream_admission_enabled: false,
    max_relay_streams: null,
    max_relay_buffer_mib: null,
    admission_memory_percent: null,
    stream_reservation_kib: null,
    max_buffered_request_mib: 256,
  });
  input.admission_sources = { max_buffered_request_mib: "default" };
  const before = structuredClone(input);
  const out = readAdmissionSettings(input);
  assert.equal(out.max_inflight_requests, 512);
  assert.equal(out.max_buffered_request_mib, 256);
  assert.equal(out.max_relay_streams, null);
  assert.deepEqual(input, before);
  out.sources.max_buffered_request_mib = "yaml";
  assert.equal(input.admission_sources.max_buffered_request_mib, "default");
  const bad = trustedParameterCatalog(5);
  bad.parameters[26].fallback = "PRIVATE_CANARY";
  const rejected = readAdmissionSettings(snapshot(), bad);
  for (const [key, v] of Object.entries(rejected)) {
    if (key !== "sources") assert.equal(v, null);
  }
  assert.deepEqual(rejected.sources, {});
  assert.equal(input.stream_idle_timeout, "2m");
  assert.equal(input.proxy_configured, true);
});
test("a zero applied relay room requires derived provenance, never YAML/default/unknown", () => {
  for (const source of [
    "yaml",
    "default",
    undefined,
    "environment",
    "PRIVATE_SOURCE",
  ]) {
    const x = snapshot();
    x.admission_sources.max_relay_streams = source;
    const out = readAdmissionSettings(x);
    assert.equal(out.max_relay_streams, null);
    assert.equal(out.sources.max_relay_streams, undefined);
  }
  assert.equal(readAdmissionSettings(snapshot()).max_relay_streams, 0);
});
