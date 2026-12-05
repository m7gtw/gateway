import assert from "node:assert/strict";
import test from "node:test";
import { readLoggingBootSetting } from "../src/loggingSettings.ts";
const snapshot = (value = "warn", source = "yaml") => [
  {
    key: "logging.level",
    group: "logging",
    value,
    default: "info",
    source,
    restart_required: true,
  },
];
test("captured levels keep exact origin including explicit info instead of equality inference", () => {
  for (const [value, source] of [
    ["info", "default"],
    ["info", "yaml"],
    ["warn", "yaml"],
    ["error", "yaml"],
  ]) {
    const input = snapshot(value, source),
      parsed = readLoggingBootSetting(input);
    assert.equal(parsed.value, value);
    assert.equal(parsed.source, source);
    assert.equal(parsed.default, "info");
    assert.equal(parsed.restart_required, true);
    input[0].value = "error";
    assert.equal(parsed.value, value);
    parsed.source = "default";
    assert.equal(input[0].source, source);
  }
});
test("uncaptured value and origin remain paired null rather than an invented default", () => {
  assert.deepEqual(
    readLoggingBootSetting(snapshot(null, null)),
    snapshot(null, null)[0],
  );
  for (const [value, source] of [
    [null, "yaml"],
    ["info", null],
    [null, "default"],
    ["", null],
  ])
    assert.equal(readLoggingBootSetting(snapshot(value, source)), null);
});
test("the one known row rejects arbitrary level/source/default/fields and malformed arrays", () => {
  for (const value of [undefined, null, {}, [], [...snapshot(), ...snapshot()]])
    assert.equal(readLoggingBootSetting(value), null);
  for (const change of [
    { value: "debug" },
    { value: "WARN" },
    { value: "info\n" },
    { value: "PRIVATE_LEVEL" },
    { value: 1 },
    { source: "environment" },
    { source: "console" },
    { source: "PRIVATE_SOURCE" },
    { value: "warn", source: "default" },
    { group: "telemetry" },
    { key: "logging.format" },
    { default: "warn" },
    { restart_required: false },
    { endpoint: "PRIVATE_URL" },
    { env: "PRIVATE_ENV" },
  ]) {
    const x = snapshot();
    Object.assign(x[0], change);
    assert.equal(readLoggingBootSetting(x), null);
  }
  for (const field of [
    "key",
    "group",
    "value",
    "default",
    "source",
    "restart_required",
  ]) {
    const x = snapshot();
    delete x[0][field];
    assert.equal(readLoggingBootSetting(x), null);
  }
  assert.equal(
    readLoggingBootSetting(snapshot("error", "yaml")).value,
    "error",
  );
});

import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
test("logging reader uses trusted enum and refuses malformed present V8 metadata", () => {
  for (const v of [1, 7, 8])
    assert.ok(readLoggingBootSetting(snapshot(), trustedParameterCatalog(v)));
  const c = trustedParameterCatalog(8);
  c.parameters[65].values.push("private");
  assert.equal(readLoggingBootSetting(snapshot(), c), null);
  assert.ok(readLoggingBootSetting(snapshot()));
});
