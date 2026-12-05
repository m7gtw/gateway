import assert from "node:assert/strict";
import test from "node:test";
import { readLifecycleBootSettings } from "../src/lifecycleSettings.ts";

const snapshot = () => [
  {
    key: "lifecycle.drain_delay",
    group: "lifecycle",
    value: "0s",
    default: "2s",
    source: "yaml",
    restart_required: true,
  },
  {
    key: "lifecycle.shutdown_timeout",
    group: "lifecycle",
    value: "130s",
    default: "2m10s",
    source: "environment",
    restart_required: true,
  },
];

test("zero drain and explicit default provenance survive independently owned lifecycle snapshots", () => {
  const input = snapshot().reverse();
  const parsed = readLifecycleBootSettings(input);
  assert.equal(parsed[0].value, "0s");
  assert.equal(parsed[0].source, "yaml");
  assert.equal(parsed[1].source, "environment");
  assert.equal(parsed[1].default, "2m10s");
  input[1].value = "2s";
  assert.equal(parsed[0].value, "0s");
  parsed[1].source = "yaml";
  assert.equal(input[0].source, "environment");
  for (const source of ["default", "yaml", "environment"]) {
    const value = snapshot();
    value[0].value = "2s";
    for (const row of value) row.source = source;
    assert.deepEqual(
      readLifecycleBootSettings(value).map((row) => row.source),
      [source, source],
      source,
    );
  }
});

test("lifecycle uses exact duration bounds and semantic defaults without accepting zero shutdown", () => {
  for (const [index, valid, invalid] of [
    [0, ["0s", "1ns", "30s", "+.5m"], ["-1ns", "30.000000001s"]],
    [
      1,
      ["1s", "300s", "2m10s", "129s1000ms"],
      ["0s", ".999999999s", "300.000000001s"],
    ],
  ]) {
    for (const value of valid) {
      const input = snapshot();
      input[index].value = value;
      assert.ok(readLifecycleBootSettings(input), value);
    }
    for (const value of invalid) {
      const input = snapshot();
      input[index].value = value;
      assert.equal(readLifecycleBootSettings(input), null, value);
    }
  }
  const input = snapshot();
  input[1].default = "130s";
  assert.ok(readLifecycleBootSettings(input));
});

test("uncaptured lifecycle values require paired nulls and never infer applied defaults", () => {
  const input = snapshot().map((row) => ({
    ...row,
    value: null,
    source: null,
  }));
  assert.deepEqual(readLifecycleBootSettings(input), input);
  for (const change of [
    { value: "0s" },
    { source: "yaml" },
    { value: "" },
    { source: "" },
  ]) {
    const value = structuredClone(input);
    Object.assign(value[0], change);
    assert.equal(readLifecycleBootSettings(value), null);
  }
});

test("unknown, duplicated and private lifecycle rows cannot become an applied value or source", () => {
  const values = [
    undefined,
    null,
    {},
    [],
    snapshot().slice(1),
    [...snapshot(), snapshot()[0]],
    [snapshot()[0], snapshot()[0]],
  ];
  for (const change of [
    { key: "server.read_timeout" },
    { group: "server" },
    { value: 0 },
    { value: "PRIVATE_VALUE" },
    { value: "2s\n" },
    { default: "3s" },
    { source: "derived" },
    { source: "env" },
    { source: "console" },
    { source: "PRIVATE_SOURCE" },
    { restart_required: false },
    { env: "PRIVATE_OVERRIDE" },
    { url: "https://PRIVATE_HOST.invalid" },
  ]) {
    const value = snapshot();
    Object.assign(value[0], change);
    values.push(value);
  }
  const missing = snapshot();
  delete missing[1].source;
  values.push(missing);
  const falseDefault = snapshot();
  falseDefault[0].source = "default";
  values.push(falseDefault);
  for (const value of values)
    assert.equal(readLifecycleBootSettings(value), null);
  assert.ok(
    readLifecycleBootSettings(snapshot()),
    "fresh valid capture recovers after malformed input",
  );
});

test("present registry metadata preserves zero drain and rejects inconsistent lifecycle contracts", async () => {
  const { trustedParameterCatalog } = await import(
    "../src/parameterCatalog.ts"
  );
  assert.ok(readLifecycleBootSettings(snapshot(), trustedParameterCatalog()));
  for (const change of [
    (c) => (c.parameters[3].minimum = "1s"),
    (c) => (c.parameters[4].maximum = "1h"),
    (c) => (c.parameters[4].restart_required = false),
  ]) {
    const c = trustedParameterCatalog();
    change(c);
    assert.equal(readLifecycleBootSettings(snapshot(), c), null);
  }
  assert.equal(readLifecycleBootSettings(snapshot(), null), null);
  assert.ok(readLifecycleBootSettings(snapshot()));
});

// In a Kubernetes Pod an omitted drain_delay defaults to 10s and the row
// reports that default; outside the two known defaults the row is refused.
test("a Pod's 10s drain default parses, is shown as the row's default, and nothing else does", () => {
  const pod = snapshot();
  pod[0] = { ...pod[0], value: "10s", default: "10s", source: "default" };
  const parsed = readLifecycleBootSettings(pod);
  assert.ok(parsed);
  assert.equal(parsed[0].default, "10s");
  assert.equal(parsed[0].value, "10s");
  const explicit = snapshot();
  explicit[0] = { ...explicit[0], value: "2s", default: "10s", source: "yaml" };
  assert.equal(readLifecycleBootSettings(explicit)[0].default, "10s");
  const mismatch = snapshot();
  mismatch[0] = {
    ...mismatch[0],
    value: "2s",
    default: "10s",
    source: "default",
  };
  assert.equal(readLifecycleBootSettings(mismatch), null);
  const unknown = snapshot();
  unknown[0] = { ...unknown[0], default: "5s" };
  assert.equal(readLifecycleBootSettings(unknown), null);
  const shutdown = snapshot();
  shutdown[1] = { ...shutdown[1], default: "10s" };
  assert.equal(readLifecycleBootSettings(shutdown), null);
});
