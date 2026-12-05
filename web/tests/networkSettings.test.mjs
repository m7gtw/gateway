import assert from "node:assert/strict";
import test from "node:test";
import {
  readNetworkBootSettings,
  networkBootSettings,
} from "../src/networkSettings.ts";
import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
import { getConfig } from "../src/api.ts";
import currentCatalog from "../src/parameterCatalog.generated.json" with { type: "json" };
const snapshot = () =>
  [
    ["request_timeout", "2m", "45s", "yaml"],
    ["response_header_timeout", "30s", "30s", "default"],
    ["connect_timeout", "10s", "10s", "yaml"],
    ["tls_handshake_timeout", "10s", "20s", "yaml"],
    ["idle_connection_timeout", "1m30s", "90s", "default"],
    ["max_idle_connections", "1024", "1024", "yaml"],
    ["max_idle_connections_per_host", "256", "64", "yaml"],
    ["force_ipv4", "false", "false", "yaml"],
    ["inflight_wait", "2s", "0s", "yaml"],
  ].map(([key, fallback, value, source]) => ({
    key: `network.${key}`,
    group: "network",
    value,
    default: fallback,
    source,
    restart_required: true,
  }));

test("nine captured settings preserve explicit zero wait, normalized idle counts and false provenance", () => {
  const input = snapshot().reverse(),
    parsed = readNetworkBootSettings(input);
  assert.equal(parsed.length, 9);
  assert.deepEqual(
    parsed.map((row) => row.source),
    [
      "yaml",
      "default",
      "yaml",
      "yaml",
      "default",
      "yaml",
      "yaml",
      "yaml",
      "yaml",
    ],
  );
  assert.equal(parsed[7].value, "false");
  assert.equal(parsed[8].value, "0s");
  assert.equal(parsed[5].value, "1024");
  input[0].value = "1s";
  assert.equal(parsed[8].value, "0s");
  parsed[0].source = "default";
  assert.equal(input[8].source, "yaml");
  for (const source of ["default", "yaml"]) {
    const value = snapshot().map((row) => ({
      ...row,
      value: row.default,
      source,
    }));
    assert.deepEqual(
      readNetworkBootSettings(value).map((row) => row.source),
      Array(9).fill(source),
    );
  }
});
test("duration bounds use exact nanoseconds and semantic Go default formatting", () => {
  for (const [index, valid, invalid] of [
    [0, ["100ms", "30m", "2m0s"], ["99.999999ms", "30m1ns"]],
    [1, ["10ms", "5m"], ["9999999ns", "5m1ns"]],
    [2, ["10ms", "1m"], ["9ms", "1m1ns"]],
    [3, ["10ms", "60s"], ["0s", "1m1ns"]],
    [4, ["1s", "30m", "1m30s"], ["999999999ns", "30m1ns"]],
    [8, ["0s", "1ns", "30s"], ["-1ns", "30.000000001s"]],
  ]) {
    for (const value of valid) {
      const x = snapshot();
      Object.assign(x[index], { value, source: "yaml" });
      assert.equal(readNetworkBootSettings(x)?.[index].value, value, value);
    }
    for (const value of invalid) {
      const x = snapshot();
      Object.assign(x[index], { value, source: "yaml" });
      assert.equal(readNetworkBootSettings(x), null, value);
    }
  }
  const x = snapshot();
  x[0].default = "120s";
  x[4].default = "90s";
  assert.ok(readNetworkBootSettings(x));
});
test("count bounds and IPv4 booleans are strict and unknown total does not fabricate a relationship", () => {
  for (const value of ["1", "10000"]) {
    const x = snapshot();
    x[5].value = value;
    x[6].value = "1";
    assert.ok(readNetworkBootSettings(x));
  }
  for (const value of ["0", "-1", "10001", "01", "1.0", 1]) {
    const x = snapshot();
    x[5].value = value;
    assert.equal(readNetworkBootSettings(x), null);
  }
  const wrong = snapshot();
  wrong[6].value = "1025";
  assert.equal(readNetworkBootSettings(wrong), null);
  wrong[5].value = null;
  wrong[5].source = null;
  assert.equal(readNetworkBootSettings(wrong)[6].value, "1025");
  for (const value of ["true", "false"]) {
    const x = snapshot();
    x[7].value = value;
    assert.equal(readNetworkBootSettings(x)[7].value, value);
  }
  for (const value of [true, false, "TRUE", "1", ""]) {
    const x = snapshot();
    x[7].value = value;
    assert.equal(readNetworkBootSettings(x), null);
  }
});
test("uncaptured rows retain paired nulls independently without using compatibility configuration", () => {
  const x = snapshot().map((row) => ({ ...row, value: null, source: null }));
  assert.deepEqual(readNetworkBootSettings(x), x);
  for (const change of [{ value: "2m" }, { source: "yaml" }, { value: "" }]) {
    const input = structuredClone(x);
    Object.assign(input[0], change);
    assert.equal(readNetworkBootSettings(input), null);
  }
  const partial = snapshot();
  partial[2].value = null;
  partial[2].source = null;
  const parsed = readNetworkBootSettings(partial);
  assert.equal(parsed[2].value, null);
  assert.equal(parsed[0].value, "45s");
});
test("unknown/private/default/source metadata fails closed and a fresh capture recovers", () => {
  for (const value of [
    undefined,
    null,
    {},
    [],
    snapshot().slice(1),
    [...snapshot(), snapshot()[0]],
    [snapshot()[0], ...snapshot().slice(0, 8)],
  ])
    assert.equal(readNetworkBootSettings(value), null);
  for (const change of [
    { group: "server" },
    { key: "network.max_connections_per_host" },
    { default: "1m" },
    { value: "PRIVATE_VALUE" },
    { value: "45s\n" },
    { source: "environment" },
    { source: "derived" },
    { source: "console" },
    { source: "PRIVATE_SOURCE" },
    { restart_required: false },
    { host: "PRIVATE_HOST" },
    { env: "PRIVATE_ENV" },
  ]) {
    const x = snapshot();
    Object.assign(x[0], change);
    assert.equal(readNetworkBootSettings(x), null);
  }
  const wrong = snapshot();
  wrong[0].source = "default";
  assert.equal(readNetworkBootSettings(wrong), null);
  const missing = snapshot();
  delete missing[0].value;
  assert.equal(readNetworkBootSettings(missing), null);
  assert.ok(readNetworkBootSettings(snapshot()));
});

test("network capture accepts trusted V1/V2 but never malformed catalog fallback", () => {
  for (const catalog of [
    undefined,
    trustedParameterCatalog(1),
    trustedParameterCatalog(2),
    trustedParameterCatalog(3),
  ])
    assert.equal(readNetworkBootSettings(snapshot(), catalog)?.length, 9);
  for (const mutate of [
    (c) => (c.parameters[10].zero_is_default = false),
    (c) => (c.parameters[12].default = "false"),
    (c) => (c.parameters[5].maximum = "24h"),
    (c) => (c.parameters[5].selector = "PRIVATE_CANARY"),
  ]) {
    const c = trustedParameterCatalog();
    mutate(c);
    assert.equal(readNetworkBootSettings(snapshot(), c), null);
  }
  const appliedZero = snapshot();
  appliedZero[5].value = "0";
  assert.equal(
    readNetworkBootSettings(appliedZero, trustedParameterCatalog()),
    null,
  );
  const unknown = snapshot().map((row) => ({
    ...row,
    value: null,
    source: null,
  }));
  assert.equal(
    readNetworkBootSettings(unknown, trustedParameterCatalog())?.every(
      (row) => row.value === null && row.source === null,
    ),
    true,
  );
  assert.throws(() => (networkBootSettings[0].minimum = "0s"));
  assert.throws(() => networkBootSettings[0].sources.push("environment"));
});
test("the explicit config client negotiates the current catalog once and preserves generic requests", async () => {
  const before = globalThis.fetch;
  const calls = [];
  globalThis.fetch = async (url, init) => {
    calls.push({ url, init });
    return { ok: true, status: 200, json: async () => ({ version: 1 }) };
  };
  try {
    assert.deepEqual(await getConfig(), { version: 1 });
    assert.equal(calls.length, 1);
    assert.equal(
      calls[0].url,
      `/api/v1/admin/config?parameter_catalog_version=${currentCatalog.version}`,
    );
    assert.equal(calls[0].init.credentials, "same-origin");
  } finally {
    globalThis.fetch = before;
  }
});
