import assert from "node:assert/strict";
import test from "node:test";
import { readPoolBootSettings } from "../src/poolSettings.ts";
const snapshot = () => [
  {
    key: "network.max_connections_per_host",
    group: "network",
    value: "0",
    default: "0",
    source: "default",
    restart_required: true,
  },
  {
    key: "storage.database.max_connections",
    group: "database",
    value: "10",
    default: "10",
    source: "yaml",
    restart_required: true,
  },
  {
    key: "storage.database.min_connections",
    group: "database",
    value: "0",
    default: "1",
    source: "yaml",
    restart_required: true,
  },
];
test("HTTP unlimited and actual zero PGminimum preserve independent captured sources", () => {
  const input = snapshot().reverse(),
    parsed = readPoolBootSettings(input);
  assert.deepEqual(
    parsed.map((row) => [row.value, row.source]),
    [
      ["0", "default"],
      ["10", "yaml"],
      ["0", "yaml"],
    ],
  );
  input[0].value = "1";
  assert.equal(parsed[2].value, "0");
  parsed[1].source = "default";
  assert.equal(input[1].source, "yaml");
  const value = snapshot();
  value[2].value = "1";
  for (const source of ["default", "yaml"]) {
    value.forEach((row) => (row.source = source));
    assert.deepEqual(
      readPoolBootSettings(value).map((row) => row.source),
      [source, source, source],
    );
  }
});
test("bounded actual counts and coupled PGlimits reject impossible captures", () => {
  for (const [index, valid, invalid] of [
    [0, ["0", "512", "10000"], ["-1", "10001", "01", "1.0"]],
    [1, ["1", "1000"], ["0", "1001"]],
    [2, ["0", "10"], ["11", "1001"]],
  ]) {
    for (const value of valid) {
      const x = snapshot();
      Object.assign(x[index], { value, source: "yaml" });
      assert.ok(readPoolBootSettings(x), value);
    }
    for (const value of invalid) {
      const x = snapshot();
      Object.assign(x[index], { value, source: "yaml" });
      assert.equal(readPoolBootSettings(x), null, value);
    }
  }
});
test("unopened or unknown rows never become zero/default inferred from other settings", () => {
  const value = snapshot();
  value[1].value = null;
  value[1].source = null;
  assert.equal(readPoolBootSettings(value)[1].value, null);
  assert.equal(readPoolBootSettings(value)[2].value, "0");
  value.forEach((row) => {
    row.value = null;
    row.source = null;
  });
  assert.deepEqual(readPoolBootSettings(value), value);
  for (const change of [{ value: "0" }, { source: "yaml" }]) {
    const x = structuredClone(value);
    Object.assign(x[0], change);
    assert.equal(readPoolBootSettings(x), null);
  }
});
test("strict known schema rejects private fields, wrong defaults/sources and duplicate rows", () => {
  for (const change of [
    { key: "network.max_idle_connections" },
    { group: "server" },
    { value: 0 },
    { value: "PRIVATE_VALUE" },
    { value: "0\n" },
    { source: "environment" },
    { source: "derived" },
    { source: "PRIVATE_SOURCE" },
    { default: "512" },
    { restart_required: false },
    { env: "PRIVATE_ENV" },
    { url: "https://PRIVATE_HOST.invalid" },
  ]) {
    const x = snapshot();
    Object.assign(x[0], change);
    assert.equal(readPoolBootSettings(x), null);
  }
  for (const x of [
    undefined,
    null,
    {},
    [],
    snapshot().slice(1),
    [...snapshot(), snapshot()[0]],
    [snapshot()[0], snapshot()[1], snapshot()[1]],
  ])
    assert.equal(readPoolBootSettings(x), null);
  const missing = snapshot();
  delete missing[0].value;
  assert.equal(readPoolBootSettings(missing), null);
  const falseDefault = snapshot();
  falseDefault[2].source = "default";
  assert.equal(readPoolBootSettings(falseDefault), null);
  assert.ok(readPoolBootSettings(snapshot()));
});

test("pool rows use trusted definitions across mixed versions and reject present poisoned catalogs", async () => {
  const { trustedParameterCatalog } = await import(
    "../src/parameterCatalog.ts"
  );
  for (const catalog of [
    undefined,
    trustedParameterCatalog(1),
    trustedParameterCatalog(2),
    trustedParameterCatalog(3),
  ])
    assert.deepEqual(readPoolBootSettings(snapshot(), catalog), snapshot());
  for (const mutate of [
    (c) => (c.parameters[14].zero_is_default = true),
    (c) => (c.parameters[15].maximum = "99999"),
    (c) => delete c.parameters[16].zero_is_default,
    (c) => (c.parameters[16].secret = "PRIVATE_CANARY"),
  ]) {
    const bad = trustedParameterCatalog(3);
    mutate(bad);
    assert.equal(readPoolBootSettings(snapshot(), bad), null);
  }
  const { poolBootDefinitions } = await import("../src/poolSettings.ts");
  assert.throws(() => (poolBootDefinitions[0].default = "512"));
  assert.throws(() => poolBootDefinitions[1].sources.push("console"));
  assert.deepEqual(
    poolBootDefinitions.map((d) => d.default),
    ["0", "10", "1"],
  );
});
