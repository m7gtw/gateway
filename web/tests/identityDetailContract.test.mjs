import assert from "node:assert/strict";
import test from "node:test";
import { validIdentityDetail } from "../src/identityDetailContract.ts";
const fixture = () => ({
  kind: "keys",
  id: "key_synthetic",
  from: "2026-10-24T00:00:00Z",
  to: "2026-10-24T01:00:00Z",
  key: {
    id: "key_synthetic",
    alias: "Synthetic key",
    principal: "synthetic",
    team: "team_synthetic",
    kind: "virtual",
    allowed_models: ["chat-default"],
    scopes: ["route:chat"],
    source: "console",
  },
  policy: {
    state: "configured",
    note: "Configured ceiling only",
    enforced: true,
    source: "yaml",
    allowed_models: ["chat-default"],
    scopes: ["route:chat"],
    console_permissions: [],
  },
  usage: {
    state: "disabled",
    recent_state: "disabled",
    note: "Persisted metadata only",
    recent: [],
    has_more: false,
  },
  audit: {
    state: "restricted",
    note: "Not authorized",
    items: [],
    has_more: false,
  },
  limits: {
    state: "restricted",
    note: "Global counters unavailable",
    rpm_state: "restricted",
    quotas_state: "restricted",
  },
  operational_gates: { chat: true, responses: false },
});
test("detail contract accepts no-data states without inventing zero usage", () => {
  const value = fixture();
  assert.equal(validIdentityDetail(value, "keys", value.id), true);
  assert.equal(value.usage.summary, undefined);
});
test("detail contract rejects identity mismatch, invalid nested data and unexpected entity ownership", () => {
  for (const mutate of [
    (v) => (v.id = "other"),
    (v) => (v.key.id = "other"),
    (v) => (v.kind = "teams"),
    (v) => (v.key.scopes = null),
    (v) => (v.operational_gates.chat = "true"),
    (v) =>
      (v.team = {
        id: "team_synthetic",
        name: {},
        source: "console",
        version: 1,
      }),
    (v) => (v.user = { name: "unbound" }),
    (v) => (v.usage.summary = { requests: 0 }),
    (v) => (v.usage.recent = Array(51).fill({})),
    (v) => (v.audit.items = [null]),
    (v) => (v.policy.console_permissions = [3]),
    (v) => (v.limits.rpm = { items: [{}] }),
    (v) => (v.limits.quotas = { items: [{}] }),
    (v) => (v.to = v.from),
  ]) {
    const value = fixture();
    mutate(value);
    assert.equal(validIdentityDetail(value, "keys", "key_synthetic"), false);
  }
});
test("console user details accept explicit unavailable inference sections and configured console actions", () => {
  const value = fixture();
  delete value.key;
  value.kind = "users";
  value.id = "usr_synthetic";
  value.user = {
    id: value.id,
    name: "Synthetic user",
    role: "viewer",
    team_ids: [],
    version: 1,
    created_at: value.from,
  };
  value.policy.state = "console_role";
  value.policy.console_permissions = ["analytics:read"];
  value.usage.state = "unavailable";
  assert.equal(validIdentityDetail(value, "users", value.id), true);
});
