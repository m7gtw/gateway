import assert from "node:assert/strict";
import test from "node:test";
import { readLoggingControl } from "../src/loggingControlState.ts";

const snapshot = (level = "warn", source = "console") => ({
  version: 4,
  override: source === "console" ? level : null,
  effective: { level, source },
  applied: { level, source },
  restart_required: false,
});

test("runtime severity uses a closed shape independent of immutable startup metadata", () => {
  for (const [level, source] of [
    ["info", "default"],
    ["info", "yaml"],
    ["warn", "yaml"],
    ["error", "console"],
  ]) {
    const input = snapshot(level, source),
      parsed = readLoggingControl(input);
    assert.deepEqual(parsed, input);
    input.applied.level = "info";
    input.effective.source = "console";
    assert.equal(parsed.applied.level, level);
    assert.equal(parsed.effective.source, source);
  }
  const unavailable = snapshot("warn", "yaml");
  unavailable.applied = { level: null, source: null };
  assert.deepEqual(readLoggingControl(unavailable), unavailable);
  unavailable.effective.source = null;
  assert.deepEqual(readLoggingControl(unavailable), unavailable);
});

test("malformed runtime state cannot echo private fields or fabricate applied sources", () => {
  for (const input of [
    null,
    undefined,
    [],
    "PRIVATE",
    {},
    { ...snapshot(), version: -1 },
    { ...snapshot(), version: 1.5 },
    { ...snapshot(), version: Number.MAX_SAFE_INTEGER + 1 },
    { ...snapshot(), restart_required: true },
    { ...snapshot(), endpoint: "PRIVATE_URL" },
  ])
    assert.equal(readLoggingControl(input), null);
  for (const key of Object.keys(snapshot())) {
    const input = snapshot();
    delete input[key];
    assert.equal(readLoggingControl(input), null);
  }
  for (const value of [
    "debug",
    "WARN",
    "warn\n",
    "PRIVATE_LEVEL",
    false,
    1,
    {},
    null,
  ]) {
    for (const key of ["effective", "applied"]) {
      const input = snapshot();
      input[key].level = value;
      assert.equal(readLoggingControl(input), null);
    }
  }
  for (const pair of [
    { level: null, source: "console" },
    { level: "warn", source: null },
    { level: "error", source: "console" },
    { level: "warn", source: "yaml" },
    { level: "warn", source: "PRIVATE_SOURCE" },
    { level: "warn", source: "console", secret: "PRIVATE" },
  ]) {
    const input = snapshot();
    input.applied = pair;
    assert.equal(readLoggingControl(input), null);
  }
});

test("persisted override and effective policy must agree, including known default semantics", () => {
  for (const input of [
    { ...snapshot(), override: null },
    { ...snapshot(), override: "error" },
    { ...snapshot(), override: "PRIVATE" },
    { ...snapshot(), effective: { level: "warn", source: "default" } },
    { ...snapshot(), effective: { level: "warn", source: null } },
    {
      ...snapshot(),
      effective: { level: "warn", source: "yaml", secret: "PRIVATE" },
    },
  ])
    assert.equal(readLoggingControl(input), null);
  assert.ok(readLoggingControl({ ...snapshot("info", "default"), version: 0 }));
  assert.ok(
    readLoggingControl({ ...snapshot(), version: Number.MAX_SAFE_INTEGER }),
  );
});
