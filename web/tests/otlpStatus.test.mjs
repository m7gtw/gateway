import assert from "node:assert/strict";
import test from "node:test";
import { otlpStatus } from "../src/otlpStatus.ts";
const active = {
  enabled: true,
  configured: true,
  source: "default",
  restart_required: true,
};
test("OTLP boot metadata distinguishes captured sources, inactive exporters and missing capture", () => {
  for (const [source, label] of [
    ["default", "Default"],
    ["yaml", "YAML"],
    ["environment", "Environment"],
  ])
    assert.equal(
      otlpStatus({ ...active, source }),
      `Enabled · Configured · ${label}`,
    );
  assert.equal(
    otlpStatus({ ...active, enabled: false, configured: false, source: null }),
    "Disabled",
  );
  assert.equal(
    otlpStatus({ ...active, configured: false, source: null }),
    "Enabled · Unavailable",
  );
});
test("malformed OTLP metadata never becomes a status or raw destination", () => {
  for (const value of [
    undefined,
    null,
    [],
    true,
    "private.invalid",
    {},
    { ...active, enabled: "true" },
    { ...active, configured: 1 },
    { ...active, restart_required: false },
    { ...active, source: null },
    { ...active, source: "constructor" },
    { ...active, source: "PRIVATE_DESTINATION" },
    { ...active, enabled: false },
    { ...active, configured: false },
    { ...active, endpoint: "http://PRIVATE_DESTINATION.invalid" },
    Object.fromEntries(
      Object.entries(active).filter(([key]) => key !== "source"),
    ),
  ])
    assert.equal(otlpStatus(value), "Unavailable");
});
