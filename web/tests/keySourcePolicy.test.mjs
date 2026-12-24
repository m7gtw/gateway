import { test } from "node:test";
import assert from "node:assert/strict";
import {
  normalizeSourceCIDR,
  parseSourceCIDRDraft,
  readKeySourcePolicy,
} from "../src/keySourcePolicy.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState, exampleFor } from "../src/endpointReference.ts";

test("source CIDR draft canonicalizes both families and rejects ambiguous or duplicate networks", () => {
  for (const [input, expected] of [
    ["192.0.2.99/24", "192.0.2.0/24"],
    ["2001:0db8::f/64", "2001:db8::/64"],
    ["2001:db8::192.0.2.1/128", "2001:db8::c000:201/128"],
    ["::/0", "::/0"],
    ["0.0.0.0/0", "0.0.0.0/0"],
  ])
    assert.equal(normalizeSourceCIDR(input), expected);
  for (const value of [
    "192.0.2.1",
    "example.com/24",
    "192.0.2.1:8080/24",
    "::ffff:192.0.2.1/128",
    "fe80::1%en0/64",
    "2001:db8::\t1/128",
    "192.000.2.1/24",
    "2001:db8::/129",
  ])
    assert.equal(normalizeSourceCIDR(value), null);
  assert.deepEqual(parseSourceCIDRDraft(""), []);
  assert.equal(parseSourceCIDRDraft("192.0.2.99/24\n192.0.2.0/24"), null);
  assert.equal(
    parseSourceCIDRDraft(Array(65).fill("192.0.2.0/24").join("\n")),
    null,
  );
});
test("source CIDR DTO has exact typed policy and never aliases or emits arbitrary fields", () => {
  const raw = {
    id: "vk_source",
    source: "console",
    version: 2,
    enabled: false,
    allowed_source_cidrs: ["192.0.2.0/24"],
  };
  assert.ok(
    readKeySourcePolicy({
      ...raw,
      id: "Bootstrap.Key",
      source: "yaml",
      version: 0,
    }),
  );
  assert.ok(
    readKeySourcePolicy({ ...raw, id: "a", source: "yaml", version: 0 }),
  );
  assert.equal(readKeySourcePolicy({ ...raw, id: "Bootstrap.Key" }), null);
  const parsed = readKeySourcePolicy(raw);
  assert.ok(parsed);
  parsed.allowed_source_cidrs[0] = "0.0.0.0/0";
  assert.equal(raw.allowed_source_cidrs[0], "192.0.2.0/24");
  for (const patch of [
    { allowed_source_cidrs: null },
    { allowed_source_cidrs: ["192.0.2.99/24"] },
    { version: -1 },
    { version: "2" },
    { source: "yaml" },
    { private_token: "PRIVATE" },
  ])
    assert.equal(readKeySourcePolicy({ ...raw, ...patch }), null);
});
test("source policy API examples fetch reviewed per-key version and never invent IDs or secrets", () => {
  const routes = endpoints.filter(
    (e) => e.path === "/api/v1/admin/keys/{id}/source-cidrs",
  );
  assert.equal(routes.length, 2);
  for (const route of routes) {
    const config = {
      admin_role: "admin",
      features: {
        ui: true,
        identity_management: true,
        source_ip_controls: false,
      },
      permissions: ["keys:read", "keys:manage"],
    };
    assert.equal(endpointState(route, config), "Available");
    const example = exampleFor(route, config, "http://localhost:8080");
    assert.match(example, /KEY_ID:\?Choose an actual/);
    assert.match(example, /--data-binary @-/);
    assert.doesNotMatch(example, /version:0|vk_example|--arg token/);
    if (route.method === "PUT") assert.match(example, /POLICY_VERSION=\$\(/);
    assert.equal(
      endpointState(route, {
        ...config,
        admin_role: "user",
        permissions: ["keys:read", "keys:manage"],
      }),
      route.method === "GET" ? "Available" : "Unavailable for role",
    );
  }
});
