import assert from "node:assert/strict";
import test from "node:test";
import { formatSeconds, readControlSync } from "../src/controlSync.ts";

const view = () => ({
  process_instance_id: "0123456789abcdef0123456789abcdef",
  interval: "5s",
  bound: "4s",
  stale_after: "30s",
  shared: true,
  last_success: "2026-12-06T10:00:00Z",
  age_seconds: 31,
  stale: true,
  refresh_rejected: false,
  failures: 2,
  trips: 4,
  stop_check_age_seconds: 31,
  propagation_bound_seconds: 36,
  emergency_stop: { applied_at: "2026-12-06T10:00:35Z", delay_seconds: 35 },
});

test("a replica's sync reads age, staleness and the emergency stop delay", () => {
  const out = readControlSync(view());
  assert.equal(out.processInstanceId, "0123456789abcdef0123456789abcdef");
  assert.equal(out.ageSeconds, 31);
  assert.equal(out.stale, true);
  assert.equal(out.refreshRejected, false);
  assert.equal(out.trips, 4);
  assert.equal(out.propagationBoundSeconds, 36);
  assert.deepEqual(out.lastStop, {
    delaySeconds: 35,
    appliedAt: "2026-12-06T10:00:35Z",
  });
});

test("a refresh refused by the replica reads as such", () => {
  const out = readControlSync({
    ...view(),
    stale: false,
    refresh_rejected: true,
  });
  assert.equal(out.stale, false);
  assert.equal(out.refreshRejected, true);
  const odd = readControlSync({ ...view(), refresh_rejected: "yes" });
  assert.equal(odd.refreshRejected, false);
});

test("before the first sync and without a stop the times are unknown", () => {
  const out = readControlSync({
    ...view(),
    age_seconds: null,
    stale: false,
    stop_check_age_seconds: null,
    propagation_bound_seconds: null,
    emergency_stop: null,
  });
  assert.equal(out.ageSeconds, null);
  assert.equal(out.lastStop, null);
  assert.equal(formatSeconds(out.ageSeconds), "unknown");
});

test("a malformed or unshared view reads as unavailable", () => {
  for (const bad of [
    null,
    [],
    "x",
    { ...view(), shared: false },
    { ...view(), process_instance_id: "not-an-id" },
    { ...view(), interval: 5 },
  ])
    assert.equal(readControlSync(bad), null);
  const odd = readControlSync({
    ...view(),
    age_seconds: -1,
    trips: 1.5,
    emergency_stop: { delay_seconds: "35" },
  });
  assert.equal(odd.ageSeconds, null);
  assert.equal(odd.trips, 0);
  assert.equal(odd.lastStop, null);
});

test("durations read in seconds, then minutes", () => {
  assert.equal(formatSeconds(0.25), "0.3 s");
  assert.equal(formatSeconds(36), "36 s");
  assert.equal(formatSeconds(600), "10 min");
});
