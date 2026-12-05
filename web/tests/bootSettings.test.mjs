import assert from "node:assert/strict";
import test from "node:test";
import { readHTTPBootSettings } from "../src/bootSettings.ts";

const snapshot = () => [
  {
    key: "server.read_timeout",
    group: "server",
    value: "45s",
    default: "30s",
    source: "environment",
    restart_required: true,
  },
  {
    key: "server.read_header_timeout",
    group: "server",
    value: "5s",
    default: "5s",
    source: "yaml",
    restart_required: true,
  },
  {
    key: "server.idle_timeout",
    group: "server",
    value: "1m0s",
    default: "1m",
    source: "default",
    restart_required: true,
  },
  {
    key: "server.listen_backlog",
    group: "server",
    value: "4096",
    default: "4096",
    source: "default",
    restart_required: true,
  },
];

test("captured HTTP provenance preserves explicit default YAML and reordered snapshots without aliasing", () => {
  const input = snapshot().reverse();
  const before = structuredClone(input);
  const parsed = readHTTPBootSettings(input);
  assert.equal(parsed[0].value, "45s");
  assert.equal(parsed[1].source, "yaml");
  assert.equal(parsed[1].value, "5s");
  assert.equal(parsed[2].source, "default");
  assert.equal(parsed[3].key, "server.listen_backlog");
  assert.equal(parsed[3].value, "4096");
  input[2].value = "55s";
  assert.equal(parsed[0].value, "45s");
  parsed[1].source = "default";
  assert.deepEqual(input[1], before[1]);
});

test("uncaptured values and sources must be null together, never inferred from defaults", () => {
  const input = snapshot().map((row) => ({
    ...row,
    value: null,
    source: null,
  }));
  assert.deepEqual(readHTTPBootSettings(input), input);
  for (const change of [
    { value: "30s" },
    { source: "default" },
    { value: "" },
    { source: "" },
  ]) {
    const malformed = structuredClone(input);
    Object.assign(malformed[0], change);
    assert.equal(readHTTPBootSettings(malformed), null);
  }
});

test("HTTP budgets use exact Go duration bounds including fractional nanosecond inverses", () => {
  const input = snapshot();
  for (const [index, valid, invalid] of [
    [
      0,
      ["5s", "5.s", "+.1m", "300s", "4s1000ms", "5.000000001s"],
      ["4.999999999s", "300.000000001s"],
    ],
    [
      1,
      ["1s", "60s", "500ms500ms", "1000000us"],
      ["999999999ns", "60.000000001s"],
    ],
    [2, ["1s", "30m"], [".999999999s", "30m1ns", "1h-30m"]],
  ]) {
    for (const value of valid) {
      input[index].value = value;
      input[index].source = "yaml";
      assert.ok(readHTTPBootSettings(input), value);
    }
    for (const value of invalid) {
      input[index].value = value;
      assert.equal(readHTTPBootSettings(input), null, value);
    }
    input[index] = snapshot()[index];
  }
  input[2].default = "60s";
  assert.ok(readHTTPBootSettings(input));
});

test("malformed, private or unsupported rows invalidate the whole snapshot without yielding raw fields", () => {
  const malformed = [
    undefined,
    null,
    {},
    [],
    snapshot().slice(1),
    [...snapshot(), snapshot()[0]],
    [snapshot()[0], snapshot()[0], snapshot()[2], snapshot()[3]],
  ];
  for (const change of [
    { key: "telemetry.otlp.logs_endpoint" },
    { group: "PRIVATE_HOST" },
    { env: "PRIVATE_VARIABLE" },
    { endpoint: "PRIVATE_HOST" },
    { source: "console" },
    { source: "derived" },
    { source: "env" },
    { source: "constructor" },
    { value: "PRIVATE_HOST" },
    { value: 30 },
    { value: "5s junk" },
    { value: " 5s" },
    { value: "5s\n" },
    { value: "5e1s" },
    { value: "Infinitys" },
    { value: "-30s" },
    { default: "31s" },
    { default: null },
    { restart_required: false },
    { restart_required: "true" },
  ]) {
    const value = snapshot();
    Object.assign(value[0], change);
    malformed.push(value);
  }
  const missing = snapshot();
  delete missing[1].source;
  malformed.push(missing);
  const impossible = snapshot();
  impossible[1].source = "environment";
  malformed.push(impossible);
  const falseDefault = snapshot();
  falseDefault[0].source = "default";
  malformed.push(falseDefault);
  for (const input of malformed)
    assert.equal(readHTTPBootSettings(input), null);
  assert.ok(
    readHTTPBootSettings(snapshot()),
    "a fresh valid snapshot recovers after malformed input",
  );
});

test("present registry metadata cannot widen or override captured HTTP validation", async () => {
  const { trustedParameterCatalog } = await import(
    "../src/parameterCatalog.ts"
  );
  assert.ok(readHTTPBootSettings(snapshot(), trustedParameterCatalog()));
  for (const change of [
    (c) => (c.parameters[0].minimum = "0s"),
    (c) => (c.parameters[0].default = "45s"),
    (c) => c.parameters[1].sources.push("environment"),
    (c) => (c.parameters[2].key = "private-canary"),
  ]) {
    const c = trustedParameterCatalog();
    change(c);
    assert.equal(readHTTPBootSettings(snapshot(), c), null);
  }
  assert.equal(readHTTPBootSettings(snapshot(), null), null);
  // Missing optional catalog is backward compatible; it never fills missing values.
  const unknown = snapshot().map((row) => ({
    ...row,
    value: null,
    source: null,
  }));
  assert.ok(readHTTPBootSettings(unknown));
  assert.ok(
    readHTTPBootSettings(unknown, trustedParameterCatalog()).every(
      (row) => row.value === null && row.source === null,
    ),
  );
});

test("listen backlog row is canonical decimal within the Windows SOMAXCONN_HINT range", () => {
  const input = snapshot();
  for (const value of ["200", "4096", "65535"]) {
    input[3].value = value;
    input[3].source = "yaml";
    assert.equal(readHTTPBootSettings(input)[3].value, value);
  }
  for (const value of [
    "199",
    "65536",
    "0",
    "-1",
    "04096",
    "+4096",
    "4096.0",
    "4e3",
    " 4096",
    "",
    4096,
    null,
  ]) {
    input[3].value = value;
    input[3].source = "yaml";
    assert.equal(readHTTPBootSettings(input), null, String(value));
  }
  const defaulted = snapshot();
  defaulted[3].value = "8192";
  assert.equal(
    readHTTPBootSettings(defaulted),
    null,
    "default source, other value",
  );
  for (const change of [
    { source: "environment" },
    { source: "console" },
    { default: "4097" },
    { default: "4096.0" },
    { group: "network" },
  ]) {
    const value = snapshot();
    Object.assign(value[3], change);
    assert.equal(readHTTPBootSettings(value), null, JSON.stringify(change));
  }
  assert.equal(readHTTPBootSettings(snapshot().slice(0, 3)), null);
});

test("V25 metadata carries the backlog bounds and cannot widen them", async () => {
  const { trustedParameterCatalog } = await import(
    "../src/parameterCatalog.ts"
  );
  const catalog = trustedParameterCatalog(25);
  const backlog = catalog.parameters.find(
    (p) => p.key === "server.listen_backlog",
  );
  assert.deepEqual(backlog, {
    key: "server.listen_backlog",
    group: "server",
    kind: "integer",
    default: "4096",
    minimum: "200",
    maximum: "65535",
    sources: ["default", "yaml"],
    restart_required: true,
    zero_is_default: true,
  });
  assert.equal(catalog.parameters.at(-1).key, "server.listen_backlog");
  assert.ok(
    trustedParameterCatalog(24).parameters.every(
      (p) => p.key !== "server.listen_backlog",
    ),
  );
  assert.ok(readHTTPBootSettings(snapshot(), catalog));
  for (const change of [
    (b) => (b.maximum = "100000"),
    (b) => (b.minimum = "1"),
    (b) => (b.default = "8192"),
    (b) => (b.zero_is_default = false),
    (b) => b.sources.push("environment"),
  ]) {
    const c = trustedParameterCatalog(25);
    change(c.parameters.find((p) => p.key === "server.listen_backlog"));
    assert.equal(readHTTPBootSettings(snapshot(), c), null);
  }
});
