import assert from "node:assert/strict";
import test from "node:test";
import { healthcheckTargetStatus } from "../src/healthcheckTarget.ts";

const captured = (selection, source) => ({
  selection,
  source,
  restart_required: true,
});

test("only captured healthcheck selection/source pairs produce provenance labels", () => {
  for (const [selection, source, label] of [
    ["configured", "yaml", "Configured · YAML"],
    ["configured", "environment", "Configured · Environment"],
    ["derived", "derived", "Derived from listen"],
    [null, null, "Unavailable"],
  ]) {
    const value = captured(selection, source);
    const before = structuredClone(value);
    assert.equal(healthcheckTargetStatus(value), label);
    assert.deepEqual(
      value,
      before,
      "summary formatting cannot mutate captured state",
    );
  }
});

test("missing, partial and private snapshots never invent a selection or echo a destination", () => {
  const valid = captured("configured", "yaml");
  for (const value of [
    undefined,
    null,
    [],
    {},
    false,
    "PRIVATE_TARGET",
    { ...valid, url: "https://PRIVATE_TARGET.invalid/health" },
    { ...valid, host: "PRIVATE_HOST" },
    { ...valid, env: "PRIVATE_OVERRIDE" },
    { ...valid, configured: true },
    { ...valid, value: "PRIVATE_TARGET" },
    { ...valid, selection: "PRIVATE_TARGET" },
    { ...valid, source: "PRIVATE_OVERRIDE" },
    { ...valid, restart_required: false },
    { ...valid, restart_required: "true" },
    Object.fromEntries(
      Object.entries(valid).filter(([key]) => key !== "source"),
    ),
  ])
    assert.equal(healthcheckTargetStatus(value), "Unavailable");
  assert.equal(
    healthcheckTargetStatus(valid),
    "Configured · YAML",
    "valid state recovers after rejected snapshots",
  );
});

test("coupled selection and source reject inconsistent defaults or unavailable capture", () => {
  for (const selection of ["configured", "derived", null, true])
    for (const source of [
      "yaml",
      "environment",
      "derived",
      null,
      "default",
      "env",
      "console",
    ])
      if (
        !(
          (selection === "configured" &&
            ["yaml", "environment"].includes(source)) ||
          (selection === "derived" && source === "derived")
        )
      )
        assert.equal(
          healthcheckTargetStatus(captured(selection, source)),
          "Unavailable",
        );
});
