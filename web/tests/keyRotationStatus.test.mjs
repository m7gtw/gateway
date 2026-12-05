import { test } from "node:test";
import assert from "node:assert/strict";
import { readKeyRotationStatus } from "../src/keyRotationState.ts";

const state = () => ({
  provider: {
    enabled: true,
    current_configured: true,
    previous_configured: true,
    previous_read_enabled: true,
    source: "yaml",
    restart_required: true,
  },
  session: {
    enabled: true,
    current_configured: true,
    previous_configured: true,
    previous_valid_until: "2030-01-01T00:00:00Z",
    previous_verification_active: true,
    source: "yaml",
    restart_required: true,
  },
  reencrypt: {
    page_size: 256,
    timeout: "2m0s",
    max_ciphertext_mib: 128,
    source: "default",
    restart_required: false,
    requires_offline: true,
  },
});
test("rotation projection is finite, private and independently owned", () => {
  const raw = state(),
    parsed = readKeyRotationStatus(raw);
  assert.ok(parsed);
  parsed.provider.enabled = false;
  assert.equal(raw.provider.enabled, true);
  for (const patch of [
    { private_key_ref: "PRIVATE" },
    {
      session: {
        ...raw.session,
        previous_verification_active: true,
        enabled: false,
      },
    },
    { session: { ...raw.session, previous_valid_until: "PRIVATE" } },
    { session: { ...raw.session, previous_configured: false } },
    {
      provider: {
        ...raw.provider,
        previous_read_enabled: true,
        enabled: false,
      },
    },
    { reencrypt: { ...raw.reencrypt, page_size: 1001 } },
    { reencrypt: { ...raw.reencrypt, timeout: "1us" } },
    { reencrypt: { ...raw.reencrypt, max_ciphertext_mib: 1025 } },
    { reencrypt: { ...raw.reencrypt, requires_offline: false } },
  ])
    assert.equal(readKeyRotationStatus({ ...state(), ...patch }), null);
});
test("disabled and expired observations remain explicit without hiding staged policy", () => {
  const v = state();
  v.session.enabled = false;
  v.session.previous_verification_active = false;
  v.provider.enabled = false;
  v.provider.previous_read_enabled = false;
  assert.ok(readKeyRotationStatus(v));
  v.session.enabled = true;
  v.session.previous_valid_until = "2000-01-01T00:00:00Z";
  assert.ok(readKeyRotationStatus(v));
  v.session.previous_configured = false;
  v.session.previous_valid_until = null;
  assert.ok(readKeyRotationStatus(v));
});
