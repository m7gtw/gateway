import test from "node:test";
import assert from "node:assert/strict";
import { readLicenseSnapshot } from "../src/license.ts";
const good = () => ({
  version: 0,
  license: {
    status: "absent",
    source: "default",
    expires_at: null,
    enterprise_available: false,
  },
});
test("license metadata is strict and never accepts raw keys or invented availability", () => {
  assert.deepEqual(readLicenseSnapshot(good()), good());
  for (const modify of [
    (r) => (r.license.key = "secret"),
    (r) => (r.license.enterprise_available = true),
    (r) => (r.version = -1),
    (r) => (r.license.status = "custom"),
    (r) => (r.license.source = "environment"),
    (r) => (r.license.expires_at = Infinity),
  ]) {
    const r = good();
    modify(r);
    assert.throws(() => readLicenseSnapshot(r));
  }
});

const trial = (status = "valid") => ({
  version: 2,
  license: {
    kind: "trial",
    status,
    source: "console",
    fingerprint: "a".repeat(64),
    license_id: "synthetic-trial",
    activated_at: 1893456000,
    expires_at: 1894665600,
    enterprise_available: status === "valid",
    ...(status !== "valid" ? { configuration_read_only: true } : {}),
  },
});

test("trial metadata preserves activation, fixed duration and terminal states", () => {
  for (const status of ["valid", "expired", "clock_rollback", "unavailable"])
    assert.deepEqual(readLicenseSnapshot(trial(status)), trial(status));
  const inactive = {
    ...good(),
    license: {
      ...good().license,
      kind: "trial",
      status: "activation_required",
      source: "yaml",
    },
  };
  assert.deepEqual(readLicenseSnapshot(inactive), inactive);
  inactive.license.status = "not_yet_valid";
  assert.deepEqual(readLicenseSnapshot(inactive), inactive);
});

test("trial metadata refuses partial, extended or contradictory activation", () => {
  for (const mutate of [
    (r) => delete r.license.activated_at,
    (r) => (r.license.activated_at = null),
    (r) => (r.license.activated_at = -1),
    (r) => (r.license.expires_at = null),
    (r) => r.license.expires_at++,
    (r) => (r.license.kind = "enterprise"),
    (r) => delete r.license.kind,
    (r) => (r.license.configuration_read_only = true),
    (r) => (r.license.configuration_read_only = "true"),
    (r) => (r.license.status = "activation_required"),
    (r) => (r.license.key = "must-never-render"),
  ]) {
    const value = trial();
    mutate(value);
    assert.throws(() => readLicenseSnapshot(value));
  }
  for (const status of ["expired", "clock_rollback"]) {
    const value = trial(status);
    delete value.license.configuration_read_only;
    assert.throws(() => readLicenseSnapshot(value));
    value.license.configuration_read_only = false;
    assert.throws(() => readLicenseSnapshot(value));
  }
  for (const status of ["activation_required", "clock_rollback"]) {
    const value = good();
    value.license.status = status;
    assert.throws(() => readLicenseSnapshot(value));
  }
});
