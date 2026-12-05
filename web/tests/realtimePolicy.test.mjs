import assert from "node:assert/strict";
import test from "node:test";
import {
  readRealtimePolicy,
  readRealtimePolicyState,
  realtimeDraft,
  parseRealtimeDraft,
} from "../src/realtimePolicyState.ts";
const policy = () => ({
  max_session: "30m0s",
  max_sessions_per_key: 100,
  key_session_limits: {},
  default_max_output_tokens: 4096,
});
const snapshot = () => ({
  version: 4,
  override: null,
  effective: policy(),
  sources: Object.fromEntries(Object.keys(policy()).map((k) => [k, "default"])),
  restart_required: false,
  applies_to: "new_sessions",
});
test("Realtime state is closed, deep-owned and separate from startup metadata", () => {
  const v = snapshot();
  v.effective.key_session_limits = Object.fromEntries([
    ["__proto__", 7],
    ["constructor", 9],
  ]);
  v.sources.key_session_limits = "yaml";
  const parsed = readRealtimePolicyState(v);
  assert.deepEqual(parsed, v);
  v.effective.key_session_limits.__proto__ = 33;
  assert.equal(parsed.effective.key_session_limits.__proto__, 7);
  assert.equal({}.polluted, undefined);
  const raw = {
    ...policy(),
    max_session: "",
    max_sessions_per_key: 0,
    default_max_output_tokens: 0,
  };
  const active = {
    ...snapshot(),
    override: raw,
    sources: Object.fromEntries(
      Object.keys(policy()).map((k) => [k, "console"]),
    ),
  };
  assert.deepEqual(readRealtimePolicyState(active), active);
});
test("Realtime readers refuse malformed shapes and contradictory provenance without private echo", () => {
  for (const value of [
    null,
    [],
    "PRIVATE",
    {},
    { ...snapshot(), version: -1 },
    { ...snapshot(), version: 1.5 },
    { ...snapshot(), version: 2 ** 54 },
    { ...snapshot(), restart_required: true },
    { ...snapshot(), applies_to: "active_sessions" },
    { ...snapshot(), secret: "PRIVATE" },
  ])
    assert.equal(readRealtimePolicyState(value), null);
  for (const key of Object.keys(snapshot())) {
    const v = snapshot();
    delete v[key];
    assert.equal(readRealtimePolicyState(v), null);
  }
  for (const p of [
    { ...policy(), max_session: "59s" },
    { ...policy(), max_session: "24h1s" },
    { ...policy(), max_session: null },
    { ...policy(), max_sessions_per_key: 0 },
    { ...policy(), max_sessions_per_key: 1.2 },
    { ...policy(), default_max_output_tokens: 100001 },
    { ...policy(), key_session_limits: null },
    { ...policy(), key_session_limits: [] },
    { ...policy(), key_session_limits: { "": 1 } },
    { ...policy(), key_session_limits: { a: 0 } },
    { ...policy(), key_session_limits: { ["é".repeat(129)]: 1 } },
    { ...policy(), secret: "PRIVATE" },
  ])
    assert.equal(readRealtimePolicy(p), null);
  const v = snapshot();
  v.sources.max_session = "console";
  assert.equal(readRealtimePolicyState(v), null);
  v.sources.max_session = "default";
  v.effective.max_session = "1h";
  assert.equal(readRealtimePolicyState(v), null);
  const active = {
    ...snapshot(),
    override: policy(),
    sources: Object.fromEntries(
      Object.keys(policy()).map((k) => [k, "console"]),
    ),
  };
  active.override.default_max_output_tokens = 17;
  assert.equal(readRealtimePolicyState(active), null);
});
test("Realtime draft preserves sentinel defaults and rejects ambiguous/duplicate map entries", () => {
  const d = realtimeDraft(policy());
  d.max_session = "";
  d.max_sessions_per_key = "0";
  d.default_max_output_tokens = "0";
  d.keys = [
    { id: "__proto__", limit: "1" },
    { id: "é".repeat(128), limit: "100000" },
  ];
  const parsed = parseRealtimeDraft(d);
  assert.equal(parsed.max_sessions_per_key, 0);
  assert.equal(parsed.key_session_limits.__proto__, 1);
  for (const value of ["", "-1", "1e2", "01", "1.0", " 1", "100001"]) {
    const bad = { ...d, max_sessions_per_key: value };
    assert.equal(parseRealtimeDraft(bad), null);
  }
  assert.equal(
    parseRealtimeDraft({
      ...d,
      keys: [
        { id: "same", limit: "1" },
        { id: "same", limit: "2" },
      ],
    }),
    null,
  );
  assert.equal(
    parseRealtimeDraft({ ...d, keys: [{ id: "one", limit: "0" }] }),
    null,
  );
  assert.equal(
    parseRealtimeDraft({
      ...d,
      keys: Array.from({ length: 1025 }, (_, i) => ({
        id: String(i),
        limit: "1",
      })),
    }),
    null,
  );
});
