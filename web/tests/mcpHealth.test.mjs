import assert from "node:assert/strict";
import test from "node:test";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
import { mcpDrift, mcpHealthSummary } from "../src/mcpHealth.ts";

const base = {
  server_id: "internal",
  reachable: true,
  tool_count: 3,
  granted_tools: 2,
  missing_tools: [],
  latency_ms: 41,
  checked_at: "2026-10-25T10:00:00Z",
  stale: false,
};

test("health summary distinguishes healthy, degraded, failed and unchecked", () => {
  assert.deepEqual(mcpHealthSummary(), { tone: "idle", text: "Not checked" });
  assert.deepEqual(mcpHealthSummary(base), {
    tone: "ok",
    text: "3 tools · 41 ms",
  });
  assert.equal(
    mcpHealthSummary({ ...base, missing_tools: ["gone"] }).text,
    "3 tools · 41 ms · 1 granted missing",
  );
  assert.equal(mcpHealthSummary({ ...base, stale: true }).tone, "warn");
  assert.deepEqual(
    mcpHealthSummary({
      ...base,
      reachable: false,
      error_class: "credentials_unavailable",
    }),
    { tone: "bad", text: "Credential unavailable" },
  );
  assert.equal(
    mcpHealthSummary({ ...base, reachable: false, error_class: "other" }).text,
    "Unreachable",
  );
});

test("health check example is an explicit CSRF-protected POST without body", () => {
  const entry = endpoints.find(
    (e) =>
      e.method === "POST" && e.path === "/api/v1/admin/mcp/servers/{id}/health",
  );
  assert.equal(entry.feature, "mcp_health_checks");
  const example = exampleFor(
    entry,
    { version: 1, models: [], features: {} },
    "https://gateway.example.com",
  );
  assert.match(example, /\/mcp\/servers\/[^/]+\/health/);
  assert.match(example, /-X POST/);
  assert.match(example, /X-CSRF-Token/);
  const call = example.slice(example.indexOf("-X POST"));
  assert.doesNotMatch(call, /--data/);
});

test("tool drift is described and turns the badge to warn", () => {
  const drifted = { ...base, changed_tools: ["lookup"], added_tools: ["new"] };
  assert.equal(mcpDrift(drifted), "added: new · schema changed: lookup");
  assert.equal(mcpHealthSummary(drifted).tone, "warn");
  assert.match(mcpHealthSummary(drifted).text, /tools changed/);
  assert.equal(mcpDrift({ ...base, added_tools: [], removed_tools: [] }), "");
});
