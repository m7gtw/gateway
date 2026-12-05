import { test } from "node:test";
import assert from "node:assert/strict";
import { readSourceIPStartup } from "../src/sourceIPStartup.ts";
const state = () => ({
  enabled: true,
  client_ip_logging_enabled: false,
  trusted_proxies: ["192.0.2.0/24"],
  admin: { allowed_source_cidrs: [] },
  forwarded_for_max_hops: 32,
  forwarded_for_max_bytes: 4096,
  source: "yaml",
  restart_required: true,
  client_ip_logging_restart_required: false,
  recording_scope: "stdout_and_otlp_only",
});
test("source startup projection validates bounded privileged metadata and owns its arrays", () => {
  const input = state(),
    parsed = readSourceIPStartup(input);
  assert.ok(parsed);
  parsed.trusted_proxies[0] = "PRIVATE";
  assert.equal(input.trusted_proxies[0], "192.0.2.0/24");
  for (const patch of [
    { private_secret: "PRIVATE" },
    { trusted_proxies: ["0.0.0.0/0"] },
    { trusted_proxies: ["192.0.2.5/24"] },
    { enabled: false, client_ip_logging_enabled: true },
    { forwarded_for_max_hops: 0 },
    { forwarded_for_max_bytes: 16385 },
    { recording_scope: "sql" },
  ])
    assert.equal(readSourceIPStartup({ ...state(), ...patch }), null);
});
